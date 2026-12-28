package access

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"fmt"
	"maps"
	"slices"
)

// Cursors makes and reads the marks with which somebody goes on in a list or a feed. A
// mark is encrypted: the place in it would tell how many rows were left out.
type Cursors struct {
	box   cipher.AEAD
	epoch string
}

// NewCursors takes 32 random bytes that only the server has, and the epoch of the
// installation, which is another one after each return to a copy.
func NewCursors(key [32]byte, epoch string) (*Cursors, error) {
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return nil, err
	}
	box, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, err
	}
	return &Cursors{box, epoch}, nil
}

// scope is what a cursor belongs to: the person and their sign-in, the action, the table,
// what they are in which project and since when, and their connections. A role that went
// and came back is another scope. Access to a single item is not in it: when that ends, the
// feed says so. ok is false for somebody who may see nothing.
func (c *Cursors) scope(g *Guard, a Action) (scope []byte, ok bool) {
	// A cursor is read before the tools are asked, because it says which items come next.
	if g.terms(a).nowhere() {
		return nil, false
	}
	s, err := subjectOf(g.graph, g.session.Person, g.session.SignedIn)
	if err != nil {
		return nil, false
	}
	scope = fmt.Appendf(nil, "%q %x %q %q %d %v %q", c.epoch, g.policy.revision, a, g.session.Person, g.session.SignedIn, s.platformAdmin, g.session.Channel)
	for _, projects := range []map[string]int64{s.admin, s.member, s.connections} {
		scope = append(scope, '|')
		for _, id := range slices.Sorted(maps.Keys(projects)) {
			scope = fmt.Appendf(scope, " %q %d", id, projects[id])
		}
	}
	return scope, true
}

// Mark gives a cursor for a place in what this person may see now.
func (c *Cursors) Mark(g *Guard, a Action, place string) (string, error) {
	scope, ok := c.scope(g, a)
	if !ok {
		return "", ErrDenied
	}
	return base64.RawURLEncoding.EncodeToString(c.box.Seal(nil, nil, []byte(place), scope)), nil
}

// Place reads a cursor. When the person, their rights or the table have changed since, it
// is refused, and the reader starts again from the beginning.
func (c *Cursors) Place(g *Guard, a Action, cursor string) (string, error) {
	scope, ok := c.scope(g, a)
	closed, err := base64.RawURLEncoding.DecodeString(cursor)
	if !ok || err != nil {
		return "", ErrDenied
	}
	place, err := c.box.Open(nil, nil, closed, scope)
	if err != nil {
		return "", ErrDenied
	}
	return string(place), nil
}
