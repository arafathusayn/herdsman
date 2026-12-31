package daemon

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/herdr"
	"github.com/arafathusayn/herdsman/internal/launch"
	"github.com/arafathusayn/herdsman/internal/ops"
	"github.com/arafathusayn/herdsman/internal/policy"
	"github.com/arafathusayn/herdsman/internal/project"
	"github.com/arafathusayn/herdsman/internal/repoconfig"
	"github.com/arafathusayn/herdsman/internal/route"
	"github.com/arafathusayn/herdsman/internal/route/routechan"
	"github.com/arafathusayn/herdsman/internal/runtime"
	"github.com/arafathusayn/herdsman/internal/runtime/core"
	"github.com/arafathusayn/herdsman/internal/sys"
	"github.com/arafathusayn/herdsman/sdk/config"
	corev1 "github.com/arafathusayn/herdsman/sdk/core/v1"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
	"github.com/arafathusayn/herdsman/sdk/rpc"
)

// routeService is the daemon's RouteService. A start runs as one journaled
// operation, so a restarted daemon finishes it without a second agent.
type routeService struct {
	d *Daemon
}

// operationEffects adds the effects of a route's start and of the project
// records to the configured ones.
func (d *Daemon) operationEffects(db store.Conn) map[string]ops.Effect {
	d.worktrees = &WorktreeService{HerdrSocket: d.cfg.HerdrSocket, Report: &d.usageApp}
	d.teardowns = newTeardownJournal(d.worktrees)
	teardown := d.cfg.RouteTeardown
	if teardown == nil {
		teardown = teardownRoute(d.worktrees)
	}
	d.worktrees.Backend, d.worktrees.OnCore, d.worktrees.CoreTask = d.taskBackend, d.taskOnCore, d.coreTask
	d.worktrees.Procs = d.cfg.Core.Procs
	d.worktrees.Executions = func() (rows []store.Execution, err error) {
		err = d.ops.Read(func(c store.Conn) error { rows, err = store.Executions(c, "", ""); return err })
		return rows, err
	}
	if d.routeDown = d.cfg.RouteDown; d.routeDown == nil {
		d.routeDown = noRouteTasks(d.worktrees)
	}
	effects := route.Effects(route.Deps{Callers: d.callers, Channel: routechan.Run, Recovery: d.routeRecovery(), Down: d.routeDown, Teardown: teardown,
		Runtime: d.followingRegistry(), Executions: d.recordExecution, Services: daemonServices{d}, CoreChannel: coreChannel{d}, Channels: routeChannels{d}, CoreApp: d.coreApp, Policy: policyNow, Launches: d.launchesBefore})
	d.worktrees.tasks = d.taskJournal()
	maps.Copy(effects, d.worktrees.tasks.effects())
	maps.Copy(effects, d.teardowns.effects())
	for name, effect := range project.Effects(db) {
		effects[name] = effect
	}
	for name, effect := range d.cfg.Effects {
		effects[name] = effect
	}
	d.traceLaunches(effects)
	return effects
}

// policyNow is the policy that governs a repository at this moment.
func policyNow(repo string) (policy.Policy, error) {
	governing, _, err := repoPolicy(context.Background(), repo)
	return governing, err
}

// Up plans a route's start and journals it, or picks up the start already
// journaled for the route. The start runs in the background; Get reports it.
func (s *routeService) Up(ctx context.Context, req *daemonv1.UpRequest) (*daemonv1.UpResponse, error) {
	if fromBrowser(ctx) && !req.GetDryRun() {
		return nil, rpc.Errorf(rpc.PermissionDenied, "a browser cannot start a route, only preview it; use herdsman up at a terminal of this machine")
	}
	if err := browserFields(ctx, req, "route", "repo", "prompt", "adjutant_command", "adjutant_kind", "orchestrator_command", "orchestrator_kind", "no_adjutant", "dry_run"); err != nil {
		return nil, err
	}
	return afterExport(ctx, s.d, func() (*daemonv1.UpResponse, error) { return s.up(ctx, req) })
}

var errConfigChanged = errors.New("the repository's configuration changed while up checked the start")

func (s *routeService) up(ctx context.Context, req *daemonv1.UpRequest) (*daemonv1.UpResponse, error) {
	for changes := 0; ; {
		res, err := s.upOnce(ctx, req)
		if !errors.Is(err, errConfigChanged) {
			return res, err
		}
		changes++
		if changes >= 3 {
			return nil, rpc.Errorf(rpc.FailedPrecondition, "the repository's configuration changed three times in a row while up checked the start; wait for it to settle, then run up again")
		}
	}
}

// requestState is the request as JSON without the date: a date that rolls over
// at midnight and the order of a map do not change what a start may do. The
// bytes are taken when the first request is read, so later changes to q's
// slices, maps and pointers do not change the copy.
func requestState(q route.UpRequest) ([]byte, error) {
	q.Date = ""
	return json.Marshal(q)
}

