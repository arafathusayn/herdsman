package daemon

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/identity"
	"github.com/arafathusayn/herdsman/internal/usage"
	"github.com/arafathusayn/herdsman/internal/usage/usagetest"
	configv1 "github.com/arafathusayn/herdsman/sdk/config/v1"
)

// signs signs somebody in as the command does, and nobody looks at the settings after it.
func (u *usageHarness) signs(subject string) {
	u.t.Helper()
	p, err := u.d.providerOf(usageOrg())
	if err != nil {
		u.t.Fatal(err)
	}
	record := identity.Record{ID: rand.Text(), Person: identity.Person{Issuer: p.Issuer, Subject: subject}, Client: p.Client()}
	if _, err := (peopleStore{u.d, "acme"}).SignIn(context.Background(), record); err != nil {
		u.t.Fatal(err)
	}
}

func (u *usageHarness) signsOut() {
	u.t.Helper()
	if err := (peopleStore{u.d, "acme"}).SignOut(); err != nil {
		u.t.Fatal(err)
	}
}

// turn switches reporting on or off.
func (u *usageHarness) turn(on bool) {
	u.mu.Lock()
	u.settings = &configv1.Usage{Enabled: &on, ReceiverPort: u.settings.ReceiverPort, Orgs: u.settings.Orgs}
	u.mu.Unlock()
	u.d.checkUsage()
}

// breaks makes the settings impossible to read.
func (u *usageHarness) breaks(err error) {
	u.mu.Lock()
	u.broken = err
	u.mu.Unlock()
	u.d.checkUsage()
}

// What waits in the memory is deleted in the same step as the sign-in that it is of. No
// heartbeat is between that and the next sign-in of the same person here.
func TestASignOutLeavesNothingInTheMemory(t *testing.T) {
	for name, c := range map[string]struct {
		people func(u *usageHarness)
		limits int
	}{
		"nothing":               {func(*usageHarness) {}, 1},
		"the same person again": {func(u *usageHarness) { u.signs("ada") }, 1},
		"a sign-out": {func(u *usageHarness) {
			u.signsOut()
			if waiting := u.d.usage.group.Waiting(); len(waiting) != 0 { // The next sign-in would hide it.
				u.t.Errorf("after the sign-out something waits for %v", waiting)
			}
			u.signs("ada")
		}, 0},
		"another person": {func(u *usageHarness) { u.signs("bob"); u.signs("ada") }, 0},
	} {
		for when, around := range map[string][2]func(u *usageHarness){
			"while it reports":     {func(*usageHarness) {}, func(*usageHarness) {}},
			"during a pause":       {func(u *usageHarness) { u.turn(false) }, func(u *usageHarness) { u.turn(true) }},
			"without the settings": {func(u *usageHarness) { u.breaks(errors.New("no settings")) }, func(u *usageHarness) { u.breaks(nil) }},
		} {
			for _, over := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/over: %v", name, when, over), func(t *testing.T) {
					u := newUsageHarness(t)
					u.signIn("ada")
					secret := u.begin("claude")
					allow := u.refuse("INSERT")
					if u.limit(secret, "org") == nil {
						t.Fatal("no error")
					}
					if over {
						u.d.usage.group.End(usage.KeyOf(secret))
					}
					allow()
					around[0](u)
					c.people(u)
					around[1](u)
					u.d.checkUsage()
					u.d.retryUsage()
					if _, limits := u.queued("acme", "https://a.example"); limits != c.limits {
						t.Errorf("%d limits are queued, want %d", limits, c.limits)
					}
				})
			}
		}
	}
}

