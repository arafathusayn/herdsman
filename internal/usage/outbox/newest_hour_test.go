package outbox

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/usage"
	"github.com/arafathusayn/herdsman/internal/usage/usagetest"
)

var (
	midnight = time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
	resets   = midnight.Add(3 * time.Hour)
)

// reading is what a queue has of a limit.
type reading struct {
	Hour, Plan string
	Waits      bool
}

func (o *office) readings() (out []reading) {
	o.t.Helper()
	waiting := map[int64]bool{}
	events, err := store.WaitingUsageEvents(o.db, "acme", 0, 100)
	o.must(err)
	for _, e := range events {
		waiting[e.Seq] = true
	}
	events, err = store.LatestUsageEvents(o.db, "acme", 100)
	o.must(err)
	for _, e := range events {
		var body Body
		err := json.Unmarshal(e.Body, &body)
		o.must(err)
		if body.Name == usage.EventLimit {
			plan, _ := body.Attributes["plan"].(string)
			out = append(out, reading{body.Time.Format("15:04"), plan, waiting[e.Seq]})
		}
	}
	return out
}

func (o *office) wantReadings(want ...reading) {
	o.t.Helper()
	if got := o.readings(); !slices.Equal(got, want) {
		o.t.Errorf("readings %+v, want %+v", got, want)
	}
}

// read queues the same limit with the hour that it was read in.
func (o *office) read(hour time.Time, plan string) {
	o.t.Helper()
	attributes := map[string]any{"event.id": "limit", "service": "claude", "limit.name": "five_hour", "limit.used_percent": 64.0}
	if plan != "" {
		attributes["plan"] = plan
	}
	o.must(usagetest.Queue(o.box, o.rules, "claude", usage.Event{ID: "limit", Name: usage.EventLimit, Service: "claude", Time: hour, Attributes: attributes}))
}

// answer settles everything that waits.
func (o *office) answer(state store.UsageState) {
	o.t.Helper()
	events, err := store.NextUsageEvents(o.db, store.UsageQueue{Org: "acme", Endpoint: first}, 100)
	o.must(err)
	for _, e := range events {
		_, err := store.MarkUsageEvent(o.db, e.Seq, state, e.Digest)
		o.must(err)
	}
}

// Whatever the order, the greatest hour stays, and in one hour the greatest plan. A row
// that was answered gets a new try only for a greater reading.
func TestTheNewestHourOfALimitStays(t *testing.T) {
	type copied struct {
		hour time.Time
		plan string
	}
	before := midnight.Add(-time.Hour)
	for name, c := range map[string]struct {
		less, more copied
		want       reading
	}{
		"a later hour":                {copied{before, ""}, copied{midnight, ""}, reading{Hour: "00:00"}},
		"a later hour without a plan": {copied{before, "pro"}, copied{midnight, ""}, reading{Hour: "00:00"}},
		"a plan in the same hour":     {copied{midnight, ""}, copied{midnight, "max"}, reading{Hour: "00:00", Plan: "max"}},
		"two plans in the same hour":  {copied{midnight, "max"}, copied{midnight, "pro"}, reading{Hour: "00:00", Plan: "pro"}},
	} {
		for _, state := range []store.UsageState{store.UsageQueued, store.UsageSent, store.UsageRefused} {
			t.Run(name+", "+string(state), func(t *testing.T) {
				settle := func(o *office) {
					if state != store.UsageQueued {
						o.answer(state)
					}
				}
				o, want := open(t), c.want
				o.read(c.less.hour, c.less.plan)
				settle(o)
				o.read(c.more.hour, c.more.plan)
				want.Waits = true
				o.wantReadings(want)
				settle(o)
				want.Waits = state == store.UsageQueued
				o.wantReadings(want)
				o.read(c.less.hour, c.less.plan)
				o.wantReadings(want)
				o.read(c.more.hour, c.more.plan)
				o.wantReadings(want)
			})
		}
	}
}

