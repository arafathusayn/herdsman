package daemon

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/herdr/herdrtest"
	"github.com/arafathusayn/herdsman/internal/notice"
	"github.com/arafathusayn/herdsman/internal/ops"
	"github.com/arafathusayn/herdsman/internal/route"
	"github.com/arafathusayn/herdsman/internal/runtime/core"
	"github.com/arafathusayn/herdsman/internal/runtime/core/coretest"
	"github.com/arafathusayn/herdsman/internal/sys"
	"github.com/arafathusayn/herdsman/sdk/client"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
	"github.com/arafathusayn/herdsman/sdk/rpc"
)

// soloRoute is a route with an orchestrator alone, driven through the daemon.
type soloRoute struct {
	t    *testing.T
	h    *harness
	w    *coretest.World // nil on the TUI
	c    *client.Client
	repo string
	req  *daemonv1.UpRequest
}

func newSoloRoute(t *testing.T, onCore bool) *soloRoute {
	t.Helper()
	r := &soloRoute{t: t}
	if onCore {
		r.h, r.w = newCoreHarness(t)
		r.w.OpenApp()
	} else {
		r.h = newHarness(t)
		herdrtest.ServeWorld(r.h.fx)
	}
	r.c = routeClient(t, r.h)
	r.repo = filepath.Join(r.h.ph, "proj")
	if err := os.MkdirAll(r.repo, 0o700); err != nil {
		t.Fatal(err)
	}
	git(t, r.repo, "init", "-q")
	git(t, r.repo, "-c", "user.name=t", "-c", "user.email=t@e", "commit", "-q", "--allow-empty", "-m", "base")
	if onCore {
		r.req = coreUp(r.repo)
		r.req.OrchestratorCommand = "claude"
	} else {
		r.req = upRequest(r.repo)
		r.req.DryRun, r.req.Caller = false, &daemonv1.UpCaller{Pid: int64(os.Getpid())}
	}
	r.req.NoAdjutant, r.req.AdjutantCommand = true, ""
	return r
}

func (r *soloRoute) up(dry, goOn bool) error {
	r.req.DryRun, r.req.Continue = dry, goOn
	_, err := r.c.Route.Up(r.t.Context(), r.req)
	return err
}

// confirm stands for the person who confirms the pair at a terminal.
func (r *soloRoute) confirm(op *ops.Operation) *ops.Operation {
	r.t.Helper()
	key := route.UpKey(r.repo, "harbor")
	caller, ok := r.h.d.callers.Get(key)
	if !ok {
		r.t.Fatal("no caller is recorded")
	}
	r.h.d.callers.Set(key, route.Caller{PID: caller.PID, Started: caller.Started, TTY: "/dev/ttys-fake"})
	if err := route.ResolveHalted(r.h.d.ops, op); err != nil {
		r.t.Fatal(err)
	}
	driven, err := r.h.d.ops.DriveWaiting(r.t.Context(), op.ID)
	if err != nil {
		r.t.Fatal(err)
	}
	return driven
}

const pendingPair = "pair is left pending"

// start runs up through its waits for a person until it ends or, with halts,
// until it has halted that often.
func (r *soloRoute) start(halts int) *ops.Operation {
	r.t.Helper()
	for i := 0; i < 9; i++ {
		var err error
		// The drive that halted lets go of the operation after it says so.
		eventually(r.t, func() bool {
			err = r.up(false, i > 0)
			return err == nil || !strings.Contains(err.Error(), "already being driven")
		})
		if err != nil {
			r.t.Fatal(err)
		}
		eventually(r.t, func() bool { return latestStart(r.t, r.h, r.repo).State != ops.OpRunning })
		op := latestStart(r.t, r.h, r.repo)
		if strings.Contains(op.Reason, pendingPair) {
			op = r.confirm(op)
		}
		if op.State != ops.OpStopped || i+1 == halts {
			return op
		}
	}
	r.t.Fatal("the start does not end")
	return nil
}

