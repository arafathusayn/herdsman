package projects

import "time"

// maxApart is how far the clocks of the computer can move apart and nobody notices. So it is
// also how much further ahead the time of day can have been than any moment shows.
const maxApart = time.Second

// Moment is what the three clocks of the computer said at once. The zero Moment is a clock
// that cannot be read.
type Moment struct {
	// Boot names the time since the computer was switched on. Elapsed and Awake can be
	// compared only within one.
	Boot string
	// Wall is the time of day, which somebody can set.
	Wall time.Time
	// Elapsed goes on while the computer sleeps, and Awake does not. Nobody can set them.
	Elapsed, Awake time.Duration
}

// plain takes away Go's own reading of the elapsed time. With it, a difference of two times
// would not show that somebody set the clock.
func (m Moment) plain() Moment { m.Wall = m.Wall.Round(0).UTC(); return m }

func (m Moment) follows(before Moment) bool {
	return m.Boot != "" && m.Boot == before.Boot && m.Elapsed >= before.Elapsed && m.Awake >= before.Awake
}

// moved is how much more the time of day went on than the time that elapsed.
func (m Moment) moved(since Moment) time.Duration {
	return m.plain().Wall.Sub(since.plain().Wall) - (m.Elapsed - since.Elapsed)
}

// origin is the time of day that it was when nothing had elapsed, if the clock was always
// as it is now. The further the time of day is ahead, the later it is.
func (m Moment) origin() time.Time { return m.plain().Wall.Add(-m.Elapsed) }

// even says whether the clocks went on together, without a sleep.
func (m Moment) even(since Moment) bool {
	return m.follows(since) && m.moved(since).Abs() <= maxApart && ((m.Elapsed-since.Elapsed)-(m.Awake-since.Awake)).Abs() <= maxApart
}

// Watch notices when the clocks do not go on together. It knows only the moments that it is
// given: a larger step ahead and back that lies wholly between two of them leaves no trace,
// and work that a tool dated meanwhile can seem to be later than it was.
type Watch struct {
	// Base is what the next moments are compared with. It stays while they are even, or
	// many small steps could add up and nobody would see it.
	Base Moment
	// Era goes up each time that the clock was set back. What a tool dated before that can
	// look new, so a session counts only in the era in which it began.
	Era int
}

// see says whether the clocks went on together since Base.
func (w *Watch) see(now Moment) bool {
	if now.Boot == "" {
		return false // The next one is compared with the same Base.
	}
	if now.even(w.Base) {
		return true
	}
	if !now.follows(w.Base) || now.moved(w.Base) < -maxApart {
		w.Era++
	}
	w.Base = now.plain()
	return false
}
