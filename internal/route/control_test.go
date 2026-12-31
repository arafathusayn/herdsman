package route_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/herdr"
	"github.com/arafathusayn/herdsman/internal/ops"
	"github.com/arafathusayn/herdsman/internal/route"
	"github.com/arafathusayn/herdsman/internal/snapshot"
)

// upped starts the whole route and returns its journaled start.
func upped(t *testing.T, r *rig) (*route.UpPlan, *ops.Operation, *ops.Engine, func()) {
	t.Helper()
	p := r.plan(r.request("claude --model opus", "codex"))
	r.attest(p.Key)
	e, done := r.engine()
	op := drive(t, e, p.Spec)
	if op.State != ops.OpDone {
		t.Fatalf("up: %s: %s", op.State, op.Reason)
	}
	return p, op, e, done
}

func control(t *testing.T, start *ops.Operation, verb route.Verb, gen int, edit ...func(*route.ControlRequest)) *route.ControlPlan {
	t.Helper()
	q := route.ControlRequest{Verb: verb, Start: start, Generation: gen, Date: "2026-11-09"}
	for _, f := range edit {
		f(&q)
	}
	c, err := route.PlanControl(context.Background(), q)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func (r *rig) keysSent(key string) []string {
	var panes []string
	for _, q := range r.srv.Requests() {
		if q.Method != "pane.send_input" {
			continue
		}
		keys, _ := q.Params["keys"].([]any)
		if slices.Contains(keys, any(key)) {
			panes = append(panes, q.Params["pane_id"].(string))
		}
	}
	return panes
}

// A person gives the checkpointer's pane another label, and its label to a pane
// of their own. Pausing and stopping leave both alone.
func TestAVerbLeavesAPaneThatOnlyHasTheLabel(t *testing.T) {
	for _, verb := range []route.Verb{route.VerbPause, route.VerbStop} {
		t.Run(string(verb), func(t *testing.T) {
			r := newRig(t)
			_, start, e, done := upped(t, r)
			defer done()
			c := herdr.New(r.srv.Socket)
			own := r.world.PaneByLabel("checkpointer")
			var split struct {
				Pane struct {
					PaneID string `json:"pane_id"`
				} `json:"pane"`
			}
			if err := c.Call(t.Context(), "pane.split", map[string]any{"target_pane_id": own, "direction": "right"}, &split); err != nil {
				t.Fatal(err)
			}
			theirs := split.Pane.PaneID
			for _, x := range [][2]string{{own, "monitor"}, {theirs, "checkpointer"}} {
				if err := c.Call(t.Context(), "pane.rename", map[string]any{"pane_id": x[0], "label": x[1]}, nil); err != nil {
					t.Fatal(err)
				}
			}
			r.srv.ForgetRequests()
			if op := drive(t, e, control(t, start, verb, 1).Spec); op.State != ops.OpDone {
				t.Fatalf("%s: %s", op.State, op.Reason)
			}
			if r.world.PaneByLabel("checkpointer") != theirs || r.world.PaneByLabel("monitor") != own {
				t.Error("a relabelled pane was closed")
			}
			if got := r.keysSent("ctrl+c"); len(got) != 0 {
				t.Errorf("ctrl+c went to %v", got)
			}
		})
	}
}

// Two Herdr servers give their panes the same ids. A route whose last attempt was
// on the server of another one does not touch that one's panes.
func TestAVerbStaysInTheRoutesWorkspace(t *testing.T) {
	for _, verb := range []route.Verb{route.VerbPause, route.VerbStop} {
		t.Run(string(verb), func(t *testing.T) {
			r, there := newRig(t), newRig(t)
			e, done := r.engine()
			defer done()
			p := r.plan(r.request("claude --model opus", "codex"))
			r.attest(p.Key)
			first := drive(t, e, failingAfter(t, p.Spec, checkpointerStep(p.Spec)))

			garden := there.request("claude --model opus", "codex")
			garden.Route = "garden"
			other := there.plan(garden)
			there.attest(other.Key)
			otherEngine, otherDone := there.engine()
			defer otherDone()
			if op := drive(t, otherEngine, other.Spec); op.State != ops.OpDone {
				t.Fatalf("garden: %s: %s", op.State, op.Reason)
			}
			if r.world.PaneByLabel("checkpointer") != there.world.PaneByLabel("checkpointer") {
				t.Fatal("the servers gave their panes other ids")
			}

			moved := r.request("claude --model opus", "codex")
			moved.HerdrSocket = there.srv.Socket
			there.fix.Fail("workspace.create", "internal")
			second := drive(t, e, retried(t, r.plan(moved).Spec, first, 2))
			there.fix.Fail("workspace.create", "")
			if second.State != ops.OpFailed {
				t.Fatalf("the retry: %s: %s", second.State, second.Reason)
			}
			there.srv.ForgetRequests()
			drive(t, e, control(t, second, verb, 1).Spec)
			for _, q := range there.srv.Requests() {
				if q.Method == "pane.close" || q.Method == "pane.send_input" {
					t.Errorf("garden's pane %v got %s", q.Params["pane_id"], q.Method)
				}
			}
		})
	}
}

func TestPauseInterruptsHoldsAndClosesNothing(t *testing.T) {
	r := newRig(t)
	p, start, e, done := upped(t, r)
	defer done()
	r.srv.ForgetRequests()
	op := drive(t, e, control(t, start, route.VerbPause, 1).Spec)
	if op.State != ops.OpDone {
		t.Fatalf("%s: %s", op.State, op.Reason)
	}
	esc := r.keysSent("esc")
	for _, label := range []string{"adjutant", "orchestrator"} {
		if !slices.Contains(esc, r.world.PaneByLabel(label)) {
			t.Fatalf("%s was not interrupted: %v", label, esc)
		}
	}
	if got := r.keysSent("ctrl+c"); !slices.Equal(got, []string{r.world.PaneByLabel("checkpointer")}) {
		t.Fatalf("checkpointer stop: %v", got)
	}
	for _, name := range []string{p.AdjutantName, p.OrchestratorName} {
		if _, err := os.Stat(filepath.Join(p.Inbox, "state", "hold-"+name)); err != nil {
			t.Fatal(err)
		}
	}
	for _, label := range []string{"adjutant", "orchestrator", "courier", "card-watch", "checkpointer"} {
		if r.world.PaneByLabel(label) == "" {
			t.Fatalf("pause closed the %s pane", label)
		}
	}
	state, err := route.ReadControlRecord(p.Folder)
	if err != nil || state.Verb != route.VerbPause || len(state.Agents) != 2 || state.Agents[0].Pane == "" {
		t.Fatalf("%+v %v", state, err)
	}
	log, _ := os.ReadFile(filepath.Join(p.Folder, "00-route.md"))
	if !strings.Contains(string(log), "paused") {
		t.Fatalf("no run-state line:\n%s", log)
	}
}

func TestPauseIsBestEffortWhenAnAgentIsGone(t *testing.T) {
	r := newRig(t)
	p, start, e, done := upped(t, r)
	defer done()
	r.fix.SetAgent(r.world.PaneByLabel("orchestrator"), nil)
	op := drive(t, e, control(t, start, route.VerbPause, 1).Spec)
	if op.State != ops.OpDone {
		t.Fatalf("%s: %s", op.State, op.Reason)
	}
	state, _ := route.ReadControlRecord(p.Folder)
	var missed bool
	for _, a := range state.Agents {
		if a.Name == p.OrchestratorName && a.Status == route.StatusNotReached {
			missed = true
		}
	}
	if !missed {
		t.Fatalf("the unreachable agent is not named: %+v", state)
	}
}

func TestACrashedPauseFinishesAndHoldsOnce(t *testing.T) {
	r := newRig(t)
	p, start, e, done := upped(t, r)
	done()
	_ = e
	spec := control(t, start, route.VerbPause, 1).Spec
	for ordinal := range spec.Steps {
		r.crashOn = "step:" + itoa(ordinal) + ":applied"
		spec := control(t, start, route.VerbPause, ordinal+1).Spec
		first, closeFirst := r.engine()
		crashDrive(t, first, spec)
		closeFirst()
		second, closeSecond := r.engine()
		if err := second.Recover(context.Background()); err != nil {
			t.Fatal(err)
		}
		ops2, err := second.List()
		if err != nil {
			t.Fatal(err)
		}
		last := ops2[0] // the newest comes first
		closeSecond()
		if last.State != ops.OpDone {
			t.Fatalf("after a crash at step %d: %s: %s", ordinal, last.State, last.Reason)
		}
	}
	if _, err := os.Stat(filepath.Join(p.Inbox, "state", "hold-"+p.OrchestratorName)); err != nil {
		t.Fatal(err)
	}
}

func TestResumeOfAPausedRouteLiftsTheHoldAndContinues(t *testing.T) {
	r := newRig(t)
	p, start, e, done := upped(t, r)
	defer done()
	drive(t, e, control(t, start, route.VerbPause, 1).Spec)
	checkpointer := r.world.PaneByLabel("checkpointer")
	before := len(r.world.Inputs(checkpointer))
	r.srv.ForgetRequests()
	op := drive(t, e, control(t, start, route.VerbResume, 2, func(q *route.ControlRequest) { q.Note = "the disk is free again"; q.From = route.ControlPaused }).Spec)
	if op.State != ops.OpDone {
		t.Fatalf("%s: %s", op.State, op.Reason)
	}
	if _, err := os.Stat(filepath.Join(p.Inbox, "state", "hold-"+p.AdjutantName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("hold still there: %v", err)
	}
	if len(r.world.Inputs(checkpointer)) != before+1 {
		t.Fatal("the checkpointer was not started again")
	}
	var prompted []string
	for _, q := range r.srv.Requests() {
		text, _ := q.Params["text"].(string)
		if q.Method == "agent.prompt" && strings.Contains(text, "Continue from where you stopped") && strings.Contains(text, "the disk is free again") {
			prompted = append(prompted, q.Params["target"].(string))
		}
	}
	if len(prompted) != 2 {
		t.Fatalf("continue prompts: %v", prompted)
	}
	if n := r.world.Starts(p.AdjutantName); n != 1 {
		t.Fatalf("a pause's resume restarted the agent: %d", n)
	}
}

// A start can fail before it launched every agent, and the route be paused
// then. The resume has nothing to say to an agent that never ran, and says so
// in its plan; up goes on with the start afterwards.
func TestResumeAfterAPauseLeavesOutAgentsThatNeverRan(t *testing.T) {
	for _, c := range []struct {
		name     string
		launched int
		retried  bool
	}{
		{"none ran", 0, false},
		{"the adjutant ran", 1, false},
		{"the adjutant ran, in the start before", 1, true},
		{"both ran", 2, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			e, done := r.engine()
			defer done()
			p := r.plan(r.request("claude --model opus", "codex"))
			r.attest(p.Key)
			names, last := []string{p.AdjutantName, p.OrchestratorName}, -1
			for i, seen := 0, 0; i < len(p.Spec.Steps); i++ {
				if p.Spec.Steps[i].Effect != "route.agent" {
					continue
				}
				if seen == c.launched {
					last = i - 1
					break
				}
				seen, last = seen+1, i
			}
			// The steps that a failed start did not reach stay in its journal.
			failing := func(last int) ops.Spec {
				spec := failingAfter(t, p.Spec, last)
				spec.Steps = append(spec.Steps, p.Spec.Steps[last+1:]...)
				return spec
			}
			start := drive(t, e, failing(last))
			earlier := []*ops.Operation{start}
			if c.retried {
				start = drive(t, e, retried(t, failing(stepWith(t, p.Spec, "route.agent")-1), start, 2))
				earlier = append(earlier, start)
			}
			if start.State != ops.OpFailed {
				t.Fatalf("the start: %s: %s", start.State, start.Reason)
			}
			chain := func(q *route.ControlRequest) { q.Earlier, q.From = earlier, route.ControlPaused }
			if op := drive(t, e, control(t, start, route.VerbPause, 1, chain).Spec); op.State != ops.OpDone {
				t.Fatalf("pause: %s: %s", op.State, op.Reason)
			}
			r.srv.ForgetRequests()
			plan := control(t, start, route.VerbResume, 2, chain)
			if op := drive(t, e, plan.Spec); op.State != ops.OpDone {
				t.Fatalf("resume: %s: %s", op.State, op.Reason)
			}
			told := r.textsTo()
			for i, name := range names {
				want := 0
				if i < c.launched {
					want = 1
				}
				if told[name] != want {
					t.Errorf("%s was told %d times, not %d", name, told[name], want)
				}
				if said := strings.Contains(plan.Text, "leave out "+name+", which no start launched"); said != (want == 0) {
					t.Errorf("the plan about %s:\n%s", name, plan.Text)
				}
			}
			if op := drive(t, e, retried(t, p.Spec, start, 3)); op.State != ops.OpDone {
				t.Fatalf("up after the resume: %s: %s", op.State, op.Reason)
			}
		})
	}
}

func TestStopEndsSessionsKeepsWorkAndLeavesThePairPending(t *testing.T) {
	r := newRig(t)
	p, start, e, done := upped(t, r)
	defer done()
	op := drive(t, e, control(t, start, route.VerbStop, 1).Spec)
	if op.State != ops.OpDone {
		t.Fatalf("%s: %s", op.State, op.Reason)
	}
	for _, label := range []string{"adjutant", "orchestrator", "courier", "card-watch", "checkpointer"} {
		if pane := r.world.PaneByLabel(label); pane != "" {
			t.Fatalf("the %s pane is still open: %s", label, pane)
		}
	}
	for _, kept := range []string{p.Folder, p.Inbox} {
		if _, err := os.Stat(kept); err != nil {
			t.Fatal(err)
		}
	}
	sum, approved, err := route.PairState(p.Inbox)
	if err != nil || sum == "" || approved {
		t.Fatalf("the pair: %q %v %v", sum, approved, err)
	}
	if st, _ := route.ReadControlRecord(p.Folder); st.Verb != route.VerbStop {
		t.Fatalf("%+v", st)
	}
}

func TestResumeOfAStoppedRouteRestartsAgentsWithoutThePrelude(t *testing.T) {
	r := newRig(t)
	p := r.plan(r.request("claude --model opus", "codex"))
	r.attest(p.Key)
	e, done := r.engine()
	defer done()
	start := drive(t, e, p.Spec)
	drive(t, e, control(t, start, route.VerbStop, 1).Spec)
	r.attest(p.Key)
	op := drive(t, e, control(t, start, route.VerbResume, 2, func(q *route.ControlRequest) { q.From = route.ControlStopped }).Spec)
	if op.State != ops.OpDone {
		t.Fatalf("%s: %s", op.State, op.Reason)
	}
	for _, name := range []string{p.AdjutantName, p.OrchestratorName} {
		if n := r.world.Starts(name); n != 2 {
			t.Fatalf("%s started %d times", name, n)
		}
	}
	if _, approved, _ := route.PairState(p.Inbox); !approved {
		t.Fatal("the pair was not approved again")
	}
	for _, label := range []string{"courier", "card-watch", "checkpointer"} {
		if r.world.PaneByLabel(label) == "" {
			t.Fatalf("%s did not come back", label)
		}
	}
}

// pipeline is the recovery backend the tests use: a real snapshot of the
// repository and the real verifier for what lies inside it. The private inbox
// must stay outside any repository, so a worktree snapshot cannot hold it; the
// pipeline stands in for the scratch archive that covers it. failVerify, when
// set, can refuse a call.
type pipeline struct {
	repo       string
	calls      int
	failVerify func(call int) error
	captured   []string
}

func (p *pipeline) Capture(ctx context.Context, q route.SnapshotRequest) error {
	p.captured = q.Targets
	_, err := snapshot.Take(ctx, snapshot.Options{Worktree: q.Repo, Dest: q.Dest, Task: "route-" + q.Route, Op: q.Operation})
	return err
}

func (p *pipeline) Verify(ctx context.Context, dest string, targets []route.SnapshotTarget) error {
	p.calls++
	if p.failVerify != nil {
		if err := p.failVerify(p.calls); err != nil {
			return err
		}
	}
	var inside []route.SnapshotTarget
	for _, target := range targets {
		if strings.HasPrefix(target.Path, p.repo+string(filepath.Separator)) {
			inside = append(inside, target)
		} else if !slices.Contains(p.captured, target.Path) {
			return errors.New("no scratch archive covers " + target.Path)
		}
	}
	return route.VerifySnapshot(ctx, dest, inside)
}

// recoverable is a rig whose repository is a real one, so that a real snapshot
// captures the route folder.
func recoverable(t *testing.T) (*rig, *pipeline) {
	t.Helper()
	r := newRig(t)
	for _, args := range [][]string{{"init", "-q"}, {"-c", "user.name=t", "-c", "user.email=t@e", "commit", "-q", "--allow-empty", "-m", "base"}} {
		if out, err := exec.Command("git", append([]string{"-C", r.repo}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	p := &pipeline{repo: r.repo}
	r.recovery = p
	r.down = func(context.Context, string, string) error { r.downs++; return nil }
	return r, p
}

func deleted(t *testing.T, r *rig) (*route.UpPlan, *ops.Operation, *ops.Engine, func()) {
	t.Helper()
	p, start, e, done := upped(t, r)
	drive(t, e, control(t, start, route.VerbStop, 1).Spec)
	return p, start, e, done
}

func assertKept(t *testing.T, r *rig, p *route.UpPlan) {
	t.Helper()
	for _, kept := range []string{p.Folder, p.Inbox} {
		if _, err := os.Stat(kept); err != nil {
			t.Fatalf("removed without verification: %v", err)
		}
		if _, err := os.Stat(kept + ".deleting"); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("left staged: %v", err)
		}
	}
}

func TestDeleteTakesAVerifiedSnapshotThenRemovesTheRoute(t *testing.T) {
	r, pipe := recoverable(t)
	p, start, e, done := deleted(t, r)
	defer done()
	c := control(t, start, route.VerbDelete, 2)
	op := drive(t, e, c.Spec)
	if op.State != ops.OpDone {
		t.Fatalf("%s: %s", op.State, op.Reason)
	}
	for _, gone := range []string{p.Folder, p.Inbox, p.Folder + ".deleting", p.Inbox + ".deleting"} {
		if _, err := os.Stat(gone); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s: %v", gone, err)
		}
	}
	if _, err := snapshot.Verify(context.Background(), c.Snapshot); err != nil {
		t.Fatalf("no verified snapshot: %v", err)
	}
	if !slices.Contains(pipe.captured, p.Folder) || !slices.Contains(pipe.captured, p.Inbox) {
		t.Fatalf("captured %v", pipe.captured)
	}
	if r.downs != 1 {
		t.Fatalf("down ran %d times", r.downs)
	}
	if ws := r.world.PaneByLabel("adjutant"); ws != "" {
		t.Fatalf("pane %s", ws)
	}
}

func TestDeleteRemovesNothingWithoutARecoveryBackend(t *testing.T) {
	r := newRig(t)
	p, start, e, done := deleted(t, r)
	defer done()
	op, err := e.Submit(context.Background(), control(t, start, route.VerbDelete, 2).Spec)
	if err != nil {
		t.Fatal(err)
	}
	if op, _ = e.Drive(context.Background(), op.ID); op.State == ops.OpDone {
		t.Fatal("delete finished with no recovery backend")
	}
	assertKept(t, r, p)
}

func TestDeleteRemovesNothingWhenTheSnapshotIsDamaged(t *testing.T) {
	r, _ := recoverable(t)
	p, start, e, done := deleted(t, r)
	defer done()
	c := control(t, start, route.VerbDelete, 2)
	r.onFault = func(point string) {
		if point == "step:1:done" {
			if err := os.WriteFile(filepath.Join(c.Snapshot, snapshot.BundleName), []byte("damaged"), 0o600); err != nil {
				t.Error(err)
			}
		}
	}
	op := drive(t, e, c.Spec)
	if op.State == ops.OpDone {
		t.Fatal("the delete went on with a damaged snapshot")
	}
	assertKept(t, r, p)
	if r.world.PaneByLabel("adjutant") != "" {
		t.Fatal("stop should have closed the pane already")
	}
}

func TestDeleteRefusesASnapshotThatOmitsATarget(t *testing.T) {
	r, _ := recoverable(t)
	p, start, e, done := deleted(t, r)
	defer done()
	c := control(t, start, route.VerbDelete, 2)
	r.onFault = func(point string) {
		if point != "step:1:done" {
			return
		}
		raw, err := os.ReadFile(filepath.Join(c.Snapshot, snapshot.ManifestName))
		if err != nil {
			t.Error(err)
			return
		}
		var m snapshot.Manifest
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Error(err)
			return
		}
		rel, _ := filepath.Rel(m.Worktree, p.Folder)
		m.Files = slices.DeleteFunc(m.Files, func(f snapshot.FileRecord) bool { return strings.HasPrefix(string(f.Path), rel+"/") })
		raw, _ = json.Marshal(m)
		if err := os.WriteFile(filepath.Join(c.Snapshot, snapshot.ManifestName), raw, 0o600); err != nil {
			t.Error(err)
		}
	}
	if op := drive(t, e, c.Spec); op.State == ops.OpDone {
		t.Fatal("a snapshot without the route folder allowed the delete")
	}
	assertKept(t, r, p)
}

func TestVerifySnapshotBindsEveryTarget(t *testing.T) {
	r, _ := recoverable(t)
	p, start, e, done := deleted(t, r)
	defer done()
	c := control(t, start, route.VerbDelete, 2, func(q *route.ControlRequest) { q.KeepFolder = true })
	drive(t, e, c.Spec)
	ctx := context.Background()
	if err := route.VerifySnapshot(ctx, c.Snapshot, []route.SnapshotTarget{{Path: p.Folder, Live: p.Folder}}); err != nil {
		t.Fatal(err)
	}
	if err := route.VerifySnapshot(ctx, c.Snapshot, []route.SnapshotTarget{{Path: t.TempDir()}}); err == nil {
		t.Fatal("a target outside the snapshot was accepted")
	}
	if err := route.VerifySnapshot(ctx, c.Snapshot, []route.SnapshotTarget{{Path: filepath.Join(r.repo, "never-captured")}}); err == nil {
		t.Fatal("a target with no inventory was accepted")
	}
	if err := route.VerifySnapshot(ctx, c.Snapshot, nil); err == nil {
		t.Fatal("no targets was accepted")
	}
	changed := filepath.Join(p.Folder, "00-route.md")
	if err := os.WriteFile(changed, []byte("changed since the snapshot, and longer"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := route.VerifySnapshot(ctx, c.Snapshot, []route.SnapshotTarget{{Path: p.Folder, Live: p.Folder}}); err == nil {
		t.Fatal("a changed file was accepted")
	}
	added := filepath.Join(p.Folder, "written-later")
	if err := os.WriteFile(added, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := route.VerifySnapshot(ctx, c.Snapshot, []route.SnapshotTarget{{Path: p.Folder, Live: p.Folder}}); err == nil {
		t.Fatal("a file the snapshot lacks was accepted")
	}
}

func TestAFailedLastCheckPutsEveryTargetBack(t *testing.T) {
	r, pipe := recoverable(t)
	p, start, e, done := deleted(t, r)
	defer done()
	c := control(t, start, route.VerbDelete, 2)
	base := pipe.calls
	_ = base
	// The snapshot and down steps verify once each, the removal's first check
	// is next, and its check after staging is the one that fails here.
	pipe.failVerify = func(call int) error {
		if call == base+4 {
			return errors.New("the snapshot went bad")
		}
		return nil
	}
	if op := drive(t, e, c.Spec); op.State == ops.OpDone {
		t.Fatal("the delete ignored its last check")
	}
	assertKept(t, r, p)
}

// A rerun finds what a crashed run already moved aside. A failed last check
// must put that target back too, not only the ones this run moved.
func TestAFailedLastCheckPutsBackWhatACrashedRunStaged(t *testing.T) {
	r, pipe := recoverable(t)
	p, start, e, done := deleted(t, r)
	defer done()
	c := control(t, start, route.VerbDelete, 2)
	base := pipe.calls
	r.onFault = func(point string) {
		if point == "step:1:done" {
			if err := os.Rename(p.Folder, p.Folder+".deleting"); err != nil {
				t.Error(err)
			}
		}
	}
	pipe.failVerify = func(call int) error {
		if call == base+4 {
			return errors.New("the snapshot went bad")
		}
		return nil
	}
	if op := drive(t, e, c.Spec); op.State == ops.OpDone {
		t.Fatal("the delete ignored its last check")
	}
	assertKept(t, r, p)
}

func TestAnAbsentTargetDoesNotExcuseAFailedVerification(t *testing.T) {
	r, pipe := recoverable(t)
	p, start, e, done := deleted(t, r)
	defer done()
	c := control(t, start, route.VerbDelete, 2)
	r.onFault = func(point string) {
		if point != "step:1:done" {
			return
		}
		if err := os.RemoveAll(p.Folder); err != nil {
			t.Error(err)
		}
		if err := os.RemoveAll(p.Inbox); err != nil {
			t.Error(err)
		}
		pipe.failVerify = func(int) error { return errors.New("the snapshot went bad") }
	}
	if op := drive(t, e, c.Spec); op.State == ops.OpDone {
		t.Fatal("a failed verification became success because the targets were gone")
	}
}

func TestDeleteRefusesAFolderTheRouteDoesNotOwn(t *testing.T) {
	r, _ := recoverable(t)
	p, start, e, done := deleted(t, r)
	defer done()
	c := control(t, start, route.VerbDelete, 2)
	other := t.TempDir()
	if err := os.WriteFile(filepath.Join(other, "precious"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for i := range c.Spec.Steps {
		c.Spec.Steps[i].Spec = strings.ReplaceAll(c.Spec.Steps[i].Spec, `"targets":["`+p.Folder+`"`, `"targets":["`+other+`"`)
	}
	if op := drive(t, e, c.Spec); op.State == ops.OpDone {
		t.Fatal("removed a folder outside the route")
	}
	if _, err := os.Stat(filepath.Join(other, "precious")); err != nil {
		t.Fatal(err)
	}
}

func TestForcedDeleteStopsAgentsFirst(t *testing.T) {
	r, _ := recoverable(t)
	p, start, e, done := upped(t, r)
	defer done()
	names, err := route.RunningAgents(context.Background(), start)
	if err != nil || len(names) != 2 {
		t.Fatalf("running agents: %v %v", names, err)
	}
	op := drive(t, e, control(t, start, route.VerbDelete, 1, func(q *route.ControlRequest) { q.Force = true }).Spec)
	if op.State != ops.OpDone {
		t.Fatalf("%s: %s", op.State, op.Reason)
	}
	if pane := r.world.PaneByLabel("orchestrator"); pane != "" {
		t.Fatalf("orchestrator pane %s", pane)
	}
	if _, err := os.Stat(p.Folder); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}

// A person sees what a delete takes away, what stays, and the way back, before it is confirmed.
func TestThePlanOfADeleteNamesWhatItRemoves(t *testing.T) {
	r, _ := recoverable(t)
	p, start, _, done := deleted(t, r)
	defer done()
	const (
		head = "\nremoves, with all that is in it:\n  "
		kept = "\nkeeps the route folder, also the old task in 00-route.md and the results of its setup, which a new start can take over"
		back = "\nto restore the removed folders, use the herdsman undo command that the delete prints, before you start again. Undo needs the snapshot and overwrites no changed folder. The restored route stays stopped.\n"
	)
	for _, force := range []bool{false, true} {
		for keep, says := range map[bool]string{false: head + p.Folder + "\n  " + p.Inbox, true: head + p.Inbox + kept} {
			got := control(t, start, route.VerbDelete, 2, func(q *route.ControlRequest) { q.Force, q.KeepFolder = force, keep }).Text
			if !strings.HasSuffix(got, says+back) {
				t.Errorf("force %v, the folder kept %v:\n%s", force, keep, got)
			}
		}
	}
	if got := control(t, start, route.VerbStop, 2).Text; strings.Contains(got, "removes") || strings.Contains(got, "undo") {
		t.Errorf("a stop removes nothing:\n%s", got)
	}
}

// Without an adjutant there is no inbox, and with a kept folder nothing goes. The way back stands
// there all the same.
func TestThePlanOfADeleteThatRemovesNoPath(t *testing.T) {
	r, _ := recoverable(t)
	q := r.request("claude --model opus", "codex")
	q.NoAdjutant, q.AdjutantCommand = true, ""
	p := r.plan(q)
	r.attest(p.Key)
	e, done := r.engine()
	defer done()
	start := drive(t, e, p.Spec)
	got := control(t, start, route.VerbDelete, 1, func(q *route.ControlRequest) { q.Force, q.KeepFolder = true, true }).Text
	if strings.Contains(got, "removes, with") || !strings.Contains(got, "\nkeeps the route folder, ") || !strings.Contains(got, "\nto restore the removed folders, ") {
		t.Errorf("got:\n%s", got)
	}
}

func TestBeginAgainSaysWhatGoes(t *testing.T) {
	const want = "begin again with this command, and then up:\n  herdsman delete r1 --force\n" +
		"Unless the route still has tasks, it ends the agents and removes the inbox, if any, and the route folder with its contracts, reports and reviews. " +
		"It asks first, and prints the command that restores them; use that before you start again, because undo overwrites no changed folder. " +
		"With --keep-folder the folder stays, but a new start can then take over the old task and setup"
	if got := route.BeginAgain("r1"); got != want {
		t.Errorf("got %q", got)
	}
}

func TestKeepFolderAndKeepWorktrees(t *testing.T) {
	r, _ := recoverable(t)
	p, start, e, done := deleted(t, r)
	defer done()
	op := drive(t, e, control(t, start, route.VerbDelete, 2, func(q *route.ControlRequest) { q.KeepFolder, q.KeepWorktrees = true, true }).Spec)
	if op.State != ops.OpDone {
		t.Fatalf("%s: %s", op.State, op.Reason)
	}
	if _, err := os.Stat(p.Folder); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p.Inbox); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if r.downs != 0 {
		t.Fatalf("down ran %d times", r.downs)
	}
}

func TestDownMustSucceedBeforeAnythingIsRemoved(t *testing.T) {
	r, _ := recoverable(t)
	p, start, _, done := deleted(t, r)
	r.down = func(context.Context, string, string) error { return errors.New("a task still holds unpushed work") }
	done()
	e, done := r.engine()
	defer done()
	if op := drive(t, e, control(t, start, route.VerbDelete, 2).Spec); op.State == ops.OpDone {
		t.Fatal("delete ignored a failed down")
	}
	assertKept(t, r, p)
}

func TestTeardownRunsWhenAsked(t *testing.T) {
	r := newRig(t)
	p, start, _, done := upped(t, r)
	var folders []string
	r.teardown = func(_ context.Context, _, folder string) error { folders = append(folders, folder); return nil }
	done()
	e, done := r.engine()
	defer done()
	op := drive(t, e, control(t, start, route.VerbPause, 1, func(q *route.ControlRequest) { q.Teardown = true }).Spec)
	if op.State != ops.OpDone || !slices.Equal(folders, []string{p.Folder}) {
		t.Fatalf("%s %s %v", op.State, op.Reason, folders)
	}
	op = drive(t, e, control(t, start, route.VerbStop, 2, func(q *route.ControlRequest) { q.Teardown = true }).Spec)
	if op.State != ops.OpDone || len(folders) != 2 {
		t.Fatalf("%s %s %v", op.State, op.Reason, folders)
	}
}

func TestPlainPauseRunsNoTeardown(t *testing.T) {
	r := newRig(t)
	_, start, e, done := upped(t, r)
	defer done()
	c := control(t, start, route.VerbPause, 1)
	for _, st := range c.Spec.Steps {
		if strings.Contains(st.Name, "teardown") {
			t.Fatalf("step %s", st.Name)
		}
	}
	_ = e
}

func TestControlStateIsTheLastFinishedVerb(t *testing.T) {
	mk := func(id, kind string, state ops.OpState) *ops.Operation {
		return &ops.Operation{ID: id, Kind: kind, State: state}
	}
	cases := []struct {
		name string
		ops  []*ops.Operation
		want string
	}{
		{"none", nil, route.ControlRunning},
		{"paused", []*ops.Operation{mk("1", route.KindPause, ops.OpDone)}, route.ControlPaused},
		{"resumed", []*ops.Operation{mk("1", route.KindPause, ops.OpDone), mk("2", route.KindResume, ops.OpDone)}, route.ControlRunning},
		{"a failed stop does not count", []*ops.Operation{mk("1", route.KindPause, ops.OpDone), mk("2", route.KindStop, ops.OpFailed)}, route.ControlPaused},
		{"deleted", []*ops.Operation{mk("1", route.KindDelete, ops.OpDone)}, route.ControlDeleted},
	}
	for _, c := range cases {
		if got := route.ControlState(c.ops); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for ; n > 0; n /= 10 {
		b = append([]byte{byte('0' + n%10)}, b...)
	}
	return string(b)
}

// Each verb is a test of its own, so that they can run in different processes.
func TestACrashAtAnyStepOfPauseFinishesOnRestart(t *testing.T) { crashAtAnyStep(t, "pause") }
func TestACrashAtAnyStepOfResumeFromStopFinishesOnRestart(t *testing.T) {
	crashAtAnyStep(t, "resume from stop")
}
func TestACrashAtAnyStepOfResumeFinishesOnRestart(t *testing.T) { crashAtAnyStep(t, "resume") }
func TestACrashAtAnyStepOfStopFinishesOnRestart(t *testing.T)   { crashAtAnyStep(t, "stop") }
func TestACrashAtAnyStepOfDeleteFinishesOnRestart(t *testing.T) { crashAtAnyStep(t, "delete") }

// crashAtAnyStep kills the engine after each step's
// effect and before its record, then restarts it.
func crashAtAnyStep(t *testing.T, name string) {
	t.Helper()
	cases := map[string]struct {
		recoverable bool
		attest      bool
		setup       []route.Verb
		verb        route.Verb
		from        string
		check       func(*testing.T, *rig, *route.UpPlan)
	}{
		"pause": {verb: route.VerbPause, check: func(t *testing.T, r *rig, p *route.UpPlan) {
			if r.world.PaneByLabel("orchestrator") == "" {
				t.Fatal("pause closed a pane")
			}
		}},
		"resume from stop": {setup: []route.Verb{route.VerbStop}, verb: route.VerbResume, from: route.ControlStopped, attest: true, check: func(t *testing.T, r *rig, p *route.UpPlan) {
			if r.world.PaneByLabel("orchestrator") == "" {
				t.Fatal("the orchestrator did not come back")
			}
		}},
		"resume": {setup: []route.Verb{route.VerbPause}, verb: route.VerbResume, from: route.ControlPaused, check: func(t *testing.T, r *rig, p *route.UpPlan) {
			if n := r.world.Starts(p.OrchestratorName); n != 1 {
				t.Fatalf("started %d times", n)
			}
		}},
		"stop": {verb: route.VerbStop, check: func(t *testing.T, r *rig, p *route.UpPlan) {
			if pane := r.world.PaneByLabel("orchestrator"); pane != "" {
				t.Fatalf("pane %s is open", pane)
			}
		}},
		"delete": {recoverable: true, setup: []route.Verb{route.VerbStop}, verb: route.VerbDelete, check: func(t *testing.T, r *rig, p *route.UpPlan) {
			if _, err := os.Stat(p.Folder); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("folder: %v", err)
			}
		}},
	}
	c, ok := cases[name]
	if !ok {
		t.Fatalf("no case %q", name)
	}
	mk := func() *rig {
		if c.recoverable {
			r, _ := recoverable(t)
			return r
		}
		return newRig(t)
	}
	probe := mk()
	pp, start, e, done := upped(t, probe)
	gen := 1
	for _, v := range c.setup {
		drive(t, e, control(t, start, v, gen).Spec)
		gen++
	}
	if c.attest {
		probe.attest(pp.Key)
	}
	steps := len(control(t, start, c.verb, gen, func(q *route.ControlRequest) { q.From = c.from }).Spec.Steps)
	done()
	for ordinal := range steps {
		for _, point := range []string{"intended", "applied"} {
			r := mk()
			p, start, e, done := upped(t, r)
			gen := 1
			for _, v := range c.setup {
				drive(t, e, control(t, start, v, gen).Spec)
				gen++
			}
			done()
			if c.attest {
				r.attest(p.Key)
			}
			spec := control(t, start, c.verb, gen, func(q *route.ControlRequest) { q.From = c.from }).Spec
			r.crashOn = "step:" + itoa(ordinal) + ":" + point
			first, closeFirst := r.engine()
			crashDriveIfReached(t, first, spec)
			closeFirst()
			if r.crashOn != "" {
				// The step's Apply failed and its probe found the effect,
				// so this boundary is never reached.
				r.crashOn = ""
				continue
			}
			second, closeSecond := r.engine()
			if err := second.Recover(context.Background()); err != nil {
				t.Fatalf("step %d %s: %v", ordinal, point, err)
			}
			all, err := second.List()
			if err != nil {
				t.Fatal(err)
			}
			last := all[0] // the newest comes first
			closeSecond()
			if last.State != ops.OpDone {
				// A step that may not be repeated stops for a person; that is the rule.
				if last.Steps[ordinal].Retry == ops.RetryNever && point == "intended" {
					continue
				}
				t.Fatalf("crash at step %d %s (%s): %s: %s", ordinal, point, last.Steps[ordinal].Key, last.State, last.Reason)
			}
			c.check(t, r, p)
		}
	}
}

// crashDriveIfReached is crashDrive for a boundary a run may legally skip.
func crashDriveIfReached(t *testing.T, e *ops.Engine, s ops.Spec) {
	t.Helper()
	defer func() {
		if v := recover(); v != nil {
			if _, ok := v.(crash); !ok {
				panic(v)
			}
		}
	}()
	drive(t, e, s)
}

func TestResumePastAPendingPairFinishesOnAFreshAttestation(t *testing.T) {
	r := newRig(t)
	p, start, e, done := upped(t, r)
	defer done()
	drive(t, e, control(t, start, route.VerbStop, 1).Spec)
	r.callers.Set(p.Key, route.Caller{})
	spec := control(t, start, route.VerbResume, 2, func(q *route.ControlRequest) { q.From = route.ControlStopped }).Spec
	op := drive(t, e, spec)
	if op.State != ops.OpStopped {
		t.Fatalf("%s: %s", op.State, op.Reason)
	}
	if sum, approved, _ := route.PairState(p.Inbox); sum == "" || approved {
		t.Fatalf("the pair should wait: %q %v", sum, approved)
	}
	if !strings.Contains(op.Reason, "herdsman resume harbor") || strings.Contains(op.Reason, "herdsman up") {
		t.Fatalf("a stopped route goes on with resume: %s", op.Reason)
	}
	r.attest(p.Key)
	if err := route.ResolveHalted(e, op); err != nil {
		t.Fatal(err)
	}
	op, err := e.Drive(context.Background(), op.ID)
	if err != nil || op.State != ops.OpDone {
		t.Fatalf("%v %s: %s", err, op.State, op.Reason)
	}
	if _, approved, _ := route.PairState(p.Inbox); !approved {
		t.Fatal("the pair was not approved")
	}
	if err := route.ResolveHalted(e, op); err != nil {
		t.Fatalf("a finished operation: %v", err)
	}
}

func TestANegativeGraceIsRefused(t *testing.T) {
	r := newRig(t)
	_, start, _, done := upped(t, r)
	defer done()
	if _, err := route.PlanControl(context.Background(), route.ControlRequest{Verb: route.VerbStop, Start: start, Generation: 1, From: route.ControlRunning, Grace: -time.Second}); err == nil || !strings.Contains(err.Error(), "grace") {
		t.Fatalf("err = %v", err)
	}
}

func TestStopInterruptsAnAgentThatOutlastsTheGrace(t *testing.T) {
	r := newRig(t)
	_, start, e, done := upped(t, r)
	defer done()
	pane := r.world.PaneByLabel("orchestrator")
	r.fix.Edit(pane, "agent_status", "working")
	r.srv.ForgetRequests()
	op := drive(t, e, control(t, start, route.VerbStop, 1, func(q *route.ControlRequest) { q.Grace = 50 * time.Millisecond }).Spec)
	if op.State != ops.OpDone {
		t.Fatalf("%s: %s", op.State, op.Reason)
	}
	if !slices.Contains(r.keysSent("esc"), pane) {
		t.Fatal("the agent past its grace was not interrupted")
	}
}
