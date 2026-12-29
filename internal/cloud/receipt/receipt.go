// Package receipt keeps changes that an older copy of the data must not undo: each one of
// rights, and every end, removal and purge. Each one gets the next number and a receipt
// that is enough to do it again. A receipt holds ids only, and its MAC covers the one
// before it, so none can be changed, left out or put in between.
package receipt

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/arafathusayn/herdsman/internal/cloud/id"
)

// ErrBroken reports receipts that are not one whole chain of this installation.
var ErrBroken = errors.New("the receipts are not a whole chain of this installation")

// ErrNewer reports a receipt that a newer program wrote. It may be whole.
var ErrNewer = errors.New("a newer program wrote this receipt")

// Version is the form of the receipts that this program writes. Those without one are
// older than the versions. A field that is new in a version is left out when it is empty,
// or the MACs of older receipts would not fit any more.
const Version = 1

// KeySize is the size of the key for the MAC. The key is used for nothing else.
const KeySize = 32

// Change is what somebody did.
type Change struct {
	Action string `json:"action"`
	Actor  string `json:"actor"`
	// Rule names the rule that allowed it.
	Rule string            `json:"rule"`
	IDs  map[string]string `json:"ids"`
	// Marks are the things of task tools that must never be taken in again.
	Marks []Mark `json:"marks,omitempty"`
	// Request is what asked for it. A copy that does the change again keeps it too, so
	// that the same request does nothing there either. It is nil when nobody asked.
	Request *Request `json:"request,omitempty"`
	// At is in milliseconds since 1970. No receipt has an earlier one than those before it.
	At int64 `json:"at"`
}

// Mark names a thing by its id at a task tool.
type Mark struct {
	Tool string `json:"tool"`
	ID   string `json:"id"`
}

// Request is one command of a person's computer.
type Request struct {
	Person   string `json:"person"`
	Computer string `json:"computer"`
	ID       string `json:"id"`
	// Digest is that of all that was asked for, made with a key. So a receipt does not help
	// to guess a text that somebody sent. Only the store has the key, and makes it.
	Digest []byte `json:"digest"`
}

// Receipt is a change in its place in the chain.
type Receipt struct {
	Version      int    `json:"version,omitempty"`
	Installation string `json:"installation"`
	Number       int64  `json:"number"`
	Change
	// Before is the MAC of the receipt before, empty for the first.
	Before []byte `json:"before"`
	MAC    []byte `json:"mac,omitempty"`
}

// Head is the end of a chain. The zero value is that of an empty one.
type Head struct {
	Number int64
	MAC    []byte
}

// Head is the end of a chain whose last receipt is r.
func (r Receipt) Head() Head { return Head{Number: r.Number, MAC: r.MAC} }

// Seal puts c behind last.
func Seal(key []byte, installation string, last Head, c Change) (Receipt, error) {
	if err := CheckKey(key); err != nil {
		return Receipt{}, err
	}
	values := []string{installation, c.Action, c.Actor, c.Rule}
	for name, value := range c.IDs {
		values = append(values, name, value)
	}
	for _, m := range c.Marks {
		values = append(values, m.Tool, m.ID)
	}
	if r := c.Request; r != nil {
		values = append(values, r.Person, r.Computer, r.ID)
		if len(r.Digest) != sha256.Size {
			return Receipt{}, fmt.Errorf("the digest of a request has %d bytes, want %d", len(r.Digest), sha256.Size)
		}
	}
	if err := id.Check(values...); err != nil {
		return Receipt{}, fmt.Errorf("a receipt holds ids only: %w", err)
	}
	r := Receipt{Version: Version, Installation: installation, Number: last.Number + 1, Change: c, Before: last.MAC}
	var err error
	r.MAC, err = sum(key, r)
	return r, err
}

// CheckKey refuses a key of a wrong size.
func CheckKey(key []byte) error {
	if len(key) != KeySize {
		return fmt.Errorf("the key for receipts has %d bytes, want %d", len(key), KeySize)
	}
	return nil
}

// Check returns the end of the chain that rs continue after from. It reports ErrBroken
// unless every one is whole, of this installation and in its place, and ErrNewer for a form
// that this program does not know.
func Check(key []byte, installation string, from Head, rs []Receipt) (Head, error) {
	if err := CheckKey(key); err != nil {
		return from, err
	}
	for _, r := range rs {
		next, err := Follow(installation, from, []Receipt{r})
		if err != nil {
			return from, err
		}
		mac, err := sum(key, r)
		if err != nil {
			return from, err
		}
		if !hmac.Equal(mac, r.MAC) {
			return from, broken(from)
		}
		from = next
	}
	return from, nil
}

// Follow is what of Check can be done without the key: every receipt is of this
// installation, in its place, and names the one before. Somebody can still have changed them.
func Follow(installation string, from Head, rs []Receipt) (Head, error) {
	for _, r := range rs {
		if r.Version > Version {
			return from, fmt.Errorf("%w: number %d has version %d, and this program knows %d", ErrNewer, r.Number, r.Version, Version)
		}
		if r.Installation != installation || r.Number != from.Number+1 || !hmac.Equal(r.Before, from.MAC) || len(r.MAC) != sha256.Size {
			return from, broken(from)
		}
		from = r.Head()
	}
	return from, nil
}

func broken(from Head) error { return fmt.Errorf("%w: after number %d", ErrBroken, from.Number) }

// sum is the MAC of r. JSON writes the names of a map in order, so equal receipts have
// equal bytes.
func sum(key []byte, r Receipt) ([]byte, error) {
	r.MAC = nil
	body, err := json.Marshal(r)
	if err != nil {
		return nil, err
	}
	h := hmac.New(sha256.New, key)
	h.Write(body)
	return h.Sum(nil), nil
}