// An answer is only for the body that was sent.
func TestALateAnswerAboutALimit(t *testing.T) {
	next := func(o *office) store.UsageEvent {
		events, err := store.NextUsageEvents(o.db, store.UsageQueue{Org: "acme", Endpoint: first}, 100)
		o.must(err)
		return events[len(events)-1]
	}
	for name, c := range map[string]struct {
		sent, other time.Time
		waits       bool
	}{
		"for the older hour": {midnight.Add(-time.Hour), midnight, true},
		"for the newer hour": {midnight, midnight.Add(-time.Hour), false},
	} {
		t.Run(name, func(t *testing.T) {
			o := open(t)
			o.read(c.sent, "")
			sent := next(o)
			o.read(c.other, "")
			marked, err := store.MarkUsageEvent(o.db, sent.Seq, store.UsageSent, sent.Digest)
			o.must(err)
			if marked == c.waits {
				t.Errorf("marked: %v", marked)
			}
			o.wantReadings(reading{"00:00", "", c.waits})
		})
	}
}

func TestEachAddressKeepsItsOwnNewestHour(t *testing.T) {
	o := open(t)
	o.read(midnight, "")
	o.answer(store.UsageSent)
	o.follow(func(r *usage.Rules) { r.Endpoints = []string{first, second} })
	o.read(midnight.Add(-time.Hour), "") // The second address has none yet.
	o.wantReadings(reading{"23:00", "", true}, reading{"00:00", "", false})
}

func TestALimitThatCannotBeReadIsReplaced(t *testing.T) {
	for _, held := range []string{"", "{", "null", `{"name":"herdsman.usage.limit","time":"later"}`} {
		o := open(t)
		o.must(store.PutUsageEvent(o.db, store.UsageQueue{Org: "acme", Endpoint: first}, "limit", []byte(held)))
		o.read(midnight, "")
		o.wantReadings(reading{"00:00", "", true})
	}
}

// The rule is for limits only. The last of any other event takes the place of the one before.
func TestTheLastOfAnyOtherEventStays(t *testing.T) {
	for _, name := range []string{usage.EventTokens, usage.EventActive} {
		o := open(t)
		o.agree()
		for _, e := range []usage.Event{
			{Time: midnight, Attributes: map[string]any{"plan": "pro", "tokens.total": 9}},
			{Time: midnight.Add(-time.Hour), Attributes: map[string]any{"tokens.total": 7}},
		} {
			e.ID, e.Name, e.Service, e.Personal = "same", name, "claude", name == usage.EventTokens
			o.must(usagetest.Queue(o.box, o.rules, "claude", e))
		}
		if got := o.waits(first, name); len(got) == 0 || got[len(got)-1] != 7 {
			t.Errorf("%s: %v", name, got)
		}
	}
}

// Two sessions read the same limit. The one that read it first learns its account last.
func TestALateSessionDoesNotTakeALimitBack(t *testing.T) {
	for _, sent := range []bool{false, true} {
		o := open(t)
		early := o.session
		late, err := usagetest.Begin(o.tracker, "claude", o.now)
		o.must(err)
		line := func(session usage.SessionKey, name string, at time.Time) {
			o.now = at
			o.must(o.tracker.Line(session, usagetest.ClaudeLine(name, 64, resets)))
		}
		named := func(session usage.SessionKey, name string, at time.Time) {
			o.now = at
			o.must(o.tracker.Metrics(session, usagetest.Claude(usagetest.Point{Session: name, Account: "org", Kind: "input", Count: 1, Start: at.Add(-time.Second), End: at})))
		}
		line(early, "early", midnight.Add(-5*time.Minute))
		line(late, "late", midnight.Add(time.Minute))
		named(late, "late", midnight.Add(2*time.Minute))
		o.wantReadings(reading{"00:00", "", true})
		if sent {
			o.answer(store.UsageSent)
		}
		named(early, "early", midnight.Add(3*time.Minute))
		o.wantReadings(reading{"00:00", "", !sent})
	}
}
