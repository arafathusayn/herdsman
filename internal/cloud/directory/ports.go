package directory

import (
	"context"

	"github.com/arafathusayn/herdsman/internal/cloud/access"
	"github.com/arafathusayn/herdsman/internal/cloud/audit"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
)

// Store keeps the people, their rights and the audit in one place, so that a decision and
// what it is about are read in one transaction.
type Store interface {
	Read(ctx context.Context, fn func(View) error) error
	// Joined reads in the transaction of a change of people, which the context carries.
	Joined(ctx context.Context, fn func(View) error) error
	// Record writes all of these into the audit, or none, and then calls look in the same
	// transaction.
	Record(ctx context.Context, entries []audit.Entry, look func(View)) error
}

// View reads in one transaction.
type View interface {
	people.View
	access.Graph
	// People gives the people whom the terms let through, by their id, from the one after
	// this one on. It gives as many as limit, or all that there are.
	People(terms access.Terms, after string, limit int) ([]access.Sealed[people.Person], error)
	// Role gives what a person is here. It is closed for whoever may not read
	// that person's rights.
	Role(person string) (access.Sealed[Role], error)
}

// Role is what somebody is in the whole Cloud.
type Role struct {
	Person        string
	PlatformAdmin bool
}

// SignIns is what package people does for this one.
type SignIns interface {
	Session(v people.View, who people.Subject) (people.Session, error)
	EndAccess(ctx context.Context, o people.Order, person string) (people.Done, error)
	Remove(ctx context.Context, o people.Order, person string) (people.Done, error)
	TakeBack(ctx context.Context, o people.Order, person string) (people.Done, error)
	Purge(ctx context.Context, o people.Order, person string) (people.Done, error)
}
