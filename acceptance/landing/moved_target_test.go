//go:build acceptance

package landing

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/acceptance/internal/modelcheck"
	"github.com/arafathusayn/herdsman/internal/landing"
	"github.com/arafathusayn/herdsman/internal/landing/ghtest"
	landinggithub "github.com/arafathusayn/herdsman/internal/landing/github"
	"github.com/arafathusayn/herdsman/internal/policy"
)

const movedHead = "2222222222222222222222222222222222222222"

func movedInitial() modelcheck.Vars {
	return modelcheck.Vars{
		"head":         "pin",
		"target":       "checked",
		"prBase":       "main",
		"prMerged":     "no",
		"prOpen":       "yes",
		"observedBase": "main",
		"puts":         "0",
		"settled":      "no",
		"resend":       "0",
	}
}

func movedWith(overrides map[string]string) modelcheck.Vars {
	vars := movedInitial()
	for key, value := range overrides {
		vars[key] = value
	}
	return vars
}

func movedUpdate(overrides map[string]string) modelcheck.Update {
	return func(in modelcheck.Vars) modelcheck.Vars {
		out := make(modelcheck.Vars, len(in)+len(overrides))
		for key, value := range in {
			out[key] = value
		}
		for key, value := range overrides {
			out[key] = value
		}
		return out
	}
}

func movedScenario(ev modelcheck.Event) (modelcheck.State, map[string]string) {
	switch ev {
	case "ReadFail":
		return "refused", nil
	case "AlreadyMergedAtPin":
		return "merged", map[string]string{"prMerged": "yes", "prOpen": "no"}
	case "AlreadyMergedOther":
		return "conflict", map[string]string{"head": "moved", "prMerged": "yes", "prOpen": "no"}
	case "ClosedUnmerged":
		return "failed", map[string]string{"prOpen": "no"}
	case "BaseRetargetBefore":
		return "conflict", map[string]string{"prBase": "release", "observedBase": "release"}
	case "HeadMovedBefore":
		return "headMoved", map[string]string{"head": "moved"}
	case "PendingHeld":
		return "pending", map[string]string{"puts": "1"}
	case "LostNoAct":
		return "unknown", map[string]string{"puts": "1"}
	case "Normal":
		return "merged", map[string]string{"puts": "1", "prMerged": "yes", "prOpen": "no"}
	case "LostActed":
		return "merged", map[string]string{"puts": "1", "prMerged": "yes", "prOpen": "no"}
	case "Refuse4xx":
		return "failed", map[string]string{"puts": "1"}
	case "Conflict409":
		return "conflict", map[string]string{"puts": "1"}
	case "HeadMovedAfter":
		return "headMoved", map[string]string{"puts": "1", "head": "moved"}
	case "RetargetAfter":
		return "needsPerson", map[string]string{"puts": "1", "prBase": "release", "prMerged": "yes", "prOpen": "no", "observedBase": "release"}
	case "TargetAdvancedBefore", "TargetAdvancedAfter":
		return "failed", map[string]string{"puts": "1", "target": "advanced"}
	default:
		return "", nil
	}
}

func movedTransition(ev modelcheck.Event) modelcheck.Transition {
	state, overrides := movedScenario(ev)
	return modelcheck.Transition{
		Name:   string(ev),
		From:   "preRead",
		To:     state,
		On:     ev,
		Update: movedUpdate(overrides),
	}
}

