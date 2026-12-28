package people

import "time"

// Clock is the time that everything here goes by.
type Clock interface {
	// Now is the time of day, which somebody can set.
	Now() time.Time
	// Elapsed grows evenly from a moment that does not matter. Nobody can set it.
	Elapsed() time.Duration
	// AfterFunc calls fn once, when this much has elapsed, unless stop comes first.
	AfterFunc(d time.Duration, fn func()) (stop func())
}

// SystemClock is the clock of the machine.
type SystemClock struct{}

var begin = time.Now()

// Now implements Clock.
func (SystemClock) Now() time.Time { return time.Now() }

// Elapsed implements Clock.
func (SystemClock) Elapsed() time.Duration { return time.Since(begin) }

// AfterFunc implements Clock.
func (SystemClock) AfterFunc(d time.Duration, fn func()) func() {
	timer := time.AfterFunc(d, fn)
	return func() { timer.Stop() }
}

// ErrClock says that the clock of the machine was set, or that the machine slept, so that
// nobody knows the time. It is an ErrUnavailable.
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

// at calls fn at this time, whatever becomes of the time of day.
func (s steady) at(t time.Time, fn func()) (stop func()) {
	return s.clock.AfterFunc(max(t.Sub(s.start.Add(s.clock.Elapsed())), time.Millisecond), fn)
}
