package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/arafathusayn/herdsman/internal/ops"
	"github.com/arafathusayn/herdsman/internal/route"
	"github.com/arafathusayn/herdsman/internal/runtime"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
	"github.com/arafathusayn/herdsman/sdk/rpc"
)

// controlCall is one lifecycle verb as the wire asks for it.
type controlCall struct {
	verb          route.Verb
	name, repo    string
	dryRun        bool
	note          string
	grace         time.Duration
	force         bool
	keepFolder    bool
	keepWorktrees bool
	teardown      bool
	caller        *daemonv1.UpCaller
	submitted     map[string]bool // the operation that this call itself made
}

// Pause interrupts a route's agents and holds its channel.
func (s *routeService) Pause(ctx context.Context, req *daemonv1.RouteServicePauseRequest) (*daemonv1.RouteServicePauseResponse, error) {
	res, err := s.control(ctx, controlCall{verb: route.VerbPause, name: req.GetRoute().GetValue(), repo: req.GetRepo(), dryRun: req.GetDryRun(), teardown: req.GetTeardown()})
	if err != nil {
		return nil, err
	}
	return &daemonv1.RouteServicePauseResponse{Result: res}, nil
}

// Resume continues a paused route or restarts a stopped one.
func (s *routeService) Resume(ctx context.Context, req *daemonv1.RouteServiceResumeRequest) (*daemonv1.RouteServiceResumeResponse, error) {
	res, err := s.control(ctx, controlCall{verb: route.VerbResume, name: req.GetRoute().GetValue(), repo: req.GetRepo(), dryRun: req.GetDryRun(), note: req.GetNote(), caller: req.GetCaller()})
	if err != nil {
		return nil, err
	}
	return &daemonv1.RouteServiceResumeResponse{Result: res}, nil
}

// Stop ends a route's sessions and keeps its work.
func (s *routeService) Stop(ctx context.Context, req *daemonv1.RouteServiceStopRequest) (*daemonv1.RouteServiceStopResponse, error) {
	res, err := s.control(ctx, controlCall{verb: route.VerbStop, name: req.GetRoute().GetValue(), repo: req.GetRepo(), dryRun: req.GetDryRun(), teardown: req.GetTeardown(), grace: time.Duration(req.GetGraceSeconds()) * time.Second})
	if err != nil {
		return nil, err
	}
	return &daemonv1.RouteServiceStopResponse{Result: res}, nil
}

// Delete removes a route, once a verified snapshot covers it.
func (s *routeService) Delete(ctx context.Context, req *daemonv1.RouteServiceDeleteRequest) (*daemonv1.RouteServiceDeleteResponse, error) {
	res, err := s.control(ctx, controlCall{verb: route.VerbDelete, name: req.GetRoute().GetValue(), repo: req.GetRepo(), dryRun: req.GetDryRun(), force: req.GetForce(), keepFolder: req.GetKeepFolder(), keepWorktrees: req.GetKeepWorktrees(), grace: time.Duration(req.GetGraceSeconds()) * time.Second})
	if err != nil {
		return nil, err
	}
	return &daemonv1.RouteServiceDeleteResponse{Result: res}, nil
}

// controlOps returns the verbs of one start of a route, oldest first.
func (s *routeService) controlOps(repo, name, startID string) ([]*ops.Operation, error) {
	all, err := s.d.ops.List()
	if err != nil && !errors.Is(err, ops.ErrNotFound) {
		return nil, rpc.Errorf(rpc.Internal, "operations: %v", err)
	}
	var out []*ops.Operation
	for _, op := range all {
		if !route.IsControlKind(op.Kind) {
			continue
		}
		verb := strings.TrimPrefix(op.Kind, "route.")
		if strings.HasPrefix(op.Key, route.ControlKeyPrefix(verb, repo, name, startID)) {
			out = append(out, op)
		}
	}
	slices.SortFunc(out, func(a, b *ops.Operation) int { return cmp.Compare(generationOf(a), generationOf(b)) })
	return out, nil
}

