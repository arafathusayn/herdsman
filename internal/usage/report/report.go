// Package report makes the weekly report about the use of herdsman in an
// organisation, from the usage reports that its Collector kept and from its staff
// list. It has the rules and owns the ports: where both come from and how the
// report is shown is the business of the packages around it.
package report

import (
	"cmp"
	"maps"
	"math"
	"slices"
	"strings"
	"time"
)

// Event is one usage report as the Collector kept it.
type Event struct {
	ID string
	// Email is the one that the Collector took from the checked token, and empty
	// when there is none.
	Email string
	Time  time.Time
	Fact  Fact
}

// Fact is what an event says: Active, Limit or Tokens.
type Fact interface{ fact() }

// Active says that the person started a session on a day.
type Active struct{}

// Limit is a reading of one limit of an account.
type Limit struct {
	Service string
	Company bool          // the account is the organisation's
	Name    string        // empty when not given
	Window  time.Duration // 0 when not given
	Used    *float64      // percentage; nil when not given
	// ResetsAt is when the limit begins anew, and zero when not given.
	ResetsAt time.Time
	// Applies is false when the service says that the account does not have this limit.
	Applies bool
}

// Tokens is what one session of an account used so far on a day.
type Tokens struct {
	Service  string
	Personal bool
	Counts   map[Kind]int64 // without the kinds that are not given
	Complete bool           // the sender says that nothing is missing
}

func (Active) fact() {}
func (Limit) fact()  {}
func (Tokens) fact() {}

// Kind is what a number of tokens counts.
type Kind string

const (
	Total      Kind = "total" // the number that the service itself calls its use
	Input      Kind = "input"
	Output     Kind = "output"
	CacheRead  Kind = "cache_read"
	CacheWrite Kind = "cache_write"
)

// Kinds has every kind, in the order to show them.
var Kinds = []Kind{Total, Input, Output, CacheRead, CacheWrite}

// Events gives what the Collector kept, in any order and more than once.
type Events interface {
	Each(take func(Event)) (Skipped, error)
}

// Skipped counts what could not be used.
type Skipped struct {
	Lines   int // that cannot be read
	Reports int // of herdsman that cannot be read, in lines that can
	Others  int // that are not from herdsman
}

// Staff gives the email addresses of the people of the organisation.
type Staff interface {
	Emails() ([]string, error)
}

// Bounds are the percentages that the lists go by.
type Bounds struct {
	Near float64 // from here on somebody is close to a limit
	Low  float64 // below it somebody barely uses an account
}

// Report is the answer for one week. All lists are in the order of the people.
type Report struct {
	Week       Week
	Bounds     Bounds
	Staff      int // how many people the staff list has
	Seen       []Person
	NotSeen    []string // the people of the staff list without any report
	Close      []Reading
	Barely     []Reading
	Unclear    []Reading // too little is known to say whether they are in Barely
	Personal   []Use
	Unverified int // reports of the week without a sender that the Collector checked
	Skipped    Skipped
}

// Person is somebody who used herdsman in the week.
type Person struct {
	Email   string
	Days    int // on how many days of the week, in UTC
	OnStaff bool
}

// Reading is the highest reading of one limit before one reset.
type Reading struct {
	Email, Service string
	Name           string        // empty when not given
	Window         time.Duration // 0 when not given
	Used           *float64      // nil when not given
	ResetsAt       time.Time     // zero when not given
}

// Use is what somebody used of their own account with one service.
type Use struct {
	Email, Service string
	Counts         map[Kind]int64 // without the kinds that nobody gave
	Complete       bool
}

const (
	weekly = 7 * day
	// late is how near to a reset the last reading has to be. The use of a limit
	// only grows, so the last one is then as good as the highest.
	late = day
	// maxSum keeps sums of numbers that somebody made up from turning negative.
	maxSum = math.MaxInt64 / 2
)

// Make reads both sources and gives the report.
func Make(events Events, staff Staff, week Week, bounds Bounds) (Report, error) {
	emails, err := staff.Emails()
	if err != nil {
		return Report{}, err
	}
	list := map[string]bool{}
	for _, email := range emails {
		list[person(email)] = true
	}
	t := tally{
		days: map[string]map[time.Time]bool{}, periods: map[period]*top{},
		weekly: map[account]bool{}, tokens: map[total]*Tokens{},
	}
	r := Report{Week: week, Bounds: bounds, Staff: len(list)}
	r.Skipped, err = events.Each(func(e Event) {
		switch {
		case !week.has(e.Time):
		case person(e.Email) == "":
			r.Unverified++
		default:
			t.add(e)
		}
	})
	if err != nil {
		return Report{}, err
	}
	for _, email := range slices.Sorted(maps.Keys(t.days)) {
		r.Seen = append(r.Seen, Person{Email: email, Days: len(t.days[email]), OnStaff: list[email]})
	}
	for _, email := range slices.Sorted(maps.Keys(list)) {
		if t.days[email] == nil {
			r.NotSeen = append(r.NotSeen, email)
		}
	}
	r.Close, r.Barely, r.Unclear = t.limits(bounds)
	r.Personal = t.use()
	return r, nil
}