func movedIgnored() map[modelcheck.State]map[modelcheck.Event]bool {
	// Terminal states need no entries because Explore skips their events.
	return map[modelcheck.State]map[modelcheck.Event]bool{
		// preRead: every merge scenario starts here; settle needs a pending or unknown merge first.
		"preRead": {"Settle": true},
		// pending: only settle may follow a held merge; another merge request must not be sent.
		"pending": {
			"ReadFail": true, "AlreadyMergedAtPin": true, "AlreadyMergedOther": true,
			"ClosedUnmerged": true, "BaseRetargetBefore": true, "HeadMovedBefore": true,
			"PendingHeld": true, "LostNoAct": true, "Normal": true, "LostActed": true,
			"Refuse4xx": true, "Conflict409": true, "HeadMovedAfter": true, "RetargetAfter": true,
			"TargetAdvancedBefore": true, "TargetAdvancedAfter": true,
		},
		// unknown: only settle may follow a lost answer; resending would duplicate the request.
		"unknown": {
			"ReadFail": true, "AlreadyMergedAtPin": true, "AlreadyMergedOther": true,
			"ClosedUnmerged": true, "BaseRetargetBefore": true, "HeadMovedBefore": true,
			"PendingHeld": true, "LostNoAct": true, "Normal": true, "LostActed": true,
			"Refuse4xx": true, "Conflict409": true, "HeadMovedAfter": true, "RetargetAfter": true,
			"TargetAdvancedBefore": true, "TargetAdvancedAfter": true,
		},
	}
}

