package route_test

import (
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
