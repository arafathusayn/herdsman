package daemon

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/usage"
	"github.com/arafathusayn/herdsman/internal/usage/usagetest"
	configv1 "github.com/arafathusayn/herdsman/sdk/config/v1"
)

// refuse makes the account database refuse a kind of change to the queues.
func (u *usageHarness) refuse(change string) (allow func()) {
	u.t.Helper()
	exec := func(sql string) {
		u.t.Helper()
		if _, err := u.d.acctDB.Exec(sql); err != nil {
			u.t.Fatal(err)
		}
	}
	exec("CREATE TRIGGER refused BEFORE " + change + " ON usage_outbox BEGIN SELECT RAISE(ABORT, 'the disk is full'); END")
	return func() { exec("DROP TRIGGER refused") }
}

// An account that was another's for a moment is not reported, also when the queue could
// not follow that settings file and the next one is as before.
func TestAnAccountThatMovedAndCameBackIsNotReported(t *testing.T) {
	u := newUsageHarness(t)
	u.signIn("ada")
	if err := u.limit(u.begin("claude"), "org"); err != nil {
		t.Fatal(err)
	}
	if _, limits := u.queued("acme", "https://a.example"); limits != 1 {
		t.Fatalf("%d limits are queued", limits)
	}
	before, other := usageOrg("claude", "codex", "antigravity"), usageOrg("claude")
	moved := usageOrg("claude", "codex", "antigravity")
	moved.CompanyAccounts = nil
	allow := u.refuse("DELETE")
	u.setOrgs(map[string]*configv1.UsageOrg{"acme": moved, "other": other})
	u.d.checkUsage()
	if u.open() {
		t.Error("the port is open")
	}
	u.setOrgs(map[string]*configv1.UsageOrg{"acme": before})
	u.d.checkUsage()
	if _, limits := u.queued("acme", "https://a.example"); limits != 0 && u.open() {
		t.Error("the port is open while the queue has the limit")
	}
	allow()
	u.d.checkUsage()
	if events, limits := u.queued("acme", "https://a.example"); limits != 0 || events != 1 || !u.open() {
		t.Errorf("%d events with %d limits are queued, open: %v", events, limits, u.open())
	}
}

// The sessions have to hear of those settings too, although nobody knew then whether the
// sign-in holds for them.
func TestSettingsThatPassedReachTheSessions(t *testing.T) {
	u := newUsageHarness(t)
	u.signIn("ada")
	agreeFor(t, u.d, "acme", "claude", "https://a.example", "https://b.example")
	secret := u.begin("claude")
	before, _ := u.queued("acme", "https://a.example")
	allow := u.refuse("INSERT")
	if u.limit(secret, "home") == nil {
		t.Fatal("no error")
	}
	allow()
	mine, other := usageOrg("claude", "codex", "antigravity"), usageOrg("claude")
	other.CompanyAccounts = []string{"claude:home"}
	exec := func(sql string) {
		t.Helper()
		if _, err := u.d.acctDB.Exec(sql); err != nil {
			t.Fatal(err)
		}
	}
	exec("ALTER TABLE usage_person RENAME TO away")
	u.setOrgs(map[string]*configv1.UsageOrg{"acme": mine, "other": other})
	u.d.checkUsage()
	u.setOrgs(map[string]*configv1.UsageOrg{"acme": mine})
	u.d.checkUsage() // Nothing hears of these either.
	exec("ALTER TABLE away RENAME TO usage_person")
	u.setOrgs(map[string]*configv1.UsageOrg{"acme": mine})
	u.d.checkUsage()
	u.d.retryUsage()
	if n, _ := u.queued("acme", "https://a.example"); n != before {
		t.Errorf("%d events about an account of somebody else", n-before)
	}
}

