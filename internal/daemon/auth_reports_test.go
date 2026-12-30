package daemon

import (
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/identity/oidctest"
	"github.com/arafathusayn/herdsman/internal/usage"
	configv1 "github.com/arafathusayn/herdsman/sdk/config/v1"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
)

// ownReport is one about the person's own account.
func ownReport(id string) usage.Event {
	return usage.Event{ID: id, Name: usage.EventTokens, Service: "claude", Personal: true}
}

func (h *authHarness) begin(org string) *daemonv1.AuthServiceBeginLoginResponse {
	h.t.Helper()
	began, err := h.BeginLogin(h.t.Context(), &daemonv1.AuthServiceBeginLoginRequest{Org: org})
	if err != nil {
		h.t.Fatal(err)
	}
	return began
}

// finish has the person of the provider sign in.
func (h *authHarness) finish(p *oidctest.Provider, began *daemonv1.AuthServiceBeginLoginResponse, secret string) (*daemonv1.AuthServiceFinishLoginResponse, error) {
	h.t.Helper()
	if err := p.Agree(began.GetAddress()); err != nil {
		h.t.Fatal(err)
	}
	return h.FinishLogin(h.t.Context(), &daemonv1.AuthServiceFinishLoginRequest{Attempt: began.GetAttempt(), ClientSecret: secret})
}

func (h *authHarness) wantReports(what string, got *daemonv1.AuthReports, personal, other int64) {
	h.t.Helper()
	if want := (&daemonv1.AuthReports{Personal: personal, Other: other}); got == nil || !proto.Equal(got, want) {
		h.t.Errorf("%s: %v, want %v", what, got, want)
	}
}

func (h *authHarness) wantWaiting(what, org string, personal, other int64) {
	h.t.Helper()
	got := h.usage(org).GetOrgs()[0]
	if got.PersonalWaiting == nil || got.GetPersonalWaiting() != personal || h.waiting(org) != personal+other {
		h.t.Errorf("%s: %v personal ones and %d in all wait at %s, want %d and %d", what, got.PersonalWaiting, h.waiting(org), org, personal, personal+other)
	}
}

// Two addresses with reports of both kinds, and another organisation, which stays as it is.
func TestALoginCountsTheReportsThatItDeletes(t *testing.T) {
	s, p := newAuthHarness(t)
	there := oidctest.Start(t, "ada@other.example", s.d.now)
	there.Be("ada@other.example", "other.example")
	other := usageOrg("claude")
	other.Issuer, other.RequiredClaims = &there.URL, map[string]string{"hd": "other.example"}
	s.set(func(orgs map[string]*configv1.UsageOrg) { orgs["other"] = other })
	s.d.cfg.HoldUsage = true

	began := s.begin("acme")
	if began.PersonalOn == nil || began.GetPersonalOn() {
		t.Errorf("nobody has said yes: %v", began)
	}
	s.wantReports("a first sign-in, before", began.GetWaiting(), 0, 0)
	got, err := s.finish(p, began, "")
	if err != nil {
		t.Fatal(err)
	}
	s.wantReports("a first sign-in", got.GetDeleted(), 0, 0)
	s.mustLogIn(there, "other")
	for _, org := range []string{"acme", "other"} {
		agreeFor(t, s.d, org, "claude", "https://a.example", "https://b.example")
		s.report(org, ownReport("own"), usage.Event{ID: "day"})
	}
	s.report("acme", usage.Event{ID: "limit", Name: usage.EventLimit, Service: "claude"})

	// One that is stopped leaves everything as it was.
	began = s.begin("acme")
	s.wantReports("before", began.GetWaiting(), 2, 4)
	if !began.GetPersonalOn() {
		t.Error("the yes is not known")
	}
	if _, err := s.CancelLogin(t.Context(), &daemonv1.AuthServiceCancelLoginRequest{Attempt: began.GetAttempt()}); err != nil {
		t.Fatal(err)
	}
	s.wantWaiting("after a cancellation", "acme", 2, 4)
	want(t, "the yes after a cancellation", s.usage("acme").GetOrgs()[0].GetPersonal(), "claude")

	// Reports come while the browser is open: the answer has those too.
	began = s.begin("acme")
	s.report("acme", ownReport("late"))
	if got, err = s.finish(p, began, ""); err != nil {
		t.Fatal(err)
	}
	s.wantReports("the same person", got.GetDeleted(), 4, 0)
	s.wantWaiting("the same person", "acme", 0, 4)

	// The yes was for the sign-in of before.
	if began = s.begin("acme"); began.PersonalOn == nil || began.GetPersonalOn() {
		t.Errorf("an old yes counts: %v", began)
	}
	s.wantReports("without a yes", began.GetWaiting(), 0, 4)

	// Somebody else. The provider wants the client's secret first, and nothing is deleted then.
	agreeFor(t, s.d, "acme", "claude", "https://a.example")
	s.report("acme", ownReport("own"))
	p.Demand("s3")
	p.Be("bob@example.org", "example.org")
	began = s.begin("acme")
	if got, err = s.finish(p, began, ""); err != nil || !got.GetNeedsClientSecret() || got.GetDeleted() != nil {
		t.Fatalf("before the secret: %v, %v", got, err)
	}
	s.wantWaiting("before the secret", "acme", 1, 4)
	if got, err = s.FinishLogin(t.Context(), &daemonv1.AuthServiceFinishLoginRequest{Attempt: began.GetAttempt(), ClientSecret: "s3"}); err != nil || got.GetEmail() != "bob@example.org" {
		t.Fatal(got, err)
	}
	s.wantReports("somebody else", got.GetDeleted(), 1, 4)
	s.wantWaiting("somebody else", "acme", 0, 0)
	s.wantWaiting("the other organisation", "other", 2, 2)
	want(t, "its yes", s.usage("other").GetOrgs()[0].GetPersonal(), "claude")
}