// What a tool uses while reporting is off is not in the total of its day, so that does not
// say that it is complete, also when the last one is sent or refused already. An address
// that is new since then does not get it.
func TestTheDayOfAPauseIsNotComplete(t *testing.T) {
	const added = "https://c.example"
	for _, state := range []store.UsageState{store.UsageQueued, store.UsageSent, store.UsageRefused} {
		t.Run(string(state), func(t *testing.T) {
			u := newUsageHarness(t)
			u.signIn("ada")
			agreeFor(t, u.d, "acme", "codex", "https://a.example", "https://b.example", added)
			secret, at := u.begin("codex"), u.clock.Now()
			if code := u.post(secret, "v1/metrics", usagetest.Codex(2, usagetest.Point{Kind: "total", Count: 5, Start: at.Add(-time.Second), End: at})); code != http.StatusOK {
				t.Fatal(code)
			}
			totals := func() (ids []string, bodies string) {
				t.Helper()
				events, err := store.LatestUsageEvents(u.d.acctDB, "acme", 100)
				if err != nil {
					t.Fatal(err)
				}
				for _, e := range events {
					if strings.Contains(string(e.Body), usage.EventTokens) {
						_, id, _ := strings.Cut(string(e.Body), `"event.id":"`)
						ids, bodies = append(ids, e.Queue.Endpoint+" "+id[:64]), bodies+string(e.Body)
					}
				}
				slices.Sort(ids)
				return ids, bodies
			}
			before, _ := totals()
			for _, endpoint := range usageOrg().Endpoints {
				waiting, err := store.NextUsageEvents(u.d.acctDB, store.UsageQueue{Org: "acme", Endpoint: endpoint}, 100)
				for _, e := range waiting {
					if err == nil && state != store.UsageQueued {
						_, err = store.MarkUsageEvent(u.d.acctDB, e.Seq, state, e.Digest)
					}
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			org := usageOrg("claude", "codex", "antigravity")
			org.Endpoints = append(org.Endpoints, added)
			u.turn(false)
			u.setOrgs(map[string]*configv1.UsageOrg{"acme": org})
			u.d.retryUsage()
			u.turn(true)
			u.d.retryUsage()
			after, bodies := totals()
			if len(before) != 2 || !slices.Equal(before, after) || strings.Contains(bodies, `"tokens.complete":true`) {
				t.Errorf("%q before, %q after: %s", before, after, bodies)
			}
			if _, raw := u.waiting(); !strings.Contains(raw, `"tokens.complete":false`) {
				t.Errorf("it does not go out again: %s", raw)
			}
			if n := strings.Count(u.logged(), "reporting for acme stopped with 1 sessions running"); n != 1 {
				t.Errorf("%d lines in the log:\n%s", n, u.logged())
			}
			if u.d.usage.group.Known(usage.KeyOf(secret)) {
				t.Error("the session goes on")
			}
		})
	}
}

// What waits when the daemon stops goes on after the next start, unless the stop could not
// finish. The log says which, also when it was only paused.
func TestAStopSaysWhatIsLost(t *testing.T) {
	for name, c := range map[string]struct {
		before func(u *usageHarness)
		waits  bool
		lines  int
	}{
		"nothing waits":  {func(*usageHarness) {}, false, 0},
		"a report waits": {func(*usageHarness) {}, true, 1},
		"in a pause": {func(u *usageHarness) {
			u.mu.Lock()
			u.settings = nil
			u.mu.Unlock()
			u.d.checkUsage()
		}, true, 1},
	} {
		for say, ended := range map[string]bool{"they are lost": false, "they are tried again after the next start": true} {
			t.Run(name+", "+say, func(t *testing.T) {
				u := newUsageHarness(t)
				u.signIn("ada")
				secret := u.begin("claude")
				if c.waits {
					allow := u.refuse("INSERT")
					if u.limit(secret, "org") == nil {
						t.Fatal("no error")
					}
					allow()
				}
				c.before(u)
				u.d.usage.gate.close() // The time of the stop begins.
				u.d.leaveUsage(ended, &publication{})
				if n := strings.Count(u.logged(), say+": acme"); n != c.lines {
					t.Errorf("%d lines in the log:\n%s", n, u.logged())
				}
			})
		}
	}
}

// An account that is somebody else's for a moment of the pause is not reported after it.
func TestARestrictionInAPauseCounts(t *testing.T) {
	u := newUsageHarness(t)
	u.signIn("ada")
	secret := u.begin("claude")
	allow := u.refuse("INSERT")
	if u.limit(secret, "org") == nil {
		t.Fatal("no error")
	}
	allow()
	u.turn(false)
	mine, moved := usageOrg("claude"), usageOrg("claude")
	moved.CompanyAccounts = nil
	u.setOrgs(map[string]*configv1.UsageOrg{"acme": moved, "other": usageOrg("claude")})
	u.d.checkUsage()
	u.setOrgs(map[string]*configv1.UsageOrg{"acme": mine})
	u.turn(true)
	u.d.retryUsage()
	if _, limits := u.queued("acme", "https://a.example"); limits != 0 {
		t.Errorf("%d limits are queued", limits)
	}
}
