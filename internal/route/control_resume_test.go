package route_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/herdr"
	"github.com/arafathusayn/herdsman/internal/launch"
	"github.com/arafathusayn/herdsman/internal/ops"
	"github.com/arafathusayn/herdsman/internal/route"
)

var routeLabels = []string{"adjutant", "orchestrator", "checkpointer", "courier", "card-watch"}

// stoppedRoute is a route in Herdr that was started and stopped.
type stoppedRoute struct {
	*rig
	p     *route.UpPlan
	start *ops.Operation
	e     *ops.Engine
	c     *herdr.Client
	gen   int
}

func newStoppedRoute(t *testing.T, edit ...func(*route.UpRequest)) *stoppedRoute {
	t.Helper()
	r := newRig(t)
	q := r.request("claude --model opus", "codex")
	for _, f := range edit {
		f(&q)
	}
	p := r.plan(q)
	r.attest(p.Key)
	e, done := r.engine()
	t.Cleanup(done)
	s := &stoppedRoute{rig: r, p: p, start: drive(t, e, p.Spec), e: e, c: herdr.New(r.srv.Socket)}
	s.ends(s.start, ops.OpDone)
	s.stop()
	return s
}

func alone(q *route.UpRequest) { q.NoAdjutant, q.AdjutantCommand = true, "" }

func (s *stoppedRoute) ends(op *ops.Operation, want ops.OpState) {
	s.t.Helper()
	if op.State != want {
		s.t.Fatalf("%s is %s: %s", op.Kind, op.State, op.Reason)
	}
}

func (s *stoppedRoute) stop() {
	s.t.Helper()
	s.gen++
	s.ends(drive(s.t, s.e, control(s.t, s.start, route.VerbStop, s.gen).Spec), ops.OpDone)
}

func (s *stoppedRoute) plan() ops.Spec {
	s.t.Helper()
	s.gen++
	s.attest(s.p.Key)
	return control(s.t, s.start, route.VerbResume, s.gen, func(q *route.ControlRequest) { q.From = route.ControlStopped }).Spec
}

func (s *stoppedRoute) resume() *ops.Operation { s.t.Helper(); return drive(s.t, s.e, s.plan()) }

func (s *stoppedRoute) call(method string, params map[string]any) string {
	s.t.Helper()
	var r struct {
		Root struct {
			ID string `json:"pane_id"`
		} `json:"root_pane"`
	}
	if err := s.c.Call(s.t.Context(), method, params, &r); err != nil {
		s.t.Fatal(err)
	}
	return r.Root.ID
}

func (s *stoppedRoute) record(name string) string {
	return filepath.Join(s.p.Folder, ".steps", s.start.ID, name)
}

func (s *stoppedRoute) write(path, text string) {
	s.t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		s.t.Fatal(err)
	}
}

// labels are those of the open panes, "" for one without, and the count of workspaces.
func (s *stoppedRoute) labels() ([]string, int) {
	s.t.Helper()
	snapshot, err := s.c.Snapshot(s.t.Context())
	if err != nil {
		s.t.Fatal(err)
	}
	all := []string{}
	for _, p := range snapshot.Panes {
		label := ""
		if p.Label != nil {
			label = *p.Label
		}
		all = append(all, label)
	}
	slices.Sort(all)
	return all, len(snapshot.Workspaces)
}

func (s *stoppedRoute) wantLabels(workspaces int, want ...string) {
	s.t.Helper()
	want = slices.Sorted(slices.Values(want))
	if got, n := s.labels(); !slices.Equal(got, want) || n != workspaces {
		s.t.Errorf("%d workspaces with the panes %q, want %d with %q", n, got, workspaces, want)
	}
}

// Herdr ends a workspace with its last pane, so a stop ends it. Each resume makes it again and
// leaves no pane over.
func TestAStoppedRouteResumesAndStopsAgainAndAgain(t *testing.T) {
	for name, k := range map[string]struct {
		edit func(*route.UpRequest)
		want []string
	}{"a pair": {func(*route.UpRequest) {}, routeLabels}, "no adjutant": {alone, []string{"orchestrator", "checkpointer"}}} {
		t.Run(name, func(t *testing.T) {
			s := newStoppedRoute(t, k.edit)
			for range 2 {
				s.wantLabels(0)
				s.ends(s.resume(), ops.OpDone)
				s.wantLabels(1, k.want...)
				s.stop()
			}
			s.wantLabels(0)
		})
	}
}

