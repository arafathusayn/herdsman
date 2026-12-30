package projects

import (
	"cmp"
	"maps"
	"math"
	"time"

	"github.com/arafathusayn/herdsman/internal/usage"
)

// maxAccounts is how many accounts one record can have work of.
const maxAccounts = 256

// Message is what one message of a tool added to what was known of its counters.
type Message struct {
	Arrived Moment
	Points  []Point
}

// Shape says how a tool counts.
type Shape int

const (
	Difference Shape = iota // what came in since Start
	Total                   // a running total since Start
	Call                    // one call, without a time
)

// Point is what one point of a counter added, with the total that is made of it.
type Point struct {
	Shape   Shape
	Account string // the tool's id of it; empty when not given
	// Counts are what is new. Of a total that went back they are below zero.
	Counts Counts
	// Lost says that nobody can tell what is new, or that a point is known to be missing.
	Lost  bool
	Start time.Time // zero when not given
	// Before is the reading before of the same running total, and nil for the first one.
	Before *Before
}

// Before is an earlier reading of a running total.
type Before struct {
	Start, End time.Time
	Arrived    Moment
}

// Counts has a number for each kind that is given.
type Counts map[usage.Kind]int64

func (p Point) nothing() bool {
	for _, n := range p.Counts {
		if n != 0 {
			return false
		}
	}
	return !p.Lost
}

// unclear says why nobody can tell what a point added.
func (p Point) unclear() Reason {
	if p.Lost {
		return Unclear
	}
	for _, n := range p.Counts {
		if n < 0 {
			return WentBack
		}
	}
	return ""
}

// from gives the time of day that is before all work in the point. The arrival of the
// reading before is none: what a tool counted until nine can arrive at ten past.
func (p Point) from() (time.Time, bool) {
	if b := p.Before; p.Shape == Total && b != nil && b.Start.Equal(p.Start) {
		return b.End, !b.End.IsZero() && !b.End.After(b.Arrived.Wall)
	}
	return p.Start, !p.Start.IsZero()
}

// Record is a copy of one series: the work of one session in one run, on one day, with one
// kind of account. The numbers only grow. A record goes to the Cloud without Personal and
// Accounts, which say on this computer what it depends on.
type Record struct {
	// Session is a digest of the tracker's id and of the kind of account. The Cloud does
	// not count a series that comes with both kinds.
	Session, Service string
	Day              string // in UTC, as "2026-12-29"
	Run              string
	Project          string
	Membership       int64
	Repository       string
	Link             int64
	Account          Account
	Sample           Sample
	Counts           Counts
	Complete         bool
	First, Last      time.Duration // since the run began, in whole milliseconds

	Personal string          // the series of the yes to reports about own use
	Accounts map[string]bool // digests of the accounts in the numbers
}

// key names a series within a run.
type key struct {
	session string // the tracker's id
	whose   Account
	day     string
}

// add adds all numbers of a point, or none.
func (r *Record) add(p Point, service string, first, last time.Duration) Reason {
	sum := maps.Clone(r.Counts)
	for kind, n := range p.Counts {
		if n > math.MaxInt64-sum[kind] {
			return TooLarge
		}
		sum[kind] += n
	}
	if p.Account != "" {
		account := digest("account", service, p.Account)
		if !r.Accounts[account] && len(r.Accounts) >= maxAccounts {
			return TooManyAccounts // Nobody could tell later that it is in the sum.
		}
		r.Accounts[account] = true
	}
	r.Counts, r.First, r.Last = sum, min(r.First, first), max(r.Last, last)
	return ""
}

func (r Record) clone() Record {
	r.Counts, r.Accounts = maps.Clone(r.Counts), maps.Clone(r.Accounts)
	return r
}

func (r Record) compare(o Record) int {
	return cmp.Or(cmp.Compare(r.Day, o.Day), cmp.Compare(r.Session, o.Session))
}
