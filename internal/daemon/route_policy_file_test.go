package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/ops"
	"github.com/arafathusayn/herdsman/internal/route"
	"github.com/arafathusayn/herdsman/internal/runtime/core"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
	"github.com/arafathusayn/herdsman/sdk/rpc"
)

const (
	noPolicyFile = "This route needs a sandbox policy file for its adjutant setup."
	recordedBare = "This start was recorded without a sandbox policy file."
)

// policyRoute is a route with an adjutant, on an account with no policy file.
type policyRoute struct {
	*soloRoute
	file string // one that is made later
}

func newPolicyRoute(t *testing.T, onCore bool) *policyRoute {
	t.Helper()
	r := &policyRoute{soloRoute: newSoloRoute(t, onCore)}
	r.req.NoAdjutant, r.req.AdjutantCommand = false, "claude"
	home := r.h.d.cfg.Home
	for _, path := range policyFiles(home) {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	r.file = filepath.Join(home, ".codex", "config.toml")
	return r
}

func (r *policyRoute) write(path, text string) {
	r.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		r.t.Fatal(err)
	}
}

// goOn is up --continue as the command sends it: with none of the plan's options.
func (r *policyRoute) goOn(dry bool) (*daemonv1.UpResponse, error) {
	return r.c.Route.Up(r.t.Context(), &daemonv1.UpRequest{Route: r.req.GetRoute(), Repo: r.repo, Caller: r.req.GetCaller(), Date: "2031-01-01", Continue: true, DryRun: dry})
}

func (r *policyRoute) starts() []*ops.Operation {
	r.t.Helper()
	starts, err := (&routeService{d: r.h.d}).starts(route.UpKey(r.repo, "harbor"))
	if err != nil {
		r.t.Fatal(err)
	}
	return starts
}

func (r *policyRoute) plan() *route.UpPlan {
	r.t.Helper()
	r.req.DryRun, r.req.Continue = false, false
	s := &routeService{d: r.h.d}
	q, err := s.request(r.req)
	if err != nil {
		r.t.Fatal(err)
	}
	sel, rc, err := r.h.d.launchRuntime(r.repo, "", "", "")
	if err != nil {
		r.t.Fatal(err)
	}
	if q.Backend = sel.Backend; r.w != nil {
		endpoint, err := keptEndpoint(rc, nil, "")
		if err != nil {
			r.t.Fatal(err)
		}
		c := r.h.d.coreRT()
		q.Core, q.Kinds = c.launchFor(keptApp(rc.Settings, nil), endpoint), core.Kinds()
	}
	plan, err := route.PlanUp(q)
	if err != nil {
		r.t.Fatal(err)
	}
	return plan
}

// failed journals a start as an earlier version did, without a policy file, and runs it.
func (r *policyRoute) failed(edit func(*ops.Spec)) *ops.Operation {
	r.t.Helper()
	spec := r.plan().Spec
	if edit != nil {
		edit(&spec)
	}
	op, err := r.h.d.ops.Submit(r.t.Context(), spec)
	if err != nil {
		r.t.Fatal(err)
	}
	if op, err = r.h.d.ops.DriveWaiting(r.t.Context(), op.ID); err != nil || op.State != ops.OpFailed {
		r.t.Fatalf("the earlier start: %+v %v", op, err)
	}
	return op
}

func isChannelStep(st ops.StepSpec) bool {
	return st.Effect == "route.inbox" || st.Effect == "core.channel"
}

func channelStep(t *testing.T, op *ops.Operation) ops.Step {
	t.Helper()
	i := slices.IndexFunc(op.Steps, func(st ops.Step) bool { return isChannelStep(st.StepSpec) })
	if i < 0 {
		t.Fatal("the start has no step for the inbox")
	}
	return op.Steps[i]
}

func onBothBackends(t *testing.T, test func(t *testing.T, onCore bool)) {
	for name, onCore := range map[string]bool{"tui": false, "core": true} {
		t.Run(name, func(t *testing.T) { test(t, onCore) })
	}
}

func wantRefusal(t *testing.T, err error, says ...string) {
	t.Helper()
	if codeOf(err) != rpc.FailedPrecondition {
		t.Fatalf("no refusal: %v", err)
	}
	for _, want := range says {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("no %q in: %v", want, err)
		}
	}
}

