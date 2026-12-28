package usage

import (
	"context"
	"maps"
	"slices"
	"time"
)

// maxLate is how old the newest work of a record can be when it arrives.
const maxLate = 7 * day

// Source is who sent a record, both from the credential that it was sent with.
type Source struct{ Person, Installation string }

// Series names one row of numbers that only grows. Two computers, two memberships or
// two links are two series, and their numbers add up.
type Series struct {
	Session, Service string
	Model            string // empty when not given
	// Day is the day of the work, by the computer's own clock in UTC, as in a Report.
	Day time.Time
	// A person who leaves a project and comes back has another membership, and a
	// repository that is linked again has another link. The Cloud numbers both.
	Project    string
	Membership int64
	Repository string
	Link       int64
}

// Record is a snapshot of one series, as a computer sent it. The account never changes.
type Record struct {
	Series
	Account Account
	Tally
	// First and Last are the first and the last work in it, by the computer's clock.
	First, Last time.Time
	// Clock is how the computer's clock stood to the Cloud's.
	Clock Clock
}

// Clock compares the computer's clock with the Cloud's at one answer of the Cloud: the
// one that told of the memberships and links, or a later one. Server is the Cloud's
// time in that answer. Sent and Received are the computer's time before and after it.
//
// It needs no tolerance. The answer was made after Sent and before Received, so what
// happened after Received happened after Server, whatever both clocks say. For that,
// Server has to be as exact as the dates of the intervals: a time that was cut to the
// second would lie before a membership that began in that second.
type Clock struct{ Sent, Received, Server time.Time }

func (c Clock) good() bool {
	return sane(c.Sent) && sane(c.Received) && sane(c.Server) && !c.Received.Before(c.Sent)
}

// earliest and latest are the bounds of a moment, by the Cloud's clock.
func (c Clock) earliest(at time.Time) time.Time { return at.Add(c.Server.Sub(c.Received)).UTC() }
func (c Clock) latest(at time.Time) time.Time   { return at.Add(c.Server.Sub(c.Sent)).UTC() }

// Check says whether the record can be right.
func (r Record) Check() error {
	if !name(r.Session) || !name(r.Service) || !optional(r.Model) || !name(r.Project) || !name(r.Repository) ||
		!r.Account.good() || !r.Counts.good() || r.Tops != nil || !r.Clock.good() ||
		!sane(r.First) || !sane(r.Last) || r.Last.Before(r.First) ||
		!midnight(r.Day) || r.First.Before(r.Day) || !r.Last.Before(r.Day.Add(day)) {
		return ErrFact
	}
	return nil
}

// Entry is what is known of one series.
type Entry struct {
	Source
	Series
	Account Account
	Tally
	// First and Last bound the work of every snapshot in it, by the Cloud's clock.
	First, Last time.Time
	// SetAside says that it also came with the other kind of account. Neither counts.
	SetAside bool
}

func entry(from Source, r Record) Entry {
	r.Day = r.Day.UTC()
	return Entry{Source: from, Series: r.Series, Account: r.Account, Tally: r.Tally, First: r.Clock.earliest(r.First), Last: r.Clock.latest(r.Last)}
}

func (e Entry) join(o Entry) Entry {
	if o.First.Before(e.First) {
		e.First = o.First
	}
	if o.Last.After(e.Last) {
		e.Last = o.Last
	}
	if e.SetAside = e.SetAside || e.Account != o.Account; !e.SetAside {
		e.Tally = e.Tally.join(o.Tally)
	}
	return e
}

func (e Entry) same(o Entry) bool {
	return e.SetAside == o.SetAside && e.Tally.same(o.Tally) && e.First.Equal(o.First) && e.Last.Equal(o.Last)
}

// counts says whether the entry already has all the numbers of another snapshot.
func (e Entry) counts(o Entry) bool {
	return !e.SetAside && e.Account == o.Account && e.Tally.same(e.Tally.join(o.Tally))
}

// Verdict is what became of a record. All but Accepted are for good.
type Verdict string

const (
	Accepted Verdict = "accepted"
	// Unreadable is a record that can never be right.
	Unreadable Verdict = "unreadable"
	// Outside is work that is not wholly inside that membership and that link. One that
	// does not exist gives the same answer.
	Outside Verdict = "outside"
	// Late is work that ended more than 7 days ago.
	Late Verdict = "late"
	// Ahead is work after now, so the computer's clock was set in between.
	Ahead Verdict = "ahead"
)

// Interval is a time in the past or up to now. To is zero while it lasts.
type Interval struct{ From, To time.Time }

func (i Interval) covers(first, last time.Time) bool {
	return !first.Before(i.From) && (i.To.IsZero() || last.Before(i.To))
}

// Past gives the intervals as the Cloud's own dates have them, also those that ended.
type Past interface {
	Membership(project, person string, generation int64) (Interval, bool, error)
	Link(project, repository string, generation int64) (Interval, bool, error)
}

