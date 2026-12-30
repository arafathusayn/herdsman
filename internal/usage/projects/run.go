package projects

import "time"

const (
	// maxRun is the most time that the Cloud takes between a sample and the work.
	maxRun = 31 * day
	// maxTook is the most time that the request of a sample can take.
	maxTook = time.Minute
)

// Sample ties a run to the clock of the Cloud. All records of a run have the same.
type Sample struct {
	Clock  string    // the Cloud's name for the run of its own clock
	Server time.Time // the Cloud's time, in whole milliseconds
	Took   time.Duration
}

// Run is one unbroken run of the computer's clocks, in which what counts did not change.
// Begun is the moment after the answer of the sample. Times in the records count from it.
type Run struct {
	Name   string
	Sample Sample
	Begun  Moment
}

// Look is a whole answer about the repositories of the person who is signed in.
type Look struct {
	SignIn       string // the one that it was asked with
	Repositories []Repository
	// What the last page says about the Cloud's time.
	Clock  string
	Server time.Time
	// Asked is before the request of the last page, and Answered after its answer.
	Asked, Answered Moment
}

// sample gives none when the request took too long, the clocks moved apart meanwhile, or
// the Cloud gave no time.
func (l Look) sample() (Sample, bool) {
	if l.Clock == "" || l.Server.IsZero() || !l.Server.Equal(l.Server.Truncate(time.Millisecond)) || !l.Answered.even(l.Asked) {
		return Sample{}, false
	}
	took := l.Answered.Elapsed - l.Asked.Elapsed
	if took > maxTook {
		return Sample{}, false
	}
	return Sample{l.Clock, l.Server.UTC(), (took + time.Millisecond - 1).Truncate(time.Millisecond)}, true
}

// Verdict is what the Cloud said about a record. Any other word is none.
type Verdict string

const (
	Accepted   Verdict = "accepted"
	Unreadable Verdict = "unreadable"
	Outside    Verdict = "outside"
	Late       Verdict = "late"
	Ahead      Verdict = "ahead"
	Stale      Verdict = "stale"
)

// span gives the possible time of the work in a point, from the latest moment that is
// certainly before it to its arrival, as the time since the run began. All of it has to be
// in the run. It is never cut to fit.
func (r Run) span(p Point, s *Session, arrived Moment) (first, last time.Duration, why Reason) {
	if !arrived.even(r.Begun) || s.Reserved.Boot != r.Begun.Boot {
		return 0, 0, BeforeRun
	}
	began := s.Reserved.Elapsed - r.Begun.Elapsed // Below zero when it is before the run.
	last = arrived.Elapsed - r.Begun.Elapsed
	if first = began; p.Shape != Call {
		from, ok := p.from()
		switch {
		case !ok:
			return 0, 0, NoTime
		case from.Before(s.Reserved.Wall):
			return 0, 0, BeforeSession
		}
		// No work of a session is from before its reservation, so the later of the two is
		// still before the work.
		first = max(from.Sub(s.Origin)-maxApart-r.Begun.Elapsed, began)
	}
	switch { // The sign comes before the rounding, which would hide a part of a millisecond.
	case first < 0:
		return 0, 0, BeforeRun
	case first > last:
		return 0, 0, AfterArrival
	}
	return first.Truncate(time.Millisecond), last.Truncate(time.Millisecond), ""
}

// date is the day in UTC by the Cloud's clock.
func (r Run) date(since time.Duration) string {
	return r.Sample.Server.Add(since).UTC().Format(time.DateOnly)
}
