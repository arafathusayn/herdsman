package access

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"sync/atomic"
)

// ErrDenied is the only refusal that leaves this package. It is the same for a thing that
// does not exist and for one that the person may not have.
var ErrDenied = errors.New("not found, or not yours")

// Entry is one decision for the audit, which only Platform Admins read.
type Entry struct {
	Person  string
	Action  Action
	Type    Type
	ID      string
	Channel Channel
	Decision
}

// Guard answers for one person in one transaction. It reads their rights again for every
// question, so a right that was taken away counts from that moment.
type Guard struct {
	policy  *Policy
	graph   Graph
	session Session
	audit   func(Entry)
	given   []Given
	ended   bool
}

// Within starts a guard in a transaction. The caller has checked the sign-in, and calls
// End before the transaction ends. Each decision goes to audit.
//
// What the task tools have just given to this person's own keys comes with it. It counts
// for the one answer that this guard is for: each page of a list and each part of a feed
// needs a new guard, and asks the tools again.
func (p *Policy) Within(tx Graph, session Session, audit func(Entry), given ...Given) *Guard {
	return &Guard{policy: p, graph: tx, session: session, audit: audit, given: given}
}

// End makes the guard and its filters refuse everything. A permit is for a transaction
// of its own.
func (g *Guard) End() { g.ended = true }

func (g *Guard) momentOf(session Session, given []Given) moment {
	return moment{
		ch: session.Channel, given: given,
		isLast: func(person string) (bool, error) { return isLastPlatformAdmin(g.graph, person) },
	}
}

func (g *Guard) decideFor(session Session, a Action, res Resource, given []Given) Decision {
	if g == nil || g.ended {
		return refuse("the transaction has ended")
	}
	s, err := subjectOf(g.graph, session.Person, session.SignedIn)
	if err != nil {
		return refuse("the person could not be read")
	}
	return g.policy.decide(s, a, res, g.momentOf(session, given))
}

func (g *Guard) decide(a Action, res Resource) error {
	if g == nil {
		return ErrDenied
	}
	d := g.decideFor(g.session, a, res, g.given)
	g.record(a, res, d)
	if !d.Allow {
		return ErrDenied
	}
	return nil
}

func (g *Guard) record(a Action, res Resource, d Decision) {
	if g.audit != nil {
		g.audit(Entry{Person: g.session.Person, Action: a, Type: res.Type, ID: res.ID, Channel: g.session.Channel, Decision: d})
	}
}

// Explain says what the answer for a person who signs in now would be, and by which rule.
// It takes the right to explain, because the rule can tell something about the thing. The
// tools are not asked for that person, so for a task the rule is that their own access is
// missing.
func (g *Guard) Explain(person string, a Action, res Resource, ch Channel) (Decision, error) {
	if err := g.decide(RightsExplain, OwnedResource(Rights, person, person)); err != nil {
		return Decision{}, err
	}
	return g.decideFor(Session{person, neverEnds, ch}, a, res, nil), nil
}

// Permit is the leave to do one thing to one resource. Only a yes makes a useful one. A use
// case that changes something takes a Permit, so it cannot be called without a decision,
// and calls Check in the transaction of the change. It works once, and the zero Permit never.
type Permit struct {
	policy      *Policy
	session     Session
	audit       func(Entry)
	given       []Given
	action      Action
	res         Resource
	revision    int64
	connections map[string]int64
	used        *atomic.Bool
}

// Permit asks whether the person may do this.
func (g *Guard) Permit(a Action, res Resource) (Permit, error) {
	if err := g.decide(a, res); err != nil {
		return Permit{}, err
	}
	s, err := subjectOf(g.graph, g.session.Person, g.session.SignedIn)
	if err != nil {
		return Permit{}, ErrDenied
	}
	revision, err := g.graph.Revision()
	if err != nil {
		return Permit{}, ErrDenied
	}
	return Permit{g.policy, g.session, g.audit, g.given, a, res, revision, s.connections, new(atomic.Bool)}, nil
}