// generationOf reads a verb's number from its key. The number, not the id, is
// the order: it is assigned from the verbs already journaled.
func generationOf(op *ops.Operation) int {
	gen, _ := strconv.Atoi(op.Key[strings.LastIndex(op.Key, "#")+1:])
	return gen
}

// controlState is a route's lifecycle state.
func (s *routeService) controlState(repo, name, startID string) (string, error) {
	verbs, err := s.controlOps(repo, name, startID)
	if err != nil {
		return "", err
	}
	return route.ControlStateUndone(verbs, s.undone()), nil
}

// routeRecovery is what makes a route's delete undoable: the configured backend
// or the daemon's own undo, nil only before the journal is open.
func (d *Daemon) routeRecovery() route.Recovery {
	if d.cfg.Recovery != nil {
		return d.cfg.Recovery
	}
	if d.recovery == nil {
		return nil
	}
	return route.Pipeline{Recovery: d.recovery}
}

// deletable refuses a delete this daemon could not undo, before anything runs
// and even for a dry run, whose plan would otherwise promise it.
func (s *routeService) deletable(ctx context.Context, call controlCall, start *ops.Operation) error {
	if call.verb != route.VerbDelete {
		return nil
	}
	if s.d.routeRecovery() == nil {
		return rpc.Errorf(rpc.FailedPrecondition, "%s", route.ErrNoRecovery.Error())
	}
	if s.d.cfg.RouteDown == nil && !call.keepWorktrees {
		if err := s.d.routeDown(ctx, call.repo, route.Describe(start).Folder); err != nil {
			return rpc.Errorf(rpc.FailedPrecondition, "%s", err.Error())
		}
	}
	return nil
}

// noRouteTasks refuses while a worktree is recorded for one of the route's
// tasks. Freeing it needs a plan of its own, which names what would be lost.
func noRouteTasks(s *WorktreeService) func(context.Context, string, string) error {
	return func(ctx context.Context, repo, folder string) error {
		r, err := s.open(ctx, repo)
		if err != nil {
			return fmt.Errorf("the route's tasks cannot be read: %w; keep-worktrees deletes the route without them", err)
		}
		defer r.close()
		chosen, err := r.targets(ctx, WorktreeTeardownPlanRequest{Dir: repo, Route: folder})
		if err != nil {
			return fmt.Errorf("the route's tasks cannot be read: %w; keep-worktrees deletes the route without them", err)
		}
		var names []string
		for _, row := range chosen.rows {
			names = append(names, row.Task)
		}
		unplanned, warnings := r.unplanned(ctx, chosen)
		names = append(names, unplanned...)
		if len(names) == 0 {
			return nil
		}
		var doubts []string
		for _, row := range chosen.skipped {
			if slices.Contains(unplanned, row.Doubt.Task) {
				doubts = append(doubts, row.Doubt.Reason)
			}
		}
		said, first := "", "free them first with"
		if warnings = append(doubts, warnings...); len(warnings) > 0 {
			said = " (" + strings.Join(warnings, "; ") + ")"
			first = "settle that first, because down passes over such a task, and then free what is left with"
		}
		return fmt.Errorf("the route still has tasks: %s%s; %s: herdsman down --route %s, or pass keep-worktrees to leave them", strings.Join(names, ", "), said, first, folder)
	}
}

func inFlight(op *ops.Operation) bool {
	return op.State != ops.OpDone && op.State != ops.OpFailed && op.State != ops.OpStale
}

// unchanged says whether a verb already holds, and refuses one that cannot
// apply to the route's state.
func unchanged(verb route.Verb, state string) (bool, error) {
	if state == route.ControlDeleted && verb != route.VerbDelete {
		return false, rpc.Errorf(rpc.FailedPrecondition, "the route is deleted")
	}
	switch verb {
	case route.VerbPause:
		if state == route.ControlStopped {
			return false, rpc.Errorf(rpc.FailedPrecondition, "the route is stopped; there is nothing to pause")
		}
		return state == route.ControlPaused, nil
	case route.VerbResume:
		return state == route.ControlRunning, nil
	case route.VerbStop:
		return state == route.ControlStopped, nil
	}
	return state == route.ControlDeleted, nil
}

