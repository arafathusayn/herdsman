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
	policy  *access.Policy
	store   Store
	signIns SignIns
	cursors *access.Cursors
}

// New makes a Directory. A list that began before does not go on after a restart, because
// the key of its marks is made here and stored nowhere.
func New(ctx context.Context, policy *access.Policy, store Store, signIns SignIns) (*Directory, error) {
	if policy == nil || store == nil || signIns == nil {
		return nil, errors.New("directory: the rights, the store and the sign-ins are needed")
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
	return &Directory{policy, store, signIns, cursors}, nil
}

// request is one question or order while it is decided.
type request struct {
	View
	*access.Guard
	session people.Session
}

// decide asks who this is, and runs fn with a guard that ends with the transaction.
func (d *Directory) decide(v View, who people.Subject, n *notes, fn func(request) error) error {
	n.all = nil // The transaction can be run again.
	session, err := d.signIns.Session(v, who)
	if err != nil {
		return err
	}
	g := d.policy.Within(v, access.Session{Person: who.Person(), SignedIn: session.SignedIn.UnixMilli(), Channel: access.Command}, n.take)
	defer g.End()
	return fn(request{v, g, session})
}

// person gives somebody whom the caller may read.
func (r request) person(id string) (people.Person, error) {
	p, _, err := r.Person(id)
	if err != nil {
		return people.Person{}, err
	}
	res, err := access.PersonResource(r, id)
	if err != nil {
		return people.Person{}, err
	}
	return access.Open(r.Guard, access.PersonRead, access.Seal(p, res))
}

// role gives what somebody is here, if the caller may read that.
func (r request) role(id string) (Role, error) {
	sealed, err := r.Role(id)
	if err != nil {
		return Role{}, err
	}
	return access.Open(r.Guard, access.RightsRead, sealed)
}

// read runs a question and records what was decided.
func (d *Directory) read(ctx context.Context, who people.Subject, fn func(request) error) error {
	var n notes
	err := d.store.Read(ctx, func(v View) error { return d.decide(v, who, &n, fn) })
	return d.recorded(ctx, who, n, "", err)
}

// recorded puts the decisions into the audit. When that fails, or when the sign-in has
// ended in the meantime, there is no answer. A caller who does not wait is recorded too.
func (d *Directory) recorded(ctx context.Context, who people.Subject, n notes, but string, err error) error {
	if len(n.all) == 0 {
		return err
	}
	var gone error
	if failed := d.store.Record(context.WithoutCancel(ctx), n.lines(but), func(v View) { _, gone = d.signIns.Session(v, who) }); failed != nil {
		return failed
	}
	if err != nil {
		return err
	}
	return gone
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
	err := d.read(ctx, who, func(r request) error {
		person, err := r.person(who.Person())
		if err != nil {
			return err
		}
		role, err := r.role(person.ID)
		out = Me{person, role.PlatformAdmin, r.session.Ends, r.session.Now}
		return err
	})
	if err != nil {
		return Me{}, err
	}
	return out, nil
}
