package route_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/herdr"
	"github.com/arafathusayn/herdsman/internal/inbox"
	"github.com/arafathusayn/herdsman/internal/ops"
	"github.com/arafathusayn/herdsman/internal/route"
)

// liveIdentities are the pane and the session of each of the names' agents now.
func liveIdentities(t *testing.T, r *rig, names ...string) map[string]inbox.Identity {
	t.Helper()
	out := map[string]inbox.Identity{}
	for _, name := range names {
		a, err := herdr.New(r.srv.Socket).AgentGet(context.Background(), name)
		if err != nil {
			t.Fatal(err)
		}
		id, code, note := inbox.LiveIdentity(context.Background(), herdr.New(r.srv.Socket), a.PaneID)
		if code != inbox.LiveOK {
			t.Fatalf("%s: %d %s", name, code, note)
		}
		out[name] = id
	}
	return out
}

func registered(t *testing.T, dir, file string) map[string]inbox.Identity {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, file))
	if err != nil {
		t.Fatal(err)
	}
	peers, ok := inbox.ValidRegistry(b)
	if !ok {
		t.Fatalf("%s is not valid: %s", file, b)
	}
	out := map[string]inbox.Identity{}
	for _, p := range peers {
		out[p.Name] = p.Identity
	}
	return out
}

// enrolledFiles is every record under enrolled/, by file name.
func enrolledFiles(t *testing.T, dir string) map[string]string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "enrolled", "*"))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		out[filepath.Base(f)] = string(b)
	}
	return out
}

func resumeStopped(t *testing.T, start *ops.Operation, gen int) ops.Spec {
	t.Helper()
	return control(t, start, route.VerbResume, gen, func(q *route.ControlRequest) { q.From = route.ControlStopped }).Spec
}

// secondPair fails unless the approved pair is the agents that run, each as
// generation 2 of its name, with the first enrollments as they were.
func (r *rig) secondPair(p *route.UpPlan, first map[string]string) {
	r.t.Helper()
	files := enrolledFiles(r.t, p.Inbox)
	if len(files) != 4 {
		r.t.Errorf("the enrollments are %v", files)
	}
	for name, was := range first {
		if files[name] != was {
			r.t.Errorf("enrolled/%s changed to %q", name, files[name])
		}
	}
	approved := registered(r.t, p.Inbox, "peers.approved")
	for name, id := range liveIdentities(r.t, r, p.AdjutantName, p.OrchestratorName) {
		if strings.Contains(first[name+".json"], id.Session.Value+`"`) {
			r.t.Errorf("%s kept its session: the fixture tells nothing", name)
		}
		if !approved[name].Same(id) {
			r.t.Errorf("%s: approved %+v, live %+v", name, approved[name], id)
		}
		all, err := (&inbox.Root{Dir: p.Inbox}).Enrollments(name)
		if err != nil || len(all) != 2 || all[1].Generation != 2 || !all[1].Identity.Same(id) {
			r.t.Errorf("the enrollments of %s: %+v %v", name, all, err)
		}
	}
}

// The agents of a stopped route come back in new panes with new sessions. The
// pair approved on the resume is theirs, so the holds of an earlier pause can be
// lifted, and what the first agents were is still on record.
func TestResumeOfAPausedAndStoppedRouteEnrollsTheNewAgents(t *testing.T) {
	r := newRig(t)
	p, start, e, done := upped(t, r)
	defer done()
	first := enrolledFiles(t, p.Inbox)
	drive(t, e, control(t, start, route.VerbPause, 1).Spec)
	drive(t, e, control(t, start, route.VerbStop, 2).Spec)
	r.attest(p.Key)
	op := drive(t, e, resumeStopped(t, start, 3))
	if op.State != ops.OpDone {
		t.Fatalf("%s: %s", op.State, lastError(op))
	}
	r.secondPair(p, first)
	for _, name := range []string{p.AdjutantName, p.OrchestratorName} {
		if _, err := os.Stat(filepath.Join(p.Inbox, "state", "hold-"+name)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the hold of %s is still there: %v", name, err)
		}
	}
}

