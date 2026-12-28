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

// ErrUnavailable says that a page could not be made as a whole, because the
// person's rights could not be read or a decision could not be recorded. It says nothing
// about any row.
var ErrUnavailable = errors.New("cannot be answered now")

// Entry is one decision for the audit, which only Platform Admins read.
type Entry struct {
	Person  string
	Action  Action
	Type    Type
	ID      string
	Channel Channel
	Decision
}

// Recorder takes every decision for the audit, also the refusals. When it cannot, the
// answer is no. A refusal usually undoes the transaction that it was made in, so the store
// has to keep it apart from that.
type Recorder func(Entry) error

// Guard answers for one person in one transaction. It reads their rights again for every
// question, so a right that was taken away counts from that moment.
type Guard struct {
	policy  *Policy
	graph   Graph
	session Session
	audit   Recorder
	given   []Given
	ended   bool
	// failed says that the person's rights could not be read, or a decision could not be
	// recorded. From then on the guard refuses everything, so that nothing goes on behind
	// a gap.
	failed bool
}

// Within starts a guard in a transaction. The caller has checked the sign-in, and calls
// End before the transaction ends. Without a transaction or an audit the guard refuses
// everything.
//
// What the task tools have just given to this person's own keys comes with it. It counts
// for the one answer that this guard is for: each page of a list and each part of a feed
// needs a new guard, and asks the tools again. Nothing here can notice a caller who does
// not, just as with the promises of a Session.
func (p *Policy) Within(tx Graph, session Session, audit Recorder, given ...Given) *Guard {
	own := make([]Given, len(given))
	for i, one := range given {
		one.Items = maps.Clone(one.Items)
		own[i] = one
	}
	return &Guard{policy: p, graph: tx, session: session, audit: audit, given: own}
}

// End makes the guard and its filters refuse everything. A permit is for a transaction
// of its own, and ends when the rights change.
func (g *Guard) End() { g.ended = true }

func (g *Guard) works() bool {
	return g != nil && !g.ended && !g.failed && g.policy != nil && g.graph != nil && g.audit != nil
}

func (g *Guard) momentOf(session Session, given []Given) moment {
	return moment{
		ch: session.Channel, given: given,
		isLast: func(person string) (bool, error) { return isLastPlatformAdmin(g.graph, person) },
	}
}

func (g *Guard) decideFor(session Session, a Action, res Resource, given []Given) Decision {
	if !g.works() {
		return refuse("there is no transaction, or it has failed")
	}
	s, err := subjectOf(g.graph, session.Person, session.SignedIn)
	if err != nil {
		g.failed = true
		return refuse("the person could not be read")
	}
	return g.policy.decide(s, a, res, g.momentOf(session, given))
}

// decide answers for an action that reads, or for one that changes something. An action of
// the other sort is refused: a leave to send usage opens none.
func (g *Guard) decide(a Action, res Resource, reading bool) error {
	if g == nil {
		return ErrDenied
	}
	d := g.decideFor(g.session, a, res, g.given)
	if d.Allow && (g.policy.row(a).kind == reads) != reading {
		d = refuse("reading and changing are asked for in different ways")
	}
	return g.answer(a, res, d)
}

// answer records a decision and turns it into the reply. What is not recorded is refused.
func (g *Guard) answer(a Action, res Resource, d Decision) error {
	if g == nil || g.audit == nil {
		return ErrDenied
	}
	err := g.audit(Entry{Person: g.session.Person, Action: a, Type: res.Type, ID: res.ID, Channel: g.session.Channel, Decision: d})
	if err != nil {
		g.failed = true
	}
	if err != nil || !d.Allow {
		return ErrDenied
	}
	return nil
}

// Explain says what the answer for a person who signs in now would be, and by which rule.
// It takes the right to explain, because the rule can tell something about the thing. The
// tools are not asked for that person, so for a task the rule is that their own access is
// missing.
func (g *Guard) Explain(person string, a Action, res Resource, ch Channel) (Decision, error) {
	if !g.works() {
		return Decision{}, ErrDenied
	}
	rights, err := RightsResource(g.graph, person)
	if err != nil {
		return Decision{}, g.answer(RightsExplain, rights, refuse("the person could not be read"))
	}
	if err := g.decide(RightsExplain, rights, true); err != nil {
		return Decision{}, err
	}
	return g.decideFor(Session{person, neverEnds, ch}, a, res, nil), nil
}

// Permit is the leave to do one thing to one resource: to exactly this link, or this pair
// that is to be linked, or this item, each with its generation. Only a yes makes a useful
// one. A use case that changes something takes a Permit, so it cannot be called without a
// decision, and calls Check in the transaction of the change. It works once, and the zero
// Permit never.
type Permit struct {
	policy      *Policy
	session     Session
	audit       Recorder
	given       []Given
	action      Action
	res         Resource
	revision    int64
	connections map[string]int64
	used        *atomic.Bool
}

