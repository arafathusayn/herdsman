// Package grants is what a person decides about the AI tools that read for them: to let one
// in, to see which ones are in, and to end one. Nobody does it for somebody else. The
// sign-in that a tool gets belongs to package people.
package grants

import (
	"context"
	"errors"

	"github.com/arafathusayn/herdsman/internal/cloud/access"
	"github.com/arafathusayn/herdsman/internal/cloud/audit"
	"github.com/arafathusayn/herdsman/internal/cloud/decision"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
)

// View reads in one transaction.
type View interface {
	decision.View
	// Grants gives the sign-ins of tools that the terms let through, by their id. There can be
	// some that do not count any more.
	Grants(terms access.Terms) ([]access.Sealed[people.Family], error)
}

// Store keeps the grants in one place with the people, their rights and the audit.
type Store interface {
	decision.Store[View]
	// Note writes the entry of a change into the transaction that the context carries.
	Note(ctx context.Context, e audit.Entry) error
}

// SignIns is what package people does for this one. *people.Service does.
type SignIns interface {
	decision.SignIns
	Grant(ctx context.Context, who people.Subject, t people.Tool, challenge string, agreed func(context.Context, people.Grant) error) (people.Code, error)
	GrantOf(v people.View, family string) (people.Grant, bool, error)
	EndGrant(ctx context.Context, id string, allowed func(context.Context, people.Grant) error) error
}

// Clients knows the tools that were registered.
type Clients interface {
	// May gives an error unless this client is registered now with this address to go back to.
	// It asks in the transaction that the context carries, so no removal comes between.
	May(ctx context.Context, client, redirect string) error
}

// Grants is the use cases. It is safe for several requests at once.
type Grants struct {
	desk    *decision.Desk[View]
	store   Store
	signIns SignIns
	clients Clients
}

// New makes Grants.
func New(policy *access.Policy, store Store, signIns SignIns, clients Clients) (*Grants, error) {
	if store == nil || signIns == nil || clients == nil {
		return nil, errors.New("grants: the store, the sign-ins and the clients are needed")
	}
	desk, err := decision.New(policy, store, signIns)
	if err != nil {
		return nil, err
	}
	return &Grants{desk, store, signIns, clients}, nil
}

type request = decision.Request[View]

// Agree lets a tool in for the person who said yes, and gives the code for it. The rights,
// the client, the code and the line in the audit are one transaction.
func (g *Grants) Agree(ctx context.Context, who people.Subject, t people.Tool, challenge string) (code people.Code, err error) {
	err = g.change(ctx, who, access.MCPGrantMake, func(allowed func(context.Context, people.Grant) error) error {
		code, err = g.signIns.Grant(ctx, who, t, challenge, func(ctx context.Context, one people.Grant) error {
			if err := allowed(ctx, one); err != nil {
				return err
			}
			return g.clients.May(ctx, t.Client, t.Redirect)
		})
		return err
	})
	if err != nil {
		return people.Code{}, err
	}
	return code, nil
}

// End ends the sign-in of one tool, and nothing else. For the id of somebody else's grant and
// for one that is not there the answer is the same.
func (g *Grants) End(ctx context.Context, who people.Subject, id string) error {
	if !decision.IsID(id, "family") {
		return decision.FieldError{Field: "grant_id"} // It goes into the audit, so it cannot be any text.
	}
	return g.change(ctx, who, access.MCPGrantEnd, func(allowed func(context.Context, people.Grant) error) error {
		return g.signIns.EndGrant(ctx, id, allowed)
	})
}

// change decides about one grant in the transaction that do makes the change in, and writes
// it down there.
func (g *Grants) change(ctx context.Context, who people.Subject, a access.Action, do func(allowed func(context.Context, people.Grant) error) error) error {
	var about people.Grant
	permit := func(r request) error {
		_, err := r.Permit(a, resourceOf(about))
		return err
	}
	return g.desk.Change(ctx, who, permit, func(allowed decision.Allowed) (bool, error) {
		return false, do(func(ctx context.Context, one people.Grant) error {
			about = one
			rule, err := allowed(ctx)
			if err != nil {
				return err
			}
			return g.store.Note(ctx, audit.Entry{Actor: who.Person(), Action: string(a), Object: one.ID, Rule: rule})
		})
	})
}

// resourceOf is a grant as the rights ask for it. Of one without a person nothing is known,
// and that is refused to everybody.
func resourceOf(g people.Grant) access.Resource {
	if g.Person == "" {
		return access.Resource{Type: access.MCPGrant, ID: g.ID}
	}
	return access.MCPGrantResource(g.ID, g.Person)
}

// List gives the tools that read for a person now, and those whose code still waits.
func (g *Grants) List(ctx context.Context, who people.Subject) (out []people.Grant, err error) {
	err = g.desk.Read(ctx, who, func(r request) error {
		out = nil
		sealed, err := r.View.Grants(r.Filter(access.MCPGrantRead).Terms())
		if err != nil {
			return err
		}
		found, err := access.OpenAll(r.Guard, access.MCPGrantRead, sealed)
		if err != nil {
			return err
		}
		for _, f := range found {
			one, counts, err := g.signIns.GrantOf(r.View, f.ID)
			if err != nil {
				return err
			}
			if counts {
				out = append(out, one)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