func TestANewStartWithoutAPolicyFileIsRefused(t *testing.T) {
	onBothBackends(t, func(t *testing.T, onCore bool) {
		r := newPolicyRoute(t, onCore)
		home := r.h.d.cfg.Home
		plan := r.plan()
		wantRefusal(t, r.up(false, false), noPolicyFile, filepath.Join(home, ".codex", "config.toml"), filepath.Join(home, ".claude", "settings.json"), "--no-adjutant", "repeat the full up command", "No new route start was recorded.")
		if n := len(r.starts()); n != 0 {
			t.Errorf("%d starts are in the journal", n)
		}
		for _, path := range []string{plan.Folder, plan.Inbox} {
			if mayExist(path) {
				t.Errorf("%s was made", path)
			}
		}
		if _, there := r.h.d.callers.Get(route.UpKey(r.repo, "harbor")); there {
			t.Error("the caller was recorded")
		}
		if _, e := r.h.d.route("harbor"); e == nil {
			t.Error("the route has a channel")
		}

		// The preview has the plan, and says the same.
		r.req.DryRun = true
		res, err := r.c.Route.Up(t.Context(), r.req)
		if err != nil {
			t.Fatal(err)
		}
		if text := res.GetStart().GetPlan(); !strings.Contains(text, "route: harbor") || !strings.Contains(text, "A real start would be refused: "+noPolicyFile) || strings.Contains(text, "was recorded") {
			t.Errorf("the preview:\n%s", text)
		}

		r.write(r.file, "")
		if res, err = r.c.Route.Up(t.Context(), r.req); err != nil || strings.Contains(res.GetStart().GetPlan(), "refused") {
			t.Errorf("a preview with the file: %v, %v", res.GetStart().GetPlan(), err)
		}
		if err := r.up(false, false); err != nil {
			t.Fatal(err)
		}
		waitHalt(t, r.c, r.repo)
		if st := channelStep(t, latestStart(t, r.h, r.repo)); st.State != ops.StepDone || !strings.Contains(st.Spec, r.file) {
			t.Errorf("the step for the inbox: %s %s", st.State, st.Spec)
		}
	})
}

// A start that failed for want of the file goes on only as a new one, by the full command.
func TestAStartRecordedWithoutAPolicyFileIsNotContinued(t *testing.T) {
	onBothBackends(t, func(t *testing.T, onCore bool) {
		r := newPolicyRoute(t, onCore)
		was := r.failed(nil)
		key := route.UpKey(r.repo, "harbor")
		same := func() {
			t.Helper()
			if now := r.starts(); len(now) != 1 || now[0].ID != was.ID || channelStep(t, now[0]).Spec != channelStep(t, was).Spec {
				t.Errorf("the journal changed: %d starts", len(now))
			}
			if _, there := r.h.d.callers.Get(key); there {
				t.Error("the caller was recorded")
			}
		}
		full := []string{recordedBare, "repeat your original full herdsman up command", "with its prompt, commands and options", "without --continue"}
		_, err := r.goOn(false)
		wantRefusal(t, err, append(full, r.file, "first")...)
		same()
		wantRefusal(t, r.up(false, false), noPolicyFile)
		same()

		r.write(r.file, "")
		_, err = r.goOn(false)
		wantRefusal(t, err, append(full, "There is one now.")...)
		if strings.Contains(err.Error(), "herdsman up harbor") || strings.Contains(err.Error(), "could not find") {
			t.Errorf("it names a command that does not work, or a file that is there: %v", err)
		}
		same()
		res, err := r.goOn(true)
		if err != nil || !strings.Contains(res.GetStart().GetPlan(), was.Plan) || !strings.Contains(res.GetStart().GetPlan(), "A real start would be refused: "+recordedBare) {
			t.Errorf("the preview: %v, %v", res.GetStart().GetPlan(), err)
		}

		// The full command on another day keeps the folder, the date and the names.
		r.req.Date = "2031-01-01"
		if err := r.up(false, false); err != nil {
			t.Fatal(err)
		}
		waitHalt(t, r.c, r.repo)
		now := latestStart(t, r.h, r.repo)
		if now.ID == was.ID || route.Describe(now) != route.Describe(was) || route.DateOf(now) != route.DateOf(was) || route.OrchestratorOf(now) != route.OrchestratorOf(was) {
			t.Errorf("%+v became %+v", route.Describe(was), route.Describe(now))
		}
		if st := channelStep(t, now); st.State != ops.StepDone || !strings.Contains(st.Spec, r.file) {
			t.Errorf("the step for the inbox: %s %s", st.State, st.Spec)
		}
	})
}

