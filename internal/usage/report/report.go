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
	// Contradictory counts the events that came again as another fact, or without the
	// subject that the same one has. They are left out.
	Contradictory int
	Skipped       Skipped
}

// Person is somebody who used herdsman in the week: one subject, or one email when the
// Collector gave no subject.
type Person struct {
	Email   string
	Days    int // on how many days of the week, in UTC
	OnStaff bool
	Shared  bool // another person has the same address
}

// Reading is the highest reading in the week of one limit before one reset.
type Reading struct {
	Email, Service string
	Name           string        // empty when not given
	Window         time.Duration // 0 when not given
	Used           *float64      // nil when not given
	ResetsAt       time.Time     // zero when not given
	Shared         bool          // another person has the same address
}

// Use is what somebody used of their own account with one service.
type Use struct {
	Email, Service string
	Counts         map[Kind]int64 // without the kinds that nobody gave
	Complete       bool           // no sender says that something is missing, and every number is known
	Shared         bool           // another person has the same address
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
	people, facts, left := t.people()
	r.Contradictory = left
	days := map[int]map[time.Time]bool{}
	for _, f := range facts {
		if days[f.who] == nil {
			days[f.who] = map[time.Time]bool{}
		}
		maps.Copy(days[f.who], f.days)
	}
	seen := map[string]bool{}
	for who, p := range people {
		p.Days, p.OnStaff = len(days[who]), list[p.Email]
		r.Seen, seen[p.Email] = append(r.Seen, p), true
	}
	for _, email := range slices.Sorted(maps.Keys(list)) {
		if !seen[email] {
			r.NotSeen = append(r.NotSeen, email)
		}
	}
	r.Close, r.Barely, r.Unclear = limits(people, facts, bounds)
	r.Personal = personal(people, facts)
	return r, nil
}

// person is one spelling for an email address.
func person(email string) string { return strings.ToLower(strings.TrimSpace(email)) }

// sender is who sent an event, as the Collector checked it: a subject, or an email when
// there is none.
type sender struct{ subject, email string }

// identity is an event of one sender. Whoever copies the id of somebody else's event
// makes another one.
type identity struct {
	sender
	id string
}

// observed is what is known of one event, however often and in whatever order it came.
type observed struct {
	who           int                  // the place in the list of people
	emails        map[string]time.Time // when it last came with each
	last          time.Time
	days          map[time.Time]bool
	fact          Fact
	tops          map[Kind]int64 // the highest numbers of the copies with the same total
	contradictory bool           // it also came as another fact, and nobody can say which is right
}

type tally map[identity]*observed

func (t tally) add(e Event) {
	email := person(e.Email)
	id := identity{sender{subject: e.Subject}, e.ID}
	if e.Subject == "" {
		id.email = email
	}
	o := t[id]
	if o == nil {
		o = &observed{emails: map[string]time.Time{}, days: map[time.Time]bool{}, fact: e.Fact}
		if use, ok := e.Fact.(Tokens); ok {
			o.tops = maps.Clone(use.Counts)
		}
		t[id] = o
	}
	if e.Time.After(o.emails[email]) {
		o.emails[email] = e.Time
	}
	if e.Time.After(o.last) {
		o.last = e.Time
	}
	o.days[e.Time.UTC().Truncate(day)] = true
	if !o.join(e.Fact) {
		o.contradictory = true
	}
	// Only a limit can be read again on another day under the same id.
	if _, limit := e.Fact.(Limit); !limit && len(o.days) > 1 {
		o.contradictory = true
	}
}

// join adds another copy of the event, and says whether it can be one. A copy has the
// same facts, except that its numbers of tokens grow, so the highest total counts.
func (o *observed) join(fact Fact) bool {
	switch a := o.fact.(type) {
	case Limit:
		b, ok := fact.(Limit)
		if !ok || (a.Used == nil) != (b.Used == nil) || a.Used != nil && *a.Used != *b.Used || !a.ResetsAt.Equal(b.ResetsAt) {
			return false
		}
		b.Used, b.ResetsAt = a.Used, a.ResetsAt
		return a == b
	case Tokens:
		b, ok := fact.(Tokens)
		if !ok || a.Service != b.Service || a.Personal != b.Personal {
			return false
		}
		switch higher := compare(a.Counts, b.Counts, Total); {
		case higher < 0:
			o.tops = maps.Clone(b.Counts)
		case higher == 0:
			for kind, n := range b.Counts {
				o.tops[kind] = max(o.tops[kind], n)
			}
		}
		// The numbers of two copies are never mixed. The other kinds decide only
		// between copies with the same total.
		if compare(a.Counts, b.Counts, Kinds...) < 0 {
			a.Counts = b.Counts
		}
		a.Complete = a.Complete && b.Complete
		o.fact = a
		return true
	}
	return o.fact == fact
}

// compare goes by the first of the kinds that is not the same. A number that is not
// given is lower than any other.
func compare(a, b map[Kind]int64, kinds ...Kind) int {
	for _, kind := range kinds {
		x, inA := a[kind]
		y, inB := b[kind]
		switch {
		case inA && !inB:
			return 1
		case inB && !inA:
			return -1
		case x != y:
			return cmp.Compare(x, y)
		}
	}
	return 0
}

