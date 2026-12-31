package outbox

import (
	"errors"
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
