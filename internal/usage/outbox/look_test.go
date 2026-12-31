package outbox

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/usage"
	"github.com/arafathusayn/herdsman/internal/usage/usagetest"
)

var (
	ten   = time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	three = ten.Add(5 * time.Hour)
	never time.Time // a reading that names no reset
)

// The accounts of two companies, as a session names them for this machine.
const (
	accountA = "company:0a5f1c"
	accountB = "company:7be204"
)

// sight is a reading of one limit. The same percentage of an account with the same reset
// is the same event in each hour.
type sight struct {
	about   string // accountA when empty
	name    string // five_hour when empty
	percent float64
	plan    string
	hour    time.Time
	resets  time.Time
	blank   bool // it has no percentage
}

func (s sight) event() usage.Event {
	if s.about == "" {
		s.about = accountA
	}
	if s.name == "" {
		s.name = "five_hour"
	}
	attributes := map[string]any{"service": "claude", "limit.name": s.name, "limit.window_seconds": 18000}
	if !s.blank {
		attributes["limit.used_percent"] = s.percent
	}
	if s.plan != "" {
		attributes["plan"] = s.plan
	}
	if !s.resets.IsZero() {
		attributes["limit.resets_at"] = s.resets.Format(time.RFC3339Nano)
	}
	return usage.Event{ID: fmt.Sprint(s.about, s.name, s.percent, s.blank, s.resets.Unix()), Name: usage.EventLimit, Service: "claude", About: []string{s.about}, Time: s.hour, Attributes: attributes}
}

// saw queues readings for these addresses. The rules allow no account by its made-up
// name, and Deliver does not ask them.
func (o *office) saw(addresses []string, seen ...sight) {
	o.t.Helper()
	rules := o.rules
	rules.Endpoints = addresses
	for _, s := range seen {
		o.must(usagetest.Queue(o.box, rules, "claude", s.event()))
	}
}

func (o *office) shows(want ...Reading) {
	o.t.Helper()
	got, err := o.box.Readings(o.now)
	o.must(err)
	for i := range want {
		if want[i].Limit == "" {
			want[i].Limit = "five_hour"
		}
		want[i].Service, want[i].Window = "claude", 5*time.Hour
	}
	if !slices.Equal(got, want) {
		o.t.Errorf("shown at %s:\n%+v, want\n%+v", o.now.Format(time.TimeOnly), got, want)
	}
}

// orders calls back with each order of the readings.
func orders(seen []sight, each func([]sight)) {
	if len(seen) < 2 {
		each(seen)
		return
	}
	for i := range seen {
		rest := slices.Concat(seen[:i], seen[i+1:])
		orders(rest, func(tail []sight) { each(append([]sight{seen[i]}, tail...)) })
	}
}

func TestTheReadingOfTheLatestHourIsShown(t *testing.T) {
	t.Run("a reading came again", func(t *testing.T) {
		o := open(t)
		o.now = ten.Add(150 * time.Minute)
		for hour, percent := range []float64{64, 65, 64} {
			o.saw([]string{first}, sight{percent: percent, hour: ten.Add(time.Duration(hour) * time.Hour), resets: three})
		}
		o.shows(Reading{Percent: 64, Hour: ten.Add(2 * time.Hour), ResetsAt: three})
	})
	t.Run("many events after it", func(t *testing.T) {
		o := open(t)
		o.now = ten.Add(90 * time.Minute)
		o.saw([]string{first}, sight{percent: 64, hour: ten, resets: three})
		var others []usage.Event
		for i := range 2000 {
			others = append(others, usage.Event{ID: fmt.Sprint("day ", i), Name: usage.EventActive, Time: ten})
		}
		o.must(usagetest.Queue(o.box, o.rules, "claude", others...))
		o.saw([]string{first}, sight{percent: 64, hour: ten.Add(time.Hour), resets: three})
		o.shows(Reading{Percent: 64, Hour: ten.Add(time.Hour), ResetsAt: three})
	})
}

