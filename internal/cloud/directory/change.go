package directory

import (
	"context"
	"errors"
	"strings"

	"github.com/arafathusayn/herdsman/internal/cloud/access"
	"github.com/arafathusayn/herdsman/internal/cloud/id"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
)

// EndAccess signs a person out everywhere. operation is the id that the caller's computer
// made for this order, so that it can send it again.
func (d *Directory) EndAccess(ctx context.Context, who people.Subject, operation, person string) error {
	return d.change(ctx, who, operation, person, access.PersonEndAccess, d.signIns.EndAccess)
}

// Remove does the same, and refuses the person until TakeBack.
func (d *Directory) Remove(ctx context.Context, who people.Subject, operation, person string) error {
	return d.change(ctx, who, operation, person, access.PersonRemove, d.signIns.Remove)
}

// TakeBack lets a removed person sign in again.
func (d *Directory) TakeBack(ctx context.Context, who people.Subject, operation, person string) error {
	return d.change(ctx, who, operation, person, access.PersonRestore, d.signIns.TakeBack)
}

// Purge deletes what is known of a removed person.
func (d *Directory) Purge(ctx context.Context, who people.Subject, operation, person string) error {
	return d.change(ctx, who, operation, person, access.PersonPurge, d.signIns.Purge)
}

type order func(context.Context, people.Order, string) (people.Done, error)

// longest is the most letters of an id that a caller sends.
const longest = 64

func isID(text string) bool { return len(text) <= longest && id.Check(text) == nil }

func (d *Directory) change(ctx context.Context, who people.Subject, operation, person string, a access.Action, do order) error {
	switch {
	case !isID(operation):
		return FieldError{"operation_id"}
	case !isID(person) || !strings.HasPrefix(person, "person_"):
		return FieldError{"person_id"} // It goes into the audit, so it cannot be any text.
	}
	var n notes
	done, err := do(ctx, people.Order{
		Actor: who.Person(), Computer: who.Computer(), ID: operation,
		Allowed: func(ctx context.Context) (rule string, err error) {
			err = d.store.Joined(ctx, func(v View) error {
				return d.decide(v, who, &n, func(r request) error { return d.permitted(r, a, person, &n) })
			})
			return n.rule(), err
		},
	}, person)
	switch {
	case err != nil:
		return d.recorded(ctx, who, n, "not-done", err)
	case done.Repeated:
		return d.recorded(ctx, who, n, "done-before", nil)
	}
	return nil // The change has its own entry, in its own transaction.
}

// permitted decides in the transaction that writes, so nothing can come between.
func (d *Directory) permitted(r request, a access.Action, person string, n *notes) error {
	res, err := access.PersonResource(r, person)
	if err != nil {
		return err
	}
	_, err = r.Permit(a, res)
	if err == nil || !d.policy.ForLastAdmin(n.last()) {
		return err
	}
	// That somebody is the last Platform Admin is a part of their rights.
	switch _, no := r.role(person); {
	case no == nil:
		return ErrLastAdmin
	case errors.Is(no, access.ErrDenied):
		return err
	default:
		return no
	}
}
