// Package usage has the Cloud's rules about the use of AI services: what counts, what
// counts once, and which project a piece of work belongs to. It owns the ports. How a
// computer's message is written, and where the facts are kept, is the business of the
// adapters around it.
//
// There are two kinds of facts, and they are never added together, because they are
// about the same work:
//
//   - A Report is about a person. It names no project. See Reports.
//   - A Record is about work in one repository of one project. See Projects.
//
// All numbers are what the person's computer said. Nobody checked them.
package usage

import (
	"cmp"
	"errors"
	"maps"
	"math"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	day = 24 * time.Hour
	// maxText is the most bytes of an id, and of a name that is not the name of a limit.
	maxText = 320
)

// Kind is what a number of tokens counts. The kinds are the service's own and can
// overlap.
type Kind string

const (
	Total      Kind = "total" // the number that the service itself calls its use
	Input      Kind = "input"
	Output     Kind = "output"
	CacheRead  Kind = "cache_read"
	CacheWrite Kind = "cache_write"
)

// Kinds gives every kind. Two snapshots are compared in this order.
func Kinds() [5]Kind { return [...]Kind{Total, Input, Output, CacheRead, CacheWrite} }

// Counts has a number for each kind that is given.
type Counts map[Kind]int64

func (c Counts) good() bool {
	kinds := Kinds()
	for kind, n := range c {
		if !slices.Contains(kinds[:], kind) || n < 0 {
			return false
		}
	}
	return true
}

