package people

import (
	"context"
	"errors"
	"sync"
	"time"
)

const (
	// endTime is how long one try to end a stolen sign-in may wait for the store.
	endTime = 5 * time.Second
	// The pause between two tries doubles, from the first to the longest.
	firstPause   = time.Second
	longestPause = time.Minute
)

// ErrUnended says that a stolen sign-in is still in the store.
var ErrUnended = errors.New("people: the store could not end a stolen sign-in, and after a restart it counts until 24 hours after its last proof")

// unended are the stolen sign-ins whose end is not stored yet. They count for nothing here
// from the moment when a used token comes again until their end is stored or their mark is
// reached.
//
// Only this process knows them. If it dies before the end is stored, whoever has the newest
// tokens of the sign-in can use them again: the renewal token until the mark, which only a
// new proof of the provider moves. It is over sooner when a used token comes once more, or
// when an admin ends the access of the person.
type unended struct {
	mu     sync.Mutex
	all    map[string]*waiting
	closed bool
}

type waiting struct {
	mark time.Time
	stop func() // Takes back the next try.
}

func (u *unended) add(f Family) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.all[f.ID] = &waiting{mark: f.Mark, stop: func() {}}
}

func (u *unended) drop(id string) { u.mu.Lock(); delete(u.all, id); u.mu.Unlock() }

func (u *unended) has(id string) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.all[id] != nil
}

// later begins to wait for the next try, unless there is nothing to do any more.
func (u *unended) later(id string, wait func() (stop func())) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if w := u.all[id]; w != nil && !u.closed {
		w.stop = wait()
	}
}

// block makes a stolen sign-in count for nothing at once, whatever the store does.
func (s *Service) block(f Family) {
	s.unended.add(f)
	s.cutFamily(f.ID)
}

// stored is for a stolen sign-in that is gone from the store. It cuts once more: an answer
// that began meanwhile can have read an older state.
func (s *Service) stored(id string) {
	s.unended.drop(id)
	s.cutFamily(id)
}

// endStolen tries once to end a stolen sign-in in the store.
func (s *Service) endStolen(ctx context.Context, id string) error {
	ctx, cancel := context.WithTimeout(ctx, endTime)
	defer cancel()
	err := s.o.Store.Restrict(ctx, func(_ context.Context, tx Tx) error { return tx.EndFamily(id) })
	if err == nil {
		s.stored(id)
	}
	return err
}

// endLater tries again after the pause, and then after longer ones, until the mark.
func (s *Service) endLater(f Family, pause time.Duration) {
	s.unended.later(f.ID, func() (stop func()) {
		return s.clock.clock.AfterFunc(pause, func() {
			if s.over(f.Mark) {
				s.unended.drop(f.ID) // It has expired in the store too.
			} else if s.endStolen(context.Background(), f.ID) != nil {
				s.endLater(f, min(2*pause, longestPause))
			}
		})
	})
}

func (s *Service) over(mark time.Time) bool { return !s.clock.about().Before(mark) }

// Close is for the end of the server, when no request runs any more and the store is still
// open. It tries once more to end the stolen sign-ins, and answers ErrUnended if one is left.
func (s *Service) Close() error {
	s.unended.mu.Lock()
	s.unended.closed = true
	left := map[string]time.Time{}
	for id, w := range s.unended.all {
		w.stop()
		left[id] = w.mark
	}
	s.unended.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), endTime) // For all of them.
	defer cancel()
	for id, mark := range left {
		if s.over(mark) {
			continue
		}
		if err := s.endStolen(ctx, id); err != nil {
			return errors.Join(ErrUnended, err)
		}
	}
	return nil
}
