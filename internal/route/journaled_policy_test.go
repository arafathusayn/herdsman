package route_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/ops"
	"github.com/arafathusayn/herdsman/internal/policy"
	"github.com/arafathusayn/herdsman/internal/route"
)

func TestAJournaledStartIsHeldToTodaysPolicy(t *testing.T) {
	r := newRig(t)
	realRepo(t, r)
	e, done := r.engine()
	defer done()
	restricted := policy.Policy{Profile: policy.ProfileRestricted}
	journal := func(name string, edit func(*route.UpRequest)) *ops.Operation {
		t.Helper()
		req := r.request("codex", "codex")
		req.Route = name
		edit(&req)
		op, err := e.Submit(t.Context(), r.plan(req).Spec)
		if err != nil {
			t.Fatal(err)
		}
		return op
	}
	open := journal("open", func(q *route.UpRequest) { q.PairManual = true })
	if err := route.AdmitJournaled(policy.Policy{}, open); err != nil {
		t.Errorf("trusted-local: %v", err)
	}
	if err := route.AdmitJournaled(restricted, open); err == nil || !strings.Contains(err.Error(), "sandbox") {
		t.Errorf("a start without a sandbox: %v", err)
	}
	prelude := journal("prelude", func(q *route.UpRequest) { q.NoAdjutant, q.OrchestratorCommand = true, "true && codex" })
	if err := route.AdmitJournaled(restricted, prelude); err == nil || !strings.Contains(err.Error(), "restricted") {
		t.Errorf("a start with a prelude: %v", err)
	}
	confined := journal("confined", func(q *route.UpRequest) { q.Policy, q.PairManual = restricted, true })
	if err := route.AdmitJournaled(restricted, confined); err != nil {
		t.Errorf("a start planned under the profile: %v", err)
	}
}

// The environment herdsman gives a coordinator is known by its names, so any
// other name in a journaled start came from the agent's command.
func TestAJournaledStartWithAnEnvironmentOfItsOwnIsRefused(t *testing.T) {
	restricted := policy.Policy{Profile: policy.ProfileRestricted}
	r, c := newRig(t), newCoreRig(t)
	tui := r.request("codex", "codex")
	tui.Policy, tui.PairManual = restricted, true
	core := c.request()
	core.Policy, core.PairManual = restricted, true
	core.AdjutantCommand, core.OrchestratorCommand = "codex --no-daemon", "codex --no-daemon"
	core.Core.NoticeSocket = "/srv/worker.sock"
	for effect, steps := range map[string][]ops.StepSpec{"route.agent": r.plan(tui).Spec.Steps, "core.spawn": c.plan(core).Spec.Steps} {
		op := &ops.Operation{}
		for _, s := range steps {
			op.Steps = append(op.Steps, ops.Step{StepSpec: s})
		}
		if err := route.AdmitJournaled(restricted, op); err != nil {
			t.Errorf("%s: herdsman's own environment: %v", effect, err)
		}
		edited := 0
		for i := range op.Steps {
			if op.Steps[i].Effect != effect {
				continue
			}
			var data map[string]any
			if err := json.Unmarshal([]byte(op.Steps[i].Spec), &data); err != nil {
				t.Fatal(err)
			}
			holder := data
			if effect == "core.spawn" {
				holder = data["core"].(map[string]any)["launch"].(map[string]any)["descriptor"].(map[string]any)
			}
			holder["env"].(map[string]any)["CODEX_HOME"] = "/tmp/other"
			raw, err := json.Marshal(data)
			if err != nil {
				t.Fatal(err)
			}
			op.Steps[i].Spec = string(raw)
			edited++
		}
		if edited == 0 {
			t.Fatalf("no %s step", effect)
		}
		if err := route.AdmitJournaled(restricted, op); err == nil || !strings.Contains(err.Error(), "holds an environment") {
			t.Errorf("%s: err = %v", effect, err)
		}
		if err := route.AdmitJournaled(policy.Policy{}, op); err != nil {
			t.Errorf("%s under trusted-local: %v", effect, err)
		}
	}
}