// pending starts the route until its pair waits for a person's confirmation.
func (r *soloRoute) pending() *ops.Operation {
	r.t.Helper()
	op := r.start(1)
	for i := 0; i < 5 && op.State == ops.OpStopped && !strings.Contains(op.Reason, pendingPair); i++ {
		eventually(r.t, func() bool {
			err := r.up(false, true)
			if err != nil && !strings.Contains(err.Error(), "already being driven") {
				r.t.Fatal(err)
			}
			return err == nil
		})
		eventually(r.t, func() bool { return latestStart(r.t, r.h, r.repo).State != ops.OpRunning })
		op = latestStart(r.t, r.h, r.repo)
	}
	if !strings.Contains(op.Reason, pendingPair) {
		r.t.Fatalf("the start does not wait for the approval: %s: %s", op.State, op.Reason)
	}
	return op
}

// brief is the effect of the step that gives the agent its task.
func (r *soloRoute) brief() string {
	if r.w != nil {
		return "core.brief"
	}
	return "route.brief"
}

// failed journals a start that fails after the step with effect.
func (r *soloRoute) failed(key, effect string) *ops.Operation {
	r.t.Helper()
	r.req.DryRun, r.req.Continue = false, false
	q, err := (&routeService{d: r.h.d}).request(r.req)
	if err != nil {
		r.t.Fatal(err)
	}
	if r.w != nil {
		sel, rc, err := r.h.d.launchRuntime(r.repo, "", "", "")
		if err != nil {
			r.t.Fatal(err)
		}
		endpoint, err := keptEndpoint(rc, nil, "")
		if err != nil {
			r.t.Fatal(err)
		}
		q.Backend, q.Core, q.Kinds = sel.Backend, r.h.d.coreRT().launchFor(rc.Settings, endpoint), core.Kinds()
	}
	plan, err := route.PlanUp(q)
	if err != nil {
		r.t.Fatal(err)
	}
	return r.failing(plan.Spec, key, effect)
}

func (r *soloRoute) failing(spec ops.Spec, key, effect string) *ops.Operation {
	r.t.Helper()
	var fields map[string]any
	if err := json.Unmarshal([]byte(spec.Steps[0].Spec), &fields); err != nil {
		r.t.Fatal(err)
	}
	fields["folder"] = "/dev/null/route"
	raw, err := json.Marshal(fields)
	if err != nil {
		r.t.Fatal(err)
	}
	last := 0
	for i, st := range spec.Steps {
		if st.Effect == effect {
			last = i
		}
	}
	spec.Key = key
	spec.Steps = append(append([]ops.StepSpec{}, spec.Steps[:last+1]...), ops.StepSpec{Name: "fail", Effect: "route.folder", Key: "fail", Spec: string(raw), Retry: ops.RetryIdempotent})
	op, err := r.h.d.ops.Submit(r.t.Context(), spec)
	if err != nil {
		r.t.Fatal(err)
	}
	if op = r.drive(op); op.State != ops.OpFailed {
		r.t.Fatalf("a start that has to fail: %+v", op)
	}
	return op
}

// drive runs a submitted operation through its waits for a person.
func (r *soloRoute) drive(op *ops.Operation) *ops.Operation {
	r.t.Helper()
	self, err := sys.Identify(os.Getpid())
	if err != nil {
		r.t.Fatal(err)
	}
	r.h.d.callers.Set(route.UpKey(r.repo, "harbor"), route.Caller{PID: self.PID, Started: self.Start})
	op, err = r.h.d.ops.DriveWaiting(r.t.Context(), op.ID)
	for i := 0; i < 5 && err == nil && op.State == ops.OpStopped; i++ {
		op = r.confirm(op)
	}
	if err != nil {
		r.t.Fatal(err)
	}
	return op
}