// A pause and a resume from it leave the agents, so the generation is the same.
func TestAPlainUnpauseKeepsTheGeneration(t *testing.T) {
	r := newRig(t)
	p, start, e, done := upped(t, r)
	defer done()
	files, approved := enrolledFiles(t, p.Inbox), registered(t, p.Inbox, "peers.approved")
	drive(t, e, control(t, start, route.VerbPause, 1).Spec)
	spec := control(t, start, route.VerbResume, 2, func(q *route.ControlRequest) { q.From = route.ControlPaused }).Spec
	for _, st := range spec.Steps {
		if strings.Contains(st.Spec, `"enrollment"`) {
			t.Errorf("%s names a generation: %s", st.Name, st.Spec)
		}
	}
	if op := drive(t, e, spec); op.State != ops.OpDone {
		t.Fatalf("%s: %s", op.State, lastError(op))
	}
	if now := enrolledFiles(t, p.Inbox); len(now) != 2 || now[p.AdjutantName+".json"] != files[p.AdjutantName+".json"] {
		t.Errorf("the enrollments are %v", now)
	}
	for name, id := range registered(t, p.Inbox, "peers.approved") {
		if !approved[name].Same(id) {
			t.Errorf("%s is now %+v", name, id)
		}
	}
}

// A crash can come after either enrollment and after the approval. The daemon
// goes on with the generation that the resume was journaled with, and nothing
// is approved before both agents are in it.
func TestACrashAroundTheEnrollmentsKeepsTheGeneration(t *testing.T) {
	for _, tc := range []struct {
		name     string
		step     string // the key's prefix of the step the crash comes in
		nth      int    // which step with that prefix
		point    string
		pending  int
		approved bool
	}{
		{"after the first enrollment", "propose:", 1, "intended", 1, false},
		{"before the first enrollment is recorded", "propose:", 0, "applied", 1, false},
		{"before the second enrollment is recorded", "propose:", 1, "applied", 2, false},
		{"after the approval", "approve", 0, "applied", 2, true},
		{"on the way to the agents", "continue:", 1, "intended", 2, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			p, start, e, done := upped(t, r)
			first := enrolledFiles(t, p.Inbox)
			drive(t, e, control(t, start, route.VerbPause, 1).Spec)
			drive(t, e, control(t, start, route.VerbStop, 2).Spec)
			r.attest(p.Key)
			spec := resumeStopped(t, start, 3)
			at := []int{}
			for i, st := range spec.Steps {
				if strings.HasPrefix(st.Key, tc.step) {
					at = append(at, i)
				}
			}
			if len(at) <= tc.nth {
				t.Fatalf("the resume has no step %d %s", tc.nth, tc.step)
			}
			r.crashOn = "step:" + itoa(at[tc.nth]) + ":" + tc.point
			crashDrive(t, e, spec)
			done()
			if n := len(registered(t, p.Inbox, "peers")); n != tc.pending {
				t.Fatalf("%d of the new agents are pending", n)
			}
			if n := len(registered(t, p.Inbox, "peers.approved")); (n != 0) != tc.approved {
				t.Fatalf("%d agents are approved", n)
			}
			if op := r.restarted(spec); op.State != ops.OpDone {
				t.Fatalf("%s: %s", op.State, lastError(op))
			}
			r.secondPair(p, first)
		})
	}
}

// texts are the prompts that an agent was sent.
func (r *rig) texts(target string) []string {
	var out []string
	for _, q := range r.srv.Requests() {
		if text, _ := q.Params["text"].(string); q.Method == "agent.prompt" && q.Params["target"] == target {
			out = append(out, text)
		}
	}
	return out
}

// A message that the first orchestrator did not acknowledge is not delivered to
// the one after it, which is told that it exists.
func TestAResumeNamesTheMailThatWasLeft(t *testing.T) {
	r := newRig(t)
	p, start, e, done := upped(t, r)
	defer done()
	mail := filepath.Join(p.Inbox, p.OrchestratorName, "new", "m000000000001.md")
	before, err := os.ReadFile(mail)
	if err != nil {
		t.Fatal(err)
	}
	drive(t, e, control(t, start, route.VerbStop, 1).Spec)
	r.srv.ForgetRequests()
	r.attest(p.Key)
	if op := drive(t, e, resumeStopped(t, start, 2)); op.State != ops.OpDone {
		t.Fatalf("%s: %s", op.State, lastError(op))
	}
	if now, err := os.ReadFile(mail); err != nil || string(now) != string(before) {
		t.Errorf("the message changed: %v", err)
	}
	told := func(name string) bool {
		texts := r.texts(name)
		if len(texts) == 0 {
			t.Fatalf("%s got no prompt", name)
		}
		return strings.Contains(strings.Join(texts, "\n"), "did not acknowledge: m000000000001. ")
	}
	if !told(p.OrchestratorName) || told(p.AdjutantName) {
		t.Errorf("the prompts are %q and %q", r.texts(p.OrchestratorName), r.texts(p.AdjutantName))
	}
}

