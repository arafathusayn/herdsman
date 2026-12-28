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
	// Subject is the token's own name for the sender, and empty when not given. It
	// stays when the email changes. It is never shown.
	Subject string
	Time    time.Time
	Fact    Fact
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
	// Contradictory counts the events that came again as another fact. They are left out.
	Contradictory int
	Skipped       Skipped
}

// Person is somebody who used herdsman in the week.
type Person struct {
	Email   string
	Days    int // on how many days of the week, in UTC
	OnStaff bool
}

// Reading is the highest reading in the week of one limit before one reset.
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
	Complete       bool           // no sender says that something is missing, and every number is known
}

const (
	weekly = 7 * day
	// late is how near to a reset the last reading has to be. The use of a limit
	// only grows, so the last one is then as good as the highest.
	late = day
	// drift is how far apart two resets can be and still be the same one. No event
	// says which account it is about, so nothing else tells them apart.
	drift = 2 * time.Minute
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
	r := Report{Week: week, Bounds: bounds, Staff: len(list)}
	t := tally{}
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
	var facts []*observed
	for _, o := range t {
		if o.contradictory {
			r.Contradictory++
		} else {
			facts = append(facts, o)
		}
	}
	days := daysSeen(facts)
	for _, email := range slices.Sorted(maps.Keys(days)) {
		r.Seen = append(r.Seen, Person{Email: email, Days: len(days[email]), OnStaff: list[email]})
	}
	for _, email := range slices.Sorted(maps.Keys(list)) {
		if days[email] == nil {
			r.NotSeen = append(r.NotSeen, email)
		}
	}
	r.Close, r.Barely, r.Unclear = limits(facts, bounds)
	r.Personal = personal(facts)
	return r, nil
}

// person is one spelling for an email address.
func person(email string) string { return strings.ToLower(strings.TrimSpace(email)) }

// identity is an event of one sender. Whoever copies the id of somebody else's event
// makes another one.
type identity struct{ subject, email, id string }

// observed is what is known of one event, however often and in whatever order it came.
type observed struct {
	email         string // of the latest time that it came
	last          time.Time
	days          map[time.Time]bool
	fact          Fact
	contradictory bool // it also came as another fact, and nobody can say which is right
}

type tally map[identity]*observed

func (t tally) add(e Event) {
	id := identity{subject: e.Subject, id: e.ID}
	if e.Subject == "" {
		id.email = person(e.Email)
	}
	o := t[id]
	if o == nil {
		o = &observed{days: map[time.Time]bool{}, fact: e.Fact}
		t[id] = o
	}
	// Of two emails at one moment any will do, as long as the order does not decide.
	if later := e.Time.Compare(o.last); later > 0 || later == 0 && person(e.Email) > o.email {
		o.email, o.last = person(e.Email), e.Time
	}
	o.days[e.Time.UTC().Truncate(day)] = true
	fact, same := joined(o.fact, e.Fact)
	o.fact, o.contradictory = fact, o.contradictory || !same
}

// joined is what two copies of one event say together. An event with the same id has
// the same facts, except that its numbers of tokens grow, so the highest one counts.
func joined(a, b Fact) (fact Fact, same bool) {
	switch a := a.(type) {
	case Limit:
		b, ok := b.(Limit)
		if !ok || (a.Used == nil) != (b.Used == nil) || a.Used != nil && *a.Used != *b.Used || !a.ResetsAt.Equal(b.ResetsAt) {
			return a, false
		}
		b.Used, b.ResetsAt = a.Used, a.ResetsAt
		return a, a == b
	case Tokens:
		b, ok := b.(Tokens)
		if !ok || a.Service != b.Service || a.Personal != b.Personal {
			return a, false
		}
		counts := map[Kind]int64{}
		maps.Copy(counts, a.Counts)
		for kind, n := range b.Counts {
			counts[kind] = max(counts[kind], n)
		}
		a.Counts, a.Complete = counts, a.Complete && b.Complete
		return a, true
	}
	return a, a == b
}

func daysSeen(facts []*observed) map[string]map[time.Time]bool {
	days := map[string]map[time.Time]bool{}
	for _, o := range facts {
		if days[o.email] == nil {
			days[o.email] = map[time.Time]bool{}
		}
		maps.Copy(days[o.email], o.days)
	}
	return days
}