// A new Herdr server gives the ids again. An old id on record is no proof that a pane is the
// route's, with a label or without.
func TestAResumeTakesNoPaneByItsOldID(t *testing.T) {
	for name, label := range map[string]string{"without a label": "", "with the label of another role": "orchestrator"} {
		t.Run("a person's pane "+name, func(t *testing.T) {
			s := newStoppedRoute(t)
			theirs := s.call("workspace.create", map[string]any{"label": s.p.Workspace})
			opened, err := os.ReadFile(s.record("pane-for-adjutant"))
			if err != nil {
				t.Fatal(err)
			}
			checksum, err := os.ReadFile(filepath.Join(s.p.Folder, ".steps", "pane-id-"+string(opened)))
			if err != nil {
				t.Fatal(err)
			}
			s.write(s.record("pane-for-adjutant"), theirs)
			s.write(filepath.Join(s.p.Folder, ".steps", "pane-id-"+theirs), string(checksum))
			if label != "" {
				s.call("pane.rename", map[string]any{"pane_id": theirs, "label": label})
				if op := s.resume(); op.State != ops.OpFailed || !strings.Contains(op.Reason, "the pane "+theirs+" has its label and is not one that this route opened") {
					t.Fatalf("%s: %s", op.State, op.Reason)
				}
			} else {
				s.ends(s.resume(), ops.OpDone)
				s.wantLabels(1, append([]string{""}, routeLabels...)...)
			}
			s.stop()
			s.wantLabels(1, label)
		})
	}
	t.Run("the new first pane has the old id of another role", func(t *testing.T) {
		s := newStoppedRoute(t)
		probe := s.call("workspace.create", map[string]any{"label": "elsewhere"})
		s.call("pane.close", map[string]any{"pane_id": probe})
		next := nextPane(t, probe)
		s.write(s.record("pane-for-orchestrator"), next)
		s.ends(s.resume(), ops.OpDone)
		s.wantLabels(1, routeLabels...)
		if got := s.world.PaneByLabel("adjutant"); got != next {
			t.Errorf("the adjutant is in %s, and the first pane was %s", got, next)
		}
	})
	t.Run("a courier's error while another pane has its old id", func(t *testing.T) {
		s := newStoppedRoute(t)
		theirs := s.call("workspace.create", map[string]any{"label": "elsewhere"})
		s.call("pane.rename", map[string]any{"pane_id": theirs, "label": "mine"})
		s.write(s.record("pane-for-courier"), theirs)
		s.fix.Fail("tab.create", "internal")
		op := s.resume()
		s.fix.Fail("tab.create", "")
		if op.State != ops.OpFailed {
			t.Fatalf("it waits for a person: %s: %s", op.State, op.Reason)
		}
	})
}

// nextPane is the first pane of the next workspace: a workspace, a tab and a pane take a number each.
func nextPane(t *testing.T, pane string) string {
	t.Helper()
	n := 0
	for _, digit := range strings.TrimPrefix(pane, "p") {
		n = n*10 + int(digit-'0')
	}
	if n == 0 {
		t.Fatalf("no number in %q", pane)
	}
	return "p" + itoa(n+3)
}

// A person's own pane keeps the workspace open. It stays theirs.
func TestAResumeUsesTheWorkspaceThatIsThere(t *testing.T) {
	s := newStoppedRoute(t)
	s.call("workspace.create", map[string]any{"label": s.p.Workspace})
	for range 2 {
		s.ends(s.resume(), ops.OpDone)
		s.wantLabels(1, append([]string{""}, routeLabels...)...)
		s.stop()
		s.wantLabels(1, "")
	}
}

// A crash between two parts of the step, or a reply that is lost, leaves neither a second
// workspace nor an old record.
func TestACrashWhileAResumeMakesTheWorkspace(t *testing.T) {
	for _, there := range []bool{false, true} {
		for _, point := range []string{"step:0:intended", "step:0:applied", "step:0:done"} {
			t.Run(point+map[bool]string{true: " with a workspace of that name"}[there], func(t *testing.T) {
				s := newStoppedRoute(t)
				want := routeLabels
				if there {
					s.call("workspace.create", map[string]any{"label": s.p.Workspace})
					want = append([]string{""}, want...)
				}
				s.crashOn = point
				crashDrive(t, s.e, s.plan())
				if err := s.e.Recover(t.Context()); err != nil {
					t.Fatal(err)
				}
				s.wantLabels(1, want...)
				for _, label := range routeLabels {
					if got, err := os.ReadFile(s.record("pane-for-" + label)); err != nil || string(got) != s.world.PaneByLabel(label) {
						t.Errorf("the record of the %s is %q, %v", label, got, err)
					}
				}
			})
		}
	}
	t.Run("the reply is lost", func(t *testing.T) {
		s := newStoppedRoute(t)
		s.world.LoseReply()
		s.ends(s.resume(), ops.OpDone)
		s.wantLabels(1, append([]string{""}, routeLabels...)...) // Nobody knows whose the first pane is.
		s.stop()
		s.wantLabels(1, "")
	})
}

// A resume that failed after it opened panes, and whose agents ended, does not refuse its own.
func TestAResumeAfterAFailedOneTakesItsOpenPanes(t *testing.T) {
	s := newStoppedRoute(t)
	s.fix.Fail("tab.create", "internal") // The courier needs a tab of its own.
	s.ends(s.resume(), ops.OpFailed)
	s.fix.Fail("tab.create", "")
	left, _ := s.labels()
	if !slices.Contains(left, "adjutant") || slices.Contains(left, "") {
		t.Fatalf("it left %q", left)
	}
	for _, label := range []string{"adjutant", "orchestrator"} {
		s.fix.SetAgent(s.world.PaneByLabel(label), nil)
	}
	s.ends(s.resume(), ops.OpDone)
	s.wantLabels(1, routeLabels...)
}

