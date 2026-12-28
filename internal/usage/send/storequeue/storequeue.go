// Package storequeue is the queue of one address in the daemon's account database.
package storequeue

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/usage"
	"github.com/arafathusayn/herdsman/internal/usage/outbox"
	"github.com/arafathusayn/herdsman/internal/usage/send"
)

// fractions are the attributes that are numbers with a fraction. JSON writes 42.0
// as 42, and an attribute must not change its type from one event to the next.
var fractions = map[string]bool{"limit.used_percent": true}

// Queue is a send.Queue.
type Queue struct {
	db store.Conn
	at store.UsageQueue
}

// New returns the queue of an address.
func New(db store.Conn, name send.Name) *Queue {
	return &Queue{db: db, at: store.UsageQueue{Org: name.Org, Endpoint: name.Endpoint}}
}

// Next implements send.Queue in one transaction. Without a person there is nothing
// to send, and what waits for one whose sign-in has ended stays. An event that cannot be read is refused, or it would hold up the others
// for good.
func (q *Queue) Next(limit int) (send.Batch, error) {
	for {
		batch, bad, err := q.read(limit)
		if err != nil || len(bad) == 0 {
			return batch, err
		}
		if err := q.Mark(bad, true); err != nil {
			return send.Batch{}, err
		}
		if len(batch.Items) > 0 {
			return batch, nil
		}
	}
}

func (q *Queue) read(limit int) (batch send.Batch, bad []send.Item, err error) {
	err = q.db.Tx(func(tx store.Conn) error {
		person, found, err := store.ReadUsagePerson(tx, q.at.Org)
		if err != nil || !found || person.Ended {
			return err
		}
		batch.Person = usage.Person{Issuer: person.Issuer, Subject: person.Subject}
		waiting, err := store.NextUsageEvents(tx, q.at, limit)
		if err != nil {
			return err
		}
		for _, w := range waiting {
			item := send.Item{Seq: w.Seq, Digest: w.Digest}
			if item.Event, err = event(w); err != nil {
				bad = append(bad, item)
				continue
			}
			batch.Items = append(batch.Items, item)
		}
		return nil
	})
	return batch, bad, err
}

func event(w store.UsageEvent) (usage.Event, error) {
	var body outbox.Body
	decoder := json.NewDecoder(bytes.NewReader(w.Body))
	decoder.UseNumber()
	if err := decoder.Decode(&body); err != nil {
		return usage.Event{}, err
	}
	for key, value := range body.Attributes {
		n, ok := value.(json.Number)
		if !ok {
			continue
		}
		var err error
		if fractions[key] || strings.ContainsAny(n.String(), ".eE") {
			body.Attributes[key], err = n.Float64()
		} else {
			body.Attributes[key], err = n.Int64()
		}
		if err != nil {
			return usage.Event{}, err
		}
	}
	return usage.Event{ID: w.ID, Name: body.Name, Time: body.Time, Attributes: body.Attributes}, nil
}

// Mark implements send.Queue.
func (q *Queue) Mark(items []send.Item, refused bool) error {
	state := store.UsageSent
	if refused {
		state = store.UsageRefused
	}
	for _, item := range items {
		if _, err := store.MarkUsageEvent(q.db, item.Seq, state, item.Digest); err != nil {
			return err
		}
	}
	return nil
}

// Waiting implements send.Queue.
func (q *Queue) Waiting() (int, error) {
	return store.CountUsageEvents(q.db, q.at)
}