func (r *soloRoute) stop() {
	r.t.Helper()
	res, err := r.c.Route.Stop(r.t.Context(), &daemonv1.RouteServiceStopRequest{Route: r.req.Route, Repo: r.repo, GraceSeconds: 1})
	if err != nil || res.GetResult().GetState() != "done" {
		r.t.Fatalf("stop: %v %v", res, err)
	}
}

func (r *soloRoute) resume() {
	r.t.Helper()
	for range 9 {
		res, err := r.c.Route.Resume(r.t.Context(), &daemonv1.RouteServiceResumeRequest{Route: r.req.Route, Repo: r.repo, Caller: r.req.Caller})
		if err != nil {
			r.t.Fatal(err)
		}
		state := res.GetResult().GetState()
		if strings.Contains(res.GetResult().GetReason(), pendingPair) {
			op, err := r.h.d.ops.Get(res.GetResult().GetOperation())
			if err != nil {
				r.t.Fatal(err)
			}
			state = string(r.confirm(op).State)
		}
		if state == "done" {
			return
		}
		if state != "stopped" {
			r.t.Fatalf("resume: %v", res)
		}
	}
	r.t.Fatal("the resume does not end")
}

func (r *soloRoute) delete(keepFolder bool) {
	r.t.Helper()
	res, err := r.c.Route.Delete(r.t.Context(), &daemonv1.RouteServiceDeleteRequest{Route: r.req.Route, Repo: r.repo, Force: true, KeepFolder: keepFolder, KeepWorktrees: true})
	if err != nil || res.GetResult().GetState() != "done" {
		r.t.Fatalf("delete: %v %v", res, err)
	}
}

func (r *soloRoute) operations() int {
	r.t.Helper()
	list, err := r.h.d.ops.List()
	if err != nil {
		r.t.Fatal(err)
	}
	return len(list)
}

// refused checks that no way of running up starts anything, and returns what
// it says.
func (r *soloRoute) refused(when string) []string {
	r.t.Helper()
	before, said := r.operations(), []string{}
	for _, dry := range []bool{true, false} {
		for _, goOn := range []bool{false, true} {
			err := r.up(dry, goOn)
			if codeOf(err) != rpc.FailedPrecondition || !strings.Contains(err.Error(), "herdsman delete harbor --force") {
				r.t.Fatalf("%s: up (dry run %v, continue %v): %v", when, dry, goOn, err)
			}
			said = append(said, err.Error())
		}
	}
	if n := r.operations(); n != before {
		r.t.Fatalf("%s: a refused up journaled %d operations", when, n-before)
	}
	return said
}

// A resume starts and tells the agents of a failed start in a history of its
// own. Up does not start such a route over, however many starts failed since
// the last delete, because it would launch or tell the agents again.
func TestUpDoesNotStartOverWhatAResumeStartedAgain(t *testing.T) {
	for _, onCore := range []bool{false, true} {
		t.Run(map[bool]string{false: "herdr-tui", true: "herdr-core"}[onCore], func(t *testing.T) {
			r := newSoloRoute(t, onCore)
			first := r.failed(route.UpKey(r.repo, "harbor"), r.brief())
			r.stop()
			r.resume()
			r.refused("after the resume")

			// An earlier version could start it over; its start failed too.
			plan, err := route.PlanOf(first)
			if err != nil {
				t.Fatal(err)
			}
			r.failing(plan.Spec, plan.Key+"#2", "")
			for _, said := range r.refused("after another failed start") {
				if !strings.Contains(said, "resume") {
					t.Errorf("the refusal does not name the resume: %s", said)
				}
			}

			// The way out that the refusal names.
			r.delete(false)
			r.req.Prompt = "begin again"
			if op := r.start(0); op.State != ops.OpDone {
				t.Fatalf("up after the delete: %s: %s", op.State, op.Reason)
			}
		})
	}
}