func movedMachine() modelcheck.Machine {
	states := []modelcheck.State{"preRead", "refused", "merged", "conflict", "failed", "headMoved", "pending", "unknown", "needsPerson"}
	events := []modelcheck.Event{
		"ReadFail", "AlreadyMergedAtPin", "AlreadyMergedOther", "ClosedUnmerged",
		"BaseRetargetBefore", "HeadMovedBefore", "PendingHeld", "LostNoAct",
		"Normal", "LostActed", "Refuse4xx", "Conflict409", "HeadMovedAfter",
		"RetargetAfter", "TargetAdvancedBefore", "TargetAdvancedAfter", "Settle",
	}
	transitions := []modelcheck.Transition{
		movedTransition("ReadFail"),
		movedTransition("AlreadyMergedAtPin"),
		movedTransition("AlreadyMergedOther"),
		movedTransition("ClosedUnmerged"),
		movedTransition("BaseRetargetBefore"),
		movedTransition("HeadMovedBefore"),
		movedTransition("PendingHeld"),
		movedTransition("LostNoAct"),
		movedTransition("Normal"),
		movedTransition("LostActed"),
		movedTransition("Refuse4xx"),
		movedTransition("Conflict409"),
		movedTransition("HeadMovedAfter"),
		movedTransition("RetargetAfter"),
		movedTransition("TargetAdvancedBefore"),
		movedTransition("TargetAdvancedAfter"),
		{
			Name: "SettlePending", From: "pending", To: "needsPerson", On: "Settle",
			Update: movedUpdate(map[string]string{"settled": "yes", "resend": "0"}),
		},
		{
			Name: "SettleUnknown", From: "unknown", To: "needsPerson", On: "Settle",
			Update: movedUpdate(map[string]string{"settled": "yes", "resend": "0"}),
		},
		{
			Name: "AssertNoPutBeforeRead", From: "preRead", To: "preRead", On: "Normal",
			Guard: func(vars modelcheck.Vars) bool { return vars["puts"] != "0" }, Forbidden: true,
		},
		{
			Name: "AssertPendingSentOnce", From: "pending", To: "pending", On: "Settle",
			Guard: func(vars modelcheck.Vars) bool { return vars["puts"] != "1" }, Forbidden: true,
		},
		{
			Name: "AssertUnknownSentOnce", From: "unknown", To: "unknown", On: "Settle",
			Guard: func(vars modelcheck.Vars) bool { return vars["puts"] != "1" }, Forbidden: true,
		},
		{
			Name: "AssertPendingUnsettled", From: "pending", To: "pending", On: "Settle",
			Guard: func(vars modelcheck.Vars) bool { return vars["settled"] != "no" }, Forbidden: true,
		},
		{
			Name: "AssertUnknownUnsettled", From: "unknown", To: "unknown", On: "Settle",
			Guard: func(vars modelcheck.Vars) bool { return vars["settled"] != "no" }, Forbidden: true,
		},
	}
	return modelcheck.Machine{
		Name:        "moved-target",
		States:      states,
		Initial:     []modelcheck.Config{{State: "preRead", Vars: movedInitial()}},
		Events:      events,
		Transitions: transitions,
		Terminal: map[modelcheck.State]bool{
			"refused": true, "merged": true, "conflict": true, "failed": true,
			"headMoved": true, "needsPerson": true,
		},
		Ignored: movedIgnored(),
		Invariants: []modelcheck.Invariant{
			{Name: "SendOncePerOperation", Check: func(state modelcheck.State, vars modelcheck.Vars) error {
				if vars["puts"] != "0" && vars["puts"] != "1" {
					return fmt.Errorf("puts = %s", vars["puts"])
				}
				if vars["resend"] != "0" {
					return fmt.Errorf("resend = %s", vars["resend"])
				}
				return nil
			}},
			{Name: "NoResendAfterUnknownOrPending", Check: func(state modelcheck.State, vars modelcheck.Vars) error {
				if state == "pending" || state == "unknown" || state == "needsPerson" {
					if vars["resend"] != "0" || vars["puts"] != "1" {
						return fmt.Errorf("puts = %s, resend = %s", vars["puts"], vars["resend"])
					}
				}
				return nil
			}},
			{Name: "MergedImpliesPinnedHeadAndObservedBase", Check: func(state modelcheck.State, vars modelcheck.Vars) error {
				if state == "merged" && (vars["head"] != "pin" || vars["prBase"] != "main" || vars["observedBase"] != "main") {
					return fmt.Errorf("head = %s, base = %s, observed = %s", vars["head"], vars["prBase"], vars["observedBase"])
				}
				return nil
			}},
			{Name: "RetargetedBaseNeverReportedMerged", Check: func(state modelcheck.State, vars modelcheck.Vars) error {
				if vars["observedBase"] != "main" && state == "merged" {
					return fmt.Errorf("merged with observed base %s", vars["observedBase"])
				}
				return nil
			}},
			{Name: "HeadMovedNeverMerged", Check: func(state modelcheck.State, vars modelcheck.Vars) error {
				if vars["head"] == "moved" && state == "merged" {
					return errors.New("merged after the head moved")
				}
				return nil
			}},
			{Name: "AdvancedTargetNeverMerged", Check: func(state modelcheck.State, vars modelcheck.Vars) error {
				if vars["target"] == "advanced" && (state == "merged" || vars["prMerged"] != "no") {
					return fmt.Errorf("%s with merged = %s after the target advanced", state, vars["prMerged"])
				}
				return nil
			}},
			{Name: "UnknownNeverRetries", Check: func(state modelcheck.State, vars modelcheck.Vars) error {
				if state == "unknown" && (vars["puts"] != "1" || vars["resend"] != "0") {
					return fmt.Errorf("puts = %s, resend = %s", vars["puts"], vars["resend"])
				}
				return nil
			}},
			{Name: "MergeDeadlineReturnsPendingOrUnknown", Check: func(state modelcheck.State, vars modelcheck.Vars) error {
				if state == "needsPerson" && vars["settled"] == "no" && vars["observedBase"] == "main" {
					return errors.New("needs_person from Merge with no base mismatch")
				}
				return nil
			}},
			{Name: "SettleLimitEndsNeedsPerson", Check: func(state modelcheck.State, vars modelcheck.Vars) error {
				if vars["settled"] == "yes" && state != "needsPerson" {
					return fmt.Errorf("settled in %s", state)
				}
				return nil
			}},
			{Name: "SettleNeverSends", Check: func(state modelcheck.State, vars modelcheck.Vars) error {
				if vars["settled"] == "yes" && (vars["puts"] != "1" || vars["resend"] != "0") {
					return fmt.Errorf("puts = %s, resend = %s", vars["puts"], vars["resend"])
				}
				return nil
			}},
			{Name: "BaseMismatchBeforeSendNoPUT", Check: func(state modelcheck.State, vars modelcheck.Vars) error {
				if state == "conflict" && vars["observedBase"] != "main" && vars["puts"] != "0" {
					return fmt.Errorf("puts = %s before send", vars["puts"])
				}
				return nil
			}},
		},
	}
}