func (s *routeService) upOnce(ctx context.Context, req *daemonv1.UpRequest) (*daemonv1.UpResponse, error) {
	q, err := s.request(req)
	if err != nil {
		return nil, err
	}
	first, err := requestState(q)
	if err != nil {
		return nil, rpc.Errorf(rpc.Internal, "compare the request: %v", err)
	}
	unchanged := func() error {
		fresh, err := s.request(req)
		if err != nil {
			return err
		}
		state, err := requestState(fresh)
		if err != nil {
			return rpc.Errorf(rpc.Internal, "compare the request: %v", err)
		}
		if !bytes.Equal(first, state) {
			return errConfigChanged
		}
		return nil
	}
	fault := func(point string) {
		if f := s.d.cfg.OpsFault; f != nil {
			f(point)
		}
	}
	// A start's names are chosen and journaled in one go, so that two starts
	// cannot choose the same.
	s.d.upMu.Lock()
	defer s.d.upMu.Unlock()
	starts, err := s.starts(route.UpKey(q.Repo, q.Route))
	if err != nil {
		return nil, err
	}
	state := route.ControlRunning
	if len(starts) > 0 {
		if state, err = s.controlState(q.Repo, q.Route, starts[len(starts)-1].ID); err != nil {
			return nil, err
		}
	}
	if state == route.ControlPaused || state == route.ControlStopped {
		if state == route.ControlStopped {
			tries, err := s.attempts(q.Repo, q.Route, starts)
			if err != nil {
				return nil, err
			}
			if err := s.refuseUndelivered(q.Route, tries); err != nil {
				return nil, err
			}
		}
		return nil, rpc.Errorf(rpc.FailedPrecondition, "the route is %s; bring it back with: herdsman resume %s", state, q.Route)
	}
	var latest *ops.Operation
	var tries []attempt
	persisted := ""
	if len(starts) > 0 && state != route.ControlDeleted {
		latest = starts[len(starts)-1]
		if tries, err = s.attempts(q.Repo, q.Route, starts); err != nil {
			return nil, err
		}
		if len(tries) == 0 {
			return nil, rpc.Errorf(rpc.FailedPrecondition, "the route was deleted while up looked at it; run up again")
		}
		if err := refuseResumed(q.Route, tries); err != nil {
			return nil, err
		}
		q.Date = route.DateOf(latest)
		persisted = route.BackendOf(latest)
		q.Named = route.NamesOf(latest)
	}
	if q.Held, err = s.heldNames(q.Repo, q.Route); err != nil {
		return nil, err
	}
	// The backend is chosen before anything is planned: a route that exists
	// keeps its own, and a backend this build cannot run stops the start with
	// a diagnostic rather than another backend.
	sel, rc, err := s.d.launchRuntime(req.GetRepo(), req.GetConfigPath(), req.GetBackend(), persisted)
	if err != nil {
		return nil, runtimeFailure(err)
	}
	q.Backend = sel.Backend
	if sel.Experimental && !req.GetDryRun() {
		s.d.logf("route %s: %s", q.Route, runtime.ExperimentNotice)
	}
	if sel.Backend == runtime.BackendCore {
		c := s.d.coreRT()
		if c == nil {
			return nil, runtimeFailure(runtime.Unavailable(runtime.BackendCore, "in this daemon: its launch socket is not open"))
		}
		endpoint, err := keptEndpoint(rc, latest, persisted)
		if err != nil {
			return nil, runtimeFailure(err)
		}
		q.Core = c.launchFor(keptApp(rc.Settings, latest), endpoint)
		// Harness kinds come from the core adapter registry, never herdr.
		q.Kinds = core.Kinds()
		if !req.GetDryRun() {
			c.watch(c.ctx, q.Core.Socket)
		}
		if latest != nil && latest.State != ops.OpDone {
			if err := refuseSecondPair(ctx, c, q, tries, req.GetContinue() || !startedOver(latest)); err != nil {
				return nil, err
			}
		}
	}
	var plan *route.UpPlan
	if req.GetContinue() && latest != nil {
		if latest.State != ops.OpDone {
			if err := route.AdmitJournaled(q.Policy, latest); err != nil {
				return nil, rpc.Errorf(rpc.FailedPrecondition, "%s", err.Error())
			}
		}
		plan, err = route.PlanOf(latest)
		if err != nil {
			return nil, rpc.Errorf(rpc.Internal, "the journaled start: %v", err)
		}
	} else if latest != nil && !startedOver(latest) {
		if plan, err = planAgain(q, latest); err != nil {
			return nil, err
		}
	} else {
		// A new start has the settings in force, or there is none.
		if !req.GetContinue() {
			if q.Launch, err = configuredLaunch(q, repoconfig.Load); err != nil {
				return nil, rpc.Errorf(rpc.InvalidArgument, "%s", err.Error())
			}
		}
		if plan, err = route.PlanUp(q); err != nil {
			return nil, rpc.Errorf(rpc.InvalidArgument, "%s", err.Error())
		}
	}
	if state == route.ControlDeleted {
		plan.Spec.Key = fmt.Sprintf("%s#%d", plan.Key, len(starts)+1)
	}
	if req.GetDryRun() {
		fault("up:planned")
		if err := unchanged(); err != nil {
			return nil, err
		}
		if why := s.lacksPolicyFile(plan.Spec, latest, req.GetContinue()); why != "" {
			plan.Text += "\nA real start would be refused: " + why + "\n"
		}
		return &daemonv1.UpResponse{Start: &daemonv1.RouteStart{
			Route: &corev1.RouteId{Value: q.Route}, State: "planned", Folder: plan.Folder, Inbox: plan.Inbox, Workspace: plan.Workspace, Plan: plan.Text, Backend: sel.Backend,
		}}, nil
	}
	// The steps of a start on its way take the caller from here on.
	if err := refuseOther(plan, latest, req.GetContinue()); err != nil {
		return nil, err
	}
	caller, err := s.verifiedCaller(ctx, req.GetCaller())
	if err != nil {
		return nil, err
	}
	verdicts := map[int]string{}
	for _, v := range req.GetVerdicts() {
		verdicts[int(v.GetStep())] = v.GetVerdict()
	}
	if len(verdicts) == 0 {
		verdicts = nil
	}
	if latest != nil && startedOver(latest) {
		acted := len(tries[len(tries)-1].verbs) > 0
		if plan.Spec, err = route.Retry(plan.Spec, latest, acted); err != nil {
			return nil, rpc.Errorf(rpc.Internal, "plan the start: %v", err)
		}
	}
	fault("up:submit")
	if err := unchanged(); err != nil {
		return nil, err
	}
	if why := s.lacksPolicyFile(plan.Spec, latest, req.GetContinue()); why != "" {
		return nil, rpc.Errorf(rpc.FailedPrecondition, "%s No new route start was recorded.", why)
	}
	// Not before the last refusal: the route keeps the caller of its last start.
	s.d.callers.Set(plan.Key, caller)
	op, err := s.begin(ctx, plan, latest, starts, verdicts, req.GetContinue())
	if err != nil {
		return nil, err
	}
	if c := s.d.coreRT(); c != nil {
		if ep, ok := route.CoreEndpointOf(op); ok {
			c.remember(q.Repo, q.Route, ep, route.CoreAppOf(op))
		}
	}
	s.d.driveLater(op.ID)
	return &daemonv1.UpResponse{Start: startOf(op)}, nil
}

