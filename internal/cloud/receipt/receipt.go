// Package receipt keeps changes that an older copy of the data must not undo: each one of
// rights, and every end, removal and purge. Each one gets the next number and a receipt
// that is enough to do it again. A receipt holds ids only, and its MAC covers the one
// before it, so none can be changed, left out or put in between.
package receipt

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/arafathusayn/herdsman/internal/cloud/id"
)

// ErrBroken reports receipts that are not one whole chain of this installation.
var ErrBroken = errors.New("the receipts are not a whole chain of this installation")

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
	// At is in milliseconds since 1970.
	At int64 `json:"at"`
}

// Mark names a thing by its id at a task tool.
type Mark struct {
	Tool string `json:"tool"`
	ID   string `json:"id"`
}

// Receipt is a change in its place in the chain.
type Receipt struct {
	Installation string `json:"installation"`
	Number       int64  `json:"number"`
	Change
	// Before is the MAC of the receipt before, empty for the first.
	Before []byte `json:"before"`
	MAC    []byte `json:"mac,omitempty"`
}

// Head is the end of a chain. The zero value is that of an empty one.
type Head struct {
	Number int64  `json:"number"`
	MAC    []byte `json:"mac"`
}

// Equal reports the same end.
func (h Head) Equal(o Head) bool { return h.Number == o.Number && hmac.Equal(h.MAC, o.MAC) }

// Head is the end of a chain whose last receipt is r.
func (r Receipt) Head() Head { return Head{Number: r.Number, MAC: r.MAC} }

// Follows reports whether r comes directly after h. It does not check r's MAC.
func (r Receipt) Follows(h Head) bool {
	return r.Number == h.Number+1 && hmac.Equal(r.Before, h.MAC)
}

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
	if err := id.Check(values...); err != nil {
		return Receipt{}, fmt.Errorf("a receipt holds ids only: %w", err)
	}
	r := Receipt{Installation: installation, Number: last.Number + 1, Change: c, Before: last.MAC}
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
// unless every one is whole, of this installation and in its place.
func Check(key []byte, installation string, from Head, rs []Receipt) (Head, error) {
	if err := CheckKey(key); err != nil {
		return from, err
	}
	for _, r := range rs {
		mac, err := sum(key, r)
		if err != nil {
			return from, err
		}
		if r.Installation != installation || !r.Follows(from) || !hmac.Equal(mac, r.MAC) {
			return from, fmt.Errorf("%w: after number %d", ErrBroken, from.Number)
		}
		from = r.Head()
	}
	return from, nil
}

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

// Archive keeps the receipts outside the server's volume.
type Archive interface {
	// Head is the last receipt that the archive has now. An archive that cannot show that
	// it is up to date reports an error; to look whole is not enough.
	Head(ctx context.Context) (Head, error)
	// After returns the receipts behind a number, in order.
	After(ctx context.Context, number int64) ([]Receipt, error)
	// Append stores rs, which follow each other, for good before it returns. Those that
	// are there already are fine; another one of the same number is not.
	Append(ctx context.Context, rs []Receipt) error
}

// Ledger is the server's own copy of the receipts.
type Ledger interface {
	// Waiting returns the oldest receipts that the archive is not known to have.
	Waiting(ctx context.Context) ([]Receipt, error)
	// Safe notes that the archive has every receipt up to this number.
	Safe(ctx context.Context, number int64) error
}

// Deliver brings all waiting receipts to the archive. A change is in force before that,
// and safe only after it.
func Deliver(ctx context.Context, from Ledger, to Archive) error {
	for {
		waiting, err := from.Waiting(ctx)
		if err != nil || len(waiting) == 0 {
			return err
		}
		if err := to.Append(ctx, waiting); err != nil {
			return fmt.Errorf("the changes from receipt %d on are in force, but not safe yet: %w", waiting[0].Number, err)
		}
		if err := from.Safe(ctx, waiting[len(waiting)-1].Number); err != nil {
			return err
		}
	}
}
