package daemon

import (
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/usage"
	"github.com/arafathusayn/herdsman/internal/usage/send"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
)

// What the reports of the person wait for passes by itself: an hour later they arrive, also
// those about the own account, and nobody has signed in for that.
func TestARefusalThatPassesNeedsNoSignIn(t *testing.T) {
	for name, status := range map[string]int{"401": http.StatusUnauthorized, "403": http.StatusForbidden} {
		t.Run(name, func(t *testing.T) {
			s, p := newAuthHarness(t)
			var open atomic.Bool
			sink := startReportSink(t, func(w http.ResponseWriter) bool {
				if !open.Load() {
					w.WriteHeader(status)
				}
				return open.Load()
			})
			s.reportsTo(sink.URL)
			s.mustLogIn(p, "acme")
			agreeFor(t, s.d, "acme", "claude", sink.URL)
			before, _, err := store.ReadUsagePerson(s.d.acctDB, "acme")
			if err != nil {
				t.Fatal(err)
			}
			first := s.waits.next(t)
			s.report("acme", ownReport("own"), usage.Event{ID: "day"})
			first.over <- time.Time{}
			retry := s.waits.next(t)
			if retry.long < time.Hour || retry.long > 66*time.Minute {
				t.Errorf("it tries again after %v", retry.long)
			}
			at := s.usage("acme").GetOrgs()[0]
			if a := at.GetAddresses()[0]; at.GetSignIn() != "signed_in" || a.GetFix() != "access" || a.GetWaiting() != 2 ||
				!strings.HasPrefix(a.GetAdvice(), "herdsman tries again by itself, normally in about an hour") || !strings.Contains(a.GetAdvice(), "deletes the 1 report about your own account") {
				t.Errorf("%v", at)
			}
			open.Store(true)
			retry.over <- time.Time{}
			s.waits.next(t)
			want(t, "an hour later", sink.got(), "ada@example.org day", "ada@example.org own")
			now, _, err := store.ReadUsagePerson(s.d.acctDB, "acme")
			if err != nil || now != before {
				t.Errorf("another sign-in: %+v, %v", now, err)
			}
			at = s.usage("acme").GetOrgs()[0]
			if a := at.GetAddresses()[0]; a.GetProblem() != "" || a.GetAdvice() != "" || a.GetWaiting() != 0 {
				t.Errorf("%v", a)
			}
			want(t, "the yes", at.GetPersonal(), "claude")
		})
	}
}

// A sign-in that is still good has time; one that has ended does not. Whoever is told to
// sign in hears what that deletes.
func TestTheAdviceKnowsWhetherTheSignInHasEnded(t *testing.T) {
	const wait, look, login = "herdsman tries again by itself", "herdsman usage status --org acme", "sign in again with: herdsman auth login --org acme"
	at := send.Name{Org: "acme", Endpoint: "https://a.example"}
	for name, c := range map[string]struct {
		signIn string
		other  bool
		fix    send.Fix
		says   []string // in this order
		not    []string
	}{
		"refused":              {"signed_in", false, send.FixAccess, []string{wait, look, "ask who runs it", "PRICE", login}, nil},
		"no sign-in found":     {"signed_in", false, send.FixSignIn, []string{wait, look, "PRICE", login}, []string{"who runs it"}},
		"ended":                {"ended", false, send.FixSignIn, []string{"PRICE", login}, []string{wait}},
		"refused, then ended":  {"ended", false, send.FixAccess, []string{"PRICE", login}, []string{wait}},
		"other settings":       {"ended", true, send.FixSignIn, []string{"the sign-in does not match the provider, client or required claims, such as the domain, in the settings", "PRICE", login}, []string{wait}},
		"a wrong address":      {"signed_in", false, send.FixAddress, []string{"usage.orgs.acme.endpoints"}, []string{login}},
		"it is down for a bit": {"signed_in", false, "", []string{"nothing to do", wait}, []string{login}},
	} {
		for personal, price := range map[int64]string{0: "", 1: "a new sign-in deletes the 1 report about your own account that waits", 3: "a new sign-in deletes the 3 reports about your own account that wait"} {
			org := &daemonv1.UsageOrgStatus{Org: "acme", SignIn: c.signIn, OtherSettings: c.other, PersonalWaiting: &personal}
			rest := addressStatus(at, send.State{Problem: "p", Fix: c.fix}, true, org).GetAdvice()
			whole := rest
			for _, part := range c.says {
				if part == "PRICE" {
					part = price
				}
				_, after, found := strings.Cut(rest, part)
				if !found {
					t.Errorf("%s, %d wait: no %q at its place in %q", name, personal, part, whole)
				}
				rest = after
			}
			for _, part := range c.not {
				if strings.Contains(whole, part) {
					t.Errorf("%s: %q in %q", name, part, whole)
				}
			}
			if personal == 0 && strings.Contains(whole, "deletes") {
				t.Errorf("%s: nothing waits, and %q", name, whole)
			}
		}
	}
	// Before the comparison with the keychain there is another thing to do.
	if a := addressStatus(at, send.State{}, false, &daemonv1.UsageOrgStatus{Org: "acme", SignIn: "signed_in", Unchecked: true}); !strings.Contains(a.GetAdvice(), "unlock the keychain") {
		t.Errorf("%v", a)
	}
}