// attempt is one start of a route with the verbs that acted on it.
type attempt struct {
	start *ops.Operation
	verbs []*ops.Operation
}

// attempts are the starts of a route since the last delete that holds, oldest
// first: the latest one and the failed ones it follows.
func (s *routeService) attempts(repo, name string, starts []*ops.Operation) ([]attempt, error) {
	undone := s.undone()
	var out []attempt
	for _, start := range slices.Backward(starts) {
		verbs, err := s.controlOps(repo, name, start.ID)
		if err != nil {
			return nil, err
		}
		if route.ControlStateUndone(verbs, undone) == route.ControlDeleted {
			break
		}
		out = append(out, attempt{start: start, verbs: verbs})
	}
	slices.Reverse(out)
	return out, nil
}

func operationsOf(tries []attempt) []*ops.Operation {
	var out []*ops.Operation
	for _, try := range tries {
		out = append(append(out, try.start), try.verbs...)
	}
	return out
}

// startedOver reports whether up makes a new start in place of this one.
func startedOver(op *ops.Operation) bool {
	return op.State == ops.OpFailed || op.State == ops.OpStale
}

// refuseResumed refuses to go on with a start, or to start the route over, when
// a resume has started its agents again since. The resume launched and told
// them in a history of its own, so up would do it a second time.
func refuseResumed(name string, tries []attempt) error {
	if tries[len(tries)-1].start.State == ops.OpDone {
		return nil
	}
	for _, try := range tries {
		if try.start.State != ops.OpDone && slices.ContainsFunc(try.verbs, route.Relaunches) {
			return rpc.Errorf(rpc.FailedPrecondition, "a start of the route did not finish and a resume has started its agents again since; up would launch or tell them a second time; %s", route.BeginAgain(name))
		}
	}
	return nil
}

