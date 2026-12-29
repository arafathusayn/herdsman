// Package memory keeps the state of package people in memory, for tests and as the
// shortest description of what a store has to do.
package memory

import (
	"context"
	"crypto/rand"
	"errors"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/people"
)

// Store implements people.Store. New makes one.
type Store struct {
	mu  sync.RWMutex
	now state
}

// New makes an empty store with an epoch of its own.
func New() *Store {
	return &Store{now: state{installation: people.Installation{Epoch: rand.Text()}, key: rand.Text()}}
}

// Restore does what a restore does to the rows here: it starts another epoch.
func (s *Store) Restore(now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.now.installation.Epoch, s.now.installation.Since = rand.Text(), now
}

// Note keeps a line in the transaction that the context carries. It stands for what
// another package writes there.
func (s *Store) Note(ctx context.Context, line string) error {
	tx, ok := ctx.Value(s).(*state)
	if !ok {
		return errors.New("there is no transaction in the context")
	}
	tx.notes = append(tx.notes, line)
	return nil
}

// Notes are the lines of the transactions that went well.
func (s *Store) Notes() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return slices.Clone(s.now.notes)
}

type state struct {
	key          string // for the ids of people
	installation people.Installation
	people       map[string]people.Person
	families     map[string]people.Family
	credentials  map[people.Digest]people.Credential
	spent        map[people.Digest]time.Time
	orders       map[string]order
	notes        []string
}

// order is what was done for an order, and for whom.
type order struct {
	people.Done
	action people.Action
	person string
}

// Read implements people.Store.
func (s *Store) Read(ctx context.Context, fn func(context.Context, people.View) error) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return fn(ctx, &s.now)
}

// Restrict implements people.Store. There is always room here.
func (s *Store) Restrict(ctx context.Context, fn func(context.Context, people.Tx) error) error {
	return s.Write(ctx, fn)
}

// Do implements people.Changes. The number counts the orders.
func (s *Store) Do(ctx context.Context, o people.Order, e people.Ending) (people.Done, error) {
	tx, ok := ctx.Value(s).(*state)
	if !ok {
		return people.Done{}, errors.New("there is no transaction in the context")
	}
	name := o.Actor + "\n" + o.Computer + "\n" + o.ID
	if before, ok := tx.orders[name]; ok {
		if before.action != e.Action || before.person != e.Person {
			return people.Done{}, people.ErrOtherOrder
		}
		before.Repeated = true
		return before.Done, nil
	}
	done := people.Done{Number: int64(len(tx.orders)) + 1}
	tx.orders[name] = order{done, e.Action, e.Person}
	return done, e.Apply(tx)
}

// Write implements people.Store. It works on a copy, which is kept if all went well.
func (s *Store) Write(ctx context.Context, fn func(context.Context, people.Tx) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := state{key: s.now.key, installation: s.now.installation, people: clone(s.now.people), families: clone(s.now.families),
		credentials: clone(s.now.credentials), spent: clone(s.now.spent), orders: clone(s.now.orders), notes: slices.Clone(s.now.notes)}
	if err := fn(context.WithValue(ctx, s, &next), &next); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	s.now = next
	return nil
}

func clone[K comparable, V any](m map[K]V) map[K]V {
	if m == nil {
		return map[K]V{}
	}
	return maps.Clone(m)
}

// Size is the number of rows of each kind, except people, who stay.
func (s *Store) Size() (families, credentials, spent int) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.now.families), len(s.now.credentials), len(s.now.spent)
}

func (s *state) Installation() (people.Installation, error) { return s.installation, nil }

func (s *state) Person(id string) (people.Person, bool, error) {
	p, ok := s.people[id]
	return p, ok, nil
}

func (s *state) PersonBy(who people.Identity) (people.Person, bool, error) {
	for _, p := range s.people {
		if p.Identity == who {
			return p, true, nil
		}
	}
	return people.Person{}, false, nil
}

func (s *state) Family(id string) (people.Family, bool, error) {
	f, ok := s.families[id]
	return f, ok, nil
}

func (s *state) Credential(d people.Digest) (people.Credential, bool, error) {
	c, ok := s.credentials[d]
	return c, ok, nil
}

func (s *state) WaitingCodes(person string, now time.Time) (n int, err error) {
	for _, c := range s.credentials {
		f := s.families[c.Family]
		if c.Kind == people.MCPCode && !c.Used && now.Before(c.Expires) && f.Person == person && f.Epoch == s.installation.Epoch {
			n++
		}
	}
	return n, nil
}

func (s *state) NewPersonID(who people.Identity) string { return people.PersonID([]byte(s.key), who) }

func (s *state) SetFirstAdmin(person string) error { s.installation.FirstAdmin = person; return nil }

func (s *state) SavePerson(p people.Person) error {
	if other, ok, _ := s.PersonBy(p.Identity); ok && other.ID != p.ID {
		return errors.New("the identity belongs to another person")
	}
	s.people[p.ID] = p
	return nil
}

func (s *state) SaveFamily(f people.Family) error { s.families[f.ID] = f; return nil }

func (s *state) SaveCredential(c people.Credential) error { s.credentials[c.Digest] = c; return nil }

func (s *state) endWhere(which func(people.Family) bool) {
	maps.DeleteFunc(s.families, func(_ string, f people.Family) bool { return which(f) })
	maps.DeleteFunc(s.credentials, func(_ people.Digest, c people.Credential) bool {
		_, ok := s.families[c.Family]
		return !ok
	})
}

func (s *state) EndFamily(id string) error {
	s.endWhere(func(f people.Family) bool { return f.ID == id })
	return nil
}

func (s *state) EndFamilies(person string) error {
	s.endWhere(func(f people.Family) bool { return f.Person == person })
	return nil
}

func (s *state) EndTools(client string) error {
	s.endWhere(func(f people.Family) bool { return f.Client == client && f.Resource != "" })
	return nil
}

func (s *state) Spend(challenge people.Digest, until time.Time) (bool, error) {
	if _, ok := s.spent[challenge]; ok {
		return false, nil
	}
	s.spent[challenge] = until
	return true, nil
}

func (s *state) Forget(now time.Time) error {
	s.endWhere(func(f people.Family) bool { return !now.Before(f.Mark) })
	maps.DeleteFunc(s.credentials, func(_ people.Digest, c people.Credential) bool { return !now.Before(c.Expires) })
	maps.DeleteFunc(s.spent, func(_ people.Digest, until time.Time) bool { return !now.Before(until) })
	return nil
}