// people gives everybody in the order to show them, what they sent, and how many
// events are left out because their copies contradict each other. Nobody's subject
// is in the result.
func (t tally) people() (people []Person, facts []*observed, left int) {
	subjects := map[string]map[string]bool{} // of each email
	checked := map[identity]bool{}           // the events with a subject, by their emails
	for id, o := range t {
		if id.subject == "" {
			continue
		}
		for email := range o.emails {
			if subjects[email] == nil {
				subjects[email] = map[string]bool{}
			}
			subjects[email][id.subject] = true
			checked[identity{sender{email: email}, id.id}] = true
		}
	}
	sent, latest := map[sender][]*observed{}, map[sender]map[string]time.Time{}
	for id, o := range t {
		// A copy without the subject says less than the one with it, and cannot change it.
		if o.contradictory || checked[id] {
			left++
			continue
		}
		who := id.sender
		if who.subject == "" && len(subjects[who.email]) == 1 {
			for subject := range subjects[who.email] { // Nobody else has the address.
				who = sender{subject: subject}
			}
		}
		if latest[who] == nil {
			latest[who] = map[string]time.Time{}
		}
		for email, at := range o.emails {
			if at.After(latest[who][email]) {
				latest[who][email] = at
			}
		}
		sent[who] = append(sent[who], o)
	}
	emails, using := map[sender]string{}, map[string]int{}
	for who, times := range latest {
		// Of two emails at one moment any will do, as long as it is the same each time.
		emails[who] = slices.MaxFunc(slices.Collect(maps.Keys(times)), func(a, b string) int {
			return cmp.Or(times[a].Compare(times[b]), cmp.Compare(a, b))
		})
		using[emails[who]]++
	}
	order := slices.SortedFunc(maps.Keys(sent), func(a, b sender) int {
		return cmp.Or(cmp.Compare(emails[a], emails[b]), cmp.Compare(a.subject, b.subject))
	})
	for i, who := range order {
		people = append(people, Person{Email: emails[who], Shared: using[emails[who]] > 1})
		for _, o := range sent[who] {
			o.who = i
		}
		facts = append(facts, sent[who]...)
	}
	return people, facts, left
}

// account is what a person has with one service.
type account struct {
	who     int
	service string
}

func byAccount(a, b account) int {
	return cmp.Or(cmp.Compare(a.who, b.who), cmp.Compare(a.service, b.service))
}

// named is one limit of an account, over all its periods.
type named struct {
	name   string
	window time.Duration
}

// period is what is known of a limit up to one reset.
type period struct {
	used  *float64 // the highest; nil when there is no number
	reset time.Time
	late  bool // a number came shortly before the reset that it came with
	off   bool // the service says that the account does not have the limit
}

func (p *period) take(q period) {
	if q.used != nil && (p.used == nil || *q.used > *p.used) {
		p.used = q.used
	}
	if q.reset.After(p.reset) {
		p.reset = q.reset
	}
	p.late, p.off = p.late || q.late, p.off || q.off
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

func limits(people []Person, facts []*observed, bounds Bounds) (near, barely, unclear []Reading) {
	accounts := map[account]map[named][]period{}
	for _, o := range facts {
		l, ok := o.fact.(Limit)
		if !ok || !l.Company {
			continue
		}
		whose, id := account{o.who, l.Service}, named{l.Name, l.Window}
		if accounts[whose] == nil {
			accounts[whose] = map[named][]period{}
		}
		accounts[whose][id] = append(accounts[whose][id], period{
			used: l.Used, reset: l.ResetsAt, off: !l.Applies,
			late: l.Used != nil && !l.ResetsAt.IsZero() && l.ResetsAt.Sub(o.last) <= late,
		})
	}
	for _, whose := range slices.SortedFunc(maps.Keys(accounts), byAccount) {
		p := people[whose.who]
		blank := Reading{Email: p.Email, Shared: p.Shared, Service: whose.service}
		readings := accounts[whose]
		names := slices.SortedFunc(maps.Keys(readings), func(a, b named) int {
			return cmp.Or(cmp.Compare(a.name, b.name), cmp.Compare(a.window, b.window))
		})
		if !slices.ContainsFunc(names, func(n named) bool { return n.window == weekly }) {
			unclear = append(unclear, blank)
		}
		for _, id := range names {
			for _, p := range periods(id.window, readings[id]) {
				r := blank
				r.Name, r.Window, r.Used, r.ResetsAt = id.name, id.window, p.used, p.reset
				if p.used != nil && *p.used >= bounds.Near {
					near = append(near, r)
				}
				switch {
				case id.window != weekly || p.used == nil && p.off || p.used != nil && *p.used >= bounds.Low:
				case p.late:
					barely = append(barely, r)
				default:
					unclear = append(unclear, r)
				}
			}
		}
	}
	return near, barely, unclear
}

// personal adds up the tokens of personal accounts.
func personal(people []Person, facts []*observed) (out []Use) {
	accounts := map[account][]*observed{}
	for _, o := range facts {
		if use, ok := o.fact.(Tokens); ok && use.Personal {
			whose := account{o.who, use.Service}
			accounts[whose] = append(accounts[whose], o)
		}
	}
	for _, whose := range slices.SortedFunc(maps.Keys(accounts), byAccount) {
		p := people[whose.who]
		sum := Use{Email: p.Email, Shared: p.Shared, Service: whose.service, Counts: map[Kind]int64{}, Complete: true}
		tooLarge := map[Kind]bool{}
		for _, o := range accounts[whose] {
			use := o.fact.(Tokens)
			_, whole := use.Counts[Total]
			sum.Complete = sum.Complete && use.Complete && whole && maps.Equal(use.Counts, o.tops)
			for kind, n := range use.Counts {
				if tooLarge[kind] = tooLarge[kind] || n > math.MaxInt64-sum.Counts[kind]; !tooLarge[kind] {
					sum.Counts[kind] += n
				}
			}
		}
		for kind, is := range tooLarge {
			if is { // The sum is not known, and no other number stands for it.
				delete(sum.Counts, kind)
				sum.Complete = false
			}
		}
		out = append(out, sum)
	}
	return out
}
