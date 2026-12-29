package people

import "time"

// Clock is the time that everything here goes by.
type Clock interface {
	// Now is the time of day, which somebody can set.
	Now() time.Time
	// Elapsed grows evenly from a moment that does not matter, also while the machine
	// sleeps. Nobody can set it.
	Elapsed() time.Duration
	// AfterFunc calls fn once, when this much has passed, unless stop comes first. A
	// timer may stand still while the machine sleeps, and then it is late.
	AfterFunc(d time.Duration, fn func()) (stop func())
}

// ErrClock says that somebody set the clock of the machine, so that nobody knows the time.
// It lasts until the clock is right again. It is an ErrUnavailable.
var ErrClock error = clockError{}

type clockError struct{}

func (clockError) Error() string { return "the clock of this machine jumped" }

func (clockError) Is(target error) bool { return target == ErrUnavailable }

// steady is the time here: the time of day at the start, and what has elapsed since. It
// counts only while the time of day agrees with it to within the tolerance.
type steady struct {
	clock Clock
	start time.Time // The time of day when nothing had elapsed.
}

func newSteady(c Clock) steady {
	// Round takes away Go's own reading of the elapsed time. With it, a difference of two
	// times would not show that somebody set the clock.
	return steady{clock: c, start: c.Now().Round(0).UTC().Add(-c.Elapsed())}
}

// now is in whole milliseconds, which every store can keep.
func (s steady) now() (time.Time, error) {
	now := s.start.Add(s.clock.Elapsed())
	if apart := s.clock.Now().Round(0).Sub(now); apart > Tolerance || apart < -Tolerance {
		return time.Time{}, ErrClock
	}
	return now.Truncate(time.Millisecond), nil
}

// about is the best that is known when nobody knows the time.
func (s steady) about() time.Time { return s.start.Add(s.clock.Elapsed()).Truncate(time.Millisecond) }

// at calls fn at this time, whatever becomes of the time of day, or later if the machine
// sleeps.
func (s steady) at(t time.Time, fn func()) (stop func()) {
	return s.clock.AfterFunc(max(t.Sub(s.start.Add(s.clock.Elapsed())), time.Millisecond), fn)
}

// WatchClock gives a question about the clock of the machine. It answers ErrClock while the
// time of day does not agree with what has elapsed since WatchClock was called.
func WatchClock(c Clock) func() error {
	s := newSteady(c)
	return func() error { _, err := s.now(); return err }
}
