package outbox

import (
	"encoding/json"
	"time"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
)

// WaitingSince returns a time by which the oldest report that waits for an address was
// there, and the zero time when none waits. A report has the time of what it is about
// and not of when it was made: the start of an hour, or of a day. So the end of that
// hour or day counts, and nothing seems to wait longer than it does.
func (o *Outbox) WaitingSince(endpoint string) (time.Time, error) {
	first, err := store.NextUsageEvents(o.db, store.UsageQueue{Org: o.org, Endpoint: endpoint}, 1)
	if err != nil || len(first) == 0 {
		return time.Time{}, err
	}
	var body struct {
		Time time.Time `json:"time"`
	}
	if json.Unmarshal(first[0].Body, &body) != nil || body.Time.IsZero() {
		return time.Time{}, nil // The sender refuses it.
	}
	at := body.Time.UTC()
	switch {
	case at.Equal(at.Truncate(24 * time.Hour)):
		at = at.Add(24 * time.Hour)
	case at.Equal(at.Truncate(time.Hour)):
		at = at.Add(time.Hour)
	}
	return at, nil
}