// Each case is shown in the same way in every order, and when an address has only some of
// the readings.
func TestWhatIsShownOfALimit(t *testing.T) {
	const minute = time.Minute
	eleven, twelve := ten.Add(time.Hour), ten.Add(2*time.Hour)
	for name, c := range map[string]struct {
		now  time.Time
		seen []sight
		want []Reading
	}{
		"an older reading that is higher": {eleven.Add(30 * minute),
			[]sight{{percent: 64, hour: eleven, resets: three}, {percent: 70, hour: ten, resets: three}},
			[]Reading{{Percent: 64, Hour: eleven, ResetsAt: three}}},
		"the limit began anew in the hour": {ten.Add(40 * minute),
			[]sight{{percent: 98, hour: ten, resets: ten.Add(30 * minute)}, {percent: 2, hour: ten, resets: ten.Add(330 * minute)}},
			[]Reading{{Percent: 2, Hour: ten, ResetsAt: ten.Add(330 * minute)}}},
		// The distance is to the latest one, so 12:00 is another period.
		"resets that differ a little": {ten.Add(30 * minute),
			[]sight{{percent: 90, hour: ten, resets: twelve}, {percent: 60, plan: "pro", hour: ten, resets: twelve.Add(2 * minute)}, {percent: 50, plan: "max", hour: ten, resets: twelve.Add(4 * minute)}},
			[]Reading{{Percent: 60, Plan: "pro", Hour: ten, ResetsAt: twelve.Add(4 * minute)}}},
		"some name no reset": {ten.Add(30 * minute),
			[]sight{{percent: 80, hour: ten, resets: never}, {percent: 40, hour: ten, resets: three}},
			[]Reading{{Percent: 40, Hour: ten, ResetsAt: three}}},
		"none names a reset": {ten.Add(30 * minute),
			[]sight{{percent: 80, hour: ten, resets: never}, {percent: 40, hour: ten, resets: never}},
			[]Reading{{Percent: 80, Hour: ten}}},
		"it has begun anew since": {ten.Add(150 * minute),
			[]sight{{percent: 80, hour: eleven, resets: twelve}, {percent: 40, hour: ten, resets: three}},
			nil},
		"an hour that is still to come": {ten.Add(30 * minute),
			[]sight{{percent: 80, hour: twelve, resets: three}, {percent: 40, hour: ten, resets: three}},
			[]Reading{{Percent: 40, Hour: ten, ResetsAt: three}}},
		"no percentage in the latest hour": {eleven.Add(30 * minute),
			[]sight{{blank: true, hour: eleven, resets: three}, {percent: 40, hour: ten, resets: three}},
			[]Reading{{Percent: 40, Hour: ten, ResetsAt: three}}},
		"two limits": {ten.Add(30 * minute),
			[]sight{{name: "seven_day", percent: 10, hour: ten, resets: three}, {percent: 40, hour: ten, resets: three}},
			[]Reading{{Percent: 40, Hour: ten, ResetsAt: three}, {Limit: "seven_day", Percent: 10, Hour: ten, ResetsAt: three}}},

		// Two accounts share a line, which is all of one of them.
		"two accounts": {ten.Add(20 * minute),
			[]sight{{about: accountA, plan: "team", percent: 95, hour: ten, resets: ten.Add(30 * minute)}, {about: accountB, plan: "max", percent: 5, hour: ten, resets: ten.Add(31 * minute)}},
			[]Reading{{Percent: 5, Plan: "max", Hour: ten, ResetsAt: ten.Add(31 * minute)}}},
		"two accounts, one begun anew": {ten.Add(30*minute + 30*time.Second),
			[]sight{{about: accountA, percent: 95, hour: ten, resets: ten.Add(31 * minute)}, {about: accountB, percent: 5, hour: ten, resets: ten.Add(30 * minute)}},
			[]Reading{{Percent: 95, Hour: ten, ResetsAt: ten.Add(31 * minute)}}},
		"the account with the later hour has begun anew": {eleven.Add(30 * minute),
			[]sight{{about: accountA, percent: 95, hour: eleven, resets: eleven.Add(20 * minute)}, {about: accountB, percent: 5, hour: ten, resets: three}},
			[]Reading{{Percent: 5, Hour: ten, ResetsAt: three}}},
		"two accounts, one later": {eleven.Add(30 * minute),
			[]sight{{about: accountA, percent: 5, hour: eleven, resets: twelve}, {about: accountB, percent: 95, hour: ten, resets: three}},
			[]Reading{{Percent: 5, Hour: eleven, ResetsAt: twelve}}},
		"two accounts, one names no reset": {ten.Add(30 * minute),
			[]sight{{about: accountA, percent: 95, hour: ten, resets: never}, {about: accountB, percent: 5, hour: ten, resets: three}},
			[]Reading{{Percent: 5, Hour: ten, ResetsAt: three}}},
		"two accounts, the same reset": {ten.Add(30 * minute),
			[]sight{{about: accountA, plan: "max", percent: 40, hour: ten, resets: three}, {about: accountB, plan: "team", percent: 30, hour: ten, resets: three}},
			[]Reading{{Percent: 40, Plan: "max", Hour: ten, ResetsAt: three}}},
		"two accounts, only the plan differs": {ten.Add(30 * minute),
			[]sight{{about: accountA, plan: "max", percent: 40, hour: ten, resets: three}, {about: accountB, plan: "team", percent: 40, hour: ten, resets: three}},
			[]Reading{{Percent: 40, Plan: "team", Hour: ten, ResetsAt: three}}},
	} {
		t.Run(name, func(t *testing.T) {
			orders(c.seen, func(seen []sight) {
				o := open(t)
				o.now = c.now
				o.saw([]string{first}, seen...)
				o.shows(c.want...)
				o = open(t)
				o.now = c.now
				o.saw([]string{first}, seen[0])
				o.saw([]string{second}, seen...)
				o.saw([]string{first}, seen[1:]...)
				o.shows(c.want...)
			})
		})
	}
}

