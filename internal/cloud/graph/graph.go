// Package graph says how things of Herdsman Cloud are linked over time. A link holds from
// one moment up to, but not including, another. It is ended and never deleted, so that
// "who was in this project then" keeps its answer.
package graph

import (
	"errors"
	"fmt"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/id"
)

var (
	// ErrUnknown reports a kind, a thing or a live link that is not there.
	ErrUnknown = errors.New("unknown")
	// ErrNotAllowed reports a link that its kind does not allow.
	ErrNotAllowed = errors.New("link not allowed")
	// ErrExists reports a second live link where only one may be.
	ErrExists = errors.New("exists already")
)

// Node is a thing. What else is known about it lies in the tables of its domain.
type Node struct{ ID, Kind string }

// Pair names a link by its kind and its two ends.
type Pair struct{ Kind, From, To string }

// Link is one time in which a pair was linked.
type Link struct {
	ID string
	Pair
	// Generation counts the times of one pair, from 1.
	Generation int64
	Since      time.Time
	// Until is zero while the link holds.
	Until time.Time
}

// Query picks links of one kind by one end or both.
type Query struct {
	Pair
	// At is the moment at which they held. Zero picks those that hold now.
	At time.Time
}

// Ends says what a kind of link joins.
type Ends struct {
	From, To string
	// OneFrom allows a node one live link that starts at it, OneTo one that ends at it.
	OneFrom, OneTo bool
}

// Kinds are the registered kinds of nodes and links. They are data, so a new kind needs
// no change of the store.
type Kinds interface {
	Node(kind string) bool
	Link(kind string) (Ends, bool)
}

// CheckNode says whether n can be stored.
func CheckNode(k Kinds, n Node) error {
	if err := id.Check(n.ID); err != nil {
		return err
	}
	if !k.Node(n.Kind) {
		return fmt.Errorf("kind of node: %w", ErrUnknown)
	}
	return nil
}

// CheckEnds says whether a link of this kind may join nodes of these kinds.
func CheckEnds(k Kinds, kind, from, to string) (Ends, error) {
	ends, ok := k.Link(kind)
	if !ok {
		return Ends{}, fmt.Errorf("kind of link: %w", ErrUnknown)
	}
	if ends.From != from || ends.To != to {
		return Ends{}, fmt.Errorf("%w: %s from %q to %q", ErrNotAllowed, kind, from, to)
	}
	return ends, nil
}