// refuseUndelivered refuses to bring back a stopped route whose agents never
// got its task. A resume only tells agents to go on, so the task would be lost,
// and with it what a start sets up before it gives the task. A resume that is
// already journaled goes on.
func (s *routeService) refuseUndelivered(name string, tries []attempt) error {
	if n := len(tries); n > 0 {
		if verbs := tries[n-1].verbs; len(verbs) > 0 && inFlight(verbs[len(verbs)-1]) {
			return nil
		}
	}
	got, err := route.Delivered(operationsOf(tries), func(key string) (bool, error) {
		svc := s.d.noticeSvc()
		if svc == nil {
			return false, errors.New("this daemon serves no notices")
		}
		_, found, err := svc.ByKey(key)
		return found, err
	})
	if err != nil {
		return rpc.Errorf(rpc.FailedPrecondition, "whether the route's agents got its task cannot be read: %v", err)
	}
	if got {
		return nil
	}
	return rpc.Errorf(rpc.FailedPrecondition, "the route was stopped before its agents got its task, so there is no work to go on with; %s", route.BeginAgain(name))
}

// launchesBefore are the launches whose work a resume may carry on: those of
// the route's starts since its last delete that holds, and of their verbs, that
// were journaled before the resume.
func (d *Daemon) launchesBefore(_ context.Context, resume string) ([]string, error) {
	op, err := d.ops.Get(resume)
	if err != nil {
		return nil, err
	}
	s := &routeService{d: d}
	repo, name := route.RepoOf(op), route.Describe(op).Route
	starts, err := s.starts(route.UpKey(repo, name))
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(starts, func(start *ops.Operation) bool { return start.ID == startOfVerb(op) })
	if i < 0 {
		return nil, fmt.Errorf("the start of the resume %s is not in the journal", resume)
	}
	tries, err := s.attempts(repo, name, starts[:i+1])
	if err != nil {
		return nil, err
	}
	if len(tries) == 0 {
		return nil, fmt.Errorf("the route of the resume %s is deleted", resume)
	}
	last := &tries[len(tries)-1]
	last.verbs = slices.DeleteFunc(last.verbs, func(verb *ops.Operation) bool { return generationOf(verb) >= generationOf(op) })
	return route.LaunchIntents(operationsOf(tries))
}

// refuseSecondPair refuses a start on herdr-core while an agent that it does
// not take over can still be at work: it would launch a second one next to it.
// A start that goes on takes over the launches of the latest one; a newly
// planned one has only fresh launches, and the person chooses whether to go on
// with the agents there are, since the new plan can differ.
func refuseSecondPair(ctx context.Context, c *coreRuntime, q route.UpRequest, tries []attempt, goesOn bool) error {
	var adopted *ops.Operation
	ways := route.BeginAgain(q.Route)
	if goesOn {
		adopted = tries[len(tries)-1].start
	} else {
		ways = "go on with them with:\n  herdsman up " + q.Route + " --continue\nor " + ways
	}
	names := route.MayRunOf(ctx, c.provider(q.Core.Socket), operationsOf(tries), adopted)
	if len(names) == 0 {
		return nil
	}
	return rpc.Errorf(rpc.FailedPrecondition, "earlier launches of the route left agents that may still run: %s; %s", strings.Join(names, ", "), ways)
}

// heldNames are the names of every other route. A deleted one keeps its names,
// because undo of the delete brings its folder and inbox back.
func (s *routeService) heldNames(repo, name string) ([]route.Names, error) {
	starts, err := s.d.latestStarts()
	if err != nil {
		return nil, rpc.Errorf(rpc.Internal, "operations: %v", err)
	}
	var held []route.Names
	for _, op := range starts {
		facts := route.Describe(op)
		if route.RepoOf(op) == repo && facts.Route == name {
			continue
		}
		if names := route.NamesOf(op); names != nil {
			held = append(held, *names)
		} else {
			held = append(held, route.Names{Workspace: facts.Workspace, Orchestrator: route.OrchestratorOf(op)})
		}
	}
	return held, nil
}

// orchestratorOf is the name the route's newest start gave its orchestrator,
// empty when the journal holds none.
func (d *Daemon) orchestratorOf(repo, name string) string {
	starts, err := (&routeService{d: d}).starts(route.UpKey(repo, name))
	if err != nil || len(starts) == 0 {
		return ""
	}
	return route.OrchestratorOf(starts[len(starts)-1])
}

// refuseOther refuses to go on with a start in progress by a call that asks for
// something else, or that does not say what the start waits to be told.
func refuseOther(plan *route.UpPlan, latest *ops.Operation, resume bool) error {
	if latest == nil || latest.State == ops.OpDone || startedOver(latest) {
		return nil
	}
	name := route.Describe(latest).Route
	if !route.SamePlan(plan.Spec, latest) {
		return rpc.Errorf(rpc.FailedPrecondition, "the route's start in progress has a different plan; finish it with the same commands, prompt, pairing and settings, %s\nor %s", goOnWith(name), route.BeginAgain(name))
	}
	if !resume && route.WaitsForStartLine(latest) {
		return rpc.Errorf(rpc.FailedPrecondition, "the route's start waits for a person, who says that it is done with:\n  herdsman up %s --continue\nIt stopped with: %s", name, latest.Reason)
	}
	return nil
}