// A setup that is there, or that nobody can look at, is for the steps to judge.
func TestASetupThatMayBeThereIsNotCalledMissing(t *testing.T) {
	onBothBackends(t, func(t *testing.T, onCore bool) {
		for name, hidden := range map[string]bool{"there": false, "cannot be looked at": true} {
			setup := func(t *testing.T, inbox string) {
				t.Helper()
				if hidden && os.Geteuid() == 0 {
					t.Skip("root can look at everything")
				}
				if err := os.WriteFile(filepath.Join(inbox, "setup.json"), []byte("{}"), 0o600); err != nil {
					t.Fatal(err)
				}
				if hidden {
					if err := os.Chmod(inbox, 0); err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { _ = os.Chmod(inbox, 0o700) })
				}
			}
			silent := func(t *testing.T, res *daemonv1.UpResponse, err error) {
				t.Helper()
				if err != nil || strings.Contains(res.GetStart().GetPlan(), "would be refused") {
					t.Errorf("the preview: %v, %v", res.GetStart().GetPlan(), err)
				}
			}
			t.Run(name+", first start", func(t *testing.T) {
				r := newPolicyRoute(t, onCore)
				inbox := r.plan().Inbox
				if err := os.MkdirAll(inbox, 0o700); err != nil {
					t.Fatal(err)
				}
				setup(t, inbox)
				r.req.DryRun = true
				res, err := r.c.Route.Up(t.Context(), r.req)
				silent(t, res, err)
				if err := r.up(false, false); err != nil {
					t.Fatal(err)
				}
				waitHalt(t, r.c, r.repo)
				if n := len(r.starts()); n != 1 {
					t.Errorf("%d starts", n)
				}
			})
			for _, goesOn := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s, after a failure, continue %v", name, goesOn), func(t *testing.T) {
					r := newPolicyRoute(t, onCore)
					setup(t, route.Describe(r.failed(nil)).Inbox)
					r.req.DryRun = true
					res, err := r.c.Route.Up(t.Context(), r.req)
					if goesOn {
						res, err = r.goOn(true)
					}
					silent(t, res, err)
					if goesOn {
						_, err = r.goOn(false)
					} else {
						err = r.up(false, false)
					}
					if hidden { // What the pair enrolled cannot be read either.
						if err == nil || !strings.Contains(err.Error(), "permission denied") {
							t.Errorf("a closed inbox: %v", err)
						}
						return
					}
					if err != nil {
						t.Fatal(err)
					}
					waitHalt(t, r.c, r.repo)
					if st := channelStep(t, latestStart(t, r.h, r.repo)); len(r.starts()) != 2 || st.State != ops.StepDone {
						t.Errorf("%d starts, the step for the inbox is %s: %s", len(r.starts()), st.State, st.Detail)
					}
				})
			}
		}
	})
}

// A start that got past its inbox failed for another reason, whatever its list says and
// even when the setup is gone by now. The full command could send its person back here.
func TestALaterFailureIsContinuedAsBefore(t *testing.T) {
	onBothBackends(t, func(t *testing.T, onCore bool) {
		for name, gone := range map[string]bool{"with its setup": false, "the setup is gone": true} {
			t.Run(name, func(t *testing.T) {
				r := newPolicyRoute(t, onCore)
				setup := filepath.Join(r.plan().Inbox, "setup.json")
				r.write(setup, "{}")
				if onCore { // A channel of core is registered with its setup.
					if err := os.MkdirAll(filepath.Join(filepath.Dir(setup), "state"), 0o700); err != nil {
						t.Fatal(err)
					}
				}
				r.failed(func(spec *ops.Spec) {
					i := slices.IndexFunc(spec.Steps, isChannelStep)
					folder := strings.Replace(spec.Steps[0].Spec, `"folder":"`, `"folder":"/dev/null`, 1)
					spec.Steps = append(slices.Clone(spec.Steps[:i+1]), ops.StepSpec{Name: "fail", Effect: "route.folder", Key: "fail", Spec: folder, Retry: ops.RetryIdempotent})
				})
				if st := channelStep(t, latestStart(t, r.h, r.repo)); st.State != ops.StepDone {
					t.Fatalf("the step for the inbox is %s: %s", st.State, st.Detail)
				}
				if gone {
					if err := os.Remove(setup); err != nil {
						t.Fatal(err)
					}
				}
				if _, err := r.goOn(false); err != nil {
					t.Fatal(err)
				}
				waitHalt(t, r.c, r.repo)
				if n := len(r.starts()); n != 2 {
					t.Errorf("%d starts", n)
				}
			})
		}
	})
}

