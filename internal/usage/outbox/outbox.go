// Package outbox keeps the usage events that wait in the daemon's account
// database.
package outbox

import (
	"encoding/json"
	"slices"
	"time"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/usage"
)

// Outbox is a usage.Outbox of one organisation in the account database.
type Outbox struct {
	db        store.Conn
	org       string
	endpoints func() []string
}

// New returns the outbox of an organisation. endpoints gives its addresses at that
// moment. Each one gets every event, in a queue of its own.
func New(db store.Conn, org string, endpoints func() []string) *Outbox {
	return &Outbox{db: db, org: org, endpoints: endpoints}
}

// Body is an event as the outbox has it.
type Body struct {
	Name       string         `json:"name"`
	Time       time.Time      `json:"time"`
	Attributes map[string]any `json:"attributes"`
}

// Deliver implements usage.Outbox in one transaction.
func (o *Outbox) Deliver(service string, build func(who usage.Person, personal bool) []usage.Event) error {
	return o.db.Tx(func(tx store.Conn) error {
		person, found, err := store.ReadUsagePerson(tx, o.org)
		if err != nil || !found {
			return err
		}
		on, err := store.UsagePersonal(tx, o.org)
		if err != nil {
			return err
		}
		endpoints := o.endpoints()
		for _, e := range build(usage.Person{Issuer: person.Issuer, Subject: person.Subject}, slices.Contains(on, service)) {
			body, err := json.Marshal(Body{Name: e.Name, Time: e.Time.UTC(), Attributes: e.Attributes})
			if err != nil {
				return err
			}
			for _, endpoint := range endpoints {
				if err := store.PutUsageEventIn(tx, store.UsageQueue{Org: o.org, Endpoint: endpoint}, e.ID, body); err != nil {
					return err
				}
			}
		}
		return nil
	})
}