// A resume that starts the agents again ends what up can do with a start, and
// one that only ends a pause does not.
func TestOnlyAResumeThatRelaunchesEndsAStart(t *testing.T) {
	for _, onCore := range []bool{false, true} {
		t.Run(map[bool]string{false: "herdr-tui", true: "herdr-core"}[onCore], func(t *testing.T) {
			r := newSoloRoute(t, onCore)
			r.failed(route.UpKey(r.repo, "harbor"), r.brief())
			res, err := r.c.Route.Pause(t.Context(), &daemonv1.RouteServicePauseRequest{Route: r.req.Route, Repo: r.repo})
			if err != nil || res.GetResult().GetState() != "done" {
				t.Fatalf("pause: %v %v", res, err)
			}
			r.resume()
			if err := r.up(true, true); err != nil {
				t.Fatalf("up after a pause: %v", err)
			}
			r.stop()
			r.resume()
			r.refused("after a resume that started the agents again")
		})
	}
}

// A resume tells the agents to go on. Before any of them got the route's task
// there is nothing to go on with, so a stopped route whose start came to an end
// or a halt before its brief is not resumed, and up and resume both name the
// way to begin again.
func TestAStoppedRouteWithoutItsTaskIsNotResumed(t *testing.T) {
	for _, c := range []struct {
		name     string
		core     bool
		adjutant bool
		start    func(*soloRoute) *ops.Operation
		state    ops.OpState
	}{
		{"herdr-tui, failed before the brief", false, false, func(r *soloRoute) *ops.Operation {
			return r.failed(route.UpKey(r.repo, "harbor"), "route.agent")
		}, ops.OpFailed},
		{"herdr-tui, the brief cut short", false, false, func(r *soloRoute) *ops.Operation {
			r.h.fx.Fail("agent.prompt", "internal")
			defer r.h.fx.Fail("agent.prompt", "")
			return r.start(1)
		}, ops.OpStopped},
		{"herdr-core, failed before any launch", true, false, func(r *soloRoute) *ops.Operation {
			r.w.Core.Fail("machine.exec", "internal")
			return r.start(1)
		}, ops.OpFailed},
		{"herdr-core, a pair at its first start line", true, true, func(r *soloRoute) *ops.Operation {
			return r.start(1)
		}, ops.OpStopped},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newSoloRoute(t, c.core)
			if c.adjutant {
				r.req.NoAdjutant, r.req.AdjutantCommand = false, "claude"
			}
			if op := c.start(r); op.State != c.state {
				t.Fatalf("the start: %s: %s", op.State, op.Reason)
			}
			r.stop()
			before := r.operations()
			for _, dry := range []bool{true, false} {
				_, err := r.c.Route.Resume(t.Context(), &daemonv1.RouteServiceResumeRequest{Route: r.req.Route, Repo: r.repo, DryRun: dry, Caller: r.req.Caller})
				if codeOf(err) != rpc.FailedPrecondition || !strings.Contains(err.Error(), "got its task") || !strings.Contains(err.Error(), "herdsman delete harbor --force") {
					t.Fatalf("resume (dry run %v): %v", dry, err)
				}
			}
			if n := r.operations(); n != before {
				t.Fatalf("a refused resume journaled %d operations", n-before)
			}
			for _, said := range r.refused("after the stop") {
				if !strings.Contains(said, "got its task") {
					t.Errorf("up says: %s", said)
				}
			}

			// The way that both name gives the agents the task.
			r.delete(false)
			if op := r.start(0); op.State != ops.OpDone {
				t.Fatalf("up after the delete: %s: %s", op.State, op.Reason)
			}
		})
	}
}