// begin decides which operation carries this call.
func (s *routeService) begin(ctx context.Context, plan *route.UpPlan, latest *ops.Operation, starts []*ops.Operation, verdicts map[int]string, resume bool) (*ops.Operation, error) {
	if latest == nil {
		if resume {
			return nil, rpc.Errorf(rpc.FailedPrecondition, "the route has no start to continue")
		}
		return s.submit(ctx, plan, starts, plan.Spec.Key)
	}
	switch latest.State {
	case ops.OpDone:
		if verdicts != nil {
			return nil, rpc.Errorf(rpc.FailedPrecondition, "the route's start is done; there is nothing to settle")
		}
		return latest, nil
	case ops.OpFailed, ops.OpStale:
		return s.submit(ctx, plan, starts, fmt.Sprintf("%s#%d", plan.Key, len(starts)+1))
	}
	if err := route.Continue(s.d.ops, s.d.callers, plan, latest, verdicts); err != nil {
		return nil, rpc.Errorf(rpc.FailedPrecondition, "%s", err.Error())
	}
	op, err := s.d.ops.Get(latest.ID)
	if err != nil {
		return nil, rpc.Errorf(rpc.Internal, "operation: %v", err)
	}
	return op, nil
}

// submit journals a new start under key. The folder can be there from an earlier
// one, a deleted one whose folder was kept included, so its prelude's markers
// get their commands first.
func (s *routeService) submit(ctx context.Context, plan *route.UpPlan, starts []*ops.Operation, key string) (*ops.Operation, error) {
	if err := route.NameMarkers(starts, plan.Folder); err != nil {
		return nil, rpc.Errorf(rpc.Internal, "the prelude's markers: %v", err)
	}
	spec := plan.Spec
	spec.Key = key
	op, err := s.d.ops.Submit(ctx, spec)
	if err != nil {
		var locked *ops.LockedError
		if errors.As(err, &locked) {
			return nil, err // afterExport answers for it
		}
		return nil, rpc.Errorf(rpc.Internal, "journal the start: %v", err)
	}
	return op, nil
}

// afterExport runs call again once the export that held it up has ended. The
// call makes all its checks again, since the wait can be long. A shutdown ends
// the wait: the call has journaled nothing yet, and the export may go on only
// in the next daemon.
func afterExport[T any](ctx context.Context, d *Daemon, call func() (T, error)) (T, error) {
	wait, stop := context.WithCancel(ctx)
	defer stop()
	d.mu.Lock()
	running := d.opsCtx
	d.mu.Unlock()
	if running != nil {
		defer context.AfterFunc(running, stop)()
	}
	for {
		res, err := call()
		if err == nil {
			return res, nil
		}
		err = d.ops.AwaitExport(wait, err)
		if wait.Err() != nil && ctx.Err() == nil {
			return res, rpc.Errorf(rpc.FailedPrecondition, "the daemon stopped while the call waited for an export; nothing was changed, so make the call again")
		}
		if err != nil {
			var locked *ops.LockedError
			if errors.As(err, &locked) {
				err = rpc.Errorf(rpc.FailedPrecondition, "%s", err.Error())
			}
			return res, err
		}
	}
}

// request fills a plan's request from the wire and the daemon's own facts.
func (s *routeService) request(req *daemonv1.UpRequest) (route.UpRequest, error) {
	name := req.GetRoute().GetValue()
	if name == "" {
		return route.UpRequest{}, rpc.Errorf(rpc.InvalidArgument, "the request names no route")
	}
	socket := req.GetHerdrSocket()
	if socket == "" {
		socket = s.d.cfg.HerdrSocket
	}
	governing, protected, err := repoPolicy(context.Background(), req.GetRepo())
	if err != nil {
		return route.UpRequest{}, rpc.Errorf(rpc.FailedPrecondition, "the repository's configuration: %v", err)
	}
	path := req.GetConfigPath()
	if path != "" {
		// The daemon's own folder means nothing to the caller.
		if !filepath.IsAbs(path) {
			path = filepath.Join(req.GetRepo(), path)
		}
		// The file does not govern the route, so a start that goes on is
		// checked too: it may not run under less than the file states.
		if err := repoconfig.AdmitFile(req.GetRepo(), path, limitsOf(governing)); err != nil {
			code := rpc.InvalidArgument
			var stricter *repoconfig.StricterError
			if errors.As(err, &stricter) {
				code = rpc.FailedPrecondition
			}
			return route.UpRequest{}, rpc.Errorf(code, "the configuration: %v", err)
		}
	}
	return route.UpRequest{
		Policy: governing, Protected: protected, SecretRefs: req.GetSecretRefs(),
		Route: name, Repo: req.GetRepo(), Prompt: req.GetPrompt(),
		AdjutantCommand: req.GetAdjutantCommand(), OrchestratorCommand: req.GetOrchestratorCommand(),
		AdjutantKind: req.GetAdjutantKind(), OrchestratorKind: req.GetOrchestratorKind(),
		NoAdjutant: req.GetNoAdjutant(), PairManual: req.GetPairManual(), ConfigPath: req.GetConfigPath(),
		HerdrSocket: socket, PrivateHome: s.d.cfg.PrivateHome, Executable: s.d.cfg.Executable,
		Date: orToday(req.GetDate(), s.d.cfg.Now()), PolicyFiles: policyFiles(s.d.cfg.Home), Kinds: req.GetKinds(),
	}, nil
}

