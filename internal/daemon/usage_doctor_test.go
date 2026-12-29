package daemon

import (
	"context"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/usage"
	"github.com/arafathusayn/herdsman/sdk/config"
	configv1 "github.com/arafathusayn/herdsman/sdk/config/v1"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
)

// What herdsman usage doctor reads of the status.
func TestTheStatusSaysWhatTheDoctorNeeds(t *testing.T) {
	s, p := newAuthHarness(t)
	refuses := startReportSink(t, func(w http.ResponseWriter) bool { w.WriteHeader(http.StatusForbidden); return false })
	s.reportsTo(refuses.URL)
	s.mustLogIn(p, "acme")
	s.report("acme", usage.Event{ID: "1"})
	s.look(1)
	got := s.usage("")
	o := got.GetOrgs()[0]
	if a := o.GetAddresses()[0]; a.GetFix() != "access" || a.GetWaiting() != 1 || a.GetWaitingSince() == 0 {
		t.Errorf("%v", a)
	}
	if got.GetReceiverPort() != s.settings.Load().GetReceiverPort() || got.GetPortTaken() || o.GetOtherSettings() || o.GetUnchecked() {
		t.Errorf("%v", got)
	}
	if got.GetSettingsDigest() == "" || got.GetSettingsDigest() != config.UsageDigest(s.settings.Load()) {
		t.Errorf("digest %q", got.GetSettingsDigest())
	}
	s.set(func(orgs map[string]*configv1.UsageOrg) {
		orgs["acme"].RequiredClaims = map[string]string{"hd": "new.example"}
	})
	if now := s.usage(""); !now.GetOrgs()[0].GetOtherSettings() || now.GetSettingsDigest() == got.GetSettingsDigest() {
		t.Errorf("another domain in the settings: %v", now)
	}
}

func TestTheStatusNamesAPortThatIsTaken(t *testing.T) {
	s, p := newAuthHarness(t)
	ln, err := net.Listen("tcp4", "127.0.0.1:"+strconv.Itoa(int(s.settings.Load().GetReceiverPort())))
	if err != nil {
		t.Fatal(err)
	}
	s.reportsTo("http://127.0.0.1:1")
	s.mustLogIn(p, "acme")
	if got := s.usage(""); !got.GetPortTaken() || got.GetReceiverPort() != 0 || got.GetProblem() == "" {
		t.Errorf("%v", got)
	}
	_ = ln.Close()
	s.d.checkUsage()
	if got := s.usage(""); got.GetPortTaken() || got.GetReceiverPort() == 0 {
		t.Errorf("the port is free again: %v", got)
	}
}

// Settings that come while a status reads the file: it names the ones that the port and
// the senders have.
func TestAStatusIsAboutTheSettingsInEffect(t *testing.T) {
	s, _ := newAuthHarness(t)
	s.d.checkUsage()
	began := make(chan struct{}, 99)
	s.set(func(orgs map[string]*configv1.UsageOrg) { orgs["acme"].Services = []string{"codex"} })
	u := &s.d.usage
	u.mu.Lock()
	s.reading.Store(new(func() { began <- struct{}{} }))
	got := make(chan string, 1)
	go func() {
		res, _ := usageRPC{s.d}.Status(context.Background(), &daemonv1.UsageServiceStatusRequest{})
		got <- res.GetSettingsDigest()
	}()
	<-began
	s.d.readUsage() // The one of the status is done after it.
	s.set(func(orgs map[string]*configv1.UsageOrg) { orgs["acme"].Services = []string{"antigravity"} })
	newer := s.d.readUsage()
	u.read = newer.number
	s.d.applyUsage(u, newer.settings, nil)
	u.mu.Unlock()
	if digest := <-got; digest != config.UsageDigest(newer.settings) {
		t.Errorf("digest %q is of settings that are not in effect", digest)
	}
}

func TestTheStatusSaysThatTheDaemonOnlyInspects(t *testing.T) {
	enabled := true
	h := newHarness(t)
	h.cfg.Usage = func() (*configv1.Usage, error) { return &configv1.Usage{Enabled: &enabled}, nil }
	for _, inspect := range []bool{false, true} {
		h.stop()
		h.cfg.Inspect = inspect
		h.start()
		got, err := usageRPC{h.d}.Status(t.Context(), &daemonv1.UsageServiceStatusRequest{})
		if err != nil || got.GetInspecting() != inspect {
			t.Errorf("inspect %v: %v, %v", inspect, got, err)
		}
	}
}

// A status asks nobody for a token, so it cannot end a sign-in or change the keychain.
func TestAStatusLeavesTheSignInAlone(t *testing.T) {
	s, p := newAuthHarness(t)
	s.reportsTo("http://127.0.0.1:1")
	s.mustLogIn(p, "acme")
	p.End()
	s.inner.clock.Add(2 * 3600e9)
	before := slices.Clone(s.usage("").GetOrgs())
	if got := s.usage("").GetOrgs(); got[0].GetSignIn() != "signed_in" || before[0].GetSignIn() != "signed_in" {
		t.Errorf("%v", got)
	}
}

// The failure of the one who was signed in before is not shown to the next one, also not in
// the moment before the senders know of the sign-in.
func TestTheStatusHasNoProblemOfSomebodyElse(t *testing.T) {
	s, p := newAuthHarness(t)
	busy := startReportSink(t, func(w http.ResponseWriter) bool {
		w.Header().Set("Retry-After", "3600")
		w.WriteHeader(http.StatusServiceUnavailable)
		return false
	})
	s.reportsTo(busy.URL)
	problem := func() string {
		a := s.usage("").GetOrgs()[0].GetAddresses()[0]
		return a.GetProblem() + a.GetFix() + a.GetAdvice()
	}
	s.mustLogIn(p, "acme")
	s.report("acme", usage.Event{ID: "1"})
	s.look(1)
	if problem() == "" {
		t.Fatal("ada has no problem")
	}
	held, _, err := store.ReadUsagePerson(s.d.acctDB, "acme")
	if err != nil {
		t.Fatal(err)
	}
	held.Subject, held.SignIn, held.SignedIn = "bob", "2", time.Unix(1, 0)
	if err := store.SignInUsage(s.d.acctDB, "acme", held); err != nil {
		t.Fatal(err)
	}
	if got := problem(); got != "" {
		t.Errorf("before the senders know: %q", got)
	}
	s.d.checkUsage()
	if got := problem(); got != "" {
		t.Errorf("after it: %q", got)
	}
}

// A renewal that brings another account than the settings ask for has the email of the
// settings in reach. It comes into neither the status nor the log.
func TestAFailedRenewalNamesNoEmail(t *testing.T) {
	s, p := newAuthHarness(t)
	refuses := startReportSink(t, func(w http.ResponseWriter) bool { w.WriteHeader(http.StatusUnauthorized); return false })
	s.reportsTo(refuses.URL)
	s.set(func(orgs map[string]*configv1.UsageOrg) {
		orgs["acme"].RequiredClaims = map[string]string{"email": "ada@example.org"}
	})
	s.mustLogIn(p, "acme")
	p.Be("new@example.org", "example.org")
	s.report("acme", usage.Event{ID: "1"})
	s.look(1)
	if got := s.usage("").GetOrgs()[0].GetAddresses()[0].GetProblem(); !strings.Contains(got, "required_claims.email") || strings.Contains(got, "@") {
		t.Errorf("%q", got)
	}
}