// A resume that failed after it started the agents leaves them at work, though
// the route counts as stopped. Another resume would start or tell them a second
// time, so it is refused until a stop has ended them, and then it carries on
// the work that the failed one had taken over.
func TestAResumeAfterAFailedOneNeedsAStop(t *testing.T) {
	for _, onCore := range []bool{false, true} {
		t.Run(map[bool]string{false: "herdr-tui", true: "herdr-core"}[onCore], func(t *testing.T) {
			r := newSoloRoute(t, onCore)
			if op := r.start(0); op.State != ops.OpDone {
				t.Fatalf("the start: %s: %s", op.State, op.Reason)
			}
			running := func() (n int) {
				if onCore {
					return len(r.w.Core.Live())
				}
				names, err := route.RunningAgents(t.Context(), latestStart(t, r.h, r.repo))
				if err != nil {
					t.Fatal(err)
				}
				return len(names)
			}
			texts := func() (n int) {
				for _, q := range r.h.srv.Requests() {
					if q.Method == "agent.prompt" {
						n++
					}
				}
				return n
			}
			stop := func(dry bool) string {
				res, err := r.c.Route.Stop(t.Context(), &daemonv1.RouteServiceStopRequest{Route: r.req.Route, Repo: r.repo, GraceSeconds: 1, DryRun: dry})
				if err != nil {
					t.Fatal(err)
				}
				return res.GetResult().GetState()
			}
			r.stop()
			if state := stop(false); state != "unchanged" {
				t.Fatalf("a second stop with nothing left: %s", state)
			}

			// Two rounds, because the first stop must not hide the second.
			for round := range 2 {
				start := latestStart(t, r.h, r.repo)
				verbs, err := (&routeService{d: r.h.d}).controlOps(r.repo, "harbor", start.ID)
				if err != nil {
					t.Fatal(err)
				}
				plan, err := route.PlanControl(t.Context(), route.ControlRequest{Verb: route.VerbResume, Start: start, Earlier: verbs, Generation: len(verbs) + 1, From: route.ControlStopped})
				if err != nil {
					t.Fatal(err)
				}
				last := "route.continue"
				if onCore {
					last = "core.brief"
				}
				r.failing(plan.Spec, plan.Spec.Key, last)
				if n := running(); n != 1 {
					t.Fatalf("round %d: the failed resume left %d agents", round, n)
				}
				var taken []notice.Notice
				if onCore {
					if taken = r.briefs(); len(taken) != 1 {
						t.Fatalf("round %d: the failed resume left the briefs %+v", round, taken)
					}
				}

				before, told := r.operations(), texts()
				for _, dry := range []bool{true, false} {
					_, err := r.c.Route.Resume(t.Context(), &daemonv1.RouteServiceResumeRequest{Route: r.req.Route, Repo: r.repo, DryRun: dry, Caller: r.req.Caller})
					if codeOf(err) != rpc.FailedPrecondition || !strings.Contains(err.Error(), "herdsman stop harbor, then resume") {
						t.Fatalf("round %d: resume (dry run %v): %v", round, dry, err)
					}
				}
				if r.operations() != before || running() != 1 || texts() != told {
					t.Fatalf("round %d: a refused resume did something", round)
				}

				if state := stop(true); state != "planned" {
					t.Fatalf("round %d: the plan of a stop: %s", round, state)
				}
				r.stop()
				if n := running(); n != 0 {
					t.Fatalf("round %d: the stop left %d agents", round, n)
				}
				if state := stop(false); state != "unchanged" {
					t.Fatalf("round %d: a stop after that: %s", round, state)
				}
				if round == 0 {
					continue
				}
				r.resume()
				if n := running(); n != 1 {
					t.Fatalf("%d agents run after the resume", n)
				}
				if onCore {
					if got := r.briefs(); len(got) != 1 || !strings.Contains(got[0].Previous, taken[0].ID) {
						t.Fatalf("after the resume the agent has the briefs %+v, not one that carries on %s", got, taken[0].ID)
					}
				}
			}
		})
	}
}

