package outbox

import (
	"errors"
	"slices"
	"testing"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/usage"
)

// The next Follow would measure a new event by the settings of before.
func TestAQueueThatOwesAChangeTakesNothing(t *testing.T) {
	o := open(t)
	var changes Changes
	box := changes.Outbox(o.db, "acme")
	h := usage.Handover{Service: "claude"}
	if _, err := box.Deliver(o.rules, h); err != nil {
		t.Fatal(err)
	}
	changes.Add(map[string]usage.Rules{"acme": o.rules}, []string{"acme"})
	if _, err := box.Deliver(o.rules, h); err == nil {
		t.Error("it takes a report before it followed")
	}
	if _, err := changes.Follow(o.db); err != nil {
		t.Fatal(err)
	}
	if _, err := box.Deliver(o.rules, h); err != nil {
		t.Error(err)
	}
}

// Only the queue knows of an organisation that was removed before the first settings that
// this daemon read, also when it is there again before the queue could follow.
func TestAQueueOfNobodyIsRemoved(t *testing.T) {
	for _, back := range []bool{false, true} {
		o := open(t)
		var changes Changes
		changes.Add(map[string]usage.Rules{"other": o.rules}, []string{"other"})
		if back {
			changes.Add(map[string]usage.Rules{"acme": o.rules, "other": o.rules}, []string{"acme", "other"})
		}
		if _, err := changes.Follow(o.db); err != nil {
			t.Fatal(err)
		}
		if orgs, err := store.UsageOutboxOrgs(o.db); err != nil || len(orgs) != 0 {
			t.Errorf("back: %v: %v still have a queue, %v", back, orgs, err)
		}
	}
}

// A settings file that is missing removes nobody, also before the queue followed the one
// that was there.
func TestNoSettingsRemoveNoQueue(t *testing.T) {
	o := open(t)
	var changes Changes
	changes.Add(map[string]usage.Rules{"acme": o.rules}, []string{"acme"})
	changes.Add(nil, nil)
	if _, err := changes.Follow(o.db); err != nil {
		t.Fatal(err)
	}
	if got := o.waits(first, usage.EventActive); len(got) != 1 {
		t.Errorf("%d reports wait", len(got))
	}
}

// A removed organisation takes nothing from then on, and not only after the queue followed.
func TestARemovedOrganisationTakesNothingAtOnce(t *testing.T) {
	o := open(t)
	var changes Changes
	box := changes.Outbox(o.db, "acme")
	changes.Add(map[string]usage.Rules{"acme": o.rules}, []string{"acme"})
	if _, err := changes.Follow(o.db); err != nil {
		t.Fatal(err)
	}
	h := usage.Handover{Service: "claude"}
	changes.Add(map[string]usage.Rules{}, []string{"other"})
	if _, err := box.Deliver(o.rules, h); !errors.Is(err, errBehind) {
		t.Errorf("removed: %v", err)
	}
	changes.Add(map[string]usage.Rules{"acme": o.rules}, []string{"acme"})
	if _, err := box.Deliver(o.rules, h); !errors.Is(err, errBehind) {
		t.Errorf("back before the queue followed: %v", err)
	}
	if _, err := changes.Follow(o.db); err != nil {
		t.Fatal(err)
	}
	if _, err := box.Deliver(o.rules, h); err != nil {
		t.Errorf("after it: %v", err)
	}
}

// An account can go from one organisation to another. A daemon that dies between their
// queues, and finds the settings of before, would send what one of them gave away.
func TestAllQueuesFollowTogether(t *testing.T) {
	o := open(t)
	put := func(org string) {
		o.must(store.PutUsageEvent(o.db, store.UsageQueue{Org: org, Endpoint: first}, "one", []byte("{}")))
	}
	for _, org := range []string{"gone", "zeta"} {
		put(org)
	}
	queues := func(what string, want ...string) {
		t.Helper()
		if orgs, err := store.UsageOutboxOrgs(o.db); err != nil || !slices.Equal(orgs, want) {
			t.Errorf("%s: %v have a queue, want %v (%v)", what, orgs, want, err)
		}
	}
	elsewhere := o.rules
	elsewhere.Endpoints = []string{second}
	var changes Changes
	changes.Add(map[string]usage.Rules{"acme": elsewhere, "zeta": elsewhere}, []string{"acme", "zeta"})
	_, err := o.db.Exec("CREATE TRIGGER refused BEFORE DELETE ON usage_outbox WHEN OLD.org = 'zeta' BEGIN SELECT RAISE(ABORT, 'the disk is full'); END")
	o.must(err)
	if _, err := changes.Follow(o.db); err == nil {
		t.Fatal("no error")
	}
	queues("one of them failed", "acme", "gone", "zeta")
	for _, org := range []string{"acme", "gone", "zeta"} {
		if _, err := changes.Outbox(o.db, org).Deliver(o.rules, usage.Handover{Service: "claude"}); !errors.Is(err, errBehind) {
			t.Errorf("%s takes a report: %v", org, err)
		}
	}
	changes.Add(map[string]usage.Rules{"acme": o.rules, "gone": o.rules, "zeta": o.rules}, []string{"acme", "gone", "zeta"})
	_, err = o.db.Exec("DROP TRIGGER refused")
	o.must(err)
	changed, err := changes.Follow(o.db)
	o.must(err)
	if !slices.Equal(changed, []string{"acme", "gone", "zeta"}) {
		t.Errorf("%v changed", changed)
	}
	queues("after settings of before")
	put("acme")
	if changed, err := changes.Follow(o.db); err != nil || len(changed) != 0 {
		t.Errorf("%v changed again, %v", changed, err)
	}
	queues("nothing is owed any more", "acme")
}

// The end of the transaction can fail too, when everything in it went well.
func TestAChangeIsOwedUntilItIsCommitted(t *testing.T) {
	o := open(t)
	o.must(store.PutUsageEvent(o.db, store.UsageQueue{Org: "gone", Endpoint: first}, "one", []byte("{}")))
	for _, sql := range []string{
		"CREATE TABLE parent (k INTEGER PRIMARY KEY)",
		"CREATE TABLE child (k INTEGER REFERENCES parent(k) DEFERRABLE INITIALLY DEFERRED)",
		"CREATE TRIGGER late AFTER DELETE ON usage_outbox BEGIN INSERT INTO child VALUES (1); END",
	} {
		_, err := o.db.Exec(sql)
		o.must(err)
	}
	elsewhere := o.rules
	elsewhere.Endpoints = []string{second}
	var changes Changes
	changes.Add(map[string]usage.Rules{"acme": elsewhere}, []string{"acme"})
	follow := func(ok bool, left ...string) {
		t.Helper()
		changed, err := changes.Follow(o.db)
		if (err == nil) != ok || !slices.Equal(changed, []string{"acme", "gone"}) {
			t.Errorf("%v changed, %v", changed, err)
		}
		if orgs, err := store.UsageOutboxOrgs(o.db); err != nil || !slices.Equal(orgs, left) {
			t.Errorf("%v have a queue, want %v (%v)", orgs, left, err)
		}
		for _, org := range changed {
			if _, err := changes.Outbox(o.db, org).Deliver(o.rules, usage.Handover{Service: "claude"}); errors.Is(err, errBehind) == ok {
				t.Errorf("%s, followed %v: %v", org, ok, err)
			}
		}
	}
	follow(false, "acme", "gone")
	changes.Add(map[string]usage.Rules{"acme": o.rules, "gone": o.rules}, []string{"acme", "gone"})
	_, err := o.db.Exec("INSERT INTO parent VALUES (1)")
	o.must(err)
	follow(true)
}
