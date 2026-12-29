// Package decision asks the rights for the use cases of the Cloud, and is the one place
// that does. A question or a change is decided in the transaction that it is made in, for a
// sign-in that is checked there again. What was decided is in the audit before anybody hears
// of it, also when the answer was no.
package decision

import (
	"cmp"
	"context"
	"errors"

	"github.com/arafathusayn/herdsman/internal/cloud/access"
	"github.com/arafathusayn/herdsman/internal/cloud/audit"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
)

// ErrDenied is the only refusal that a caller hears of.
var ErrDenied = access.ErrDenied

// View is what each decision reads. A use case adds its own questions to it.
type View interface {
	people.View
	access.Graph
}

// Store keeps what V reads, the rights and the audit in one place.
type Store[V View] interface {
	Read(ctx context.Context, fn func(V) error) error
	// Joined reads in the transaction of a change, which the context carries.
	Joined(ctx context.Context, fn func(V) error) error
	// Record writes all of these into the audit, or none, and then calls look in the same
	// transaction. Allowed says that the rights had allowed all of it. Only then may the
	// entries about actions that take something away use the room that is kept free for
	// those, or a caller who is refused could use that up.
	Record(ctx context.Context, entries []audit.Entry, allowed bool, look func(V)) error
}

// SignIns says whether a sign-in still counts. *people.Service does.
type SignIns interface {
	Session(v people.View, who people.Subject) (people.Session, error)
	// Confirm does the same for somebody who has no session, but the token that their
	// computer sends with usage reports.
	Confirm(v people.View, who people.Subject) error
}

// Desk decides for the use cases of one view. It is safe for several requests at once.
type Desk[V View] struct {
	policy  *access.Policy
	store   Store[V]
	signIns SignIns
}

// New makes a Desk.
func New[V View](policy *access.Policy, store Store[V], signIns SignIns) (*Desk[V], error) {
	if policy == nil || store == nil || signIns == nil {
		return nil, errors.New("decision: the rights, the store and the sign-ins are needed")
	}
	return &Desk[V]{policy, store, signIns}, nil
}

// Request is one question or change while it is decided. Its guard ends with it.
type Request[V View] struct {
	*access.Guard
	View    V
	Session people.Session

	policy *access.Policy
	notes  *notes
}

// Filter gives the terms for a list or a total. In the audit the request is one about a list
// from then on, however many rows it finds.
func (r Request[V]) Filter(a access.Action) access.Filter {
	r.notes.list = true
	return r.Guard.Filter(a)
}

// ForLastAdmin says whether the last decision was no because the Cloud would have no
// Platform Admin after it. It is not for everybody to know.
func (r Request[V]) ForLastAdmin() bool { return r.policy.ForLastAdmin(r.notes.last()) }

// Read answers a question. fn opens what it reads with the guard. When Read gives an
// error, nothing that fn found may leave.
func (d *Desk[V]) Read(ctx context.Context, who people.Subject, fn func(Request[V]) error) error {
	var n notes
	err := d.store.Read(ctx, func(v V) error { return d.decide(v, who, &n, fn) })
	return d.recorded(ctx, who, n, false, "", err)
}

// Allowed decides a change. Whoever makes it calls this in the transaction that writes, with
// its context, stops at an error, and writes the rule into the audit entry of the change.
type Allowed func(context.Context) (rule string, err error)

// Change makes a change. permit asks the guard for a permit. do makes the change, and says
// whether an earlier order had made it already.
func (d *Desk[V]) Change(ctx context.Context, who people.Subject, permit func(Request[V]) error, do func(Allowed) (repeated bool, err error)) error {
	return d.ChangeAndAnswer(ctx, who, permit, nil, func(allowed Allowed, _ Answered) (bool, error) { return do(allowed) })
}

// Answered reads the answer to a change. Whoever makes the change calls it last in the same
// transaction, with its context, and stops at an error. note writes into the audit there.
type Answered func(ctx context.Context, note func(audit.Entry) error) error