// Another server has a workspace of the same name, whose first pane has the id on record. It is
// a person's: only the same terminal is the pane that was opened.
func TestTheSameIDOnAnotherServerIsAnotherPane(t *testing.T) {
	for _, point := range []string{"step:0:applied", "step:0:done"} {
		for _, label := range []string{"", "adjutant"} {
			t.Run(point+" label "+label, func(t *testing.T) {
				s := newStoppedRoute(t)
				s.crashOn = point
				crashDrive(t, s.e, s.plan())
				theirs, err := os.ReadFile(s.record("pane-for-adjutant"))
				if err != nil {
					t.Fatal(err)
				}
				s.world.NewServer()
				if label != "" {
					s.call("pane.rename", map[string]any{"pane_id": string(theirs), "label": label})
				}
				if err := s.e.Recover(t.Context()); err != nil {
					t.Fatal(err)
				}
				starts := s.world.Starts(s.p.AdjutantName)
				if label != "" {
					if starts != 1 {
						t.Errorf("the adjutant was started %d times", starts)
					}
					s.wantLabels(1, label)
					return
				}
				s.wantLabels(1, append([]string{""}, routeLabels...)...)
				if s.world.PaneByLabel("adjutant") == string(theirs) {
					t.Error("the adjutant took the person's pane")
				}
				s.stop()
				s.wantLabels(1, "")
			})
		}
	}
	t.Run("a start that recorded no terminal", func(t *testing.T) {
		s := newStoppedRoute(t)
		s.crashOn = "step:0:done"
		crashDrive(t, s.e, s.plan())
		kept, err := filepath.Glob(filepath.Join(s.p.Folder, ".steps", "pane-terminal-*"))
		if err != nil || len(kept) == 0 {
			t.Fatal(kept, err)
		}
		for _, path := range kept {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		}
		if err := s.e.Recover(t.Context()); err != nil {
			t.Fatal(err)
		}
		s.wantLabels(1, routeLabels...)
	})
}