// The hold of another owner outlasts a stop and the new pair as well.
func TestAResumeOfAStoppedRouteLeavesTheHoldOfAnotherOwner(t *testing.T) {
	r := newRig(t)
	p, start, e, done := upped(t, r)
	defer done()
	r.adjutantHolds(p)
	drive(t, e, control(t, start, route.VerbPause, 1).Spec)
	drive(t, e, control(t, start, route.VerbStop, 2).Spec)
	r.attest(p.Key)
	if op := drive(t, e, resumeStopped(t, start, 3)); op.State != ops.OpDone {
		t.Fatalf("%s: %s", op.State, lastError(op))
	}
	if got := holdOwners(t, p.Inbox, p.OrchestratorName); !slices.Equal(got, []string{p.AdjutantName}) {
		t.Errorf("after the resume the holds are of %v", got)
	}
}

// A resume that an earlier version journaled names no generation, and that
// version approved the ended pair again. Neither is taken for the new agents'
// enrollment, and a stop and a resume put the route right.
func TestARouteOfAnEarlierVersionGoesOn(t *testing.T) {
	r := newRig(t)
	p, start, e, done := upped(t, r)
	defer done()
	first := enrolledFiles(t, p.Inbox)
	if len(first) != 2 {
		t.Fatalf("the enrollments are %v", first)
	}
	old, err := os.ReadFile(filepath.Join(p.Inbox, "peers"))
	if err != nil {
		t.Fatal(err)
	}
	drive(t, e, control(t, start, route.VerbPause, 1).Spec)
	drive(t, e, control(t, start, route.VerbStop, 2).Spec)
	spec := resumeStopped(t, start, 3)
	for i := range spec.Steps {
		var fields map[string]any
		if err := json.Unmarshal([]byte(spec.Steps[i].Spec), &fields); err != nil {
			t.Fatal(err)
		}
		delete(fields, "enrollment")
		raw, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		spec.Steps[i].Spec = string(raw)
	}
	r.attest(p.Key)
	op := drive(t, e, spec)
	if op.State == ops.OpDone || !strings.Contains(lastError(op), "name is immutable") {
		t.Fatalf("%s: %s", op.State, lastError(op))
	}
	if n := len(registered(t, p.Inbox, "peers.approved")); n != 0 {
		t.Fatalf("the resume approved %d agents", n)
	}
	if err := os.WriteFile(filepath.Join(p.Inbox, "peers.approved"), old, 0o600); err != nil {
		t.Fatal(err)
	}
	if op := drive(t, e, control(t, start, route.VerbStop, 4).Spec); op.State != ops.OpDone {
		t.Fatalf("the stop: %s: %s", op.State, lastError(op))
	}
	r.attest(p.Key)
	if op := drive(t, e, resumeStopped(t, start, 5)); op.State != ops.OpDone {
		t.Fatalf("the resume: %s: %s", op.State, lastError(op))
	}
	r.secondPair(p, first)
}

