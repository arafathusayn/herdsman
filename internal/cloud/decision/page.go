package decision

import (
	"context"
	"crypto/rand"
	"errors"
	"strings"

	"github.com/arafathusayn/herdsman/internal/cloud/access"
	"github.com/arafathusayn/herdsman/internal/cloud/id"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
)

// ErrListChanged says that a list has to start again.
var ErrListChanged = errors.New("the list has changed since")

// FieldError is a request that can never be right, because of this field. It does not
// repeat what was in it.
type FieldError struct{ Field string }

func (e FieldError) Error() string { return e.Field + " is not right" }

// longest is the most letters of an id that a caller sends.
const longest = 64

// IsID says whether a caller can mean an id by this text. What they send goes into the
// audit, so it cannot be any text. An id of a thing here starts with what it names.
func IsID(text, what string) bool {
	return len(text) <= longest && id.Check(text) == nil && (what == "" || strings.HasPrefix(text, what+"_"))
}

const (
	usualPage = 100
	mostPage  = 500
)

// PageSize gives the rows of a page for what a caller asked for.
func PageSize(asked int) (int, error) {
	switch {
	case asked < 0:
		return 0, FieldError{Field: "page_size"}
	case asked == 0:
		return usualPage, nil
	}
	return min(asked, mostPage), nil
}

// Pages makes and reads the marks between the pages of lists. A list that began before does
// not go on after a restart, because the key is made here and stored nowhere.
type Pages struct{ cursors *access.Cursors }

// NewPages makes the marks for the installation of a store.
func NewPages[V View](ctx context.Context, store Store[V]) (*Pages, error) {
	var inst people.Installation
	if err := store.Read(ctx, func(v V) (err error) { inst, err = v.Installation(); return err }); err != nil {
		return nil, err
	}
	var key [32]byte
	_, _ = rand.Read(key[:]) // It never fails.
	cursors, err := access.NewCursors(key, inst.Epoch)
	return &Pages{cursors}, err
}

// From gives the place after which a page begins: "" without a mark.
func (p *Pages) From(g *access.Guard, a access.Action, q access.Question, mark string) (string, error) {
	if mark == "" {
		return "", nil
	}
	place, err := p.cursors.Place(g, a, q, mark)
	if err != nil {
		return "", ErrListChanged
	}
	return place, nil
}

// Mark gives the mark for the page after a place.
func (p *Pages) Mark(g *access.Guard, a access.Action, q access.Question, place string) (string, error) {
	return p.cursors.Mark(g, a, q, place)
}

// Page opens the rows of one page, and gives the mark of the next one, or "" at the end.
// rows reads as many as limit after a place, and place says where a row is.
func Page[T any](p *Pages, g *access.Guard, a access.Action, q access.Question, size int, mark string,
	rows func(after string, limit int) ([]access.Sealed[T], error), place func(T) string,
) ([]T, string, error) {
	size, err := PageSize(size)
	if err != nil {
		return nil, "", err
	}
	after, err := p.From(g, a, q, mark)
	if err != nil {
		return nil, "", err
	}
	// One more than fits says whether there is another page.
	sealed, err := rows(after, size+1)
	if err != nil {
		return nil, "", err
	}
	more := len(sealed) > size
	sealed = sealed[:min(size, len(sealed))]
	open, err := access.OpenAll(g, a, sealed)
	if err != nil {
		return nil, "", err
	}
	if len(open) != len(sealed) {
		return nil, "", access.ErrUnavailable // The query and the rights do not agree.
	}
	if !more {
		return open, "", nil
	}
	next, err := p.Mark(g, a, q, place(open[size-1]))
	return open, next, err
}