// The fake restarts as Herdr does. The other tests of a restart stand on this.
func TestARestartOfHerdrBringsThePanesBack(t *testing.T) {
	s := newStoppedRoute(t)
	s.ends(s.resume(), ops.OpDone)
	read := func() herdr.Snapshot {
		t.Helper()
		snapshot, err := s.c.Snapshot(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return snapshot
	}
	before := read()
	if len(s.world.Env(before.Panes[0].ID)) == 0 {
		t.Fatal("a pane without an environment proves nothing")
	}
	s.world.Restart()
	after := read()
	if len(after.Panes) != len(before.Panes) || len(after.Agents) != 2 || len(before.Agents) != 2 {
		t.Fatalf("%d panes and %d agents, before %d and %d", len(after.Panes), len(after.Agents), len(before.Panes), len(before.Agents))
	}
	for i, p := range after.Panes {
		was := before.Panes[i]
		if p.ID != was.ID || *p.Label != *was.Label || p.WorkspaceID != was.WorkspaceID || p.TerminalID == was.TerminalID || len(s.world.Env(p.ID)) != 0 {
			t.Errorf("%+v, before %+v", p, was)
		}
	}
}

// A stop after a restart ends the agents that Herdr started again.
func TestAStopAfterARestartOfHerdrClosesTheRoutesPanes(t *testing.T) {
	s := newStoppedRoute(t)
	for range 2 {
		s.ends(s.resume(), ops.OpDone)
		s.world.Restart()
		s.stop()
		s.wantLabels(0)
	}
}

// A restored pane has lost its environment, so no agent is started in it. The panes stay the
// route's, and a stop closes them.
func TestAResumeAfterAFailedOneAndARestartOfHerdr(t *testing.T) {
	s := newStoppedRoute(t)
	s.fix.Fail("tab.create", "internal")
	s.ends(s.resume(), ops.OpFailed)
	s.fix.Fail("tab.create", "")
	pane := s.world.PaneByLabel("adjutant")
	for _, label := range []string{"adjutant", "orchestrator"} {
		s.fix.SetAgent(s.world.PaneByLabel(label), nil)
	}
	s.world.Restart()
	want := "the pane " + pane + " has the label adjutant"
	if op := s.resume(); op.State != ops.OpFailed || !strings.Contains(op.Reason, "herdsman stop harbor, which closes it, then resume again") || !strings.Contains(op.Reason, want) {
		t.Errorf("%s: %s", op.State, op.Reason)
	}
	s.wantLabels(1, "adjutant", "orchestrator")
	s.stop()
	s.wantLabels(0)
	s.ends(s.resume(), ops.OpDone)
	s.wantLabels(1, routeLabels...)
}

// Herdr starts agents again by itself. A resume takes such an agent by its name, as before, and
// then refuses the restored pane of the courier. The id of that pane stays on record, so a stop
// closes that pane and no other one with its label.
func TestARestoredServicePaneStaysOnRecord(t *testing.T) {
	refused := func(t *testing.T, older bool) (*stoppedRoute, string) {
		s := newStoppedRoute(t)
		s.ends(s.resume(), ops.OpDone)
		pane := s.world.PaneByLabel("courier")
		starts, typed := s.world.Starts(s.p.AdjutantName), len(s.world.Inputs(pane))
		if older { // Such a version only recorded that it started the service.
			s.write(s.record("service-courier"), "")
		}
		s.world.Restart()
		if op := s.resume(); op.State != ops.OpFailed || !strings.Contains(op.Reason, "the pane "+pane+" has the label courier") {
			t.Fatalf("%s: %s", op.State, op.Reason)
		}
		if n := s.world.Starts(s.p.AdjutantName); n != starts {
			t.Errorf("the adjutant that Herdr started again was started %d times more", n-starts)
		}
		if n := len(s.world.Inputs(pane)); n != typed {
			t.Errorf("%d lines went into the restored pane", n-typed)
		}
		return s, pane
	}
	for _, older := range []bool{false, true} {
		t.Run("the pane has its label, older "+strconv.FormatBool(older), func(t *testing.T) {
			s, _ := refused(t, older)
			s.stop()
			s.wantLabels(0)
			s.ends(s.resume(), ops.OpDone)
			s.wantLabels(1, routeLabels...)
		})
	}
	t.Run("another pane has the label", func(t *testing.T) {
		s, pane := refused(t, false)
		s.call("pane.rename", map[string]any{"pane_id": pane, "label": "mine"})
		s.call("pane.split", map[string]any{"target_pane_id": pane, "direction": "right"})
		s.call("pane.rename", map[string]any{"pane_id": s.world.PaneByLabel(""), "label": "courier"})
		s.stop()
		s.wantLabels(1, "courier", "mine")
	})
}

// The same for a failed start that up runs again, also when the start is of a version that
// recorded the terminal only with the service.
func TestUpAgainAfterARestartOfHerdrKeepsTheServiceID(t *testing.T) {
	for _, older := range []bool{false, true} {
		t.Run("older "+strconv.FormatBool(older), func(t *testing.T) {
			r := newRig(t)
			p := r.plan(r.request("claude --model opus", "codex"))
			r.attest(p.Key)
			e, done := r.engine()
			defer done()
			spec := failingAfter(t, p.Spec, slices.IndexFunc(p.Spec.Steps, func(s ops.StepSpec) bool { return s.Key == "service:courier" }))
			failed := drive(t, e, spec)
			if failed.State != ops.OpFailed {
				t.Fatalf("%s: %s", failed.State, failed.Reason)
			}
			pane := r.world.PaneByLabel("courier")
			if older {
				if err := os.Remove(filepath.Join(p.Folder, ".steps", "pane-terminal-"+pane)); err != nil {
					t.Fatal(err)
				}
			}
			r.world.Restart()
			op := drive(t, e, retried(t, p.Spec, failed, 2))
			want := "HERDR_SOCKET_PATH='" + r.srv.Socket + "' herdr pane close '" + pane + "', then run the same command again"
			if op.State != ops.OpFailed || !strings.Contains(op.Reason, want) {
				t.Errorf("%s: %s", op.State, op.Reason)
			}
			if raw, err := os.ReadFile(filepath.Join(p.Folder, ".steps", failed.ID, "pane-for-courier")); err != nil || string(raw) != pane {
				t.Errorf("the pane on record is %q, want %s: %v", raw, pane, err)
			}
		})
	}
}

// busyShell makes the first n starts of an agent find a shell that is not ready, and calls then
// at each of them. It returns the panes and the time limits of all starts.
func (s *stoppedRoute) busyShell(agent string, n int, code string, then func(try int)) func() (panes []string, limits []float64) {
	s.fix.OnAgentStart(func(p map[string]any) string {
		if p["name"] != agent {
			return ""
		}
		if n--; n < 0 {
			return ""
		}
		if then != nil {
			then(n)
		}
		return code
	})
	return func() (panes []string, limits []float64) {
		for _, q := range s.srv.Requests() {
			if q.Method == "agent.start" && q.Params["name"] == agent {
				pane, _ := q.Params["pane_id"].(string)
				limit, _ := q.Params["timeout_ms"].(float64)
				panes, limits = append(panes, pane), append(limits, limit)
			}
		}
		return panes[1:], limits[1:] // without the first start of the route
	}
}

// The shell of a new pane is not ready at once. Herdr says so and starts nothing.
func TestAnAgentWaitsForTheShellOfItsPane(t *testing.T) {
	const busy = "agent_pane_busy"
	t.Run("busy twice", func(t *testing.T) {
		s := newStoppedRoute(t)
		asked := s.busyShell(s.p.AdjutantName, 2, busy, nil)
		s.ends(s.resume(), ops.OpDone)
		panes, limits := asked()
		if len(panes) != 3 || panes[0] != panes[2] || limits[2] >= limits[0] {
			t.Errorf("the starts were in %q with the limits %v", panes, limits)
		}
		s.wantLabels(1, routeLabels...)
	})
	t.Run("another answer", func(t *testing.T) {
		s := newStoppedRoute(t)
		asked := s.busyShell(s.p.AdjutantName, 9, "agent_start_failed", nil)
		s.ends(s.resume(), ops.OpFailed)
		if panes, _ := asked(); len(panes) != 1 {
			t.Errorf("%d starts after an answer that says something else", len(panes))
		}
	})
	t.Run("busy to the end", func(t *testing.T) {
		s := newStoppedRoute(t)
		asked := s.busyShell(s.p.AdjutantName, 1<<20, busy, nil)
		op := s.resume()
		if op.State != ops.OpFailed || !strings.Contains(op.Reason, "When the pane of the adjutant shows a prompt, run the same command again") {
			t.Fatalf("%s: %s", op.State, op.Reason)
		}
		panes, limits := asked()
		if left := limits[len(limits)-1]; left < 2000 {
			t.Errorf("the last start had %v ms left: the wait goes on for all the time of the agent", left)
		}
		s.fix.OnAgentStart(nil)
		s.ends(s.resume(), ops.OpDone)
		if got := s.world.PaneByLabel("adjutant"); len(panes) < 3 || got != panes[0] {
			t.Errorf("the adjutant is in the pane %s, and %d starts were refused in %s", got, len(panes), panes[0])
		}
		s.wantLabels(1, routeLabels...)
	})
	t.Run("busy to the end for the second agent", func(t *testing.T) {
		s := newStoppedRoute(t)
		s.busyShell(s.p.OrchestratorName, 1<<20, busy, nil)
		op := s.resume()
		if op.State != ops.OpFailed || !strings.Contains(op.Reason, "When the pane of the orchestrator shows a prompt, run: herdsman stop harbor, then resume again") {
			t.Fatalf("%s: %s", op.State, op.Reason)
		}
		// The daemon refuses the next resume for the same reason.
		if running, err := route.RunningAgents(t.Context(), s.start); err != nil || !slices.Equal(running, []string{s.p.AdjutantName}) {
			t.Fatalf("%q run: %v", running, err)
		}
		s.fix.OnAgentStart(nil)
		s.stop()
		s.ends(s.resume(), ops.OpDone)
		s.wantLabels(1, routeLabels...)
	})
	t.Run("the route file goes away between two tries", func(t *testing.T) {
		s := newStoppedRoute(t, alone)
		file := filepath.Join(s.p.Folder, "00-route.md")
		asked := s.busyShell(s.p.OrchestratorName, 1, busy, func(int) {
			if err := os.Rename(file, file+".moved"); err != nil {
				t.Error(err)
			}
		})
		if op := s.resume(); op.State != ops.OpFailed || !strings.Contains(op.Reason, file) {
			t.Errorf("%s: %s", op.State, op.Reason)
		}
		if panes, _ := asked(); len(panes) != 1 {
			t.Errorf("%d starts, though the route file was gone", len(panes))
		}
		if running, err := route.RunningAgents(t.Context(), s.start); err != nil || len(running) != 0 {
			t.Errorf("%q run: %v", running, err)
		}
	})
	t.Run("the context ends", func(t *testing.T) {
		s := newStoppedRoute(t)
		ctx, leave := context.WithCancel(t.Context())
		defer leave()
		asked := s.busyShell(s.p.AdjutantName, 1<<20, busy, func(int) { leave() })
		op, err := s.e.Submit(t.Context(), s.plan())
		if err != nil {
			t.Fatal(err)
		}
		if op, err = s.e.Drive(ctx, op.ID); err == nil && op.State == ops.OpDone {
			t.Fatal("the resume ended without an agent")
		}
		if panes, _ := asked(); len(panes) != 1 {
			t.Errorf("%d starts after the context had ended", len(panes))
		}
	})
	t.Run("Herdr restarts between two tries", func(t *testing.T) {
		s := newStoppedRoute(t)
		asked := s.busyShell(s.p.AdjutantName, 1, busy, func(int) { s.world.Restart() })
		op := s.resume()
		if op.State != ops.OpFailed || !strings.Contains(op.Reason, "After a restart of Herdr") {
			t.Errorf("%s: %s", op.State, op.Reason)
		}
		if panes, _ := asked(); len(panes) != 1 {
			t.Errorf("the restored pane got a start: %q", panes)
		}
		s.stop()
		s.wantLabels(0)
	})
}

// The pane that has the id and the label can be in another workspace. No advice names it then.
func TestUpAgainNamesNoPaneOfAnotherWorkspace(t *testing.T) {
	r := newRig(t)
	p := r.plan(r.request("claude --model opus", "codex"))
	r.attest(p.Key)
	e, done := r.engine()
	defer done()
	failed := drive(t, e, failingAfter(t, p.Spec, slices.IndexFunc(p.Spec.Steps, func(s ops.StepSpec) bool { return s.Key == "service:courier" })))
	if failed.State != ops.OpFailed {
		t.Fatalf("%s: %s", failed.State, failed.Reason)
	}
	pane := r.world.PaneByLabel("courier")
	r.world.Restart()
	c := herdr.New(r.srv.Socket)
	snapshot, err := c.Snapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	theirs := snapshot.Workspaces[0].ID
	if err := c.Call(t.Context(), "workspace.rename", map[string]any{"workspace_id": theirs, "label": "theirs"}, nil); err != nil {
		t.Fatal(err)
	}
	typed := len(r.world.Inputs(pane))
	op := drive(t, e, retried(t, p.Spec, failed, 2))
	if op.State != ops.OpDone {
		t.Errorf("%s: %s", op.State, op.Reason)
	}
	if n := len(r.world.Inputs(pane)); n != typed {
		t.Errorf("%d lines went into the other workspace", n-typed)
	}
	if snapshot, err = c.Snapshot(t.Context()); err != nil {
		t.Fatal(err)
	}
	couriers := 0
	for _, p := range snapshot.Panes {
		if p.Label != nil && *p.Label == "courier" && p.WorkspaceID != theirs {
			couriers++
		}
	}
	if couriers != 1 {
		t.Errorf("%d couriers in the route's workspace", couriers)
	}
}

// People pause a route to go on later, also after a restart of the computer.
func TestAPauseARestartOfHerdrAndAResume(t *testing.T) {
	s := newStoppedRoute(t)
	s.ends(s.resume(), ops.OpDone)
	pane := s.world.PaneByLabel("checkpointer")
	s.gen++
	s.world.Restart()
	s.ends(drive(t, s.e, control(t, s.start, route.VerbPause, s.gen).Spec), ops.OpDone)
	if got := s.keysSent("ctrl+c"); !slices.Contains(got, pane) {
		t.Errorf("the pause reached %q, not the checkpointer in %s", got, pane)
	}
	s.world.Restart()
	typed := len(s.world.Inputs(pane))
	s.gen++
	s.ends(drive(t, s.e, control(t, s.start, route.VerbResume, s.gen, func(q *route.ControlRequest) { q.From = route.ControlPaused }).Spec), ops.OpDone)
	s.wantLabels(1, routeLabels...)
	if got := s.world.Inputs(pane); len(got) != typed+1 || !strings.Contains(got[typed], "checkpointer") {
		t.Errorf("the checkpointer's pane got %q", got[typed:])
	}
}

// A crash between two of the three writes about a new pane never makes a pane of another server
// look like one that an earlier version opened.
func TestAPaneIsOnRecordByItsTerminalFirst(t *testing.T) {
	for _, c := range []struct {
		stuck string
		moved bool // to another server
	}{{"terminal", true}, {"id", true}, {"for", true}, {"for", false}} {
		stuck := c.stuck
		t.Run(stuck+" moved "+strconv.FormatBool(c.moved), func(t *testing.T) {
			r := newRig(t)
			p := r.plan(r.request("claude --model opus", "codex"))
			r.attest(p.Key)
			e, done := r.engine()
			defer done()
			spec, first := p.Spec, "p3" // A workspace, a tab and a pane take a number each.
			at := stepIndex(t, spec, "route.workspace")
			r.crashOn = "step:" + strconv.Itoa(at) + ":intended"
			crashDrive(t, e, spec)
			op, err := e.Submit(t.Context(), spec)
			if err != nil {
				t.Fatal(err)
			}
			block := filepath.Join(p.Folder, ".steps", "pane-"+stuck+"-"+first+".tmp")
			if stuck == "for" {
				block = filepath.Join(p.Folder, ".steps", op.ID, "pane-for-.tmp")
			}
			if err := os.MkdirAll(block, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := e.Reconcile(t.Context()); err != nil {
				t.Fatal(err)
			}
			r.onFault = func(point string) { // The write fails as if the daemon ended there.
				if point == "step:"+strconv.Itoa(at)+":done" || point == "step:"+strconv.Itoa(at+1)+":intended" {
					r.onFault = nil
					if err := os.Remove(block); err != nil {
						t.Error(err)
					}
					if c.moved {
						r.world.NewServer()
					}
				}
			}
			op, err = e.Drive(t.Context(), op.ID)
			if err != nil {
				t.Fatal(err)
			}
			snapshot, err := herdr.New(r.srv.Socket).Snapshot(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if r.onFault != nil || snapshot.Panes[0].ID != first {
				t.Fatalf("the write did not fail at %s: %s %s, first pane %s", block, op.State, op.Reason, snapshot.Panes[0].ID)
			}
			if label := snapshot.Panes[0].Label; c.moved == (label != nil && *label != "") {
				t.Errorf("the first pane has the label %v, on another server: %v", label, c.moved)
			}
		})
	}
}

// A pane is put on record once more before it gets its label. When that fails, the terminal that
// was on record stays, so the pane with this id on another server is not taken.
func TestAFailedWriteKeepsTheTerminalOnRecord(t *testing.T) {
	r := newRig(t)
	p := r.plan(r.request("claude --model opus", "codex"))
	r.attest(p.Key)
	e, done := r.engine()
	defer done()
	at, pane, block := stepIndex(t, p.Spec, "route.workspace"), "", ""
	r.onFault = func(point string) {
		if point != "step:"+strconv.Itoa(at)+":done" {
			return
		}
		r.onFault = nil
		pane = r.world.PaneByLabel("")
		block = filepath.Join(p.Folder, ".steps", "pane-terminal-"+pane+".tmp")
		if err := os.Mkdir(block, 0o700); err != nil {
			t.Error(err)
		}
	}
	failed := drive(t, e, p.Spec)
	if failed.State != ops.OpFailed || !strings.Contains(failed.Reason, "pane-terminal-"+pane) {
		t.Fatalf("%s: %s", failed.State, failed.Reason)
	}
	if err := os.Remove(block); err != nil {
		t.Fatal(err)
	}
	r.world.NewServer()
	if op := drive(t, e, retried(t, p.Spec, failed, 2)); op.State != ops.OpDone {
		t.Fatalf("%s: %s", op.State, op.Reason)
	}
	if got := r.world.PaneByLabel(""); got != pane {
		t.Errorf("the start took the person's pane %s; without a label is %q", pane, got)
	}
}

// The folder can go away while Herdr answers. It is not made again then.
func TestAFolderThatGoesAwayWhileHerdrAnswers(t *testing.T) {
	s := newStoppedRoute(t)
	spec := s.plan()
	s.world.OnSnapshot(func() {
		if err := os.Rename(s.p.Folder, s.p.Folder+".moved"); err != nil {
			t.Error(err)
		}
	})
	if op := drive(t, s.e, spec); op.State != ops.OpFailed || !strings.Contains(op.Reason, "00-route.md") {
		t.Errorf("%s: %s", op.State, op.Reason)
	}
	s.wantLabels(0)
	if _, err := os.Stat(s.p.Folder); !os.IsNotExist(err) {
		t.Errorf("the folder was made again: %v", err)
	}
}

// A first start that was cut off takes its first pane by the terminal too.
func TestAStartTakesItsFirstPaneByTheTerminal(t *testing.T) {
	r := newRig(t)
	p := r.plan(r.request("claude --model opus", "codex"))
	r.attest(p.Key)
	e, done := r.engine()
	defer done()
	r.crashOn = "step:" + strconv.Itoa(stepIndex(t, p.Spec, "route.workspace")) + ":done"
	crashDrive(t, e, p.Spec)
	r.world.NewServer()
	if err := e.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	snapshot, err := herdr.New(r.srv.Socket).Snapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if first := snapshot.Panes[0]; first.Label != nil && *first.Label != "" {
		t.Errorf("the start took the person's pane as %q", *first.Label)
	}
}

func stepIndex(t *testing.T, spec ops.Spec, effect string) int {
	t.Helper()
	i := slices.IndexFunc(spec.Steps, func(s ops.StepSpec) bool { return s.Effect == effect })
	if i < 0 {
		t.Fatalf("no step %s", effect)
	}
	return i
}

// A stamp that a delete without --force left makes no resume leave out a service.
func TestAnOldStampLeavesNoServiceOut(t *testing.T) {
	s := newStoppedRoute(t)
	for _, label := range []string{"courier", "card-watch", "checkpointer"} {
		s.write(s.record("service-"+label), "")
		s.write(s.record("reopen-"+label), "")
	}
	s.ends(s.resume(), ops.OpDone)
	s.wantLabels(1, routeLabels...)
}

// Without the files a resume would start agents with nothing to go on from, and make an empty
// route folder. The refusal names the path, also while a workspace of that name is there.
func TestAResumeRefusesWithoutTheFilesOfTheRoute(t *testing.T) {
	second := filepath.Join(t.TempDir(), "second")
	for name, path := range map[string]func(*stoppedRoute) string{
		"route folder": func(s *stoppedRoute) string { return s.p.Folder },
		"route file":   func(s *stoppedRoute) string { return filepath.Join(s.p.Folder, "00-route.md") },
		"inbox":        func(s *stoppedRoute) string { return s.p.Inbox },
	} {
		for _, there := range []bool{false, true} {
			t.Run(name+map[bool]string{true: ", workspace there"}[there], func(t *testing.T) {
				s := newStoppedRoute(t)
				if there {
					s.call("workspace.create", map[string]any{"label": s.p.Workspace})
				}
				gone, spec := path(s), s.plan()
				if err := route.CheckResume(t.Context(), s.start, false); err != nil {
					t.Fatalf("before: %v", err)
				}
				if err := os.Rename(gone, gone+".moved"); err != nil {
					t.Fatal(err)
				}
				if err := route.CheckResume(t.Context(), s.start, false); err == nil || !strings.Contains(err.Error(), gone) {
					t.Errorf("before the journal: %v", err)
				}
				before, _ := s.labels()
				if op := drive(t, s.e, spec); op.State != ops.OpFailed || !strings.Contains(op.Reason, gone) {
					t.Errorf("in the journal: %s: %s", op.State, op.Reason)
				}
				if after, _ := s.labels(); !slices.Equal(after, before) {
					t.Errorf("the panes are %q, and were %q", after, before)
				}
				if _, err := os.Stat(gone); !os.IsNotExist(err) {
					t.Errorf("%s was made again: %v", gone, err)
				}
			})
		}
	}
	t.Run("the folder goes away after the workspace step", func(t *testing.T) {
		s := newStoppedRoute(t)
		s.onFault = func(point string) {
			if point == "step:0:done" {
				s.onFault = nil
				if err := os.Rename(s.p.Folder, s.p.Folder+".moved"); err != nil {
					t.Error(err)
				}
			}
		}
		if op := s.resume(); op.State != ops.OpFailed || !strings.Contains(op.Reason, s.p.Folder) {
			t.Errorf("%s: %s", op.State, op.Reason)
		}
		if _, err := os.Stat(s.p.Folder); !os.IsNotExist(err) {
			t.Errorf("the folder was made again: %v", err)
		}
		if n := s.world.Starts(s.p.AdjutantName); n != 1 {
			t.Errorf("the adjutant was started %d times", n)
		}
	})
	t.Run("the inbox goes away while the daemon is down", func(t *testing.T) {
		s := newStoppedRoute(t)
		s.crashOn = "step:0:applied"
		spec := s.plan()
		crashDrive(t, s.e, spec)
		if err := os.Rename(s.p.Inbox, s.p.Inbox+".moved"); err != nil {
			t.Fatal(err)
		}
		if err := s.e.Recover(t.Context()); err != nil {
			t.Fatal(err)
		}
		if op := drive(t, s.e, spec); op.State != ops.OpFailed || !strings.HasPrefix(op.Reason, "step 0:") || !strings.Contains(op.Reason, s.p.Inbox) {
			t.Errorf("%s: %s", op.State, op.Reason)
		}
	})
	t.Run("the folder of the second agent", func(t *testing.T) {
		if err := os.Mkdir(second, 0o755); err != nil {
			t.Fatal(err)
		}
		s := newStoppedRoute(t, func(q *route.UpRequest) {
			q.OrchestratorCommand, q.Launch = "", &launch.Spec{Command: []string{"codex"}, Cwd: second}
		})
		if err := route.CheckResume(t.Context(), s.start, false); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(second); err != nil {
			t.Fatal(err)
		}
		if err := route.CheckResume(t.Context(), s.start, false); err == nil || !strings.Contains(err.Error(), second) {
			t.Errorf("got %v", err)
		}
	})
}

// The name of the workspace begins with the folder of the repository, so it can hold anything.
func TestTheNameInTheAdviceIsOneWord(t *testing.T) {
	s := newStoppedRoute(t)
	s.ends(s.resume(), ops.OpDone)
	snapshot, err := s.c.Snapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	s.call("workspace.rename", map[string]any{"workspace_id": snapshot.Workspaces[0].ID, "label": "mine"})
	for _, name := range []string{"it's my project-harbor", "$(id) `id`; x-harbor"} {
		start := *s.start
		start.Steps = slices.Clone(start.Steps)
		for i := range start.Steps {
			start.Steps[i].Spec = strings.ReplaceAll(start.Steps[i].Spec, `"workspace":"`+s.p.Workspace+`"`, `"workspace":"`+name+`"`)
		}
		err := route.CheckResume(t.Context(), &start, false)
		if err == nil {
			t.Fatal("no refusal")
		}
		_, command, _ := strings.Cut(err.Error(), "name it back with: ")
		command, _, _ = strings.Cut(command, ", then resume again")
		out, err := exec.Command("/bin/sh", "-c", `herdr() { printf '%s\n' "$HERDR_SOCKET_PATH" "$@"; }; `+command).CombinedOutput()
		if want := s.srv.Socket + "\nworkspace\nrename\n" + snapshot.Workspaces[0].ID + "\n" + name + "\n"; err != nil || string(out) != want {
			t.Errorf("a shell reads\n%s%v, want\n%s", out, err, want)
		}
	}
}

// Secrets that cannot be read end the resume before it changes a record or makes anything.
func TestAResumeReadsTheSecretsFirst(t *testing.T) {
	s := newStoppedRoute(t)
	s.write(s.record("service-courier"), "p1\n\nterm")
	spec := s.plan()
	spec.Steps[0].Spec = strings.Replace(spec.Steps[0].Spec, "{", `{"secret_refs":"TOKEN",`, 1)
	before, err := os.ReadFile(s.record("pane-for-adjutant"))
	if err != nil {
		t.Fatal(err)
	}
	s.ends(drive(t, s.e, spec), ops.OpFailed)
	s.wantLabels(0)
	if after, err := os.ReadFile(s.record("pane-for-adjutant")); err != nil || string(after) != string(before) {
		t.Errorf("the record is %q, %v", after, err)
	}
	if _, err := os.Stat(s.record("service-courier")); err != nil {
		t.Error(err)
	}
}

// The agents that start again are the work of a person's stop. Those of a pause are there.
func TestOnlyAStoppedRouteGetsItsWorkspaceAgain(t *testing.T) {
	s := newStoppedRoute(t)
	stopped := s.plan()
	if stopped.Steps[0].Effect != "route.workspace" || strings.Count(stopped.Plan, "create the workspace") != 1 {
		t.Errorf("the plan is\n%s", stopped.Plan)
	}
	paused := control(t, s.start, route.VerbResume, 9, func(q *route.ControlRequest) { q.From = route.ControlPaused }).Spec
	if strings.Contains(paused.Plan, "workspace") {
		t.Errorf("a paused one's plan is\n%s", paused.Plan)
	}
}

// An id is replaced in one move: when it cannot be, the earlier one is whole.
func TestAFailedWriteLeavesNoEmptyPaneID(t *testing.T) {
	s := newStoppedRoute(t)
	path := s.record("pane-for-orchestrator")
	before, err := os.ReadFile(path)
	if err != nil || len(before) == 0 {
		t.Fatal(string(before), err)
	}
	if err := os.Mkdir(path+".tmp", 0o700); err != nil {
		t.Fatal(err)
	}
	s.call("workspace.create", map[string]any{"label": s.p.Workspace})
	// The name of the workspace alone does not finish the step.
	if op := s.resume(); op.State != ops.OpFailed || !strings.HasPrefix(op.Reason, "step 0:") {
		t.Errorf("%s: %s", op.State, op.Reason)
	}
	if after, err := os.ReadFile(path); err != nil || string(after) != string(before) {
		t.Errorf("the record is %q, %v", after, err)
	}
	if err := os.Remove(path + ".tmp"); err != nil {
		t.Fatal(err)
	}
	s.ends(s.resume(), ops.OpDone)
}