// With a manual pair a person confirms the new agents: what they confirmed for
// the agents that ended approves nothing.
func TestResumeAsksAPersonAboutTheNewAgentsOfAManualPair(t *testing.T) {
	r := newRig(t)
	q := r.request("claude --model opus", "codex")
	q.PairManual = true
	p := r.plan(q)
	e, done := r.engine()
	defer done()
	confirm := func() string {
		t.Helper()
		sum, _, err := route.PairState(p.Inbox)
		if err != nil || sum == "" {
			t.Fatalf("no pending pair: %v", err)
		}
		r.attest(p.Key)
		caller, _ := r.callers.Get(p.Key)
		caller.Confirmed = sum
		r.callers.Set(p.Key, caller)
		return sum
	}
	goOn := func(op *ops.Operation) *ops.Operation {
		t.Helper()
		if err := route.ResolveHalted(e, op); err != nil {
			t.Fatal(err)
		}
		op, err := e.Drive(context.Background(), op.ID)
		if err != nil {
			t.Fatal(err)
		}
		return op
	}
	r.attest(p.Key)
	start := drive(t, e, p.Spec)
	old := confirm()
	if start = goOn(start); start.State != ops.OpDone {
		t.Fatalf("up: %s: %s", start.State, start.Reason)
	}
	first := enrolledFiles(t, p.Inbox)
	drive(t, e, control(t, start, route.VerbPause, 1).Spec)
	drive(t, e, control(t, start, route.VerbStop, 2).Spec)
	op := drive(t, e, resumeStopped(t, start, 3))
	if _, approved, _ := route.PairState(p.Inbox); op.State != ops.OpStopped || approved {
		t.Fatalf("the old confirmation went on: %s: %s", op.State, op.Reason)
	}
	if now := confirm(); now == old {
		t.Fatal("the person is shown the agents that ended")
	}
	if op = goOn(op); op.State != ops.OpDone {
		t.Fatalf("%s: %s", op.State, op.Reason)
	}
	r.secondPair(p, first)
}

// A start that follows a failed one keeps the pair whose agents still run. If
// one of them ended, the pair with the new agent is the next generation, also
// after a crash around either enrollment, and the handshake is sent to the
// orchestrator that is there now.
func TestAStartAfterAFailedOneEnrollsWhoIsThere(t *testing.T) {
	for _, tc := range []struct {
		ended      string // the role of the agent that ended
		crash      int    // which of the two enrollments the crash comes in, from 1
		point      string
		generation int // of the pair after it
	}{
		{"", 0, "", 1},
		{"orchestrator", 0, "", 2},
		{"orchestrator", 1, "intended", 2},
		{"orchestrator", 2, "intended", 2},
		{"adjutant", 0, "", 2},
		{"adjutant", 1, "applied", 2},
	} {
		t.Run(strings.TrimSpace(tc.ended+" "+itoa(tc.crash)+" "+tc.point), func(t *testing.T) {
			r := newRig(t)
			e, done := r.engine()
			p := r.plan(r.request("claude --model opus", "codex"))
			r.attest(p.Key)
			failed := drive(t, e, failingAfter(t, p.Spec, len(p.Spec.Steps)-1))
			if failed.State != ops.OpFailed {
				t.Fatalf("the first start: %s: %s", failed.State, failed.Reason)
			}
			first := enrolledFiles(t, p.Inbox)
			if tc.ended != "" {
				r.closePane(tc.ended)
			}
			if tc.ended == "orchestrator" {
				r.closePane("checkpointer") // it works on the pane that is gone
			}
			next := retried(t, p.Spec, failed, 2)
			var op *ops.Operation
			if tc.crash == 0 {
				op = drive(t, e, next)
				done()
			} else {
				at := []int{}
				for i, st := range next.Steps {
					if st.Effect == "route.propose" {
						at = append(at, i)
					}
				}
				r.crashOn = "step:" + itoa(at[tc.crash-1]) + ":" + tc.point
				crashDrive(t, e, next)
				done()
				op = r.restarted(next)
			}
			if op.State != ops.OpDone {
				t.Fatalf("the start after it: %s: %s", op.State, lastError(op))
			}
			root := &inbox.Root{Dir: p.Inbox}
			approved := registered(t, p.Inbox, "peers.approved")
			for name, id := range liveIdentities(t, r, p.AdjutantName, p.OrchestratorName) {
				all, err := root.Enrollments(name)
				if err != nil || len(all) != tc.generation || !all[len(all)-1].Identity.Same(id) {
					t.Errorf("the enrollments of %s: %+v %v", name, all, err)
				}
				if !approved[name].Same(id) {
					t.Errorf("%s: approved %+v, live %+v", name, approved[name], id)
				}
			}
			for name, was := range first {
				if now := enrolledFiles(t, p.Inbox)[name]; now != was {
					t.Errorf("enrolled/%s changed to %q", name, now)
				}
			}
			earlier, err := root.EarlierMail(p.OrchestratorName)
			if err != nil {
				t.Fatal(err)
			}
			own := 0
			for _, f := range handshakes(p, "new") {
				if !earlier(f) {
					own++
				}
			}
			if own != 1 {
				t.Errorf("the orchestrator has %d handshakes", own)
			}
		})
	}
}
