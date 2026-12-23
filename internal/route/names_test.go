package route_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/inbox"
	"github.com/arafathusayn/herdsman/internal/ops"
	"github.com/arafathusayn/herdsman/internal/route"
)

func TestARouteWithALongNameEnrollsItsAgents(t *testing.T) {
	r := newRig(t)
	req := r.request("claude", "codex")
	req.Route = "fix-login-redirect"
	p := r.plan(req)
	r.attest(p.Key)
	e, done := r.engine()
	defer done()
	if op := drive(t, e, p.Spec); op.State != ops.OpDone {
		t.Fatalf("state %s: %s", op.State, op.Reason)
	}
}

func TestAgentNamesAreAlwaysNamesTheChannelTakes(t *testing.T) {
	r := newRig(t)
	seen := map[string]string{}
	for _, repo := range []string{"/x/herdsman", "/y/herdsman", "/x/My_Repo.git", "/x/9lives", "/x/_", "/x/an-extremely-long-repository-name"} {
		for _, name := range []string{"fix-login-redirect", "fix-login-redirects", "a-route-name-well-over-thirty-two-characters"} {
			for _, backend := range []*route.UpRequest{new(r.request("claude", "codex")), new(newCoreRig(t).request())} {
				backend.Repo, backend.Route = repo, name
				p, err := route.PlanUp(*backend)
				if err != nil {
					t.Fatal(err)
				}
				for _, agent := range []string{p.AdjutantName, p.OrchestratorName} {
					if !inbox.NameOK(agent) {
						t.Errorf("%s %s: %q", repo, name, agent)
					}
					owner := repo + " " + name
					if had, ok := seen[agent]; ok && had != owner {
						t.Errorf("%s names an agent of %s and of %s", agent, had, owner)
					}
					seen[agent] = owner
				}
				if !strings.HasSuffix(p.AdjutantName, "-adjutant") || !strings.HasSuffix(p.OrchestratorName, "-orchestrator") {
					t.Errorf("the role is not in %s, %s", p.AdjutantName, p.OrchestratorName)
				}
			}
		}
	}
}

func TestANameThatFitsStaysAsItWas(t *testing.T) {
	r := newRig(t)
	p := r.plan(r.request("claude", "codex"))
	if p.Workspace != "proj-harbor" || p.AdjutantName != "proj-harbor-adjutant" || p.OrchestratorName != "proj-harbor-orchestrator" || filepath.Base(p.Inbox) != "proj-harbor" {
		t.Fatalf("%s %s %s %s", p.Workspace, p.AdjutantName, p.OrchestratorName, p.Inbox)
	}
}

func TestTwoCheckoutsWithOneFolderNameShareNothing(t *testing.T) {
	r := newRig(t)
	req := r.request("claude", "codex")
	first := r.plan(req)
	r.attest(first.Key)
	e, done := r.engine()
	defer done()
	if op := drive(t, e, first.Spec); op.State != ops.OpDone {
		t.Fatalf("first: %s: %s", op.State, op.Reason)
	}
	req.Repo, req.Prompt = filepath.Join(filepath.Dir(r.repo), "review", "proj"), "the second prompt"
	req.Held = []route.Names{{Workspace: first.Workspace, Adjutant: first.AdjutantName, Orchestrator: first.OrchestratorName}}
	if err := os.MkdirAll(filepath.Join(req.Repo, ".git", "info"), 0o755); err != nil {
		t.Fatal(err)
	}
	second := r.plan(req)
	r.attest(second.Key)
	if op := drive(t, e, second.Spec); op.State != ops.OpDone {
		t.Fatalf("second: %s: %s", op.State, op.Reason)
	}
	if first.Workspace == second.Workspace || first.Inbox == second.Inbox || r.world.Starts(second.AdjutantName) != 1 || r.world.Starts(second.OrchestratorName) != 1 {
		t.Fatalf("%s and %s: agents of the second start: %d, %d", first.Workspace, second.Workspace, r.world.Starts(second.AdjutantName), r.world.Starts(second.OrchestratorName))
	}
	for _, q := range r.srv.Requests() {
		if q.Method == "agent.prompt" && strings.Contains(q.Params["text"].(string), "the second prompt") && q.Params["target"] != second.AdjutantName {
			t.Fatalf("the second prompt went to %v", q.Params)
		}
	}
}

// Every name that a start falls back to is checked as the usual one is.
func TestAStartTakesNoNameOfAnotherRoute(t *testing.T) {
	r := newRig(t)
	req := r.request("claude", "codex")
	var had []route.Names
	for range 4 {
		p := r.plan(req)
		for _, o := range had {
			if p.Workspace == o.Workspace || p.AdjutantName == o.Adjutant || p.OrchestratorName == o.Orchestrator {
				t.Fatalf("%s %s %s belong to %+v", p.Workspace, p.AdjutantName, p.OrchestratorName, o)
			}
		}
		if !inbox.NameOK(p.OrchestratorName) {
			t.Fatalf("the channel refuses %s", p.OrchestratorName)
		}
		had = append(had, route.Names{Workspace: p.Workspace, Adjutant: p.AdjutantName, Orchestrator: p.OrchestratorName})
		req.Held = had
	}
	// Only the agents of a route that keeps its workspace get other names.
	long := "a-name-over-thirty-two-characters-orchestrator"
	req.Named, req.Held = &route.Names{Workspace: "proj-harbor", Adjutant: long, Orchestrator: long}, nil
	first := r.plan(req)
	req.Held = []route.Names{{Workspace: "other", Orchestrator: first.OrchestratorName}}
	if second := r.plan(req); second.Workspace != "proj-harbor" || second.OrchestratorName == first.OrchestratorName {
		t.Fatalf("%s %s", second.Workspace, second.OrchestratorName)
	}
}

// A route keeps the names its start was journaled with, whatever a later start
// of the same route would choose.
func TestARouteKeepsItsJournaledNames(t *testing.T) {
	r := newRig(t)
	req := r.request("", "codex")
	req.NoAdjutant = true
	req.Held = []route.Names{{Workspace: "PROJ-harbor"}}
	first := r.plan(req)
	if first.Workspace == "proj-harbor" {
		t.Fatal("a name that differs only in case was given twice")
	}
	op := &ops.Operation{}
	for _, s := range first.Spec.Steps {
		op.Steps = append(op.Steps, ops.Step{StepSpec: s})
	}
	req.Held, req.Named = nil, route.NamesOf(op)
	if again := r.plan(req); again.OrchestratorName != first.OrchestratorName || again.Workspace != first.Workspace || again.Spec.Plan != first.Spec.Plan {
		t.Fatalf("%s %s, were %s %s", again.Workspace, again.OrchestratorName, first.Workspace, first.OrchestratorName)
	}
	req.Named = &route.Names{Workspace: "proj-harbor", Orchestrator: "a-name-over-thirty-two-characters-orchestrator"}
	if again := r.plan(req); again.OrchestratorName != req.Named.Orchestrator {
		t.Fatalf("a route without a channel lost its name: %s", again.OrchestratorName)
	}
}