// ProjectStore keeps the records.
type ProjectStore interface {
	// WriteProjects is as ReportStore.WriteReports. The intervals and the entries are
	// read in the same state that is written.
	WriteProjects(ctx context.Context, change func(ProjectTx) error) error
	// EachEntry gives the entries for which Question.LetsEntry is true, in any order,
	// and no others: the filter belongs in the query. take does not use the store.
	EachEntry(ctx context.Context, project string, q Question, take func(Entry)) error
}

// ProjectTx is one change. It sees its own writes.
type ProjectTx interface {
	Past
	Entry(Source, Series) (Entry, bool, error)
	PutEntry(Entry) error
}

// Projects has the rules for work in projects.
type Projects struct {
	store ProjectStore
	now   func() time.Time
}

// NewProjects returns the rules over a store. now is the Cloud's clock.
func NewProjects(store ProjectStore, now func() time.Time) *Projects { return &Projects{store, now} }

// Accept decides about each record that a computer sent, and keeps the accepted ones,
// in one step. What was accepted stays, whatever moves later. After an error nothing is
// kept, and the same records can come again.
func (p *Projects) Accept(ctx context.Context, from Source, records []Record) ([]Verdict, error) {
	if from.Person == "" || from.Installation == "" {
		return nil, errNobody
	}
	verdicts := make([]Verdict, len(records))
	err := p.store.WriteProjects(ctx, func(tx ProjectTx) error {
		now := p.now()
		for i, record := range records {
			verdicts[i] = Unreadable
			if record.Check() != nil {
				continue
			}
			var err error
			if verdicts[i], err = accept(tx, now, entry(from, record), record.Clock); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return verdicts, nil
}

func accept(tx ProjectTx, now time.Time, e Entry, clock Clock) (Verdict, error) {
	kept, found, err := tx.Entry(e.Source, e.Series)
	if err != nil {
		return "", err
	}
	verdict, err := decide(tx, now, e, clock)
	switch {
	case err != nil:
		return "", err
	case verdict != Accepted && found && kept.counts(e):
		return Accepted, nil // It was accepted before, and only the answer got lost.
	case verdict != Accepted:
		return verdict, nil
	case !found:
		return Accepted, tx.PutEntry(e)
	}
	if joined := kept.join(e); !joined.same(kept) {
		return Accepted, tx.PutEntry(joined)
	}
	return Accepted, nil
}

func decide(past Past, now time.Time, e Entry, clock Clock) (Verdict, error) {
	// The earliest that the last work can have been. Both rules about now need the
	// bound that does not blame a slow answer on the computer.
	last := e.Last.Add(clock.Sent.Sub(clock.Received))
	switch {
	case last.After(now):
		return Ahead, nil
	case now.Sub(last) > maxLate:
		return Late, nil
	}
	for _, look := range []func() (Interval, bool, error){
		func() (Interval, bool, error) { return past.Membership(e.Project, e.Person, e.Membership) },
		func() (Interval, bool, error) { return past.Link(e.Project, e.Repository, e.Link) },
	} {
		if interval, found, err := look(); err != nil {
			return "", err
		} else if !found || !interval.covers(e.First, e.Last) {
			return Outside, nil
		}
	}
	return Accepted, nil
}

// ProjectUse is what was used in one project.
type ProjectUse struct {
	Project string
	People  []MemberUse
	// Tokens is the sum of the project, as far as somebody may see it. It is there only
	// for those who may see more of the project than their own work.
	Tokens []Use
}

// MemberUse is what one person used in a project.
type MemberUse struct {
	Person string
	Tokens []Use
	// SetAside counts the series that contradict themselves. They are in no number.
	SetAside int
}

// Ask answers a question about one project, or about all when it is empty. What the
// filter does not let through leaves no trace in the answer, so a project of which
// nothing passes and one that does not exist look the same.
func (p *Projects) Ask(ctx context.Context, project string, q Question) ([]ProjectUse, error) {
	if !q.In.good() {
		return nil, ErrPeriod
	}
	entries := map[string]map[string][]Entry{}
	err := p.store.EachEntry(ctx, project, q, func(e Entry) {
		// The store has done this already. A store that forgets it shows nothing.
		if !q.LetsEntry(project, e) {
			return
		}
		if entries[e.Project] == nil {
			entries[e.Project] = map[string][]Entry{}
		}
		entries[e.Project][e.Person] = append(entries[e.Project][e.Person], e)
	})
	if err != nil {
		return nil, err
	}
	var out []ProjectUse
	for _, id := range slices.Sorted(maps.Keys(entries)) {
		one, all := ProjectUse{Project: id}, []used(nil)
		for _, person := range slices.Sorted(maps.Keys(entries[id])) {
			member, tokens := MemberUse{Person: person}, []used(nil)
			for _, e := range entries[id][person] {
				if e.SetAside {
					member.SetAside++
					continue
				}
				tokens = append(tokens, used{e.Service, e.Account, e.Tally})
			}
			member.Tokens = sum(tokens)
			one.People, all = append(one.People, member), append(all, tokens...)
		}
		if _, admin := q.May.Projects[id]; admin || q.May.All {
			one.Tokens = sum(all)
		}
		out = append(out, one)
	}
	return out, nil
}
