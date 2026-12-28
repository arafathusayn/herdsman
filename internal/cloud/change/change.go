// Package change makes the changes that must not be lost: of rights, and ends, removals and
// purges. Each one is a transaction with its audit entry and its receipt. An action works
// from nothing but its receipt's content, so that it can be done again from a receipt.
package change

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/arafathusayn/herdsman/internal/cloud/audit"
	"github.com/arafathusayn/herdsman/internal/cloud/graph"
	"github.com/arafathusayn/herdsman/internal/cloud/operation"
	"github.com/arafathusayn/herdsman/internal/cloud/receipt"
)

// ErrUnknownAction reports an action that this program does not have.
var ErrUnknownAction = errors.New("unknown action")

// Things is what an action can change.
type Things interface {
	AddLink(id string, p graph.Pair, at int64) error
	EndLink(p graph.Pair, at int64) error
	// EndLinks ends every live link from and to a node.
	EndLinks(node string, at int64) error
	// Block keeps the person whom an identity provider knows by this name out for good.
	Block(issuer, subject string, at int64) error
	// Purge deletes what the register of tables names for a person, and returns the ids
	// that task tools have for it.
	Purge(person string) ([]receipt.Mark, error)
	// Mark refuses these things of task tools from now on.
	Mark(marks []receipt.Mark, at int64) error
}

// Begin is the action of the first receipt of each installation. Nobody can ask for it. It
// binds the key for receipts, and an archive, to the installation.
const Begin = "installation.begin"

// Tx is one transaction.
type Tx interface {
	Things
	operation.Log
	Note(e audit.Entry) error
	// AddReceipt gives c the next number.
	AddReceipt(c receipt.Change) (receipt.Receipt, error)
	// IsSafe reports whether the archive has the receipt of this number.
	IsSafe(number int64) (bool, error)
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
	// Apply does it. It may add marks to the change.
	Apply func(t Things, c *receipt.Change) error
}

// Actions are the known kinds of changes by name.
type Actions map[string]Action

// Builtin returns the actions on links and people. A domain adds its own with Add.
func Builtin() Actions {
	return Actions{
		"link.add": {
			Name: "link.add", Object: "to",
			Apply: func(t Things, c *receipt.Change) error { return t.AddLink(c.IDs["link"], pair(*c), c.At) },
		},
		"link.end": {
			Name: "link.end", Object: "to", Restricts: true,
			Apply: func(t Things, c *receipt.Change) error { return t.EndLink(pair(*c), c.At) },
		},
		"person.remove": {
			Name: "person.remove", Object: "person", Restricts: true,
			Apply: func(t Things, c *receipt.Change) error {
				if err := t.EndLinks(c.IDs["person"], c.At); err != nil {
					return err
				}
				return t.Block(c.IDs["issuer"], c.IDs["subject"], c.At)
			},
		},
		"person.purge": {
			Name: "person.purge", Object: "person", Restricts: true,
			Apply: func(t Things, c *receipt.Change) error {
				found, err := t.Purge(c.IDs["person"])
				if err != nil {
					return err
				}
				c.Marks = append(c.Marks, found...)
				return t.Mark(c.Marks, c.At)
			},
		},
	}
}

func pair(c receipt.Change) graph.Pair {
	return graph.Pair{Kind: c.IDs["kind"], From: c.IDs["from"], To: c.IDs["to"]}
}

// Add registers an action. It refuses a name that exists, because receipts of it do too.
func (a Actions) Add(more Action) error {
	if _, dup := a[more.Name]; dup || more.Name == "" || more.Name == Begin || more.Apply == nil {
		return fmt.Errorf("action %q is empty or exists", more.Name)
	}
	a[more.Name] = more
	return nil
}

// Result says what became of a change. It is in force in any case.
type Result struct {
	Number int64
	// Safe is true once the archive has its receipt. Only then is the change done.
	Safe bool
	// Repeated is true when an earlier request had made the change.
	Repeated bool
}

// Do makes the change c, which op asks for, with its audit entry and its receipt.
func (a Actions) Do(ctx context.Context, s Store, op operation.Operation, c receipt.Change) (Result, error) {
	action, ok := a[c.Action]
	if !ok {
		return Result{}, ErrUnknownAction
	}
	var result Result
	err := s.Change(ctx, action.Restricts, func(tx Tx) error {
		c := c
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
		if len(ids) != 1 {
			return fmt.Errorf("the operation has %d results, want 1", len(ids))
		}
		number, err := strconv.ParseInt(ids[0], 10, 64)
		if err != nil {
			return err
		}
		safe, err := tx.IsSafe(number)
		result = Result{Number: number, Safe: safe, Repeated: repeated}
		return err
	})
	if err != nil {
		return Result{}, err
	}
	return result, nil
}

func (a Action) do(tx Tx, c *receipt.Change) error {
	if err := a.Apply(tx, c); err != nil {
		return err
	}
	return tx.Note(audit.Entry{Actor: c.Actor, Action: c.Action, Object: c.IDs[a.Object], Rule: c.Rule, At: c.At})
}