// Each address can have the same event with another plan and another hour.
func TestTheRowsOfTwoAddressesDiffer(t *testing.T) {
	for _, addresses := range [][]string{{first, second}, {second, first}} {
		o := open(t)
		o.now = ten.Add(90 * time.Minute)
		o.saw(addresses[:1], sight{percent: 40, plan: "max", hour: ten, resets: three})
		o.saw(addresses[1:], sight{percent: 40, plan: "pro", hour: ten, resets: three})
		o.shows(Reading{Percent: 40, Plan: "pro", Hour: ten, ResetsAt: three})
		o.saw(addresses[:1], sight{percent: 40, plan: "max", hour: ten.Add(time.Hour), resets: three})
		o.shows(Reading{Percent: 40, Plan: "max", Hour: ten.Add(time.Hour), ResetsAt: three})
	}
}

// Without the length of a window, two resets can differ a little too.
func TestALimitWithoutAWindow(t *testing.T) {
	o := open(t)
	o.now = ten
	for i, percent := range []float64{60, 50} {
		e := sight{percent: percent, hour: ten, resets: three.Add(time.Duration(i) * time.Second)}.event()
		delete(e.Attributes, "limit.window_seconds")
		o.must(usagetest.Queue(o.box, o.rules, "claude", e))
	}
	got, err := o.box.Readings(o.now)
	o.must(err)
	if len(got) != 1 || got[0].Percent != 60 || !got[0].ResetsAt.Equal(three.Add(time.Second)) {
		t.Errorf("%+v", got)
	}
}

// Half of a short window is less than what two resets of one period can differ.
func TestALimitWithAShortWindow(t *testing.T) {
	o := open(t)
	o.now = ten
	for i, percent := range []float64{60, 50} {
		e := sight{percent: percent, hour: ten, resets: three.Add(time.Duration(i) * time.Minute)}.event()
		e.Attributes["limit.window_seconds"] = 60
		o.must(usagetest.Queue(o.box, o.rules, "claude", e))
	}
	got, err := o.box.Readings(o.now)
	o.must(err)
	if len(got) != 1 || got[0].Percent != 50 {
		t.Errorf("%+v", got)
	}
}

func TestOnlyLimitsAreShown(t *testing.T) {
	o := open(t)
	o.agree()
	o.now = ten.Add(30 * time.Minute)
	o.saw([]string{first}, sight{percent: 40, hour: ten, resets: three})
	for name, personal := range map[string]bool{usage.EventTokens: true, usage.EventActive: false, "herdsman.usage.later": false} {
		e := sight{percent: 90, hour: ten, resets: three}.event()
		e.ID, e.Name, e.Personal = name, name, personal
		o.must(usagetest.Queue(o.box, o.rules, "claude", e))
	}
	at := store.UsageQueue{Org: "acme", Endpoint: first}
	for id, body := range map[string]string{"cut": `{"name":"herdsman.usage.limit"`, "a plan": `{"name":"herdsman.usage.limit","time":"2026-12-28T10:00:00Z","attributes":{"plan":7,"service":"claude","limit.name":"five_hour","limit.window_seconds":18000,"limit.used_percent":91,"limit.resets_at":"2026-12-28T15:00:00Z"}}`} {
		o.must(o.db.Tx(func(tx store.Conn) error {
			return store.PutUsageEventIn(tx, at, store.NewUsageEvent{ID: id, About: accountA, Service: "claude", Body: []byte(body)})
		}))
	}
	o.must(o.db.Tx(func(tx store.Conn) error {
		return store.PutUsageEventIn(tx, store.UsageQueue{Org: "other", Endpoint: first}, store.NewUsageEvent{ID: "1", About: accountA, Service: "claude",
			Body: []byte(`{"name":"herdsman.usage.limit","time":"2026-12-28T10:00:00Z","attributes":{"service":"claude","limit.name":"five_hour","limit.window_seconds":18000,"limit.used_percent":92,"limit.resets_at":"2026-12-28T15:00:00Z"}}`)})
	}))
	o.shows(Reading{Percent: 40, Hour: ten, ResetsAt: three})
}