func TestARouteThatNeedsNoPolicyFileStarts(t *testing.T) {
	onBothBackends(t, func(t *testing.T, onCore bool) {
		r := newPolicyRoute(t, onCore)
		r.req.NoAdjutant, r.req.AdjutantCommand = true, ""
		if err := r.up(false, false); err != nil {
			t.Fatal(err)
		}
		waitHalt(t, r.c, r.repo)
	})
}

// Whoever takes the files away has no new start to make, and up says how the route is.
func TestAStartOnItsWayAsksForNoPolicyFile(t *testing.T) {
	onBothBackends(t, func(t *testing.T, onCore bool) {
		r := newPolicyRoute(t, onCore)
		r.write(r.file, "")
		if err := r.up(false, false); err != nil {
			t.Fatal(err)
		}
		if state := waitHalt(t, r.c, r.repo).GetState(); state != "stopped" {
			t.Fatalf("the start is %s", state)
		}
		if err := os.Remove(r.file); err != nil {
			t.Fatal(err)
		}
		for _, goOn := range []bool{false, true} {
			if err := r.up(false, goOn); err != nil && (strings.Contains(err.Error(), noPolicyFile) || strings.Contains(err.Error(), recordedBare)) {
				t.Errorf("continue %v: %v", goOn, err)
			}
			waitHalt(t, r.c, r.repo)
		}
		if n := len(r.starts()); n != 1 {
			t.Errorf("%d starts", n)
		}
	})
}

// A route that was deleted is planned again, so it needs the file like a first start.
func TestADeletedRouteNeedsAPolicyFileAgain(t *testing.T) {
	onBothBackends(t, func(t *testing.T, onCore bool) {
		r := newPolicyRoute(t, onCore)
		r.failed(nil)
		res, err := r.c.Route.Delete(t.Context(), &daemonv1.RouteServiceDeleteRequest{Route: r.req.GetRoute(), Repo: r.repo, Force: true, KeepWorktrees: true})
		if err != nil || res.GetResult().GetState() != "done" {
			t.Fatalf("delete: %+v %v", res, err)
		}
		wantRefusal(t, r.up(false, false), noPolicyFile)
		if n := len(r.starts()); n != 1 {
			t.Errorf("%d starts", n)
		}
		r.write(r.file, "")
		if err := r.up(false, false); err != nil {
			t.Fatal(err)
		}
		waitHalt(t, r.c, r.repo)
		if st := channelStep(t, latestStart(t, r.h, r.repo)); st.State != ops.StepDone {
			t.Errorf("the step for the inbox is %s: %s", st.State, st.Detail)
		}
	})
}

// Only a failed or a stale start is planned again; the others keep what they have.
func TestOnlyAStartThatIsPlannedAgainNeedsAPolicyFile(t *testing.T) {
	onBothBackends(t, func(t *testing.T, onCore bool) {
		r := newPolicyRoute(t, onCore)
		s, spec, latest := &routeService{d: r.h.d}, r.plan().Spec, *r.failed(nil)
		for state, again := range map[ops.OpState]bool{ops.OpFailed: true, ops.OpStale: true, ops.OpDone: false, ops.OpRunning: false, ops.OpStopped: false} {
			latest.State = state
			for goesOn, says := range map[bool]string{false: noPolicyFile, true: recordedBare} {
				if why := s.lacksPolicyFile(spec, &latest, goesOn); again != strings.HasPrefix(why, says) || !again && why != "" {
					t.Errorf("%s, continue %v: %q", state, goesOn, why)
				}
			}
		}
	})
}
