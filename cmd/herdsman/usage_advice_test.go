package main

import (
	"strings"
	"testing"

	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
)

// The status says what a new sign-in costs where it asks for one, and only then.
func TestUsageStatusSaysWhatANewSignInDeletes(t *testing.T) {
	three, none := int64(3), int64(0)
	for name, c := range map[string]struct {
		signIn  string
		waiting *int64
		says    bool
	}{
		"ended":                  {"ended", &three, true},
		"ended, nothing waits":   {"ended", &none, false},
		"ended, an older daemon": {"ended", nil, false},
		"signed in":              {"signed_in", &three, false},
	} {
		acme := acmeUsage(&daemonv1.UsageAddressStatus{Address: "https://a.example", Waiting: 5})
		acme.SignIn, acme.PersonalWaiting = c.signIn, c.waiting
		d := &usageDaemon{status: &daemonv1.UsageServiceStatusResponse{Enabled: true, Orgs: []*daemonv1.UsageOrgStatus{acme}}}
		_, out, _ := usageCall(t, d, "", "status")
		if got := strings.Contains(out, "a new sign-in deletes the 3 reports about your own account that wait"); got != c.says || strings.Contains(out, "deletes") != c.says {
			t.Errorf("%s:\n%s", name, out)
		}
		_, out, _ = usageCall(t, d, "", "status", "--json")
		if want := map[bool]string{true: `"personal_waiting":`}[c.waiting != nil]; c.waiting != nil && !strings.Contains(out, want) || c.waiting == nil && strings.Contains(out, "personal_waiting") {
			t.Errorf("%s: %s", name, out)
		}
	}
	// The services are those that are reported, whosever accounts they are.
	d := &usageDaemon{status: &daemonv1.UsageServiceStatusResponse{Enabled: true, Orgs: []*daemonv1.UsageOrgStatus{acmeUsage(&daemonv1.UsageAddressStatus{Address: "https://a.example"})}}}
	if _, out, _ := usageCall(t, d, "", "status"); !strings.Contains(out, "  Services: claude, codex. Your own account: no service.\n") || strings.Contains(out, "Company accounts") {
		t.Error(out)
	}
}
