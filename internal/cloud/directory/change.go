package directory

import (
	"context"
	"errors"
	"strings"

	"github.com/arafathusayn/herdsman/internal/cloud/access"
	"github.com/arafathusayn/herdsman/internal/cloud/decision"
	"github.com/arafathusayn/herdsman/internal/cloud/id"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
)

// EndAccess signs a person out everywhere. operation is the id that the caller's computer
// made for this order, so that it can send it again.
func (d *Directory) EndAccess(ctx context.Context, who people.Subject, operation, person string) error {
	return d.change(ctx, who, operation, person, access.PersonEndAccess, access.PersonResource, d.signIns.EndAccess)
}

// Remove does the same, and refuses the person until TakeBack.
func (d *Directory) Remove(ctx context.Context, who people.Subject, operation, person string) error {
	return d.change(ctx, who, operation, person, access.PersonRemove, access.PersonResource, d.signIns.Remove)
}

// TakeBack lets a removed person sign in again.
func (d *Directory) TakeBack(ctx context.Context, who people.Subject, operation, person string) error {
	return d.change(ctx, who, operation, person, access.PersonRestore, access.PersonResource, d.signIns.TakeBack)
}

// Purge deletes what is known of a removed person.
func (d *Directory) Purge(ctx context.Context, who people.Subject, operation, person string) error {
	return d.change(ctx, who, operation, person, access.PersonPurge, access.PersonResource, d.signIns.Purge)
}

// Grant makes a person a Platform Admin.
func (d *Directory) Grant(ctx context.Context, who people.Subject, operation, person string) error {
	return d.change(ctx, who, operation, person, access.PlatformAdminGrant, access.RightsResource, d.admins.Grant)
}

// Revoke takes that role away. The last one keeps it.
func (d *Directory) Revoke(ctx context.Context, who people.Subject, operation, person string) error {
	return d.change(ctx, who, operation, person, access.PlatformAdminRevoke, access.RightsResource, d.admins.Revoke)
}

// about gives what the rights are asked about: a person, or what they may do here.
type about func(g access.Graph, person string) (access.Resource, error)

type order func(context.Context, people.Order, string) (people.Done, error)

// longest is the most letters of an id that a caller sends.
const longest = 64

func isID(text string) bool { return len(text) <= longest && id.Check(text) == nil }

func (d *Directory) change(ctx context.Context, who people.Subject, operation, person string, a access.Action, of about, do order) error {
	switch {
	case !isID(operation):
		return FieldError{Field: "operation_id"}
	case !isID(person) || !strings.HasPrefix(person, "person_"):
		return FieldError{Field: "person_id"} // It goes into the audit, so it cannot be any text.
	}
	return d.desk.Change(ctx, who, func(r request) error { return permitted(r, a, of, person) }, func(allowed decision.Allowed) (bool, error) {
		done, err := do(ctx, people.Order{Actor: who.Person(), Computer: who.Computer(), ID: operation, Allowed: allowed}, person)
		return done.Repeated, err
	})
}

// permitted decides in the transaction that writes, so nothing can come between.
func permitted(r request, a access.Action, of about, person string) error {
	res, err := of(r.View, person)
	if err != nil {
		return err
	}
	_, err = r.Permit(a, res)
	if err == nil || !r.ForLastAdmin() {
		return err
	}
	// That somebody is the last Platform Admin is a part of their rights.
	switch _, no := roleOf(r, person); {
	case no == nil:
		return ErrLastAdmin
	case errors.Is(no, access.ErrDenied):
		return err
	default:
		return no
	}
}