func (s *routeService) control(ctx context.Context, call controlCall) (*daemonv1.RouteControl, error) {
	if call.name == "" || call.repo == "" {
		return nil, rpc.Errorf(rpc.InvalidArgument, "the request needs a route and a repository")
	}
	if call.grace < 0 {
		return nil, rpc.Errorf(rpc.InvalidArgument, "the grace is negative")
	}
	if !call.dryRun {
		// A shutdown waits for the verb before it closes the database.
		_, release, e := s.d.recoveryContext()
		if e != nil {
			return nil, rpcFailure(ctx, e)
		}
		defer release()
	}
	var op *ops.Operation
	call.submitted = map[string]bool{}
	res, err := afterExport(ctx, s.d, func() (res *daemonv1.RouteControl, err error) {
		op, res, err = s.journalControl(ctx, call)
		return res, err
	})
	if op == nil {
		return res, err
	}
	return s.driveControl(ctx, call, op)
}

// journalControl returns the operation that carries the verb, or the answer
// when none has to run. The route's state decides about the verb, so no other
// verb of the route is journaled between the look at the state and this one.
// The operation runs after that, so that another call can report its progress.
func (s *routeService) journalControl(ctx context.Context, call controlCall) (*ops.Operation, *daemonv1.RouteControl, error) {
	lock, _ := s.d.verbLocks.LoadOrStore(route.UpKey(call.repo, call.name), &sync.Mutex{})
	lock.(*sync.Mutex).Lock()
	defer lock.(*sync.Mutex).Unlock()
	starts, err := s.starts(route.UpKey(call.repo, call.name))
	if err != nil {
		return nil, nil, err
	}
	if len(starts) == 0 {
		return nil, nil, rpc.Errorf(rpc.NotFound, "no start is journaled for route %s", call.name)
	}
	start := starts[len(starts)-1]
	if start.State == ops.OpRunning {
		return nil, nil, rpc.Errorf(rpc.FailedPrecondition, "the route is still starting; wait for up to finish")
	}
	verbs, err := s.controlOps(call.repo, call.name, start.ID)
	if err != nil {
		return nil, nil, err
	}
	state := route.ControlStateUndone(verbs, s.undone())
	if err := s.deletable(ctx, call, start); err != nil {
		return nil, nil, err
	}
	if call.verb == route.VerbResume && state == route.ControlStopped {
		// Each agent starts again, so the start must hold under today's policy.
		governing, err := policyNow(call.repo)
		if err != nil {
			return nil, nil, rpc.Errorf(rpc.FailedPrecondition, "the repository's configuration: %v", err)
		}
		if err := route.AdmitJournaled(governing, start); err != nil {
			return nil, nil, rpc.Errorf(rpc.FailedPrecondition, "%s", err.Error())
		}
	}
	if n := len(verbs); n > 0 && inFlight(verbs[n-1]) {
		return s.finishInFlight(ctx, call, verbs[n-1], state)
	}
	same, err := unchanged(call.verb, state)
	if err != nil {
		return nil, nil, err
	}
	left := route.FailedRelaunches(verbs)
	if same && (call.verb != route.VerbStop || len(left) == 0) {
		return nil, &daemonv1.RouteControl{State: "unchanged", Control: state}, nil
	}
	tries, err := s.attempts(call.repo, call.name, starts)
	if err != nil {
		return nil, nil, err
	}
	if call.verb == route.VerbResume && state == route.ControlStopped {
		if err := s.refuseUndelivered(call.name, tries); err != nil {
			return nil, nil, err
		}
		if err := route.CheckResume(ctx, start, len(left) > 0); err != nil {
			return nil, nil, rpc.Errorf(rpc.FailedPrecondition, "%s", err.Error())
		}
		if err := s.refuseSecondResume(ctx, call.name, start, left); err != nil {
			return nil, nil, err
		}
	}
	plan, err := route.PlanControl(ctx, route.ControlRequest{
		Verb: call.verb, Start: start, Earlier: operationsOf(tries), Generation: len(verbs) + 1, From: state, Note: call.note,
		Grace: call.grace, Force: call.force, KeepFolder: call.keepFolder, KeepWorktrees: call.keepWorktrees, Teardown: call.teardown, Date: s.d.cfg.Now().Format("2006-01-02"),
	})
	if err != nil {
		return nil, nil, rpc.Errorf(rpc.Internal, "plan the %s: %v", call.verb, err)
	}
	if call.dryRun {
		return nil, &daemonv1.RouteControl{State: "planned", Control: state, Plan: plan.Text, Snapshot: plan.Snapshot}, nil
	}
	if err := s.admit(ctx, call, start, state); err != nil {
		return nil, nil, err
	}
	op, err := s.d.ops.Submit(ctx, plan.Spec)
	if err != nil {
		var locked *ops.LockedError
		if errors.As(err, &locked) {
			return nil, nil, err // afterExport answers for it
		}
		return nil, nil, rpc.Errorf(rpc.Internal, "journal the %s: %v", call.verb, err)
	}
	call.submitted[op.ID] = true
	return op, nil, nil
}