// Permit asks whether the person may do this.
func (g *Guard) Permit(a Action, res Resource) (Permit, error) {
	res = res.own()
	if err := g.decide(a, res, false); err != nil {
		return Permit{}, err
	}
	s, err := subjectOf(g.graph, g.session.Person, g.session.SignedIn)
	revision, errRevision := g.graph.Revision()
	if err != nil || errRevision != nil {
		return Permit{}, g.answer(a, res, refuse("the rights could not be read again"))
	}
	return Permit{g.policy, g.session, g.audit, g.given, a, res, revision, s.connections, new(atomic.Bool)}, nil
}

// Check says whether this is a permit for that action on that resource, made with the
// rights and the connections as they are now, and decides once more. The transaction is
// the one that writes, and now is the resource as it was just read in it. A Permit that
// was shown for something else is used up too. Something that waits does not keep a
// Permit; it asks for a new one.
func (p Permit) Check(tx Graph, a Action, now Resource) error {
	if p.policy == nil {
		return ErrDenied
	}
	g := p.policy.Within(tx, p.session, p.audit, p.given...)
	if rule := p.fails(g, a, now); rule != "" {
		return g.answer(a, now, refuse(rule))
	}
	return g.decide(a, now, false)
}

func (p Permit) fails(g *Guard, a Action, now Resource) string {
	switch {
	case p.used.Swap(true):
		return "the permit was used"
	case p.action != a || !p.res.same(now):
		return "the permit is for something else"
	case !g.works():
		return "there is no transaction"
	}
	revision, err := g.graph.Revision()
	if err != nil || revision != p.revision {
		return "the permit is of older rights"
	}
	s, err := subjectOf(g.graph, p.session.Person, p.session.SignedIn)
	if err != nil || !maps.Equal(s.connections, p.connections) {
		return "the permit is of another connection"
	}
	return ""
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

// Seal closes data that belongs to this resource. The store calls it, with the resource
// of the very row that the data came from: owner, projects, time, link and item are all
// read in this transaction. The wrong ones here open the data to the wrong person, and
// nothing after this can notice it.
func Seal[T any](v T, res Resource) Sealed[T] {
	res = res.own()
	return Sealed[T]{value: func() T { return v }, res: res}
}

// Format writes a fixed word in place of the content.
func (Sealed[T]) Format(w fmt.State, _ rune) { _, _ = io.WriteString(w, "sealed") }

// MarshalText refuses, so that sealed data cannot be sent by mistake.
func (Sealed[T]) MarshalText() ([]byte, error) { return nil, errors.New("access: sealed data") }

// Open gives the content if the person may read exactly this thing. For an action that
// changes something it gives nothing.
func Open[T any](g *Guard, a Action, s Sealed[T]) (T, error) {
	var none T
	if err := g.decide(a, s.res, true); err != nil {
		return none, err
	}
	return s.value(), nil
}

// OpenAll gives the rows of a list that the person may have. The store has filtered them
// already; this decides on each of them again. A row that is refused is left out. When
// rights could not be read or a decision could not be recorded, also before, there is no
// page but ErrUnavailable, and the guard gives no cursor any more.
func OpenAll[T any](g *Guard, a Action, rows []Sealed[T]) ([]T, error) {
	open := []T{}
	for _, row := range rows {
		if v, err := Open(g, a, row); err == nil {
			open = append(open, v)
		}
	}
	if !g.works() {
		return nil, ErrUnavailable
	}
	return open, nil
}

// Filter is the leave to count or list with these terms. Only a Guard makes a useful one.
type Filter struct {
	guard  *Guard
	action Action
	terms  Terms
}

// Filter gives the terms for a list or a total.
func (g *Guard) Filter(a Action) Filter {
	terms := g.terms(a)
	if terms.nowhere() {
		_ = g.answer(a, Resource{}, refuse("no row can be read")) // the terms refuse already
	}
	return Filter{g, a, terms}
}

func (g *Guard) terms(a Action) Terms {
	if !g.works() {
		return Terms{}
	}
	s, err := subjectOf(g.graph, g.session.Person, g.session.SignedIn)
	if err != nil {
		g.failed = true
		return Terms{}
	}
	return g.policy.terms(s, a, g.momentOf(g.session, g.given))
}

// Terms are the conditions for the query, as a copy. They end with the guard.
func (f Filter) Terms() Terms {
	if !f.guard.works() {
		return Terms{}
	}
	return f.terms.own()
}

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
	if s.from == nil || s.from.guard != g || s.from.action != a {
		return none, g.answer(a, Resource{}, refuse("not counted with this filter"))
	}
	now := g.terms(a)
	d := refuse("no row can be read")
	if !now.nothing() && now.equal(s.from.terms) {
		d = Decision{true, "only rows that can be read"}
	}
	if err := g.answer(a, Resource{}, d); err != nil {
		return none, err
	}
	return s.value(), nil
}
