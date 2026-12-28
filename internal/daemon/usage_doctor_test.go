package daemon

import (
	"net"
	"net/http"
	"slices"
	"strconv"
	"testing"

	"github.com/arafathusayn/herdsman/internal/usage"
	"github.com/arafathusayn/herdsman/sdk/config"
	configv1 "github.com/arafathusayn/herdsman/sdk/config/v1"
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