// configuredLaunch is the [launch] section of the file a person named, over the
// user's own settings; nil when no file was named.
func configuredLaunch(q route.UpRequest, load func(config.Options) (*config.Result, error)) (*launch.Spec, error) {
	path := q.ConfigPath
	if path == "" {
		return nil, nil
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(q.Repo, path)
	}
	result, err := load(config.Options{ConfigPath: path, RepoRoot: q.Repo})
	if err != nil {
		return nil, fmt.Errorf("the configuration: %w", err)
	}
	spec, err := route.ConfigLaunch(result.Config.GetLaunch(), q.Repo)
	if err != nil {
		return nil, fmt.Errorf("the configuration: %w", err)
	}
	return spec, nil
}

// planAgain is the plan of up for a route whose latest start is done or on its
// way. Up starts nothing new then, so the user's settings for this repository
// alone, which can be younger than the start or of no use, do not get in its
// way: the same command without them goes on too. What goes on is the journaled
// plan, with the ids it reserved.
func planAgain(q route.UpRequest, latest *ops.Operation) (*route.UpPlan, error) {
	planWith := func(load func(config.Options) (*config.Result, error)) (*route.UpPlan, error) {
		var err error
		if q.Launch, err = configuredLaunch(q, load); err != nil {
			return nil, err
		}
		return route.PlanUp(q)
	}
	plan, err := planWith(repoconfig.Load)
	if q.ConfigPath != "" && (err != nil || latest.State != ops.OpDone && !route.SamePlan(plan.Spec, latest)) {
		if without, werr := planWith(config.Load); werr == nil && (latest.State == ops.OpDone || route.SamePlan(without.Spec, latest)) {
			plan, err = without, nil
		}
	}
	switch {
	case err != nil && latest.State == ops.OpDone:
		return nil, rpc.Errorf(rpc.InvalidArgument, "%s", err.Error())
	case err != nil:
		return nil, rpc.Errorf(rpc.InvalidArgument, "%s; the route has a start in progress: %s", err.Error(), goOnWith(q.Route))
	case latest.State == ops.OpDone || !route.SamePlan(plan.Spec, latest):
		return plan, nil // Nothing runs by it; a dry run shows it.
	}
	if err := route.AdmitJournaled(q.Policy, latest); err != nil {
		return nil, rpc.Errorf(rpc.FailedPrecondition, "%s", err.Error())
	}
	if plan, err = route.PlanOf(latest); err != nil {
		return nil, rpc.Errorf(rpc.Internal, "the journaled start: %v", err)
	}
	return plan, nil
}

func goOnWith(name string) string {
	return "go on with it as it was started, once what it waits for is done, with:\n  herdsman up " + name + " --continue"
}

func orToday(date string, now time.Time) string {
	if date != "" {
		return date
	}
	return now.Format("2006-01-02")
}

// lacksPolicyFile says why up makes no new start that would fail for want of a sandbox policy
// file, and what to do, or nothing. A start that is done or on its way is left alone. One that
// goes on repeats its recorded plan, so it never gets a file that the plan does not have.
func (s *routeService) lacksPolicyFile(spec ops.Spec, latest *ops.Operation, goesOn bool) string {
	if latest != nil && !startedOver(latest) {
		return ""
	}
	missing := "Herdsman could not find a regular file at " + strings.Join(policyPaths(s.d.cfg.Home), " or ") + "."
	if !goesOn {
		if !route.LacksPolicyFile(spec) {
			return ""
		}
		return "This route needs a sandbox policy file for its adjutant setup. " + missing + " Create or restore the file your tool uses and repeat the full up command. To run without an adjutant, use --no-adjutant."
	}
	if latest == nil || !route.StoppedWithoutPolicyFile(latest) {
		return ""
	}
	first := "There is one now."
	if len(policyFiles(s.d.cfg.Home)) == 0 {
		first = missing + " Create or restore the file your tool uses first."
	}
	return "This start was recorded without a sandbox policy file. --continue repeats that plan and cannot add a file. " + first +
		" From the same repository, repeat your original full herdsman up command, with its prompt, commands and options, without --continue. This makes a new plan using current settings."
}

