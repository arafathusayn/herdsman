// Package outbox keeps the usage events that wait in the daemon's account
// database.
package outbox

import (
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/usage"
)

// Outbox is a usage.Outbox of one organisation in the account database.
type Outbox struct {
	db     store.Conn
	org    string
	behind func() bool // see Changes; nil is never
}

// New returns the outbox of an organisation. Each of its addresses gets every
// event, in a queue of its own.
func New(db store.Conn, org string) *Outbox { return &Outbox{db: db, org: org} }

// Follow makes what waits fit other rules. An address that is not in them loses
// its queue, and an event about a service that is not in them, or about an account
// with another owner now, is not sent. It needs a transaction that is open.
func (o *Outbox) Follow(rules usage.Rules) error {
	return store.KeepUsageEventsIn(o.db, o.org, rules.Endpoints, func(about string) bool { return rules.Allow(strings.Fields(about)) }, rules.Keeps)
}

// Body is an event as the outbox has it.
type Body struct {
	Name       string         `json:"name"`
	Time       time.Time      `json:"time"`
	Attributes map[string]any `json:"attributes"`
}

// replaces asks about the body that is there. One that cannot be read gives way.
func replaces(e usage.Event) func(held []byte) bool {
	return func(held []byte) bool {
		var b Body
		return json.Unmarshal(held, &b) != nil || e.Replaces(usage.Event{Name: b.Name, Time: b.Time, Attributes: b.Attributes})
	}
}

// Binding implements usage.Outbox.
func (o *Outbox) Binding(rules usage.Rules, service string) (by usage.Binding, err error) {
	err = o.db.Tx(func(tx store.Conn) error {
		by, _, err = o.binding(tx, rules, service)
		return err
	})
	return by, err
}

// binding also returns the addresses that the personal events may go to.
func (o *Outbox) binding(tx store.Conn, rules usage.Rules, service string) (by usage.Binding, agreed []string, err error) {
	person, found, err := store.ReadUsagePerson(tx, o.org)
	if err != nil || !found || person.Ended {
		return by, nil, err
	}
	yes, _, err := consents{tx, o.org}.Consent(service)
	if err != nil {
		return by, nil, err
	}
	by.Person = usage.Person{Issuer: person.Issuer, Subject: person.Subject, SignIn: person.SignIn}
	if agreed = yes.Reaches(person.SignIn, rules.Endpoints); len(agreed) > 0 {
		by.Series = yes.Series
	}
	return by, agreed, nil
}

// Deliver implements usage.Outbox in one transaction.
func (o *Outbox) Deliver(rules usage.Rules, h usage.Handover) (taken bool, err error) {
	if o.behind != nil && o.behind() {
		return false, errBehind
	}
	err = o.db.Tx(func(tx store.Conn) error {
		by, agreed, err := o.binding(tx, rules, h.Service)
		switch {
		case err != nil:
			return err
		case by == usage.Binding{}:
			return usage.ErrNoSignIn
		case !by.Person.Same(h.Binding.Person):
			return nil
		}
		taken = true
		for _, e := range h.Events {
			if e.Personal && by != h.Binding {
				taken = false
				continue
			}
			body, err := json.Marshal(Body{Name: e.Name, Time: e.Time.UTC(), Attributes: e.Attributes})
			if err != nil {
				return err
			}
			row := store.NewUsageEvent{ID: e.ID, About: strings.Join(e.About, " "), Service: e.Service, Personal: e.Personal, Body: body, Replaces: replaces(e)}
			to := rules.Endpoints
			if e.Personal {
				to = agreed
			}
			for _, endpoint := range to {
				if !slices.Contains(e.To, endpoint) {
					continue
				}
				if err := store.PutUsageEventIn(tx, store.UsageQueue{Org: o.org, Endpoint: endpoint}, row); err != nil {
					return err
				}
			}
		}
		return nil
	})
	return taken && err == nil, err
}
