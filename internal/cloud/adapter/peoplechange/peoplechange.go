// Package peoplechange gives every end of somebody's access, and the role of an admin, a
// receipt and an entry in the audit. They are in one transaction with the sign-ins, the
// links and what others write for it.
package peoplechange

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/change"
	"github.com/arafathusayn/herdsman/internal/cloud/graph"
	"github.com/arafathusayn/herdsman/internal/cloud/id"
	"github.com/arafathusayn/herdsman/internal/cloud/operation"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
	"github.com/arafathusayn/herdsman/internal/cloud/receipt"
)

// The kinds that the first admin is made with. The registry of the kinds has them.
const (
	organisation  = "organisation"
	platformAdmin = "platform_admin_of"
)

// makeFirst is the action of the first admin. A name never changes.
const makeFirst = "person.first_admin"

// ErrLastAdmin reports that the only Platform Admin was to go or to lose the role.
var ErrLastAdmin = errors.New("the last Platform Admin has to stay")

// rows is what a transaction has beside change.Tx.
type rows interface {
	people.Tx
	AddMissingNode(n graph.Node) error
	HasLink(p graph.Pair) (bool, error)
	OtherActive(p graph.Pair) (bool, error)
}

func rowsOf(t change.Things) (rows, error) {
	if r, ok := t.(rows); ok {
		return r, nil
	}
	return nil, errors.New("this transaction does not know the people")
}

// Actions are the changes of people. The store is opened with them.
func Actions() []change.Action {
	return []change.Action{
		{Name: string(people.DoEndAccess), Object: "person", Restricts: true, Apply: endSignIns},
		{Name: string(people.DoRemove), Object: "person", Restricts: true, Apply: remove},
		{Name: string(people.DoTakeBack), Object: "person", Apply: endSignIns},
		{Name: string(people.DoPurge), Object: "person", Restricts: true, Apply: purge},
		{Name: makeFirst, Object: "person", Apply: first},
		{Name: grant, Object: "person", Apply: makeAdmin},
		{Name: revoke, Object: "person", Restricts: true, Apply: endAdmin},
	}
}

// remove needs no Block of its own: a person who is saved as removed is blocked.
func remove(t change.Things, c *receipt.Change) error {
	if err := endSignIns(t, c); err != nil {
		return err
	}
	return t.EndLinks(c.IDs["person"])
}

func purge(t change.Things, c *receipt.Change) error {
	if err := endSignIns(t, c); err != nil {
		return err
	}
	found, err := t.Purge(c.IDs["person"])
	if err != nil {
		return err
	}
	c.Marks = append(c.Marks, found...)
	return t.Mark(c.Marks)
}

func endSignIns(t change.Things, c *receipt.Change) error {
	tx, err := rowsOf(t)
	if err != nil {
		return err
	}
	// The date of the change is not the time by which the sign-ins go: the store's dates
	// never go back, and with one that is far ahead a person would be locked out.
	at, err := strconv.ParseInt(c.IDs["ended"], 10, 64)
	if err != nil {
		return errors.New("the receipt does not say when the access ended")
	}
	return people.Ending{
		Action: people.Action(c.Action), Person: c.IDs["person"], Identity: identity(c),
		At: time.UnixMilli(at).UTC(), Undated: c.IDs["undated"] != "",
	}.Apply(tx)
}

func identity(c *receipt.Change) people.Identity {
	return people.Identity{Issuer: c.IDs["issuer"], Subject: c.IDs["subject"]}
}

// first is the grant of the first admin. At a sign-in it adds the right alone.
func first(t change.Things, c *receipt.Change) error {
	tx, err := rowsOf(t)
	if err != nil {
		return err
	}
	if err := addMissing(tx, c); err != nil {
		return err
	}
	inst, err := tx.Installation()
	if err != nil {
		return err
	}
	if inst.FirstAdmin == "" {
		if err := tx.SetFirstAdmin(c.IDs["person"]); err != nil {
			return err
		}
	}
	return makeAdmin(t, c)
}

// addMissing adds the person and the organisation of a role when they are not there, as in
// an older copy.
func addMissing(tx rows, c *receipt.Change) error {
	person := c.IDs["person"]
	_, known, err := tx.Person(person)
	if err != nil {
		return err
	}
	if !known {
		if err := tx.SavePerson(people.Person{ID: person, Identity: identity(c), State: people.Active, Added: time.UnixMilli(c.At).UTC()}); err != nil {
			return err
		}
	}
	return tx.AddMissingNode(graph.Node{ID: c.IDs[organisation], Kind: organisation})
}

// Port implements people.Changes and people.Admins.
type Port struct {
	joined       change.Joined
	organisation string
}

// New makes a Port. joined takes part in the transaction of the context that it gets, and
// organisation is the id of the one that the Cloud is for. It refuses a store that was
// opened without Actions.
func New(joined change.Joined, organisation string) (*Port, error) {
	for _, a := range Actions() {
		if err := joined.Has(a.Name); err != nil {
			return nil, err
		}
	}
	return &Port{joined, organisation}, id.Check(organisation)
}

// Do implements people.Changes.
func (p *Port) Do(ctx context.Context, o people.Order, e people.Ending) (people.Done, error) {
	ids := map[string]string{"person": e.Person, "issuer": e.Issuer, "subject": e.Subject, "ended": strconv.FormatInt(e.At.UnixMilli(), 10)}
	if e.Undated {
		ids["undated"] = "yes"
	}
	return p.order(ctx, o, string(e.Action), e.Person, ids)
}

// order makes one change for an order. The same order does nothing a second time.
func (p *Port) order(ctx context.Context, o people.Order, action, person string, ids map[string]string) (people.Done, error) {
	op, err := operation.New(o.Actor, o.Computer, o.ID, []byte(action+"\n"+person))
	if err != nil {
		return people.Done{}, err
	}
	done, err := p.joined.Do(ctx, op, receipt.Change{Action: action, Actor: o.Actor, Rule: o.Rule, IDs: ids})
	if errors.Is(err, operation.ErrReused) {
		err = fmt.Errorf("%w: %w", people.ErrOtherOrder, err)
	}
	return people.Done(done), err
}

// MakeFirst implements people.Admins.
func (p *Port) MakeFirst(ctx context.Context, who people.Person, _ time.Time) error {
	op, err := operation.New(who.ID, "cloud", makeFirst, []byte(who.ID))
	if err != nil {
		return err
	}
	_, err = p.joined.Do(ctx, op, receipt.Change{Action: makeFirst, Actor: who.ID, Rule: "first_admin_email", IDs: p.role(who)})
	return err
}

// MayGo implements people.Admins. Somebody who was removed does not count as an admin.
func (p *Port) MayGo(ctx context.Context, person string) error {
	return p.joined.Look(ctx, func(t change.Tx) error {
		tx, err := rowsOf(t)
		if err != nil {
			return err
		}
		is, err := tx.HasLink(graph.Pair{Kind: platformAdmin, From: person, To: p.organisation})
		if err != nil || !is {
			return err
		}
		others, err := tx.OtherActive(graph.Pair{Kind: platformAdmin, From: person, To: p.organisation})
		if err == nil && !others {
			err = ErrLastAdmin
		}
		return err
	})
}
