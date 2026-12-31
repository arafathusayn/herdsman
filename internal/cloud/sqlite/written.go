package sqlite

import (
	"errors"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/people"
)

const (
	// mostBehind is how long somebody may take to write down a time and start the command.
	mostBehind = 5 * time.Minute
	// mostAhead is how far the clock of the computer may be behind that time. With a clock
	// that is behind, something from before a restore could count after it.
	mostAhead = people.Tolerance
)

var (
	// ErrWrittenAhead reports that the clock of the computer is behind the written time.
	ErrWrittenAhead = errors.New("the clock of this computer is more than a minute behind the time that you gave; set the clock right, and then give the time again")
	// ErrWrittenOld reports a written time that is over.
	ErrWrittenOld = errors.New("the time that you gave is more than 5 minutes before the clock of this computer; give the time that another clock shows now, and if this comes again, set the clock of this computer right")
	// ErrClockMoved reports a clock that was set since the written time was checked.
	ErrClockMoved = errors.New("somebody set the clock of this computer while the restore worked; when the clock is right, start again with the time of another clock")
)

// WrittenTime is a time that a person read from another clock and wrote down. It goes on
// evenly from when it was checked.
type WrittenTime struct {
	written, checked time.Time
	clock            people.Time
}

// CheckWritten compares a written time with the clock of the computer. That has to come before
// any long work, or the written time would be old by then.
func CheckWritten(clock people.Clock, written time.Time) (*WrittenTime, error) {
	w := &WrittenTime{written: written, clock: people.StartTime(clock)}
	w.checked = w.clock.Now()
	switch ahead := written.Sub(w.checked); {
	case ahead > mostAhead:
		return nil, ErrWrittenAhead
	case ahead < -mostBehind:
		return nil, ErrWrittenOld
	}
	return w, nil
}

// now is the time that it is by the written one or by this reading of the clock of the computer,
// whichever is later. The reading has to be the one that all else is decided with: another one
// could be right again while this one is not. Without a written time it is the reading.
func (w *WrittenTime) now(clock time.Time) (time.Time, error) {
	if w == nil {
		return clock, nil
	}
	steady := w.clock.Now()
	if apart := clock.Round(0).Sub(steady); apart > people.Tolerance || apart < -people.Tolerance {
		return time.Time{}, ErrClockMoved
	}
	if at := w.written.Add(steady.Sub(w.checked)); at.After(clock) {
		return at, nil
	}
	return clock, nil
}
