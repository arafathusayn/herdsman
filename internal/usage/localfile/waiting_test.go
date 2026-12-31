package localfile

import (
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/usage"
	"github.com/arafathusayn/herdsman/internal/usage/usagetest"
)

// everyStart runs a test in the first daemon, and in one that starts after it.
func everyStart(t *testing.T, service string, test func(*testing.T, *rig)) {
	for name, again := range map[string]bool{"the first daemon": false, "the next one": true} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, service)
			if again {
				r.tracker.End(r.session)
				r.open()
				secret, err := r.tracker.Reserve(service)
				r.must(err)
				r.session = usage.KeyOf(secret)
				r.must(r.tracker.Confirm(r.session, r.now))
			}
			test(t, r)
		})
	}
}

func (r *rig) limit(percent float64) error {
	r.pass(time.Second)
	if err := r.tracker.Line(r.session, usagetest.ClaudeLine("the-conversation", percent, r.now.Add(time.Hour))); err != nil {
		return err
	}
	return r.tracker.Metrics(r.session, usagetest.Claude(usagetest.Point{Session: "the-conversation", Account: "the-company", Kind: "input", Count: 1, Start: r.now, End: r.now.Add(time.Millisecond)}))
}

// awayAndBack changes to another address, and back.
func (r *rig) awayAndBack() {
	r.t.Helper()
	before, now := r.rules, r.rules
	now.Endpoints = []string{"https://b.example"}
	r.must(r.use(now))
	r.must(r.use(before))
}

// An address that was taken away while a report waited gets only what is newer.
func TestANewReportGivesAnOldOneNoAddressBack(t *testing.T) {
	everyStart(t, "codex", func(t *testing.T, r *rig) {
		r.fail["deliver"] = errFull
		if r.total(100) == nil {
			t.Fatal("no error")
		}
		r.awayAndBack()
		r.pass(2 * time.Hour)
		delete(r.fail, "deliver")
		r.must(r.total(130))
		r.must(r.tracker.Flush())
		if days := r.days(); len(days) != 1 || days["2026-12-28"].tokens != 30 {
			t.Errorf("%v is reported, want only the 30 of the new day", days)
		}
	})
	everyStart(t, "claude", func(t *testing.T, r *rig) {
		r.fail["deliver"] = errFull
		if r.limit(10) == nil {
			t.Fatal("no error")
		}
		r.awayAndBack()
		delete(r.fail, "deliver")
		r.must(r.delta(7, r.now, r.now.Add(time.Second)))
		r.must(r.tracker.Flush())
		r.want("the new report", total{7, true})
		if events, err := store.LatestUsageEvents(r.account, org, 10); err != nil || len(events) != 1 {
			t.Errorf("%d events, %v; want the tokens alone", len(events), err)
		}
	})
}

// No message of the session comes any more that could bring it.
func TestTheLastReportOfASessionIsTriedAgain(t *testing.T) {
	everyStart(t, "claude", func(t *testing.T, r *rig) {
		r.refuse("INSERT", true)
		if r.limit(10) == nil {
			t.Fatal("no error")
		}
		r.tracker.End(r.session)
		r.refuse("INSERT", false)
		r.must(r.tracker.Flush())
		if events, err := store.LatestUsageEvents(r.account, org, 10); err != nil || len(events) != 2 {
			t.Errorf("%d events, %v; want the start and the limit", len(events), err)
		}
	})
}

// The state has to know it, because a start marks the day as not complete and reports it
// again.
func TestAnAddressStaysAwayAfterAStart(t *testing.T) {
	r := newRig(t, "codex")
	r.must(r.total(100))
	r.awayAndBack()
	r.must(r.restart())
	r.must(r.tracker.Flush())
	r.want("after the start", total{0, true})
}

// A session that is over has nobody else who could forget its reports.
func TestTheLastReportFollowsTheSettings(t *testing.T) {
	everyStart(t, "claude", func(t *testing.T, r *rig) {
		r.refuse("INSERT", true)
		if r.limit(10) == nil {
			t.Fatal("no error")
		}
		r.tracker.End(r.session)
		r.refuse("INSERT", false)
		r.awayAndBack()
		r.must(r.tracker.Flush())
		if events, err := store.LatestUsageEvents(r.account, org, 10); err != nil || len(events) != 0 {
			t.Errorf("%d events, %v", len(events), err)
		}
	})
}

// What the file has is from before them, and other ones can come before anything goes out.
func TestTheFirstSettingsAfterAStartAreAChange(t *testing.T) {
	r := newRig(t, "codex")
	r.starts(0, 1)
	before := r.rules
	r.start()
	r.rules.Endpoints = []string{"https://b.example"}
	r.tracker = r.newTracker()
	r.must(r.tracker.Use(r.rules))
	r.waits("after them", 0)
	r.must(r.tracker.Use(before))
	r.must(r.tracker.Drain())
	r.waits("after the next ones", 0)
}