// refuseSecondResume refuses a resume while an agent that a failed one started
// can still be at work: on herdr-core it would launch a second one next to it,
// and on the TUI tell that agent everything again. A stop ends the agent and
// gives its work back, for the next resume to carry on.
func (s *routeService) refuseSecondResume(ctx context.Context, name string, start *ops.Operation, left []*ops.Operation) error {
	if len(left) == 0 {
		return nil
	}
	var running []string
	if route.BackendOf(start) == runtime.BackendCore {
		c := s.d.coreRT()
		if c == nil {
			return runtimeFailure(runtime.Unavailable(runtime.BackendCore, "in this daemon: its launch socket is not open"))
		}
		endpoint, _ := route.CoreEndpointOf(start)
		running = route.MayRunOf(ctx, c.provider(endpoint.Socket), left, nil)
	} else {
		var err error
		if running, err = route.RunningAgents(ctx, start); err != nil {
			return rpc.Errorf(rpc.Unavailable, "%s", err.Error())
		}
	}
	if len(running) == 0 {
		return nil
	}
	return rpc.Errorf(rpc.FailedPrecondition, "an earlier resume failed and left agents that may still run: %s; end them with: herdsman stop %s, then resume", strings.Join(running, ", "), name)
}

// admit makes the checks only a real run needs.
func (s *routeService) admit(ctx context.Context, call controlCall, start *ops.Operation, state string) error {
	if call.verb == route.VerbDelete && !call.force {
		running, err := route.RunningAgents(ctx, start)
		if err != nil {
			return rpc.Errorf(rpc.Unavailable, "%s", err.Error())
		}
		if len(running) > 0 {
			return rpc.Errorf(rpc.FailedPrecondition, "agents still run: %s; stop the route first, or pass force", strings.Join(running, ", "))
		}
	}
	if call.verb == route.VerbResume && state == route.ControlStopped {
		return s.attestResume(ctx, call)
	}
	return nil
}

// attestResume records who asked, because a restart approves the pair again.
func (s *routeService) attestResume(ctx context.Context, call controlCall) error {
	caller, err := s.verifiedCaller(ctx, call.caller)
	if err != nil {
		return err
	}
	s.d.callers.Set(route.UpKey(call.repo, call.name), caller)
	return nil
}

