package daemon

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/identity/oidctest"
	"github.com/arafathusayn/herdsman/internal/usage"
	"github.com/arafathusayn/herdsman/internal/usage/outbox"
	configv1 "github.com/arafathusayn/herdsman/sdk/config/v1"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
	"github.com/arafathusayn/herdsman/sdk/rpc"
)

func (h *authHarness) check(test bool) *daemonv1.UsageServiceCheckResponse {
	h.t.Helper()
	got, err := usageRPC{h.d}.Check(h.t.Context(), &daemonv1.UsageServiceCheckRequest{TestAddresses: test})
	if err != nil {
		h.t.Fatal(err)
	}
	return got
}

// results is each address as "org result", in order.
func results(got *daemonv1.UsageServiceCheckResponse) (out []string) {
	for _, o := range got.GetOrgs() {
		for _, a := range o.GetAddresses() {
			out = append(out, o.GetOrg()+" "+a.GetResult())
		}
	}
	return out
}

// Two organisations: each address gets a request of its own, with the token of its
// own organisation, and no report.
func TestTheCheckTestsEachAddress(t *testing.T) {
	s, p := newAuthHarness(t)
	there := oidctest.Start(t, "ada@other.example", s.d.now)
	there.Be("ada@other.example", "other.example")
	tokens := make(chan string, 9)
	good := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { tokens <- r.Header.Get("Authorization") }))
	defer good.Close()
	refuses := startReportSink(t, func(w http.ResponseWriter) bool { w.WriteHeader(http.StatusUnauthorized); return false })
	other := usageOrg("claude")
	other.Issuer, other.RequiredClaims, other.Endpoints, other.CompanyAccounts = &there.URL, map[string]string{"hd": "other.example"}, []string{good.URL}, nil
	s.reportsTo(good.URL, refuses.URL)
	s.set(func(orgs map[string]*configv1.UsageOrg) { orgs["other"] = other })
	want(t, "signed out", results(s.check(true)), "acme off", "acme off", "other off")
	s.mustLogIn(p, "acme")
	s.mustLogIn(there, "other")
	s.report("acme", usage.Event{ID: "1"})
	want(t, "without a test", results(s.check(false)), "acme ", "acme ", "other ")
	if len(tokens) != 0 {
		t.Fatal("a request without a test")
	}
	got := s.check(true)
	want(t, "with a test", results(got), "acme ok", "acme access", "other ok")
	if a, b := <-tokens, <-tokens; a == b || !strings.HasPrefix(a, "Bearer ey") {
		t.Errorf("tokens %q and %q", a, b)
	}
	if got.GetReceiverPort() != s.settings.Load().GetReceiverPort() || got.GetProblem() != "" || got.GetPortTaken() {
		t.Errorf("%v", got)
	}
	for _, a := range got.GetOrgs()[0].GetAddresses() {
		if a.GetWaiting() != 1 || a.GetWaitingSince() == 0 || a.GetRefused() != 0 {
			t.Errorf("the queue changed: %v", a)
		}
	}
	if text := got.String(); strings.Contains(text, "Bearer") || strings.Contains(text, "ada@") {
		t.Errorf("the answer names a person or a token: %s", text)
	}
	browser := context.WithValue(t.Context(), browserKey{}, true)
	if _, err := (usageRPC{s.d}).Check(browser, &daemonv1.UsageServiceCheckRequest{TestAddresses: true}); codeOf(err) != rpc.PermissionDenied {
		t.Errorf("a browser: %v", err)
	}
}

// An address that came after the person's yes gets no token, also when the settings
// changed a moment ago.
func TestTheCheckSendsNoTokenWhereNobodyAgreedTo(t *testing.T) {
	s, p := newAuthHarness(t)
	agreed, added := startReportSink(t, nil), 0
	later := startReportSink(t, func(http.ResponseWriter) bool { added++; return true })
	s.reportsTo(agreed.URL)
	s.mustLogIn(p, "acme")
	if err := outbox.New(s.d.acctDB, "acme").Agree("claude", []string{agreed.URL}, s.usage("acme").GetOrgs()[0].GetRevision()); err != nil {
		t.Fatal(err)
	}
	s.reportsTo(agreed.URL, later.URL)
	got := s.check(true)
	want(t, "an address that is new", results(got), "acme ok", "acme not_agreed")
	if a := got.GetOrgs()[0].GetAddresses()[1]; a.GetService() != "claude" || a.GetDetail() == "" || added != 0 {
		t.Errorf("%v, asked %d times", a, added)
	}
}

func TestTheCheckSaysWhatIsWrongWithASignIn(t *testing.T) {
	s, p := newAuthHarness(t)
	s.reportsTo("http://127.0.0.1:1")
	s.mustLogIn(p, "acme")
	s.set(func(orgs map[string]*configv1.UsageOrg) {
		orgs["acme"].RequiredClaims = map[string]string{"hd": "new.example"}
	})
	if o := s.check(true).GetOrgs()[0]; o.GetSignIn() != "ended" || !o.GetOtherSettings() || o.GetAddresses()[0].GetResult() != "off" {
		t.Errorf("another domain in the settings: %v", o)
	}
	s.set(func(orgs map[string]*configv1.UsageOrg) {
		orgs["acme"].RequiredClaims = map[string]string{"hd": "example.org"}
	})
	p.End()
	s.inner.clock.Add(2 * time.Hour)
	if o := s.check(true).GetOrgs()[0]; o.GetAddresses()[0].GetResult() != "sign_in" {
		t.Errorf("ended at the provider: %v", o)
	}
	if o := s.check(false).GetOrgs()[0]; o.GetSignIn() != "ended" || o.GetOtherSettings() {
		t.Errorf("ended: %v", o)
	}
}

func TestTheCheckNamesAPortThatIsTaken(t *testing.T) {
	s, p := newAuthHarness(t)
	ln, err := net.Listen("tcp4", "127.0.0.1:"+strconv.Itoa(int(s.settings.Load().GetReceiverPort())))
	if err != nil {
		t.Fatal(err)
	}
	s.reportsTo("http://127.0.0.1:1")
	s.mustLogIn(p, "acme")
	if got := s.check(false); !got.GetPortTaken() || got.GetReceiverPort() != 0 || got.GetProblem() == "" {
		t.Errorf("%v", got)
	}
	_ = ln.Close()
	s.d.checkUsage()
	if got := s.check(false); got.GetPortTaken() || got.GetReceiverPort() == 0 {
		t.Errorf("the port is free again: %v", got)
	}
}