// Check says whether this is a permit for that action on that resource, made with the
// rights and the connections as they are now, and decides once more. The transaction is
// the one that writes. Something that waits does not keep a Permit; it asks for a new one.
func (p Permit) Check(tx Graph, a Action, t Type, id string) error {
	if p.policy == nil || p.action != a || p.res.Type != t || p.res.ID != id || p.used.Swap(true) {
		return ErrDenied
	}
	g := p.policy.Within(tx, p.session, p.audit, p.given...)
	revision, err := tx.Revision()
	if err != nil || revision != p.revision {
		g.record(a, p.res, refuse("the permit is of older rights"))
		return ErrDenied
	}
	s, err := subjectOf(tx, p.session.Person, p.session.SignedIn)
	if err != nil || !maps.Equal(s.connections, p.connections) {
		g.record(a, p.res, refuse("the permit is of another connection"))
		return ErrDenied
	}
	return g.decide(a, p.res)
}

// Sealed is data that nobody has asked a Guard about yet. A store returns nothing else, so
// a use case has to open it. It does not show its content when it is printed or encoded.
// The zero value is what a store returns for something that does not exist.
type Sealed[T any] struct {
	// value is behind a function, so that no printer or encoder can reach it.
	value func() T
	res   Resource
	from  *Filter
}

// Seal closes data that belongs to this resource.
func Seal[T any](v T, res Resource) Sealed[T] {
	return Sealed[T]{value: func() T { return v }, res: res}
}

// Format writes a fixed word in place of the content.
func (Sealed[T]) Format(w fmt.State, _ rune) { _, _ = io.WriteString(w, "sealed") }

// MarshalText refuses, so that sealed data cannot be sent by mistake.
func (Sealed[T]) MarshalText() ([]byte, error) { return nil, errors.New("access: sealed data") }

// Open gives the content if the person may do this with exactly this thing.
func Open[T any](g *Guard, a Action, s Sealed[T]) (T, error) {
	var none T
	if err := g.decide(a, s.res); err != nil {
		return none, err
	}
	return s.value(), nil
}

// OpenAll gives the rows of a list that the person may have. The store has filtered them
// already; this decides on each of them again.
func OpenAll[T any](g *Guard, a Action, rows []Sealed[T]) []T {
	open := []T{}
	for _, row := range rows {
		if v, err := Open(g, a, row); err == nil {
			open = append(open, v)
		}
	}
	return open
}

// Filter is the leave to count or list with these terms. Only a Guard makes a useful one.
type Filter struct {
	guard  *Guard
	action Action
	terms  Terms
}

// Filter gives the terms for a list or a total.
func (g *Guard) Filter(a Action) Filter {
	return Filter{g, a, g.terms(a)}
}

func (g *Guard) terms(a Action) Terms {
	if g == nil || g.ended {
		return Terms{}
	}
	s, err := subjectOf(g.graph, g.session.Person, g.session.SignedIn)
	if err != nil {
		return Terms{}
	}
	return g.policy.terms(s, a, g.momentOf(g.session, g.given))
}

// Terms are the conditions for the query.
func (f Filter) Terms() Terms { return f.terms }

// SealTotal closes a number that was counted with this filter. It belongs to no single
// thing, so Open refuses it.
func SealTotal[T any](v T, f Filter) Sealed[T] {
	return Sealed[T]{value: func() T { return v }, from: &f}
}

// OpenTotal gives a total that was counted with this guard's own filter for this action.
// So a total covers only rows that the person could read one by one, and says no more than
// they do.
func OpenTotal[T any](g *Guard, a Action, s Sealed[T]) (T, error) {
	var none T
	if g == nil || s.from == nil || s.from.guard != g || s.from.action != a {
		return none, ErrDenied
	}
	now := g.terms(a)
	d := refuse("no row can be read")
	if !now.nothing() && now.equal(s.from.terms) {
		d = Decision{true, "only rows that can be read"}
	}
	g.record(a, Resource{}, d)
	if !d.Allow {
		return none, ErrDenied
	}
	return s.value(), nil
}