// A sign-in that has ended still has the yes that was given in it.
func TestALoginAfterTheEndKnowsTheYes(t *testing.T) {
	s, p := newAuthHarness(t)
	s.d.cfg.HoldUsage = true
	s.mustLogIn(p, "acme")
	agreeFor(t, s.d, "acme", "claude", "https://a.example")
	if err := store.EndUsage(s.d.acctDB, "acme"); err != nil {
		t.Fatal(err)
	}
	if began := s.begin("acme"); !began.GetPersonalOn() {
		t.Errorf("%v", began)
	}
}

// When the database does not take the sign-in, everything still waits and nothing is counted.
func TestALoginThatFailsDeletesNothing(t *testing.T) {
	s, p := newAuthHarness(t)
	s.d.cfg.HoldUsage = true
	s.mustLogIn(p, "acme")
	agreeFor(t, s.d, "acme", "claude", "https://a.example")
	s.report("acme", ownReport("own"), usage.Event{ID: "day"})
	if err := s.d.ops.Read(func(c store.Conn) error {
		_, err := c.Exec("CREATE TRIGGER refuse BEFORE INSERT ON usage_person BEGIN SELECT RAISE(ABORT, 'no'); END")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got, err := s.finish(p, s.begin("acme"), ""); err == nil || got.GetDeleted() != nil {
		t.Errorf("%v, %v", got, err)
	}
	s.wantWaiting("after it", "acme", 1, 2)
	want(t, "the yes", s.usage("acme").GetOrgs()[0].GetPersonal(), "claude")
}

// Nobody has to be able to count for a sign-in to begin. Then nothing is said about numbers.
func TestALoginBeginsWithoutACount(t *testing.T) {
	s, _ := newAuthHarness(t)
	s.d.cfg.HoldUsage = true
	if err := s.d.ops.Read(func(c store.Conn) error { _, err := c.Exec("DROP TABLE usage_personal"); return err }); err != nil {
		t.Fatal(err)
	}
	if began := s.begin("acme"); began.GetAddress() == "" || began.GetWaiting() != nil || began.PersonalOn != nil {
		t.Errorf("%v", began)
	}
}
