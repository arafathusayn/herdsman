package usage

import (
	"context"
	"errors"
	"time"
)

// maxApart is how far the time of day can move away from the elapsed time within one run
// of the Cloud's clock. It is for the whole run and not for each correction.
const maxApart = time.Minute

// ClockReading is what the Cloud's computer says about the time at one moment.
type ClockReading struct {
	// Boot names the time since the computer was switched on. No other boot of this or
	// another computer has the same name. It is empty when the computer does not tell.
	Boot string
	// Wall is the time of day, which somebody can set.
	Wall time.Time
	// Elapsed grows evenly from a moment that does not matter, also while the computer
	// sleeps and while the Cloud is stopped. Nobody can set it. It begins again with each
	// boot, so it can be compared only within one.
	Elapsed time.Duration
}

// ClockRun is one run of the Cloud's clock, in which its dates are in the true order. Name is
// never used twice. Begun is the reading at its start, in whole milliseconds, and stays:
// with a later one, many small corrections could add up and nobody would see it.
type ClockRun struct {
	Name  string
	Begun ClockReading
}

// SameRun says whether the time of day went on as evenly as the elapsed time between the
// start of a run and now. That a time of day looks plausible is no evidence. The name of
// the boot is needed too, because a computer that forgets the time when it is switched
// off can begin at the same time of day after each boot.
func SameRun(begun, now ClockReading) bool {
	if begun.Boot == "" || begun.Boot != now.Boot || now.Elapsed < begun.Elapsed {
		return false
	}
	// Round takes away Go's own reading of the elapsed time. With it, a difference of two
	// times would not show that somebody set the clock.
	even := begun.Wall.Round(0).Add(now.Elapsed - begun.Elapsed)
	apart := now.Wall.Sub(even)
	return -maxApart <= apart && apart <= maxApart
}

// Start decides whether the run of the Cloud's clock goes on. If not, it ends at the
// latest date from before, and another one begins with the given name, all in one step.
//
// The Cloud calls this at each start, and each time that it noticed a jump, before it
// gives any sample, writes any date and accepts any work. After an error it does none of
// these. The clock of the whole Cloud goes on from this same reading: its time of day,
// and what has elapsed since.
func (p *Projects) Start(ctx context.Context, now ClockReading, fresh string) error {
	if !name(fresh) {
		return ErrFact
	}
	return p.store.WriteProjects(ctx, func(tx ProjectTx) error {
		run, err := tx.Run()
		if err != nil || run.Name != "" && SameRun(run.Begun, now) {
			return err
		}
		if _, used, err := tx.Clock(fresh); err != nil {
			return err
		} else if used {
			return errors.New("usage: a run of the clock has a name that was used before")
		}
		now.Wall, now.Elapsed = cut(now.Wall), now.Elapsed.Truncate(time.Millisecond)
		return tx.BeginRun(ClockRun{fresh, now})
	})
}

// ErrClock says that the Cloud's clock is behind a date that the Cloud has written, so
// nobody knows the time. Nothing is wrong with what was sent: it can come again later.
// After several changes in one millisecond, that is some milliseconds later.
var ErrClock = errors.New("usage: the clock of the Cloud is behind its own dates")

// time gives the Cloud's time and the run of its clock, if the time is known.
func (p *Projects) time(tx ProjectTx) (time.Time, string, error) {
	now, err := p.now()
	if err != nil {
		return time.Time{}, "", err
	}
	latest, err := tx.Latest()
	if err != nil {
		return time.Time{}, "", err
	}
	run, err := tx.Run()
	if err != nil {
		return time.Time{}, "", err
	}
	if cut(now).Before(latest) || run.Name == "" {
		return time.Time{}, "", ErrClock
	}
	return now, run.Name, nil
}

// Sample is what an answer of the Cloud says about its time. The computer adds how long
// the request took. While nobody knows the time, it is an ErrClock.
func (p *Projects) Sample(ctx context.Context) (Sample, error) {
	var out Sample
	err := p.store.WriteProjects(ctx, func(tx ProjectTx) error {
		now, run, err := p.time(tx)
		out = Sample{Clock: run, Server: cut(now)}
		return err
	})
	if err != nil {
		return Sample{}, err
	}
	return out, nil
}