// policyPaths are the places of the sandbox policy files of this account.
func policyPaths(home string) []string {
	return []string{filepath.Join(home, ".codex", "config.toml"), filepath.Join(home, ".claude", "settings.json")}
}

// policyFiles lists the sandbox policy files that exist for this account.
func policyFiles(home string) []string {
	var out []string
	for _, path := range policyPaths(home) {
		if st, err := os.Stat(path); err == nil && st.Mode().IsRegular() {
			out = append(out, path)
		}
	}
	return out
}

// connKey holds a request's connection in its context.
type connKey struct{}

// verifiedCaller builds the caller from what the kernel and the process table
// say about the socket's peer. Of the request it keeps only the pane, which
// herdr checks, and the confirmed checksum, which needs a verified terminal.
func (s *routeService) verifiedCaller(ctx context.Context, claimed *daemonv1.UpCaller) (route.Caller, error) {
	conn, ok := ctx.Value(connKey{}).(syscall.Conn)
	if !ok {
		return route.Caller{}, rpc.Errorf(rpc.PermissionDenied, "the request's connection has no peer to verify")
	}
	peer, err := sys.PeerCredentials(conn)
	if err != nil {
		return route.Caller{}, rpc.Errorf(rpc.PermissionDenied, "read the caller's credentials: %v", err)
	}
	if claimed.GetPid() != int64(peer.PID) {
		return route.Caller{}, rpc.Errorf(rpc.PermissionDenied, "the request claims process %d but comes from process %d", claimed.GetPid(), peer.PID)
	}
	identity, err := sys.Identify(peer.PID)
	if err != nil {
		return route.Caller{}, rpc.Errorf(rpc.PermissionDenied, "identify the caller: %v", err)
	}
	read := s.d.readProc
	if read == nil {
		read = systemProcFacts
	}
	facts := inspectCaller(peer.PID, read)
	caller := route.Caller{
		Pane: claimed.GetPane(), PID: peer.PID, Started: identity.Start, TTY: facts.tty,
		HarnessAncestor: facts.harness, CoreCommand: facts.coreCommand, Unread: facts.unread, Confirmed: claimed.GetConfirmedChecksum(),
	}
	// A caller is an agent when its process descends from a registered
	// core execution's process: evidence, never what the request says.
	if c := s.d.coreRT(); c != nil {
		if e, ok := c.callerExecution(ctx, peer.PID); ok {
			caller.Execution = e.ID
		}
	}
	return caller, nil
}

// procFacts is one process-table row.
type procFacts struct {
	ppid int
	tty  string
	herdr.Process
}

func systemProcFacts(pid int) (procFacts, error) {
	out, err := exec.Command("ps", "-o", "ppid=,tty=,command=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return procFacts{}, err
	}
	fields := strings.Fields(string(out))
	if len(fields) < 3 {
		return procFacts{}, fmt.Errorf("process %d: short process-table row", pid)
	}
	ppid, err := strconv.Atoi(fields[0])
	if err != nil {
		return procFacts{}, err
	}
	// A second read: a name may hold spaces, so it cannot share a row with
	// the command line.
	name, err := herdr.ProcessName(context.Background(), pid)
	if err != nil {
		return procFacts{}, err
	}
	return procFacts{ppid: ppid, tty: fields[1], Process: herdr.Process{Name: name, Command: strings.Join(fields[2:], " ")}}, nil
}

// callerFacts is what the process table says about a caller and its ancestors.
type callerFacts struct {
	// tty is the caller's controlling terminal.
	tty string
	// harness names a coding agent found among the caller and its ancestors.
	harness string
	// coreCommand names the program of the herdr-core terminal the caller
	// runs in, when that program is not a shell a person types in.
	coreCommand string
	// unread is the process at which reading the chain stopped short.
	unread int
}

// inspectCaller reads a process's controlling terminal and looks among it and
// its ancestors for a coding agent and for herdr-core. A script harness runs
// under an interpreter, so the first argument of a program counts as well as
// the program. The first two words of the command line count too, wherever the
// program's path ends: an agent's name there refuses the caller, never the
// reverse. The process just below a herdr-core process is the program
// herdr-core started in a terminal: the caller itself, or the ancestor it
// descends from. A holder sits below herdr-core's server, so a herdr-core
// process below another is not a terminal's program.
func inspectCaller(pid int, inspect func(int) (procFacts, error)) callerFacts {
	var out callerFacts
	var below herdr.Process // one step down the chain
	for depth := 0; pid > 1 && depth < 64; depth++ {
		facts, err := inspect(pid)
		if err != nil {
			out.unread = pid
			return out
		}
		if depth == 0 && facts.tty != "" && !strings.HasPrefix(facts.tty, "?") {
			out.tty = "/dev/" + facts.tty
		}
		program, args := facts.Split()
		words := strings.Fields(facts.Command)
		for _, path := range slices.Concat([]string{program}, args[:min(len(args), 1)], words[:min(len(words), 2)]) {
			if name := filepath.Base(path); slices.Contains(route.HarnessNames, name) {
				out.harness = name
				return out
			}
		}
		if depth > 0 && out.coreCommand == "" && facts.IsCore() && !below.IsCore() {
			out.coreCommand = route.CoreTerminalCommand(below)
		}
		below, pid = facts.Process, facts.ppid
	}
	if pid > 1 {
		out.unread = pid // the chain is longer than the walk
	}
	return out
}

