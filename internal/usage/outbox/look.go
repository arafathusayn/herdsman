package outbox

import (
	"encoding/json"
	"time"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/usage"
)

// SetPersonal switches the reports about the person's own account at a service on
// or off. Off also deletes the ones that wait, because nobody wants them sent any
// more.
func (o *Outbox) SetPersonal(service string, on bool) error {
	return o.db.Tx(func(tx store.Conn) error {
		if err := store.SetUsagePersonalIn(tx, o.org, service, on); err != nil || on {
			return err
		}
		return store.DropUsageEventsIn(tx, o.org, func(raw []byte) bool {
			var b Body
			return json.Unmarshal(raw, &b) == nil && b.Name == usage.EventTokens && b.Attributes["service"] == service
		})
	})
}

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

// recent is how many events Readings looks at.
const recent = 2000

// Readings returns the last percentage of each limit in the reports, sent or not.
// A limit that has begun anew since then is left out.
func (o *Outbox) Readings(now time.Time) ([]Reading, error) {
	events, err := store.LatestUsageEvents(o.db, o.org, recent)
	if err != nil {
		return nil, err
	}
	type limit struct {
		service, name string
		window        time.Duration
	}
	var out []Reading
	seen := map[limit]bool{}
	for _, e := range events {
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
		if json.Unmarshal(e.Body, &b) != nil || b.Name != usage.EventLimit || b.Attributes.Percent == nil {
			continue
		}
		a := b.Attributes
		r := Reading{Service: a.Service, Plan: a.Plan, Limit: a.Name, Window: time.Duration(a.Seconds) * time.Second, Percent: *a.Percent, ResetsAt: a.Resets, Hour: b.Time}
		key := limit{r.Service, r.Limit, r.Window}
		if seen[key] {
			continue
		}
		seen[key] = true
		if r.ResetsAt.IsZero() || r.ResetsAt.After(now) {
			out = append(out, r)
		}
	}
	return out, nil
}
