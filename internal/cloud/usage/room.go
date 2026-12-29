package usage

import (
	"cmp"
	"context"
	"errors"
	"slices"
)

// MaxRoom is the most bytes that are kept of one person, so that nobody can fill the
// store for all others.
const MaxRoom = 1 << 30

// ErrNoRoom says that a person has no room left. Nothing of the change is kept, and the
// same can come again when there is room. Nothing old is ever dropped for something new.
var ErrNoRoom = errors.New("usage: the room of this person is full")

// Size is how many bytes a store needs at most for the report with its indexes. It was
// measured with SQLite, which needs between half of it and all of it: a long text can leave
// much of a page empty. It is the same for every store, so the limit is too.
func (k Kept) Size() int64 {
	size := 200 + 3*(len(k.Person)+len(k.ID)) + len(k.Seen)*(100+3*len(k.Person))
	switch f := k.Fact.(type) {
	case Limit:
		size += 2 * (len(f.Service) + len(f.Account) + len(f.Name))
	case Tokens:
		size += 2 * (len(f.Service) + len(f.Account))
	}
	return int64(size)
}

// Size is how many bytes a store needs at most for the entry with its indexes.
func (e Entry) Size() int64 {
	return int64(500 + 4*(len(e.Person)+len(e.Installation)+len(e.Session)+len(e.Service)+len(e.Model)+len(e.Run)+
		len(e.Project)+len(e.Repository)+len(e.Account)+len(e.Sample.Clock)))
}

// RoomTx is the part of a change that knows how much is kept of a person.
type RoomTx interface {
	// Used is the sum of the Size of each report and each entry of a person. It sees the
	// change's own writes. It is asked at every request, so a store keeps the number.
	Used(person string) (int64, error)
}

// within lets a change through when the person has room for it. What needs no more bytes
// than before always passes: a repeat, and numbers that grow.
func within(tx RoomTx, person string, do func() error) error {
	before, err := tx.Used(person)
	if err != nil {
		return err
	}
	if err := do(); err != nil {
		return err
	}
	after, err := tx.Used(person)
	if err == nil && after > before && after > MaxRoom {
		return ErrNoRoom
	}
	return err
}

// Room is how much is kept of one person.
type Room struct {
	Person string
	Used   int64
	// Left is what remains of MaxRoom. It can be much when reports are refused for it: a
	// request needs room for all that it brings, or nothing of it is kept.
	Left int64
}

// Rooms tells how much is kept of each person that the filter lets through, those with the
// least room left first. Whose reports have to wait is in the log of the intake, because a
// refusal changes nothing here.
func (r *Reports) Rooms(ctx context.Context, may Filter) ([]Room, error) {
	var out []Room
	err := r.store.EachRoom(ctx, may, func(person string, used int64) {
		if may.Person(person) {
			out = append(out, Room{Person: person, Used: used, Left: max(MaxRoom-used, 0)})
		}
	})
	if err != nil {
		return nil, err
	}
	slices.SortFunc(out, func(a, b Room) int {
		return cmp.Or(cmp.Compare(b.Used, a.Used), cmp.Compare(a.Person, b.Person))
	})
	return out, nil
}
