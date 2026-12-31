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

// ErrUnended says that a stolen sign-in is still in the store, or can be.
var ErrUnended = errors.New("people: a stolen sign-in may be left in the store, and after a restart it counts until 24 hours after its last proof")

// unended are the stolen sign-ins whose end is not stored yet. They count for nothing here
// from the moment when a used token comes again until their end is stored or their mark is
// reached.
//
// Only this process knows them. If it dies before the end is stored, whoever has the newest
// tokens of the sign-in can use them again: the renewal token until the mark, which only a
// new proof of the provider moves. It is over sooner when a used token comes once more, or
// when an admin ends the access of the person.
type unended struct {
	mu      sync.Mutex
	all     map[string]*waiting
	running int           // Renewals. Only they find a stolen sign-in.
	closed  bool          // No renewal and no wait begins any more.
	idle    chan struct{} // Closed when it is closed and no renewal runs.
}

type waiting struct {
	mark time.Time
	stop func() // Takes back the next try.
}

// enter counts a renewal in, unless the server stops.
func (u *unended) enter() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	if !u.closed {
		u.running++
	}
	return !u.closed
}

func (u *unended) leave() {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.running--; u.closed && u.running == 0 {
		close(u.idle)
	}
}

func (u *unended) close() {
	u.mu.Lock()
	defer u.mu.Unlock()
	if !u.closed && u.running == 0 {
		close(u.idle)
	}
	u.closed = true
}

// stop takes back every wait, and gives the marks of what is left.
func (u *unended) stop() map[string]time.Time {
	u.mu.Lock()
	defer u.mu.Unlock()
	left := map[string]time.Time{}
	for id, w := range u.all {
		w.stop()
		left[id] = w.mark
	}
	return left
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

// endStolen tries once to end a stolen sign-in in the store. Its time is
// never that of whoever asked, so nobody can tell now when it is over.
func (s *Service) endStolen(ctx context.Context, id string) error {
	ctx, cancel := context.WithTimeout(ctx, endTime)
	defer cancel()
	err := s.o.Store.Restrict(ctx, func(_ context.Context, tx Tx) error { return tx.EndFamily(id) })
	if err == nil {
		s.stored(id)
	} else if errors.Is(err, context.DeadlineExceeded) {
		// It does not wrap err: every surface takes that for the end of the caller's time.
		err = errors.Join(ErrUnavailable, errors.New("the store took too long"))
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

// Close is for the end of the server, while the store is still open. It lets no renewal begin
// any more and waits for those that run, because each can still find a stolen sign-in. Then it
// tries once more to end what is left. It answers ErrUnended if that did not work, or if a
// renewal did not end in time.
func (s *Service) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), endTime) // For everything here.
	defer cancel()
	s.unended.close()
	var errs []error
	select {
	case <-s.unended.idle:
	case <-ctx.Done():
		errs = append(errs, errors.New("people: a renewal still runs"))
	}
	for id, mark := range s.unended.stop() {
		if !s.over(mark) {
			errs = append(errs, s.endStolen(ctx, id))
		}
	}
	if err := errors.Join(errs...); err != nil {
		return errors.Join(ErrUnended, err)
	}
	return nil
}