// A brief that a crash cut short right after it was sent has its record, and
// that is a delivery.
func TestABriefWithItsRecordIsDelivered(t *testing.T) {
	r := newSoloRoute(t, false)
	r.h.fx.Fail("agent.prompt", "internal")
	op := r.start(1)
	r.h.fx.Fail("agent.prompt", "")
	if op.State != ops.OpStopped {
		t.Fatalf("the start: %s: %s", op.State, op.Reason)
	}
	steps := filepath.Join(route.Describe(op).Folder, ".steps", op.ID)
	if err := os.MkdirAll(steps, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(steps, "sent-brief-"+route.OrchestratorOf(op)), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	r.stop()
	r.resume()
	r.refused("after the resume")
}

// The journal gives a resume the launches before it since the last delete, and
// none of a route that was deleted or of the resume itself.
func TestTheLaunchesBeforeAResume(t *testing.T) {
	r := newSoloRoute(t, true)
	if op := r.start(0); op.State != ops.OpDone {
		t.Fatalf("the first route: %s: %s", op.State, op.Reason)
	}
	r.stop()
	r.delete(true)
	key := route.UpKey(r.repo, "harbor")
	first := r.failed(key+"#2", r.brief())
	plan, err := route.PlanOf(first)
	if err != nil {
		t.Fatal(err)
	}
	// A failed start before the latest one, as a retry leaves it.
	r.failing(plan.Spec, key+"#3", r.brief())
	var want []string
	for range 2 {
		r.stop()
		r.resume()
		verbs, err := (&routeService{d: r.h.d}).controlOps(r.repo, "harbor", latestStart(t, r.h, r.repo).ID)
		if err != nil {
			t.Fatal(err)
		}
		resume := verbs[len(verbs)-1]
		if want == nil {
			if want, err = route.LaunchIntents([]*ops.Operation{first, latestStart(t, r.h, r.repo)}); err != nil {
				t.Fatal(err)
			}
		}
		got, err := r.h.d.launchesBefore(t.Context(), resume.ID)
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("before %s: %v %v, not %v", resume.Key, got, err, want)
		}
		own, err := route.LaunchIntents([]*ops.Operation{resume})
		if err != nil || len(own) != 1 {
			t.Fatalf("the resume's launches: %v %v", own, err)
		}
		want = append(want, own...)
	}
	if _, err := r.h.d.launchesBefore(t.Context(), "gone"); err == nil {
		t.Error("an unknown resume has launches")
	}
}

// A failed start that was not resumed is started over as before.
func TestUpStartsOverAFailedStartThatAnEarlierRouteResumed(t *testing.T) {
	r := newSoloRoute(t, false)
	key := route.UpKey(r.repo, "harbor")
	r.failed(key, "route.brief")
	r.stop()
	r.resume()
	r.delete(false)
	r.failed(key+"#2", "route.agent")
	if op := r.start(0); op.State != ops.OpDone {
		t.Fatalf("up after a new failure: %s: %s", op.State, op.Reason)
	}
}

// An agent of a failed start before the latest one counts as well, and the
// latest one's --continue does not take that agent over.
func TestUpSeesTheLiveAgentOfAnEarlierFailedStart(t *testing.T) {
	r := newSoloRoute(t, true)
	if op := r.start(1); op.State != ops.OpStopped || r.w.Core.Calls("terminal.run") != 1 {
		t.Fatalf("the first start: %s: %s", op.State, op.Reason)
	}
	first := latestStart(t, r.h, r.repo)
	plan, err := route.PlanOf(first)
	if err != nil {
		t.Fatal(err)
	}
	r.failing(plan.Spec, plan.Key+"#2", "")
	for i, said := range r.refused("with a live agent of the first start") {
		goesOn := i%2 == 1
		if !strings.Contains(said, "orchestrator") || strings.Contains(said, "--continue") == goesOn {
			t.Errorf("up (continue %v) says: %s", goesOn, said)
		}
	}
}

