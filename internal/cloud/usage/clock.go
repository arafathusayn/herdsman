package usage

import (
	"context"
	"errors"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/usage/internal/runname"
)

// maxApart is how far the time of day can move away from the elapsed time since a run of
// the Cloud's clock began. So any two readings of a run agree to within a minute, also one
// that is fast and one that is slow. It is for the whole run and not for each correction.
const maxApart = 30 * time.Second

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
	if begun.Boot == "" || begun.Boot != now.Boot || begun.Elapsed < 0 || now.Elapsed < begun.Elapsed {
		return false
	}
	// Round takes away Go's own reading of the elapsed time. With it, a difference of two
	// times would not show that somebody set the clock.
	even := begun.Wall.Round(0).Add(now.Elapsed - begun.Elapsed)
	apart := now.Wall.Sub(even)
	return -maxApart <= apart && apart <= maxApart
}

// StartProjects returns the rules over a store, and there is no other way to get them. It
// decides whether the run of the Cloud's clock goes on. If not, that ends at the latest
// date from before, and another one begins with a new random name, all in one step.
//
// The Cloud calls this at each start, and each time that it noticed a jump, before it
// writes a date of any kind. After another run began, the rules from before give no sample
// and accept nothing.
//
// clock is the Cloud's clock. It goes on from this same reading: its time of day, and what
// has elapsed since. It has no time but an error after a jump, for as long as nobody knows
// the time.
func StartProjects(ctx context.Context, store ProjectStore, clock func() (time.Time, error), now ClockReading) (*Projects, error) {
	return StartNamed(ctx, store, clock, now, runname.Source{})
}

// StartNamed is StartProjects for tests that know the names of the runs. Only packages of
// the usage can make a Source: see usagetest.Start.
func StartNamed(ctx context.Context, store ProjectStore, clock func() (time.Time, error), now ClockReading, names runname.Source) (*Projects, error) {
	p := &Projects{store: store, now: clock}
	err := store.WriteProjects(ctx, func(tx ProjectTx) error {
		run, err := tx.Run()
		if p.run = run.Name; err != nil || p.run != "" && SameRun(run.Begun, now) {
			return err
		}
		fresh := names.Next()
		if _, used, err := tx.Clock(fresh); err != nil {
			return err
		} else if used {
			return errors.New("usage: a run of the clock has a name that was used before")
		}
		now.Wall, now.Elapsed = cut(now.Wall), now.Elapsed.Truncate(time.Millisecond)
		p.run = fresh
		return tx.BeginRun(ClockRun{fresh, now})
	})
	if err != nil {
		return nil, err
	}
	return p, nil
}

// ErrClock says that the Cloud's clock is behind a date that the Cloud has written, so
// nobody knows the time. Nothing is wrong with what was sent: it can come again later.
// After several changes in one millisecond, that is some milliseconds later. It also comes
// from rules that were started before another run of the clock began.
var ErrClock = errors.New("usage: the clock of the Cloud is behind its own dates")

// time gives the Cloud's time, if it is known.
func (p *Projects) time(tx ProjectTx) (time.Time, error) {
	now, err := p.now()
	if err != nil {
		return time.Time{}, err
	}
	latest, err := tx.Latest()
	if err != nil {
		return time.Time{}, err
	}
	run, err := tx.Run()
	if err != nil {
		return time.Time{}, err
	}
	if cut(now).Before(latest) || run.Name != p.run {
		return time.Time{}, ErrClock
	}
	return now, nil
}

// Sample is what an answer of the Cloud says about its time. The computer adds how long
// the request took. While nobody knows the time, it is an ErrClock.
func (p *Projects) Sample(ctx context.Context) (Sample, error) {
	var out Sample
	err := p.store.WriteProjects(ctx, func(tx ProjectTx) error {
		now, err := p.time(tx)
		out = Sample{Clock: p.run, Server: cut(now)}
		return err
	})
	if err != nil {
		return Sample{}, err
	}
	return out, nil
}