// finishInFlight picks up the route's unfinished verb. Only the same verb may
// do that; a different one waits until a person settles the first.
func (s *routeService) finishInFlight(ctx context.Context, call controlCall, op *ops.Operation, state string) (*ops.Operation, *daemonv1.RouteControl, error) {
	if op.Kind != route.KindOf(call.verb) {
		return nil, nil, rpc.Errorf(rpc.FailedPrecondition, "operation %s (%s) has not finished: %s", op.ID, op.Kind, op.Reason)
	}
	if call.dryRun {
		return nil, &daemonv1.RouteControl{Operation: op.ID, State: string(op.State), Reason: op.Reason, Control: state, Plan: op.Plan, Snapshot: route.SnapshotOf(op)}, nil
	}
	if call.verb == route.VerbResume {
		if err := s.attestResume(ctx, call); err != nil {
			return nil, nil, err
		}
		if err := route.ResolveHalted(s.d.ops, op); err != nil {
			return nil, nil, rpc.Errorf(rpc.FailedPrecondition, "%s", err.Error())
		}
	}
	return op, nil, nil
}

// driveControl runs the verb. It outlives the caller's connection, so a client
// that goes away cannot leave the route half way through a step. Nor does a
// shutdown cancel it: a step cut short can need a person to settle it.
func (s *routeService) driveControl(ctx context.Context, call controlCall, op *ops.Operation) (*daemonv1.RouteControl, error) {
	drive := s.d.ops.Drive
	if call.submitted[op.ID] {
		drive = s.d.ops.DriveWaiting // The recovery pass of a new daemon can be first.
	}
	done, err := drive(context.WithoutCancel(ctx), op.ID)
	if errors.Is(err, ops.ErrBusy) {
		if done, err = s.d.ops.Get(op.ID); err != nil {
			return nil, rpc.Errorf(rpc.Internal, "operation: %v", err)
		}
		return s.controlResult(call, done)
	}
	if done == nil {
		return nil, rpc.Errorf(rpc.Internal, "%s: %v", call.verb, err)
	}
	if err != nil && done.Reason == "" {
		done.Reason = fmt.Sprintf("%v", err)
	}
	return s.controlResult(call, done)
}

func (s *routeService) controlResult(call controlCall, op *ops.Operation) (*daemonv1.RouteControl, error) {
	verbs, err := s.controlOps(call.repo, call.name, startOfVerb(op))
	if err != nil {
		return nil, err
	}
	state := route.ControlStateUndone(verbs, s.undone())
	return &daemonv1.RouteControl{Operation: op.ID, State: string(op.State), Reason: op.Reason, Control: state, Plan: op.Plan, Snapshot: route.SnapshotOf(op)}, nil
}

// startOfVerb reads the start a verb acts on from its key.
func startOfVerb(op *ops.Operation) string {
	key := op.Key[strings.LastIndex(op.Key, "@")+1:]
	return key[:strings.LastIndex(key, "#")]
}

// teardownRoute stops the task processes of a route folder through the
// worktree service. The command showed its plan and was confirmed, so what the
// service plans is approved.
func teardownRoute(s *WorktreeService) func(context.Context, string, string) error {
	return func(ctx context.Context, repo, folder string) error {
		plans, err := s.TeardownPlan(ctx, WorktreeTeardownPlanRequest{Dir: repo, Route: folder})
		if err != nil {
			return err
		}
		var failed []error
		if len(plans.Unplanned) > 0 {
			failed = append(failed, fmt.Errorf("what these tasks run was not stopped: %s; %s", strings.Join(plans.Unplanned, ", "), strings.Join(plans.Warnings, "; ")))
		}
		if len(plans.Plans) == 0 {
			return errors.Join(failed...)
		}
		done, err := s.Teardown(ctx, WorktreeTeardownRequest{Dir: repo, Plans: plans.Plans})
		if err != nil {
			return errors.Join(append(failed, err)...)
		}
		for _, report := range done.Reports {
			if report.Error != "" {
				failed = append(failed, fmt.Errorf("%s: %s", report.Task, report.Error))
			}
		}
		return errors.Join(failed...)
	}
}