// With no launch reached, there is no agent to look for, and up goes on also
// when core gives no answer.
func TestUpAfterAFailureBeforeAnyLaunchDoesNotAskCore(t *testing.T) {
	r := newSoloRoute(t, true)
	r.w.Core.Fail("machine.exec", "internal")
	if op := r.start(1); op.State != ops.OpFailed || r.w.Core.Calls("terminal.run") != 0 {
		t.Fatalf("the first start: %s: %s", op.State, op.Reason)
	}
	asked := r.w.Core.Calls("terminal.list")
	r.w.Core.Fail("terminal.list", "internal")
	for _, goOn := range []bool{false, true} {
		if err := r.up(true, goOn); err != nil {
			t.Errorf("up (continue %v): %v", goOn, err)
		}
	}
	if n := r.w.Core.Calls("terminal.list"); n != asked {
		t.Errorf("core was asked %d times", n-asked)
	}
}

// A deleted route's work ended with it: a new route of the same name does not
// get its brief when its agents start again. Its own brief does carry over.
func TestAResumeCarriesOnlyTheRoutesOwnWork(t *testing.T) {
	r := newSoloRoute(t, true)
	r.req.Prompt = "old-brief"
	if op := r.start(0); op.State != ops.OpDone {
		t.Fatalf("the first route: %s: %s", op.State, op.Reason)
	}
	r.stop()
	r.delete(true)
	r.req.Prompt = "new-brief"
	if op := r.start(0); op.State != ops.OpDone {
		t.Fatalf("the new route: %s: %s", op.State, op.Reason)
	}
	for _, round := range []string{"first", "second"} {
		before := r.briefs()[0]
		r.stop()
		r.resume()
		briefs := r.briefs()
		if len(briefs) != 1 || !strings.Contains(briefs[0].Content, "new-brief") || !strings.Contains(briefs[0].Previous, before.ID) {
			t.Fatalf("after the %s resume the agent has the briefs %+v, before %s", round, briefs, before.ID)
		}
	}
}

// A start that waits for a person can be paused and brought back before its
// pair is approved. The resume tells the agents nothing, because the gate is
// closed and they have no work to go on with; the start goes on and gives each
// its brief once.
func TestAPauseBeforeThePairIsApprovedIsLifted(t *testing.T) {
	for _, c := range []struct {
		name          string
		adjutant      bool
		halts, briefs int
	}{
		{"orchestrator alone", false, 1, 1},
		{"pair, first start line", true, 1, 2},
		{"pair, second start line", true, 2, 2},
		{"pair, its approval", true, 0, 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newSoloRoute(t, true)
			if c.adjutant {
				r.req.NoAdjutant, r.req.AdjutantCommand = false, "claude"
			}
			waiting := func() *ops.Operation {
				if c.halts > 0 {
					return r.start(c.halts)
				}
				return r.pending()
			}()
			if waiting.State != ops.OpStopped {
				t.Fatalf("the start: %s: %s", waiting.State, waiting.Reason)
			}
			pause, err := r.c.Route.Pause(t.Context(), &daemonv1.RouteServicePauseRequest{Route: r.req.Route, Repo: r.repo})
			if err != nil || pause.GetResult().GetState() != "done" {
				t.Fatalf("pause: %v %v", pause, err)
			}
			res, err := r.c.Route.Resume(t.Context(), &daemonv1.RouteServiceResumeRequest{Route: r.req.Route, Repo: r.repo, Caller: r.req.Caller})
			if err != nil || res.GetResult().GetState() != "done" {
				t.Fatalf("resume: %v %v", res, err)
			}
			if got := r.notices(); len(got) != 0 {
				t.Fatalf("an agent outside an approved pair was told %+v", got)
			}
			if err := r.up(false, true); err != nil {
				t.Fatalf("up --continue: %v", err)
			}
			eventually(t, func() bool { return latestStart(t, r.h, r.repo).State != ops.OpRunning })
			op := latestStart(t, r.h, r.repo)
			for i := 0; i < 5 && op.State == ops.OpStopped; i++ {
				if strings.Contains(op.Reason, pendingPair) {
					op = r.confirm(op)
					continue
				}
				eventually(t, func() bool {
					err = r.up(false, true)
					return err == nil || !strings.Contains(err.Error(), "already being driven")
				})
				if err != nil {
					t.Fatal(err)
				}
				eventually(t, func() bool { return latestStart(t, r.h, r.repo).State != ops.OpRunning })
				op = latestStart(t, r.h, r.repo)
			}
			if op.State != ops.OpDone {
				t.Fatalf("the start after the resume: %s: %s", op.State, op.Reason)
			}
			if all, briefs := r.notices(), r.briefs(); len(all) != c.briefs || len(briefs) != c.briefs {
				t.Fatalf("the agents were told %+v", all)
			}
		})
	}
}