// sortStarts orders starts oldest first: by the number in the key, which each
// new start increments, then by id, which sorts by time only to the millisecond.
func sortStarts(starts []*ops.Operation) {
	number := func(op *ops.Operation) int {
		i := strings.LastIndex(op.Key, "#")
		if i < 0 {
			return 1 // the first start's key carries no number
		}
		n, _ := strconv.Atoi(op.Key[i+1:])
		return n
	}
	slices.SortFunc(starts, func(a, b *ops.Operation) int {
		return cmp.Or(cmp.Compare(number(a), number(b)), strings.Compare(a.ID, b.ID))
	})
}

// starts returns the operations of one route's start, oldest first.
func (s *routeService) starts(key string) ([]*ops.Operation, error) {
	all, err := s.d.ops.List()
	if err != nil {
		return nil, rpc.Errorf(rpc.Internal, "operations: %v", err)
	}
	var out []*ops.Operation
	for _, op := range all {
		if op.Kind == route.OperationKind && (op.Key == key || strings.HasPrefix(op.Key, key+"#")) {
			out = append(out, op)
		}
	}
	sortStarts(out)
	return out, nil
}

// Get reports the latest start of one route.
func (s *routeService) Get(_ context.Context, req *daemonv1.RouteServiceGetRequest) (*daemonv1.RouteServiceGetResponse, error) {
	name := req.GetRoute().GetValue()
	if name == "" || req.GetRepo() == "" {
		return nil, rpc.Errorf(rpc.InvalidArgument, "the request needs a route and a repository")
	}
	starts, err := s.starts(route.UpKey(req.GetRepo(), name))
	if err != nil {
		return nil, err
	}
	if len(starts) == 0 {
		return nil, rpc.Errorf(rpc.NotFound, "no start is journaled for route %s", name)
	}
	start := startOf(starts[len(starts)-1])
	if start.Control, err = s.controlState(req.GetRepo(), name, start.GetOperation()); err != nil {
		return nil, err
	}
	return &daemonv1.RouteServiceGetResponse{Start: start}, nil
}

// List reports every journaled start.
func (s *routeService) List(context.Context, *daemonv1.RouteServiceListRequest) (*daemonv1.RouteServiceListResponse, error) {
	all, err := s.d.ops.List()
	if err != nil && !errors.Is(err, ops.ErrNotFound) {
		return nil, rpc.Errorf(rpc.Internal, "operations: %v", err)
	}
	out := &daemonv1.RouteServiceListResponse{}
	for _, op := range all {
		if op.Kind == route.OperationKind {
			start := startOf(op)
			if start.Control, err = s.controlState(route.RepoOf(op), start.GetRoute().GetValue(), op.ID); err != nil {
				return nil, err
			}
			out.Starts = append(out.Starts, start)
		}
	}
	return out, nil
}

func startOf(op *ops.Operation) *daemonv1.RouteStart {
	facts := route.Describe(op)
	start := &daemonv1.RouteStart{
		Operation: op.ID, Route: &corev1.RouteId{Value: facts.Route}, State: string(op.State), Reason: op.Reason,
		Folder: facts.Folder, Inbox: facts.Inbox, Workspace: facts.Workspace, Plan: op.Plan, Backend: route.BackendOf(op), Socket: facts.Socket,
	}
	for _, st := range op.Steps {
		start.Steps = append(start.Steps, &daemonv1.RouteStep{Ordinal: int32(st.Ordinal), Name: st.Name, Key: st.Key, State: string(st.State), Detail: st.Detail})
	}
	if facts.Inbox != "" {
		sum, approved, err := route.PairState(facts.Inbox)
		if route.BackendOf(op) == runtime.BackendCore {
			sum, approved, err = route.CorePairState(op)
		}
		if err == nil {
			pair := &daemonv1.PairStatus{Checksum: sum, Approved: approved}
			record := filepath.Join(facts.Inbox, "pair-approval.json")
			if route.BackendOf(op) == runtime.BackendCore {
				record = filepath.Join(facts.Folder, ".steps", "core-pair.json")
			}
			if approved {
				if _, err := os.Stat(record); err == nil {
					pair.Record = record
				}
			}
			start.Pair = pair
		}
	}
	return start
}