// compare goes by the first of the kinds that is not the same. A number that is not
// given is lower than any other.
func compare(a, b Counts, kinds ...Kind) int {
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

// Account says whose AI account was used.
type Account string

const (
	Company  Account = "company"
	Personal Account = "personal"
)

func (a Account) good() bool { return a == Company || a == Personal }

// Tally is a number of tokens that grows while a session runs. It joins every snapshot
// that came, so the order and the repeats do not matter.
type Tally struct {
	// Counts is the largest whole snapshot. The numbers of two are never mixed.
	Counts Counts
	// Tops has the highest numbers of the snapshots with the same total. It is nil in
	// a snapshot, and only for stores to keep.
	Tops Counts
	// Complete is false when any snapshot said that something is missing.
	Complete bool
}

func (t Tally) tops() Counts {
	if t.Tops == nil {
		return t.Counts
	}
	return t.Tops
}

func (t Tally) join(o Tally) Tally {
	kinds := Kinds()
	out := Tally{Counts: t.Counts, Tops: maps.Clone(t.tops()), Complete: t.Complete && o.Complete}
	switch higher := compare(t.Counts, o.Counts, Total); {
	case higher < 0:
		out.Tops = maps.Clone(o.tops())
	case higher == 0:
		for kind, n := range o.tops() {
			if out.Tops == nil {
				out.Tops = Counts{}
			}
			out.Tops[kind] = max(out.Tops[kind], n)
		}
	}
	if compare(t.Counts, o.Counts, kinds[:]...) < 0 {
		out.Counts = o.Counts
	}
	return out
}

func (t Tally) same(o Tally) bool {
	return t.Complete == o.Complete && maps.Equal(t.Counts, o.Counts) && maps.Equal(t.tops(), o.tops())
}

// Whole says whether the tally can stand for all that was used.
func (t Tally) Whole() bool {
	_, total := t.Counts[Total]
	return t.Complete && total && maps.Equal(t.Counts, t.tops())
}

// Use is a sum of tokens of one service and one kind of account.
type Use struct {
	Service string
	Account Account
	Counts  Counts // without the kinds that nobody gave
	// Complete is false when something is known to be missing, or when the numbers of
	// one session contradict each other.
	Complete bool
}

// sums adds up for each service and account, and keeps nothing else of what it adds.
type sums struct {
	room
	of map[group]*sum
}

type group struct {
	service string
	account Account
}

type sum struct {
	Use
	tooLarge map[Kind]bool
}

func (s *sums) add(u Use) {
	g := group{u.Service, u.Account}
	one := s.of[g]
	if one == nil {
		if !s.fits(1000 + len(u.Service)) {
			return
		}
		one = &sum{Use{Service: u.Service, Account: u.Account, Counts: Counts{}, Complete: true}, map[Kind]bool{}}
		if s.of == nil {
			s.of = map[group]*sum{}
		}
		s.of[g] = one
	}
	one.Complete = one.Complete && u.Complete
	for kind, n := range u.Counts {
		if n > math.MaxInt64-one.Counts[kind] {
			one.tooLarge[kind] = true
		} else {
			one.Counts[kind] += n
		}
	}
}

// uses gives the sums in the order of their names.
func (s *sums) uses() (out []Use) {
	for _, g := range slices.SortedFunc(maps.Keys(s.of), func(a, b group) int {
		return cmp.Or(cmp.Compare(a.service, b.service), cmp.Compare(a.account, b.account))
	}) {
		one := s.of[g]
		for kind := range one.tooLarge { // The sum is not known, and no other number stands for it.
			delete(one.Counts, kind)
			one.Complete = false
		}
		out = append(out, one.Use)
	}
	return out
}

// mostKept is how many bytes a part of an answer keeps at most while it reads, about. What
// people really have is far below it: a year of one person with a hundred readings a day of
// a limit that is never the same needs 8 MB.
const mostKept = 16 << 20

// ErrTooMuch says that the answer to a question is too large. One about a shorter time has
// less. There is no answer then, and never a part of one.
var ErrTooMuch = errors.New("usage: too much for one answer")

// room counts what is kept while an answer is added up.
type room struct{ kept int }

// fits says whether so many bytes more can be kept.
func (r *room) fits(more int) bool {
	r.kept += more
	return r.err() == nil
}

func (r *room) err() error {
	if r.kept > mostKept {
		return ErrTooMuch
	}
	return nil
}

// Filter is what the rights let somebody see. The zero Filter lets nothing through. It
// is applied to each fact, before anything is added up.
type Filter struct {
	All   bool
	Owner string // whose own facts pass, when it is not empty
	// Projects lets the records of a project through whose work began after this time:
	// the start of the present term of its admin, to the millisecond. Work of the same
	// millisecond can be from before the term.
	Projects map[string]time.Time
}

// Same says whether both let the same through.
func (f Filter) Same(other Filter) bool {
	return f.All == other.All && f.Owner == other.Owner && maps.EqualFunc(f.Projects, other.Projects, time.Time.Equal)
}

// Person says whether what is about a person, and about no project, passes.
func (f Filter) Person(person string) bool {
	return f.All || f.Owner != "" && f.Owner == person
}

// Project says whether a person's work in a project, begun at a time, passes.
func (f Filter) Project(project, person string, began time.Time) bool {
	return f.Person(person) || f.whole(project, began)
}

// whole says whether work in a project passes whoever did it. Only such work is in a sum.
func (f Filter) whole(project string, began time.Time) bool {
	since, admin := f.Projects[project]
	return f.All || admin && began.After(since)
}

// Period is some whole days in UTC, from the start of From to the start of To.
type Period struct{ From, To time.Time }

// Has says whether a moment is in the period.
func (p Period) Has(at time.Time) bool { return !at.Before(p.From) && at.Before(p.To) }

func (p Period) good() bool { return midnight(p.From) && midnight(p.To) && p.From.Before(p.To) }

// ErrPeriod is a period that is not some whole days.
var ErrPeriod = errors.New("usage: a period is one whole day in UTC or more")

// Question is what somebody asks.
type Question struct {
	May    Filter
	In     Period
	Person string // only what is about them; empty for everybody
}

func (q Question) about(person string) bool { return q.Person == "" || q.Person == person }

// LetsReport says whether a report belongs to the answer.
func (q Question) LetsReport(k Kept) bool {
	return q.May.Person(k.Person) && q.about(k.Person) && slices.ContainsFunc(k.Seen, q.In.Has)
}

// LetsEntry says whether an entry belongs to the answer about a project, or about all
// projects when it is empty.
func (q Question) LetsEntry(project string, e Entry) bool {
	return q.May.Project(e.Project, e.Person, e.First) && q.about(e.Person) && q.In.Has(e.Day) && (project == "" || project == e.Project)
}

// cut is a time as the stores keep it: whole milliseconds in UTC. The rules give no
// other time to a store, so that nothing is different when it comes back.
func cut(at time.Time) time.Time { return at.UTC().Truncate(time.Millisecond) }

func midnight(at time.Time) bool { return at.Equal(at.UTC().Truncate(day)) }

// sane says whether a computer can have meant this time. Within these years no
// difference of two times is too large to hold.
func sane(at time.Time) bool { y := at.UTC().Year(); return y >= 2000 && y < 2200 }

// name says whether a text can be a name or an id. One that a terminal would obey is
// none.
func name(text string) bool { return text != "" && optional(text) }

func optional(text string) bool { return len(text) <= maxText && printable(text) }

func printable(text string) bool { return each(text, unicode.IsPrint) }

// shown is for the name of a limit, which is what the AI tool calls it. rc.1 sends it as it
// is and loses what is refused, so every kind of space can be in it. What a terminal would
// obey cannot, and nothing that nobody sees, such as a letter without a width.
func shown(text string) bool { return each(text, unicode.IsGraphic) }

func each(text string, is func(rune) bool) bool {
	return utf8.ValidString(text) && !strings.ContainsFunc(text, func(r rune) bool { return !is(r) })
}