// A resume does not take an approval that is gone for a pair that was never
// approved: it goes on failing at the gate, whatever became of the pair's file.
func TestAResumeStillFailsWhenTheApprovalIsGone(t *testing.T) {
	for name, pairFile := range map[string]func(path string) error{
		"withdrawn":             func(string) error { return nil },
		"its file is lost":      os.Remove,
		"file of another start": func(path string) error { return os.WriteFile(path, []byte(`{"start":"another"}`), 0o600) },
	} {
		t.Run(name, func(t *testing.T) {
			r := newSoloRoute(t, true)
			op := r.start(0)
			if op.State != ops.OpDone {
				t.Fatalf("the start: %s: %s", op.State, op.Reason)
			}
			// Its brief is handled, so that the resume has something to say.
			svc := r.h.d.coreRT().provider(r.w.Core.Socket).Notices
			for _, n := range r.notices() {
				if _, err := svc.ReturnExecution(n.Execution, "test"); err != nil {
					t.Fatal(err)
				}
				if err := svc.Withdraw(n.Execution); err != nil {
					t.Fatal(err)
				}
			}
			plan, err := route.PlanOf(op)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(plan.Folder, ".steps", "core-pair.json")
			if _, err := os.Stat(path); err != nil {
				t.Fatal(err)
			}
			if err := pairFile(path); err != nil {
				t.Fatal(err)
			}
			pause, err := r.c.Route.Pause(t.Context(), &daemonv1.RouteServicePauseRequest{Route: r.req.Route, Repo: r.repo})
			if err != nil || pause.GetResult().GetState() != "done" {
				t.Fatalf("pause: %v %v", pause, err)
			}
			res, err := r.c.Route.Resume(t.Context(), &daemonv1.RouteServiceResumeRequest{Route: r.req.Route, Repo: r.repo, Caller: r.req.Caller})
			if err == nil && res.GetResult().GetState() == "done" {
				t.Fatal("the resume went past an approval that is gone")
			}
			if said := fmt.Sprint(res, err); !strings.Contains(said, "approved pair") {
				t.Fatalf("the resume says: %s", said)
			}
		})
	}
}

// briefs are the briefs of the agents that are to run.
func (r *soloRoute) briefs() []notice.Notice {
	r.t.Helper()
	return slices.DeleteFunc(r.notices(), func(n notice.Notice) bool { return n.Kind != notice.KindBrief })
}

// notices are all notices of the agents that are to run.
func (r *soloRoute) notices() []notice.Notice {
	r.t.Helper()
	var rows []store.Execution
	if err := r.h.d.ops.Read(func(c store.Conn) error {
		var err error
		rows, err = store.Executions(c, r.repo, "harbor")
		return err
	}); err != nil {
		r.t.Fatal(err)
	}
	var out []notice.Notice
	for _, row := range rows {
		if string(row.DesiredState) != "running" {
			continue
		}
		got, err := r.h.d.coreRT().provider(r.w.Core.Socket).Notices.List(row.ID)
		if err != nil {
			r.t.Fatal(err)
		}
		out = append(out, got...)
	}
	return out
}
