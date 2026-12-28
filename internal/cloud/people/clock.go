package people

import (
	"sync"
	"time"
)

// Clock is the time that everything here goes by.
type Clock interface {
	Now() time.Time
	// AfterFunc calls fn once, when this much time has passed.
	AfterFunc(d time.Duration, fn func())
}

// SystemClock is the clock of the machine.
type SystemClock struct{}

// Now implements Clock.
func (SystemClock) Now() time.Time { return time.Now() }

// AfterFunc implements Clock.
func (SystemClock) AfterFunc(d time.Duration, fn func()) { time.AfterFunc(d, fn) }

// ErrClock says that the clock was set back by more than the tolerance. Nothing counts
// until it has caught up or the process has started again, because every end would come
// later than it was promised. It is an ErrUnavailable.
var ErrClock error = clockError{}

type clockError struct{}

func (clockError) Error() string { return "the clock of this machine was set back" }

func (clockError) Is(target error) bool { return target == ErrUnavailable }

// steady is a clock that never goes back. It stands still for a small correction, and
// gives an error for a larger one.
type steady struct {
	clock Clock
	mu    sync.Mutex
	last  time.Time
}

// now is in whole milliseconds, which every store can keep.
func (s *steady) now() (time.Time, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch now := s.clock.Now().UTC().Truncate(time.Millisecond); {
	case !now.Before(s.last):
		s.last = now
	case s.last.Sub(now) > Tolerance:
		return time.Time{}, ErrClock
	}
	return s.last, nil
}
