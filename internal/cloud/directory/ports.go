package directory

import (
	"context"

	"github.com/arafathusayn/herdsman/internal/cloud/access"
	"github.com/arafathusayn/herdsman/internal/cloud/decision"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
)

// Store keeps the people, their rights and the audit in one place, so that a decision and
// what it is about are read in one transaction.
type Store = decision.Store[View]

// View reads in one transaction.
type View interface {
	decision.View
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

// Admins gives and takes the role of a Platform Admin. It asks the order whether it is
// allowed in the transaction that writes.
type Admins interface {
	Grant(ctx context.Context, o people.Order, person string) (people.Done, error)
	Revoke(ctx context.Context, o people.Order, person string) (people.Done, error)
}

// SignIns is what package people does for this one.
type SignIns interface {
	decision.SignIns
	EndAccess(ctx context.Context, o people.Order, person string) (people.Done, error)
	Remove(ctx context.Context, o people.Order, person string) (people.Done, error)
	TakeBack(ctx context.Context, o people.Order, person string) (people.Done, error)
	Purge(ctx context.Context, o people.Order, person string) (people.Done, error)
}