type account struct{ email, service string }

// named is one limit of a person, over all its periods.
type named struct {
	account
	name   string
	window time.Duration
}

// period is what is known of a limit up to one reset.
type period struct {
	used  *float64  // the highest; nil when there is no number
	last  time.Time // when a number came last
	reset time.Time
	off   bool // the service says that the account does not have the limit
}

func (p *period) take(q period) {
	if q.used != nil && (p.used == nil || *q.used > *p.used) {
		p.used = q.used
	}
	if q.last.After(p.last) {
		p.last = q.last
	}
	if q.reset.After(p.reset) {
		p.reset = q.reset
	}
	p.off = p.off || q.off
}

// periods joins the readings of one limit whose resets are nearly the same. The
// distance is to the earliest of them, so that small steps do not add up. Readings
// without a reset are a period of their own.
func periods(window time.Duration, readings []period) []period {
	near := drift
	if window > 0 {
		near = min(near, window/2)
	}
	slices.SortFunc(readings, func(a, b period) int { return a.reset.Compare(b.reset) })
	var out []period
	var earliest time.Time
	for i, q := range readings {
		if i > 0 && (q.reset.Equal(earliest) || !earliest.IsZero() && q.reset.Sub(earliest) <= near) {
			out[len(out)-1].take(q)
			continue
		}
		out, earliest = append(out, q), q.reset
	}
	return out
}

func limits(facts []*observed, bounds Bounds) (near, barely, unclear []Reading) {
	readings := map[named][]period{}
	hasWeekly := map[account]bool{} // every company account, and whether a weekly limit of it is known
	for _, o := range facts {
		l, ok := o.fact.(Limit)
		if !ok || !l.Company {
			continue
		}
		whose := account{o.email, l.Service}
		hasWeekly[whose] = hasWeekly[whose] || l.Window == weekly
		p := period{used: l.Used, reset: l.ResetsAt, off: !l.Applies}
		if l.Used != nil {
			p.last = o.last
		}
		id := named{whose, l.Name, l.Window}
		readings[id] = append(readings[id], p)
	}
	for id, list := range readings {
		for _, p := range periods(id.window, list) {
			r := Reading{Email: id.email, Service: id.service, Name: id.name, Window: id.window, Used: p.used, ResetsAt: p.reset}
			if p.used != nil && *p.used >= bounds.Near {
				near = append(near, r)
			}
			switch {
			case id.window != weekly:
			case p.used == nil && p.off:
			case p.used == nil:
				unclear = append(unclear, r)
			case *p.used >= bounds.Low:
			case !p.reset.IsZero() && p.reset.Sub(p.last) <= late:
				barely = append(barely, r)
			default:
				unclear = append(unclear, r)
			}
		}
	}
	for whose, known := range hasWeekly {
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

// personal adds up the tokens of personal accounts.
func personal(facts []*observed) []Use {
	sums, tooLarge := map[account]*Use{}, map[account]map[Kind]bool{}
	for _, o := range facts {
		tokens, ok := o.fact.(Tokens)
		if !ok || !tokens.Personal {
			continue
		}
		whose := account{o.email, tokens.Service}
		sum := sums[whose]
		if sum == nil {
			sum = &Use{Email: o.email, Service: tokens.Service, Counts: map[Kind]int64{}, Complete: true}
			sums[whose], tooLarge[whose] = sum, map[Kind]bool{}
		}
		_, whole := tokens.Counts[Total]
		sum.Complete = sum.Complete && tokens.Complete && whole
		for kind, n := range tokens.Counts {
			if tooLarge[whose][kind] = tooLarge[whose][kind] || n > math.MaxInt64-sum.Counts[kind]; !tooLarge[whose][kind] {
				sum.Counts[kind] += n
			}
		}
	}
	var out []Use
	for whose, sum := range sums {
		for kind, is := range tooLarge[whose] {
			if is { // The sum is not known, and no other number stands for it.
				delete(sum.Counts, kind)
				sum.Complete = false
			}
		}
		out = append(out, *sum)
	}
	slices.SortFunc(out, func(a, b Use) int {
		return cmp.Or(cmp.Compare(a.Email, b.Email), cmp.Compare(a.Service, b.Service))
	})
	return out
}