// person is one spelling for an email address.
func person(email string) string { return strings.ToLower(strings.TrimSpace(email)) }

type account struct{ email, service string }

// period is one limit of a person up to one reset. Two accounts of the same person
// are told apart by their resets alone, because no report names an account.
type period struct {
	account
	name   string
	window time.Duration
	reset  time.Time
}

type top struct {
	used float64
	last time.Time
}

type total struct{ email, id string }

// tally is what is known of the week. An event that comes again changes nothing in
// it. One that comes again with another time or a higher total counts with both.
type tally struct {
	days    map[string]map[time.Time]bool
	periods map[period]*top
	weekly  map[account]bool // the company accounts, and whether a weekly limit of them is known
	tokens  map[total]*Tokens
}

func (t *tally) add(e Event) {
	email := person(e.Email)
	if t.days[email] == nil {
		t.days[email] = map[time.Time]bool{}
	}
	t.days[email][e.Time.UTC().Truncate(day)] = true
	switch fact := e.Fact.(type) {
	case Limit:
		if fact.Company {
			t.limit(account{email, fact.Service}, fact, e.Time)
		}
	case Tokens:
		if fact.Personal {
			t.count(total{email, e.ID}, fact)
		}
	}
}

func (t *tally) limit(whose account, l Limit, at time.Time) {
	known := l.Window == weekly && (l.Used != nil || !l.Applies)
	t.weekly[whose] = t.weekly[whose] || known
	if l.Used == nil {
		return
	}
	id := period{account: whose, name: l.Name, window: l.Window, reset: l.ResetsAt.UTC()}
	p := t.periods[id]
	if p == nil {
		p = &top{}
		t.periods[id] = p
	}
	p.used = max(p.used, *l.Used)
	if at.After(p.last) {
		p.last = at
	}
}

// count keeps the highest total of each kind, because the numbers of one event only
// grow. An event that once was incomplete stays so.
func (t *tally) count(id total, use Tokens) {
	before := t.tokens[id]
	if before == nil {
		before = &Tokens{Service: use.Service, Counts: map[Kind]int64{}, Complete: true}
		t.tokens[id] = before
	}
	before.Complete = before.Complete && use.Complete
	for kind, n := range use.Counts {
		before.Counts[kind] = max(before.Counts[kind], n)
	}
}

func (t *tally) limits(bounds Bounds) (near, barely, unclear []Reading) {
	for id, p := range t.periods {
		r := Reading{Email: id.email, Service: id.service, Name: id.name, Window: id.window, Used: &p.used, ResetsAt: id.reset}
		if p.used >= bounds.Near {
			near = append(near, r)
		}
		if id.window != weekly || p.used >= bounds.Low {
			continue
		}
		if !id.reset.IsZero() && id.reset.Sub(p.last) <= late {
			barely = append(barely, r)
		} else {
			unclear = append(unclear, r)
		}
	}
	for whose, known := range t.weekly {
		if !known {
			unclear = append(unclear, Reading{Email: whose.email, Service: whose.service})
		}
	}
	for _, list := range [][]Reading{near, barely, unclear} {
		slices.SortFunc(list, func(a, b Reading) int {
			return cmp.Or(cmp.Compare(a.Email, b.Email), cmp.Compare(a.Service, b.Service), cmp.Compare(a.Name, b.Name), cmp.Compare(a.Window, b.Window), a.ResetsAt.Compare(b.ResetsAt))
		})
	}
	return near, barely, unclear
}

func (t *tally) use() []Use {
	sums := map[account]*Use{}
	for id, tokens := range t.tokens {
		whose := account{id.email, tokens.Service}
		sum := sums[whose]
		if sum == nil {
			sum = &Use{Email: id.email, Service: tokens.Service, Counts: map[Kind]int64{}, Complete: true}
			sums[whose] = sum
		}
		_, whole := tokens.Counts[Total]
		sum.Complete = sum.Complete && tokens.Complete && whole
		for kind, n := range tokens.Counts {
			sum.Counts[kind] = min(maxSum, sum.Counts[kind]+min(maxSum, n))
		}
	}
	var out []Use
	for _, sum := range sums {
		out = append(out, *sum)
	}
	slices.SortFunc(out, func(a, b Use) int {
		return cmp.Or(cmp.Compare(a.Email, b.Email), cmp.Compare(a.Service, b.Service))
	})
	return out
}