type movedDriver struct {
	fake    *ghtest.Fake
	backend *landinggithub.Backend
	state   modelcheck.State
	vars    modelcheck.Vars
	uuid    string
}

func (d *movedDriver) Reset(t *testing.T, c modelcheck.Config) {
	t.Helper()
	if c.State != "preRead" {
		t.Fatalf("moved driver initial state = %q, want preRead", c.State)
	}
	fake := ghtest.New(t, repo)
	fake.AddPR(ghtest.PR{Number: 7, HeadRef: "feat/x", HeadSHA: head, BaseRef: "main", MergeableState: "clean"})
	backend, err := landinggithub.New(repo, landinggithub.Options{
		Bin: fake.Bin(), CallTimeout: 3 * time.Second, PollInterval: time.Millisecond, PollTimeout: 100 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	d.fake = fake
	d.backend = backend
	d.state = "preRead"
	d.vars = movedInitial()
	d.uuid = ""
}

func (d *movedDriver) Supports(ev modelcheck.Event) bool {
	switch ev {
	case "ReadFail", "AlreadyMergedAtPin", "AlreadyMergedOther", "ClosedUnmerged",
		"BaseRetargetBefore", "HeadMovedBefore", "PendingHeld", "LostNoAct",
		"Normal", "LostActed", "Refuse4xx", "Conflict409", "HeadMovedAfter",
		"RetargetAfter", "TargetAdvancedBefore", "TargetAdvancedAfter", "Settle":
		return true
	}
	return false
}

func (d *movedDriver) Apply(t *testing.T, ev modelcheck.Event, effect string) {
	t.Helper()
	if ev == "Settle" {
		result, err := landing.Settle(context.Background(), d.backend, landing.MergeRef{
			Number: 7, Head: head, Base: "main", UUID: d.uuid,
		}, landing.SettleLimit{Attempts: 1, Interval: time.Millisecond})
		if err != nil {
			t.Fatalf("Settle: %v", err)
		}
		if result.State != landing.MergeNeedsPerson {
			t.Fatalf("Settle state = %s, want needs_person", result.State)
		}
		if puts := d.fake.Count("PUT", mergeCall); puts != 1 {
			t.Fatalf("Settle sent %d PUT calls, want 1", puts)
		}
		d.state = "needsPerson"
		d.vars = cloneMovedVars(d.vars)
		d.vars["settled"] = "yes"
		d.vars["puts"] = "1"
		d.vars["resend"] = "0"
		return
	}

	switch ev {
	case "ReadFail":
		d.fake.Inject(ghtest.Fault{Method: "GET", Path: "/pulls/7", Status: 500, Body: "{}"})
	case "AlreadyMergedAtPin":
		d.fake.MergeNow(7)
	case "AlreadyMergedOther":
		d.fake.PushHead(7, movedHead)
		d.fake.MergeNow(7)
	case "ClosedUnmerged":
		d.fake.Close(7)
	case "BaseRetargetBefore":
		d.fake.Retarget(7, "release")
	case "HeadMovedBefore":
		d.fake.PushHead(7, movedHead)
	case "PendingHeld":
		d.fake.Configure(func() { d.fake.Hold = true })
	case "LostNoAct":
		d.fake.Inject(ghtest.Fault{Method: "PUT", Path: mergeCall, Lost: true})
	case "Normal":
	case "LostActed":
		d.fake.Inject(ghtest.Fault{Method: "PUT", Path: mergeCall, Apply: true, Lost: true})
	case "Refuse4xx":
		d.fake.Inject(ghtest.Fault{Method: "PUT", Path: mergeCall, Status: 400, Body: `{"status":"failed","message":"refused"}`})
	case "Conflict409":
		d.fake.Inject(ghtest.Fault{Method: "PUT", Path: mergeCall, Status: 409, Body: `{"status":"pending"}`})
	case "HeadMovedAfter":
		d.fake.Inject(ghtest.Fault{Method: "PUT", Path: mergeCall, Apply: true, Before: func() {
			d.fake.PushHead(7, movedHead)
		}})
	case "RetargetAfter":
		d.fake.Inject(ghtest.Fault{Method: "PUT", Path: mergeCall, Apply: true, Before: func() {
			d.fake.Retarget(7, "release")
		}})
	case "TargetAdvancedBefore":
		requireUpToDate(d.fake)
		d.fake.AdvanceBase("main")
	case "TargetAdvancedAfter":
		requireUpToDate(d.fake)
		d.fake.Inject(ghtest.Fault{Method: "PUT", Path: mergeCall, Apply: true, Before: func() {
			d.fake.AdvanceBase("main")
		}})
	default:
		t.Fatalf("moved driver has no scenario for %q", ev)
	}

	result, err := d.backend.Merge(context.Background(), landing.MergeRequest{
		Number: 7, Head: head, Base: "main", Method: "squash", Title: "feat: x (#7)", Message: "body",
	})
	state, overrides := movedScenario(ev)
	wantPuts := 1
	switch ev {
	case "ReadFail", "AlreadyMergedAtPin", "AlreadyMergedOther", "ClosedUnmerged", "BaseRetargetBefore", "HeadMovedBefore":
		wantPuts = 0
	}
	wantMerges := 0
	switch ev {
	case "AlreadyMergedAtPin", "AlreadyMergedOther", "Normal", "LostActed", "RetargetAfter":
		wantMerges = 1
	}
	if ev == "ReadFail" {
		if err == nil {
			t.Fatal("Merge accepted a failed pre-read")
		}
	} else {
		if err != nil {
			t.Fatalf("%s: Merge: %v", ev, err)
		}
		if result.State != movedStateFor(state) {
			t.Fatalf("%s: state = %s (%s), want %s", ev, result.State, result.Reason, movedStateFor(state))
		}
	}
	if puts := d.fake.Count("PUT", mergeCall); puts != wantPuts {
		t.Fatalf("%s: %d PUT calls, want %d", ev, puts, wantPuts)
	}
	if merges := d.fake.Merges(7); merges != wantMerges {
		t.Fatalf("%s: %d merges, want %d", ev, merges, wantMerges)
	}
	d.uuid = result.UUID
	d.state = state
	d.vars = movedWith(overrides)
}

func movedStateFor(state modelcheck.State) landing.MergeState {
	switch state {
	case "merged":
		return landing.MergeMerged
	case "conflict":
		return landing.MergeConflict
	case "failed":
		return landing.MergeFailed
	case "headMoved":
		return landing.MergeHeadMoved
	case "pending":
		return landing.MergePending
	case "unknown":
		return landing.MergeUnknown
	case "needsPerson":
		return landing.MergeNeedsPerson
	default:
		return ""
	}
}

func cloneMovedVars(in modelcheck.Vars) modelcheck.Vars {
	out := make(modelcheck.Vars, len(in))
	for key, value := range in {
		out[key] = value
	}
	return out
}

func (d *movedDriver) Observe(t *testing.T) modelcheck.Observation {
	t.Helper()
	vars := cloneMovedVars(d.vars)
	vars["puts"] = strconv.Itoa(d.fake.Count("PUT", mergeCall))
	if d.fake.Merges(7) == 0 {
		vars["prMerged"] = "no"
	} else {
		vars["prMerged"] = "yes"
	}
	return modelcheck.Observation{Config: modelcheck.Config{State: d.state, Vars: vars}}
}

// requireUpToDate makes main refuse heads that lack its newest commit, the rule
// that makes a landing exact.
func requireUpToDate(fake *ghtest.Fake) {
	fake.Configure(func() {
		fake.Rulesets["main"] = []map[string]any{{
			"type": "required_status_checks",
			"parameters": map[string]any{
				"strict_required_status_checks_policy": true,
				"required_status_checks":               []map[string]any{{"context": "test"}},
			},
		}}
	})
}

// checkAdvancedTarget moves main itself after the checks, with the head and the
// base name unchanged. Under an exact contract nothing lands. Without the
// up-to-date rule the service would land it. There the contract is delegated,
// and the test checks that CheckLanding refuses the delegated contract. Nothing
// outside tests joins that check to a merge yet. The test sends the merge
// itself as the control that shows the up-to-date rule makes the difference.
func checkAdvancedTarget(t *testing.T) {
	for _, c := range []struct {
		name     string
		exact    bool
		contract landing.Contract
		state    landing.MergeState
		merges   int
	}{
		{"exact", true, landing.ContractExact, landing.MergeFailed, 0},
		{"delegated", false, landing.ContractDelegated, landing.MergeMerged, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			fake := ghtest.New(t, repo)
			fake.AddPR(ghtest.PR{Number: 7, HeadRef: "feat/x", HeadSHA: head, BaseRef: "main", MergeableState: "clean"})
			if c.exact {
				requireUpToDate(fake)
			}
			backend, err := landinggithub.New(repo, landinggithub.Options{
				Bin: fake.Bin(), CallTimeout: 3 * time.Second, PollInterval: time.Millisecond, PollTimeout: 100 * time.Millisecond,
			})
			if err != nil {
				t.Fatal(err)
			}
			rules, err := backend.Rules(context.Background(), "main")
			if err != nil {
				t.Fatal(err)
			}
			if rules.Contract != c.contract {
				t.Fatalf("contract = %s, want %s", rules.Contract, c.contract)
			}
			err = policy.Policy{}.CheckLanding(policy.Landing{Contract: policy.Contract(rules.Contract), Reviewed: true})
			var refusal *policy.Refusal
			if c.exact && err != nil {
				t.Fatalf("policy refused an exact landing: %v", err)
			}
			if !c.exact && (!errors.As(err, &refusal) || refusal.Reason != policy.ReasonLanding) {
				t.Fatalf("policy on a delegated landing = %v, want a landing refusal", err)
			}

			fake.AdvanceBase("main")
			result, err := backend.Merge(context.Background(), landing.MergeRequest{
				Number: 7, Head: head, Base: "main", Method: "squash", Title: "feat: x (#7)", Message: "body",
			})
			if err != nil {
				t.Fatal(err)
			}
			if result.State != c.state || fake.Merges(7) != c.merges {
				t.Fatalf("state = %s (%s) with %d merges, want %s with %d", result.State, result.Reason, fake.Merges(7), c.state, c.merges)
			}
			if puts := fake.Count("PUT", mergeCall); puts != 1 {
				t.Fatalf("%d merge requests, want 1", puts)
			}
		})
	}
}

func checkMovedPolicy(t *testing.T) {
	t.Helper()
	fake := ghtest.New(t, repo)
	fake.AddPR(ghtest.PR{Number: 7, HeadRef: "feat/x", HeadSHA: head, BaseRef: "main", MergeableState: "clean"})
	backend, err := landinggithub.New(repo, landinggithub.Options{
		Bin: fake.Bin(), CallTimeout: 3 * time.Second, PollInterval: time.Millisecond, PollTimeout: 100 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	rules, err := backend.Rules(context.Background(), "main")
	if err != nil {
		t.Fatal(err)
	}
	if rules.Contract != landing.ContractDelegated {
		t.Fatalf("default contract = %s, want delegated", rules.Contract)
	}
	var refusal *policy.Refusal
	err = policy.Policy{}.CheckLanding(policy.Landing{Contract: policy.LandingDelegated, Reviewed: true})
	if !errors.As(err, &refusal) || refusal.Reason != policy.ReasonLanding {
		t.Fatalf("delegated policy refusal = %v, want landing", err)
	}
	requireUpToDate(fake)
	rules, err = backend.Rules(context.Background(), "main")
	if err != nil {
		t.Fatal(err)
	}
	if rules.Contract != landing.ContractExact {
		t.Fatalf("strict contract = %s, want exact", rules.Contract)
	}
}

func TestMovedTargetStopsExactLanding(t *testing.T) {
	t.Run("contract and policy", checkMovedPolicy)
	t.Run("advanced target", checkAdvancedTarget)
	t.Run("modelcheck", func(t *testing.T) {
		modelcheck.Conform(t, movedMachine(), &movedDriver{})
	})
}