// ChangeAndAnswer is Change with an answer that answer opens with the guard, as it is behind
// the change. Without the answer or its entry in the audit there is no change either: a
// caller who hears of an error can believe that nothing was done.
func (d *Desk[V]) ChangeAndAnswer(ctx context.Context, who people.Subject, permit, answer func(Request[V]) error, do func(Allowed, Answered) (repeated bool, err error)) error {
	var n, read notes
	repeated, err := do(func(ctx context.Context) (string, error) {
		read = notes{}
		err := d.store.Joined(ctx, func(v V) error { return d.decide(v, who, &n, permit) })
		return n.rule(), err
	}, func(ctx context.Context, note func(audit.Entry) error) error {
		if err := d.store.Joined(ctx, func(v V) error { return d.decide(v, who, &read, answer) }); err != nil {
			return err
		}
		for _, e := range read.lines("") {
			if err := note(e); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		n.all = append(n.all, read.all...) // Its entries went with the change.
	}
	switch {
	case err != nil:
		return d.recorded(ctx, who, n, n.allowed(), "not-done", err)
	case repeated:
		return d.recorded(ctx, who, n, n.allowed(), "done-before", nil)
	}
	return nil // The change has its own entry, in its own transaction.
}

// Report decides about a write of somebody who brings no session, but the token that their
// computer sends with usage reports. It is Change for them, with the one difference that
// only a refusal gets into the audit: a report comes every few minutes from each computer,
// and what it changed names its person already.
func (d *Desk[V]) Report(ctx context.Context, who people.Subject, permit func(*access.Guard) error, do func(allowed func(context.Context) error) error) error {
	var n notes
	err := do(func(ctx context.Context) error {
		return d.store.Joined(ctx, func(v V) error {
			n = notes{} // The transaction can be run again.
			if err := d.signIns.Confirm(v, who); err != nil {
				return err
			}
			person, _, err := v.Person(who.Person())
			if err != nil {
				return err
			}
			// It counts, so it is newer than the last end of their access.
			return d.within(v, access.Session{Person: who.Person(), SignedIn: person.Ended.UnixMilli() + 1, Channel: access.UsageToken}, &n, permit)
		})
	})
	if err == nil || !errors.Is(err, ErrDenied) {
		return err
	}
	if failed := d.store.Record(context.WithoutCancel(ctx), n.lines("not-done"), false, func(V) {}); failed != nil {
		return failed
	}
	return err
}

// decide checks the sign-in, and runs fn with a guard.
func (d *Desk[V]) decide(v V, who people.Subject, n *notes, fn func(Request[V]) error) error {
	*n = notes{} // The transaction can be run again.
	session, err := d.signIns.Session(v, who)
	if err != nil {
		return err
	}
	return d.within(v, access.Session{Person: who.Person(), SignedIn: session.SignedIn.UnixMilli(), Channel: access.Command}, n, func(g *access.Guard) error {
		return fn(Request[V]{Guard: g, View: v, Session: session, policy: d.policy, notes: n})
	})
}

// within runs fn with a guard of the rights, which does not outlive it.
func (d *Desk[V]) within(v V, session access.Session, n *notes, fn func(*access.Guard) error) error {
	g := d.policy.Within(v, session, n.take)
	defer g.End()
	return fn(g)
}

// recorded puts the decisions into the audit. When the sign-in has ended in the meantime,
// that is the answer, whatever else went wrong. When there is no entry, there is no answer
// either. A caller who does not wait is recorded too.
func (d *Desk[V]) recorded(ctx context.Context, who people.Subject, n notes, allowed bool, but string, err error) error {
	if len(n.all) == 0 {
		return err
	}
	var gone error
	failed := d.store.Record(context.WithoutCancel(ctx), n.lines(but), allowed, func(v V) { _, gone = d.signIns.Session(v, who) })
	return cmp.Or(gone, failed, err)
}
