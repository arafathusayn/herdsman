// Package change makes the changes that must not be lost: of rights, and ends, removals and
// purges. Each one is a transaction with its audit entry and its receipt. An action works
// from nothing but its receipt's content, so that it can be done again from a receipt.
package change

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"

	"github.com/arafathusayn/herdsman/internal/cloud/audit"
	"github.com/arafathusayn/herdsman/internal/cloud/graph"
	"github.com/arafathusayn/herdsman/internal/cloud/operation"
	"github.com/arafathusayn/herdsman/internal/cloud/receipt"
)

// ErrUnknownAction reports an action that this program does not have.
var ErrUnknownAction = errors.New("unknown action")

// Things is what an action can change. It takes no dates: all gets that of the transaction.
type Things interface {
	AddLink(id string, p graph.Pair) error
	EndLink(p graph.Pair) error
	// EndLinks ends every live link from and to a node.
	EndLinks(node string) error
	// Block keeps the person whom an identity provider knows by this name out for good.
	Block(issuer, subject string) error
	// Purge deletes what the register of tables names for a person, and returns the ids
	// that task tools have for it.
	Purge(person string) ([]receipt.Mark, error)
	// Mark refuses these things of task tools from now on.
	Mark(marks []receipt.Mark) error
}

// Begin is the action of the first receipt of each installation. Nobody can ask for it. It
// binds the key for receipts to the installation.
const Begin = "installation.begin"

// Tx is one transaction.
type Tx interface {
	Things
	// At is the date of everything that this transaction writes, in milliseconds since
	// 1970. It is later than any date before it, also while the clock is behind.
	At() int64
	operation.Log
	// Note and AddReceipt put the date of the transaction in place of the one that they get.
	Note(e audit.Entry) error
	// AddReceipt gives c the next number.
	AddReceipt(c receipt.Change) (receipt.Receipt, error)
}

// Store runs a change in one transaction. One that restricts may use the space that is
// kept free for it.
type Store interface {
	Change(ctx context.Context, restricts bool, fn func(Tx) error) error
}

// Action is a kind of change.
type Action struct {
	Name string
	// Object names the id that the audit shows.
	Object string
	// Restricts is true for an action that takes something away, and so must work when
	// the disk is full.
	Restricts bool
	// Apply does it. It may add marks to the change, whose At is the date of all.
	Apply func(t Things, c *receipt.Change) error
}

// Actions are the kinds of changes that a program knows. They never change.
type Actions struct{ byName map[string]Action }

// New returns the actions on links together with those that the domains bring. It refuses a
// name that is there twice, because receipts of it exist.
func New(more ...Action) (Actions, error) {
	all := Actions{map[string]Action{}}
	for _, a := range append([]Action{
		{
			Name: "link.add", Object: "to",
			Apply: func(t Things, c *receipt.Change) error { return t.AddLink(c.IDs["link"], pair(*c)) },
		},
		{
			Name: "link.end", Object: "to", Restricts: true,
			Apply: func(t Things, c *receipt.Change) error { return t.EndLink(pair(*c)) },
		},
	}, more...) {
		if a.Name == "" || a.Name == Begin || a.Apply == nil || all.has(a.Name) {
			return Actions{}, fmt.Errorf("action %q is empty or exists", a.Name)
		}
		all.byName[a.Name] = a
	}
	return all, nil
}

func (a Actions) has(name string) bool { _, ok := a.byName[name]; return ok }

// Has reports ErrUnknownAction for a name that is not there.
func (a Actions) Has(names ...string) error {
	for _, name := range names {
		if !a.has(name) {
			return fmt.Errorf("%w: %q", ErrUnknownAction, name)
		}
	}
	return nil
}

// Restrict says whether each of these is an action that takes something away.
func (a Actions) Restrict(names ...string) bool {
	return len(names) > 0 && !slices.ContainsFunc(names, func(name string) bool { return !a.byName[name].Restricts })
}

// Changes makes changes in a store with the actions that it was opened with. Do is the only
// way to one, so that none is without its receipt.
type Changes struct {
	store   Store
	actions Actions
}

// In gives the changes that these actions make in a store.
func (a Actions) In(store Store) Changes { return Changes{store, a} }

// Has reports ErrUnknownAction for a name that is not there.
func (s Changes) Has(names ...string) error { return s.actions.Has(names...) }

// Joined are the changes for the port of a domain. They take part in a transaction of its
// store, and Look lets the port ask that transaction something.
type Joined struct{ Changes }

// JoinedIn gives the changes for the port of a domain. store finds the transaction in the
// context.
func (a Actions) JoinedIn(store Store) Joined { return Joined{a.In(store)} }

// Look runs fn in the transaction that the context carries.
func (s Joined) Look(ctx context.Context, fn func(Tx) error) error {
	return s.store.Change(ctx, false, fn)
}

func pair(c receipt.Change) graph.Pair {
	return graph.Pair{Kind: c.IDs["kind"], From: c.IDs["from"], To: c.IDs["to"]}
}

// Result says what became of a change that is in force.
type Result struct {
	Number int64
	// Repeated is true when an earlier request had made the change.
	Repeated bool
}

// Do makes the change c, which op asks for, with its audit entry and its receipt. The
// store gives it its date.
func (s Changes) Do(ctx context.Context, op operation.Operation, c receipt.Change) (Result, error) {
	if err := s.Has(c.Action); err != nil {
		return Result{}, err
	}
	action := s.actions.byName[c.Action]
	var result Result
	err := s.store.Change(ctx, action.Restricts, func(tx Tx) error {
		c := c
		c.At = tx.At()
		asked := receipt.Request(op)
		c.Request = &asked
		c.Marks = append([]receipt.Mark(nil), c.Marks...)
		ids, repeated, err := operation.Once(tx, op, func() ([]string, error) {
			if err := action.do(tx, &c); err != nil {
				return nil, err
			}
			r, err := tx.AddReceipt(c)
			return []string{strconv.FormatInt(r.Number, 10)}, err
		})
		if err != nil {
			return err
		}
		number, err := NumberOf(ids)
		result = Result{Number: number, Repeated: repeated}
		return err
	})
	if err != nil {
		return Result{}, err
	}
	return result, nil
}

// NumberOf gives the number of the receipt from the stored results of an operation.
func NumberOf(results []string) (int64, error) {
	if len(results) != 1 {
		return 0, fmt.Errorf("the operation has %d results, want 1", len(results))
	}
	return strconv.ParseInt(results[0], 10, 64)
}

func (a Action) do(tx Tx, c *receipt.Change) error {
	if err := a.Apply(tx, c); err != nil {
		return err
	}
	return tx.Note(audit.Entry{Actor: c.Actor, Action: c.Action, Object: c.IDs[a.Object], Rule: c.Rule})
}
