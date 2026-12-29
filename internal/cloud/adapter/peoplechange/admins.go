package peoplechange

import (
	"context"
	"errors"

	"github.com/arafathusayn/herdsman/internal/cloud/change"
	"github.com/arafathusayn/herdsman/internal/cloud/graph"
	"github.com/arafathusayn/herdsman/internal/cloud/id"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
	"github.com/arafathusayn/herdsman/internal/cloud/receipt"
)

// The actions on the role of a Platform Admin. A name never changes.
const (
	grant  = "platform_admin.grant"
	revoke = "platform_admin.revoke"
)

// Admins gives and takes the role of a Platform Admin, each time in a transaction of its
// own with a receipt.
type Admins struct {
	store people.Store
	port  *Port
}

// NewAdmins makes Admins. port has to be of the same store.
func NewAdmins(store people.Store, port *Port) (*Admins, error) {
	if store == nil || port == nil {
		return nil, errors.New("peoplechange: the store or its port is missing")
	}
	return &Admins{store, port}, nil
}

// Grant makes a person who is here a Platform Admin. For somebody who is one already it
// changes nothing, and has its receipt all the same: an order that comes again after the
// role was taken away must not give it back.
func (a *Admins) Grant(ctx context.Context, o people.Order, person string) (people.Done, error) {
	return a.do(ctx, a.store.Write, o, grant, person, func(ctx context.Context, p people.Person) error {
		if p.State != people.Active {
			return people.ErrNoPerson // The role would wait for their return.
		}
		return nil
	})
}

// Revoke takes the role away, also when there is no room for anything new. The last one
// keeps it. Whoever has none is left as they are.
func (a *Admins) Revoke(ctx context.Context, o people.Order, person string) (people.Done, error) {
	return a.do(ctx, a.store.Restrict, o, revoke, person, func(ctx context.Context, _ people.Person) error {
		return a.port.MayGo(ctx, person)
	})
}

type write func(context.Context, func(context.Context, people.Tx) error) error

func (a *Admins) do(ctx context.Context, in write, o people.Order, action, person string, may func(context.Context, people.Person) error) (people.Done, error) {
	if o.Allowed == nil {
		return people.Done{}, errors.New("peoplechange: nobody says that this order is allowed")
	}
	var done people.Done
	err := in(ctx, func(ctx context.Context, tx people.Tx) (err error) {
		if o.Rule, err = o.Allowed(ctx); err != nil {
			return err
		}
		p, known, err := tx.Person(person)
		switch {
		case err != nil:
			return err
		case !known:
			return people.ErrNoPerson
		}
		if err := may(ctx, p); err != nil {
			return err
		}
		done, err = a.port.order(ctx, o, action, person, a.port.role(p))
		return err
	})
	if err != nil {
		return people.Done{}, err
	}
	return done, nil
}

// role has everything that makes somebody an admin, also in a copy of the store from before
// they came.
func (p *Port) role(who people.Person) map[string]string {
	return map[string]string{"person": who.ID, "issuer": who.Issuer, "subject": who.Subject, organisation: p.organisation, "link": id.New("link")}
}

func pairOf(c *receipt.Change) graph.Pair {
	return graph.Pair{Kind: platformAdmin, From: c.IDs["person"], To: c.IDs[organisation]}
}

func makeAdmin(t change.Things, c *receipt.Change) error {
	tx, err := rowsOf(t)
	if err != nil {
		return err
	}
	if err := addMissing(tx, c); err != nil {
		return err
	}
	is, err := tx.HasLink(pairOf(c))
	if err != nil || is {
		return err
	}
	return t.AddLink(c.IDs["link"], pairOf(c))
}

func endAdmin(t change.Things, c *receipt.Change) error {
	tx, err := rowsOf(t)
	if err != nil {
		return err
	}
	is, err := tx.HasLink(pairOf(c))
	if err != nil || !is {
		return err
	}
	return t.EndLink(pairOf(c))
}
