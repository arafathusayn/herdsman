package outbox

import (
	"cmp"
	"encoding/json"
	"maps"
	"slices"
	"time"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/usage"
)

// Reading is how much of one limit the person had used.
type Reading struct {
	Service  string
	Plan     string        // empty when not known
	Limit    string        // its name; empty when the tool gave none
	Window   time.Duration // 0 when not known
	Percent  float64
	ResetsAt time.Time // zero when not known
	Hour     time.Time // the hour that it is of
}

// drift is how far apart two resets can be and still be the same one, as in the reports.
const drift = 2 * time.Minute

// limit is what has one line.
type limit struct {
	service, name string
	window        time.Duration
}

// Readings returns one reading of each limit in the reports of the person who is signed
// in, sent or not. All events are of that person, and nobody has any. It is the highest
// percentage in the latest hour that was seen, because an hour does not say which of its
// readings was the last. The accounts of a person are looked at one by one: a limit of an
// account that has begun anew since then is left out, and of the others the limit shows
// one, with all that is its own.
func (o *Outbox) Readings(now time.Time) ([]Reading, error) {
	if _, found, err := store.ReadUsagePerson(o.db, o.org); err != nil || !found {
		return nil, err
	}
	type owned struct {
		about string
		limit
	}
	latest := map[owned][]Reading{} // those of the latest hour
	err := store.ReadUsageOfServices(o.db, o.org, func(about string, body []byte) error {
		r, ok := readingOf(body)
		if !ok || r.Hour.After(now) { // The clock was ahead.
			return nil
		}
		whose := owned{about, limit{r.Service, r.Limit, r.Window}}
		held := latest[whose]
		switch {
		case len(held) == 0 || r.Hour.After(held[0].Hour):
			latest[whose] = []Reading{r}
		case r.Hour.Equal(held[0].Hour):
			latest[whose] = append(held, r)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	shown := map[limit]Reading{}
	for whose, readings := range latest {
		r := highest(readings)
		if !r.ResetsAt.IsZero() && !r.ResetsAt.After(now) {
			continue
		}
		if other, there := shown[whose.limit]; !there || later(r, other) > 0 {
			shown[whose.limit] = r
		}
	}
	return slices.SortedFunc(maps.Values(shown), func(a, b Reading) int {
		return cmp.Or(cmp.Compare(a.Service, b.Service), cmp.Compare(a.Limit, b.Limit), cmp.Compare(a.Window, b.Window))
	}), nil
}

// readingOf reads an event, and says whether it is a limit with a percentage.
func readingOf(body []byte) (Reading, bool) {
	var b struct {
		Name       string    `json:"name"`
		Time       time.Time `json:"time"`
		Attributes struct {
			Service string    `json:"service"`
			Plan    string    `json:"plan"`
			Name    string    `json:"limit.name"`
			Seconds int64     `json:"limit.window_seconds"`
			Percent *float64  `json:"limit.used_percent"`
			Resets  time.Time `json:"limit.resets_at"`
		} `json:"attributes"`
	}
	if json.Unmarshal(body, &b) != nil || b.Name != usage.EventLimit || b.Attributes.Percent == nil {
		return Reading{}, false
	}
	a := b.Attributes
	return Reading{Service: a.Service, Plan: a.Plan, Limit: a.Name, Window: time.Duration(a.Seconds) * time.Second, Percent: *a.Percent, ResetsAt: a.Resets, Hour: b.Time}, true
}

// highest is the reading of one limit of one account in one hour. The latest reset says
// which period it is, and the distance is to that one, so the order does not matter. A
// reading that names no reset counts only when none does.
func highest(readings []Reading) Reading {
	last := slices.MaxFunc(readings, func(a, b Reading) int { return a.ResetsAt.Compare(b.ResetsAt) }).ResetsAt
	near := drift
	if window := readings[0].Window; window > 0 {
		near = min(near, window/2)
	}
	period := slices.DeleteFunc(readings, func(r Reading) bool { return last.Sub(r.ResetsAt) > near })
	top := slices.MaxFunc(period, func(a, b Reading) int {
		return cmp.Or(cmp.Compare(a.Percent, b.Percent), cmp.Compare(a.Plan, b.Plan))
	})
	top.ResetsAt = last
	return top
}

// later compares what two accounts have for one limit. No reset is before any other.
func later(a, b Reading) int {
	return cmp.Or(a.Hour.Compare(b.Hour), a.ResetsAt.Compare(b.ResetsAt), cmp.Compare(a.Percent, b.Percent), cmp.Compare(a.Plan, b.Plan))
}
