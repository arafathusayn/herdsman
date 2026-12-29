// Package directory answers for the people of a Cloud: who asks, who is here, and what an
// admin does about somebody. Each answer and each change is asked of the rights in the
// transaction that it is made in, and it is in the audit before anybody hears of it.
package directory

import (
	"context"
	"crypto/rand"
	"errors"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/access"
	"github.com/arafathusayn/herdsman/internal/cloud/decision"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
)

var (
	// ErrListChanged says that a list has to start again.
	ErrListChanged = errors.New("the list has changed since")
	// ErrLastAdmin refuses what would leave the Cloud without a Platform Admin. Only
	// somebody who may read that person's rights gets it.
	ErrLastAdmin = errors.New("the last Platform Admin has to stay")
)

// FieldError is a request that can never be right, because of this field. It does not
// repeat what was in it.
type FieldError struct{ Field string }

func (e FieldError) Error() string { return e.Field + " is not right" }

// Directory is the use cases. It is safe for several requests at once.
type Directory struct {
	desk    *decision.Desk[View]
	signIns SignIns
	admins  Admins
	cursors *access.Cursors
}

// New makes a Directory. A list that began before does not go on after a restart, because
// the key of its marks is made here and stored nowhere.
func New(ctx context.Context, policy *access.Policy, store Store, signIns SignIns, admins Admins) (*Directory, error) {
	if admins == nil {
		return nil, errors.New("directory: nobody gives the role of an admin")
	}
	desk, err := decision.New(policy, store, signIns)
	if err != nil {
		return nil, err
	}
	var inst people.Installation
	if err := store.Read(ctx, func(v View) (err error) { inst, err = v.Installation(); return err }); err != nil {
		return nil, err
	}
	var key [32]byte
	_, _ = rand.Read(key[:]) // It never fails.
	cursors, err := access.NewCursors(key, inst.Epoch)
	if err != nil {
		return nil, err
	}
	return &Directory{desk, signIns, admins, cursors}, nil
}

type request = decision.Request[View]

// personOf gives somebody whom the caller may read.
func personOf(r request, id string) (people.Person, error) {
	p, _, err := r.View.Person(id)
	if err != nil {
		return people.Person{}, err
	}
	res, err := access.PersonResource(r.View, id)
	if err != nil {
		return people.Person{}, err
	}
	return access.Open(r.Guard, access.PersonRead, access.Seal(p, res))
}

// roleOf gives what somebody is here, if the caller may read that.
func roleOf(r request, id string) (Role, error) {
	sealed, err := r.View.Role(id)
	if err != nil {
		return Role{}, err
	}
	return access.Open(r.Guard, access.RightsRead, sealed)
}

// Me is what somebody hears about themselves.
type Me struct {
	people.Person
	PlatformAdmin bool
	// Ends is when they have to sign in again. Now is the time here.
	Ends, Now time.Time
}

// WhoAmI says who is signed in.
func (d *Directory) WhoAmI(ctx context.Context, who people.Subject) (Me, error) {
	var out Me
	err := d.desk.Read(ctx, who, func(r request) error {
		person, err := personOf(r, who.Person())
		if err != nil {
			return err
		}
		role, err := roleOf(r, person.ID)
		out = Me{person, role.PlatformAdmin, r.Session.Ends, r.Session.Now}
		return err
	})
	if err != nil {
		return Me{}, err
	}
	return out, nil
}