// Nobody knows then what may still go out.
func TestNothingIsTriedAgainWithoutTheSettings(t *testing.T) {
	u := newUsageHarness(t)
	u.signIn("ada")
	agreeFor(t, u.d, "acme", "codex", "https://a.example", "https://b.example")
	secret := u.begin("codex")
	before, _ := u.queued("acme", "https://a.example")
	allow := u.refuse("INSERT")
	at := u.clock.Now()
	if code := u.post(secret, "v1/metrics", usagetest.Codex(2, usagetest.Point{Kind: "total", Count: 5, Start: at.Add(-time.Second), End: at})); code == http.StatusOK {
		t.Fatal("no error")
	}
	allow()
	u.mu.Lock()
	u.broken = errors.New("no settings")
	u.mu.Unlock()
	u.d.checkUsage()
	u.d.retryUsage()
	if n, _ := u.queued("acme", "https://a.example"); n != before {
		t.Errorf("%d events went out without the settings", n-before)
	}
	u.mu.Lock()
	u.broken = nil
	u.mu.Unlock()
	u.d.checkUsage()
	u.d.retryUsage()
	if n, _ := u.queued("acme", "https://a.example"); n != before+1 || !u.d.usage.group.Known(usage.KeyOf(secret)) {
		t.Errorf("%d events went out with them", n-before)
	}
}

// set puts other settings in place of those of now, which it returns.
func (u *usageHarness) set(settings *configv1.Usage) (before *configv1.Usage) {
	u.mu.Lock()
	defer u.mu.Unlock()
	before, u.settings = u.settings, settings
	return before
}

// What waited for an organisation is gone with it, also when it is there again before the
// queue could follow. One that is only switched off keeps it, and so does everybody
// without a settings file.
func TestAnOrganisationThatWasRemovedAndCameBackHasNothing(t *testing.T) {
	enabled, disabled := true, false
	other := map[string]*configv1.UsageOrg{"other": usageOrg("claude")}
	for name, c := range map[string]struct {
		between *configv1.Usage
		events  int
	}{
		"removed":      {&configv1.Usage{Enabled: &enabled, Orgs: other}, 0},
		"all removed":  {&configv1.Usage{Enabled: &enabled}, 0},
		"switched off": {&configv1.Usage{Enabled: &disabled, Orgs: map[string]*configv1.UsageOrg{"acme": usageOrg("claude")}}, 2},
		"no file":      {nil, 2},
	} {
		t.Run(name, func(t *testing.T) {
			u := newUsageHarness(t)
			u.signIn("ada")
			if err := u.limit(u.begin("claude"), "org"); err != nil {
				t.Fatal(err)
			}
			if events, limits := u.queued("acme", "https://a.example"); events != 2 || limits != 1 {
				t.Fatalf("%d events with %d limits are queued", events, limits)
			}
			allow := u.refuse("DELETE")
			before := u.set(c.between)
			u.d.checkUsage()
			u.set(before)
			u.d.checkUsage()
			if events, _ := u.queued("acme", "https://a.example"); events != c.events && u.open() {
				t.Error("the port is open before the queue followed")
			}
			allow()
			u.d.checkUsage()
			if events, _ := u.queued("acme", "https://a.example"); events != c.events || !u.open() {
				t.Errorf("%d events are queued, want %d, open: %v", events, c.events, u.open())
			}
		})
	}
}

// The log says it once.
func TestALossIsInTheLog(t *testing.T) {
	u := newUsageHarness(t)
	u.signIn("ada")
	agreeFor(t, u.d, "acme", "codex", "https://a.example", "https://b.example")
	secret := u.begin("codex")
	exec := func(sql string) {
		t.Helper()
		if _, err := u.d.acctDB.Exec(sql); err != nil {
			t.Fatal(err)
		}
	}
	exec("ALTER TABLE usage_person RENAME TO away")
	at := u.clock.Now()
	if code := u.post(secret, "v1/metrics", usagetest.Codex(2, usagetest.Point{Kind: "total", Count: 5, Start: at.Add(-time.Second), End: at})); code == http.StatusOK {
		t.Fatal("no error")
	}
	exec("ALTER TABLE away RENAME TO usage_person")
	u.d.retryUsage()
	u.d.retryUsage()
	if n := strings.Count(u.logged(), "some counts for acme are missing"); n != 1 {
		t.Errorf("%d lines in the log:\n%s", n, u.logged())
	}
}
