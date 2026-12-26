package route_test

import (
	"encoding/json"
	"testing"

	"github.com/arafathusayn/herdsman/internal/launch"
	"github.com/arafathusayn/herdsman/internal/ops"
	"github.com/arafathusayn/herdsman/internal/route"
)

// journaledAs is a start in progress with the steps of spec.
func journaledAs(spec ops.Spec) *ops.Operation {
	op := &ops.Operation{ID: "op-1", Kind: spec.Kind, Plan: spec.Plan, State: ops.OpStopped}
	for i, st := range spec.Steps {
		op.Steps = append(op.Steps, ops.Step{StepSpec: st, OpID: "op-1", Ordinal: i, State: ops.StepPending})
	}
	return op
}

// changed is spec with edit applied to the data of each of its steps.
func changed(t *testing.T, spec ops.Spec, edit func(data map[string]any)) ops.Spec {
	t.Helper()
	spec.Steps = append([]ops.StepSpec{}, spec.Steps...)
	for i := range spec.Steps {
		var data map[string]any
		if err := json.Unmarshal([]byte(spec.Steps[i].Spec), &data); err != nil {
			t.Fatal(err)
		}
		edit(data)
		raw, err := json.Marshal(data)
		if err != nil {
			t.Fatal(err)
		}
		spec.Steps[i].Spec = string(raw)
	}
	return spec
}

// launched gives the orchestrator's launch with everything a plan can hold.
func launched(q route.UpRequest) route.UpRequest {
	q.OrchestratorCommand = ""
	q.Launch = &launch.Spec{
		Command: []string{"claude", "--verbose"}, Env: map[string]string{"TARGET": "live"}, Cwd: q.Repo,
		Prelude: []launch.Step{{Command: launch.Command{Argv: []string{"make", "setup"}}}},
	}
	q.SecretRefs = "TOKEN=svc/acct"
	return q
}

// A new field that differs from plan to plan fails here: plainSteps has to name
// it, or up could never go on with a start.
func TestAPlanMadeTwiceIsTheSame(t *testing.T) {
	r, c := newRig(t), newCoreRig(t)
	solo := r.request("", "claude")
	solo.NoAdjutant = true
	coreSolo := c.request()
	coreSolo.NoAdjutant, coreSolo.AdjutantCommand = true, ""
	for name, q := range map[string]route.UpRequest{
		"tui": r.request("claude", "codex"), "tui, one agent": solo, "tui, a launch": launched(r.request("claude", "")), "tui, restricted": restrictedRequest(r),
		"core": c.request(), "core, one agent": coreSolo, "core, a launch": launched(c.request()), "core, restricted": confinedCore(c),
	} {
		t.Run(name, func(t *testing.T) {
			first, second := r.plan(q).Spec, r.plan(q).Spec
			if !route.SamePlan(second, journaledAs(first)) {
				t.Fatal("two plans of one request differ")
			}
			failed := journaledAs(first)
			failed.State = ops.OpFailed
			for _, acted := range []bool{false, true} { // The second leaves a step out.
				retry, err := route.Retry(first, failed, acted)
				if err != nil {
					t.Fatal(err)
				}
				if !route.SamePlan(second, journaledAs(retry)) {
					t.Errorf("the plan of a retry differs, acted %v", acted)
				}
				q := q
				q.Prompt = "other work"
				if route.SamePlan(r.plan(q).Spec, journaledAs(retry)) {
					t.Errorf("a retry with another prompt is the same, acted %v", acted)
				}
			}
		})
	}
}

// Most of these print the same plan.
func TestAnotherRequestIsAnotherPlan(t *testing.T) {
	r, c := newRig(t), newCoreRig(t)
	for backend, base := range map[string]func() route.UpRequest{
		"tui":  func() route.UpRequest { return launched(r.request("claude", "")) },
		"core": func() route.UpRequest { return launched(c.request()) },
	} {
		first := journaledAs(r.plan(base()).Spec)
		for name, edit := range map[string]func(*route.UpRequest){
			"prompt":        func(q *route.UpRequest) { q.Prompt = "other work" },
			"pairing":       func(q *route.UpRequest) { q.PairManual = true },
			"variable":      func(q *route.UpRequest) { q.Launch.Env["TARGET"] = "test" },
			"folder":        func(q *route.UpRequest) { q.Launch.Cwd = "/srv" },
			"secret":        func(q *route.UpRequest) { q.SecretRefs = "TOKEN=svc/other" },
			"command":       func(q *route.UpRequest) { q.AdjutantCommand = "claude --verbose" },
			"prelude":       func(q *route.UpRequest) { q.Launch.Prelude[0].Command.Argv[1] = "deploy" },
			"one agent":     func(q *route.UpRequest) { q.NoAdjutant, q.AdjutantCommand = true, "" },
			"policy's file": func(q *route.UpRequest) { q.PolicyFiles = append(q.PolicyFiles, "/srv/policy") },
		} {
			t.Run(backend+", "+name, func(t *testing.T) {
				q := base()
				edit(&q)
				if route.SamePlan(r.plan(q).Spec, first) {
					t.Fatal("the plan is the same")
				}
			})
		}
	}
}

// What an earlier or a later version journaled counts as another plan.
func TestAnotherVersionsPlanIsAnotherPlan(t *testing.T) {
	c := newCoreRig(t)
	plan := c.plan(c.request()).Spec
	drop := func(names ...string) func(map[string]any) {
		return func(data map[string]any) {
			for _, name := range names[:len(names)-1] {
				data, _ = data[name].(map[string]any)
			}
			delete(data, names[len(names)-1])
		}
	}
	for name, edit := range map[string]func(map[string]any){
		"no owner":            drop("start"),
		"no execution":        drop("core", "launch", "execution"),
		"no intent":           drop("core", "launch", "descriptor", "intent"),
		"no tab":              drop("core", "launch", "placement", "tab"),
		"no app":              drop("core", "app"),
		"no intents":          drop("core", "intents"),
		"a field of later":    func(data map[string]any) { data["later"] = true },
		"a zero field":        func(data map[string]any) { data["manual"] = false },
		"an enrollment alone": func(data map[string]any) { data["enrollment"] = 2 },
	} {
		if route.SamePlan(plan, journaledAs(changed(t, plan, edit))) {
			t.Errorf("%s: the plan is the same", name)
		}
	}
	if !route.SamePlan(plan, journaledAs(changed(t, plan, func(map[string]any) {}))) {
		t.Error("the unchanged plan differs")
	}
	broken := journaledAs(plan)
	broken.Steps[0].Spec = "null"
	if route.SamePlan(plan, broken) {
		t.Error("a step without data is the same")
	}
}
