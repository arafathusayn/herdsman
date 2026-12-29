package usage

import (
	"cmp"
	"context"
	"time"
)

// maxLate is how old the newest work of a record can be when it arrives.
const maxLate = 7 * day

const (
	// maxRun is the most time between a sample and the work that is dated by it.
	maxRun = 31 * day
	// maxTook is the most time that the request of a sample can have taken.
	maxTook = time.Minute
	// driftPart is how much the computer's clock can be wrong about a length of time that
	// the Cloud's clock measures: one part in 2,000, which is as fast as a system turns
	// its clock towards the right time. It is for both clocks together.
	driftPart = 2000
)

// Source is who sent a record, both from the credential that it was sent with.
type Source struct{ Person, Installation string }

// Series names one row of numbers that only grows. Two computers, two memberships or
// two links are two series, and their numbers add up.
type Series struct {
	Session, Service string
	Model            string // empty when not given
	// Day is the day of the work in UTC by the Cloud's clock: that of the sample's time
	// plus First, and also plus Last. Nobody knows how long the answer was on its way, so
	// it is an estimate: work soon after midnight can have the day before. No right goes
	// by it, only the period of a question. The day of the computer's own calendar is
	// nowhere in a record. Only a Report goes by that one.
	Day time.Time
	// Run is the computer's name for one unbroken run of its clock. See Sample. The
	// numbers of each run begin at zero, because those of all runs are added up.
	Run string
	// A person who leaves a project and comes back has another membership, and a
	// repository that is linked again has another link. The Cloud numbers both.
	Project    string
	Membership int64
	Repository string
	Link       int64
}

// Record is a snapshot of one series, as a computer sent it. The account and the sample
// never change.
type Record struct {
	Series
	Account Account
	Tally
	Sample Sample
	// First and Last are the first and the last work in it, as the time since the answer
	// of the sample arrived. Both are rounded down to whole milliseconds, so that work in
	// the last one of a day stays in that day.
	First, Last time.Duration
}

// Sample ties the work of one run to the Cloud's clock, by one answer of the Cloud. No
// time of the computer's own calendar is in a record, so setting that has no effect.
//
// The computer measures Took and the times of a record with one monotonic clock. A run
// ends when that clock may have stopped or begun anew: with the program, when the
// computer slept, and when its calendar and its monotonic clock moved apart. It also ends
// with a Stale verdict, and when the computer learns of a new membership or link: work
// is dated with some seconds of doubt, and by an older sample it would seem to begin
// before them. Then the answer that told of it, or a later one, begins another run with
// other series, and work in between has no record. The Cloud cannot see whether a
// computer keeps to this.
type Sample struct {
	// Clock is the Cloud's name for the run of its own clock that Server is from, as that
	// answer had it. See Past.
	Clock string
	// Server is the Cloud's time in that answer, cut to the millisecond as the dates of
	// the intervals are. Cut to the second, it would lie before a membership that began
	// in that second.
	Server time.Time
	// Took is the time from before the request to after the answer, in whole
	// milliseconds, rounded up.
	Took time.Duration
}

func (s Sample) good() bool {
	return name(s.Clock) && sane(s.Server) && s.Server.Equal(cut(s.Server)) && s.Took >= 0 && s.Took <= maxTook && s.Took%time.Millisecond == 0
}

func (s Sample) same(o Sample) bool {
	return s.Clock == o.Clock && s.Server.Equal(o.Server) && s.Took == o.Took
}

// at is the time of the Cloud's clock when nothing was slow. earliest and latest are
// its bounds: the answer was made while the request ran, and the clock can drift.
func (s Sample) at(since time.Duration) time.Time { return s.Server.Add(since).UTC() }
func (s Sample) earliest(since time.Duration) time.Time {
	return cut(s.at(since - since/driftPart))
}
func (s Sample) latest(since time.Duration) time.Time {
	// A clock that is slow by one part in 2,000 misses one part in 1,999 of what it shows,
	// also while the request ran. Server and since were both rounded down by up to a
	// millisecond, and the clock can have missed a part of what since lost. The result is
	// rounded up.
	span := since + s.Took + time.Millisecond
	missed := (span + driftPart - 2) / (driftPart - 1)
	return cut(s.at(span + missed + 2*time.Millisecond - 1))
}

// Check says whether the record can be right.
func (r Record) Check() error {
	if !name(r.Session) || !name(r.Run) || !name(r.Service) || !optional(r.Model) || !name(r.Project) || !name(r.Repository) ||
		!r.Account.good() || !r.Counts.good() || r.Tops != nil || !r.Sample.good() ||
		r.First < 0 || r.Last < r.First || r.Last > maxRun || r.First%time.Millisecond != 0 || r.Last%time.Millisecond != 0 ||
		!r.Day.Equal(r.Sample.at(r.First).Truncate(day)) || !r.Day.Equal(r.Sample.at(r.Last).Truncate(day)) {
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
	Sample Sample
	// First and Last bound the work of every snapshot in it, by the Cloud's clock.
	First, Last time.Time
	// SetAside says that it also came with the other kind of account, or with another
	// sample for the same run. Neither counts.
	SetAside bool
}

func entry(from Source, r Record) Entry {
	r.Day, r.Sample.Server = r.Day.UTC(), r.Sample.Server.UTC()
	return Entry{Source: from, Series: r.Series, Account: r.Account, Tally: r.Tally, Sample: r.Sample, First: r.Sample.earliest(r.First), Last: r.Sample.latest(r.Last)}
}

func (e Entry) join(o Entry) Entry {
	if o.First.Before(e.First) {
		e.First = o.First
	}
	if o.Last.After(e.Last) {
		e.Last = o.Last
	}
	if e.SetAside = e.SetAside || e.Account != o.Account || !e.Sample.same(o.Sample); !e.SetAside {
		e.Tally = e.Tally.join(o.Tally)
	}
	return e
}

func (e Entry) same(o Entry) bool {
	return e.SetAside == o.SetAside && e.Tally.same(o.Tally) && e.First.Equal(o.First) && e.Last.Equal(o.Last)
}

// has says whether the entry already has all of another snapshot: its numbers and all
// of its time.
func (e Entry) has(o Entry) bool {
	joined := e.join(o)
	return !e.SetAside && !joined.SetAside && joined.same(e)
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
	// Ahead is work after now, so the times are not from one unbroken run.
	Ahead Verdict = "ahead"
	// Stale is work that the Cloud cannot date for certain: another run of its own
	// clock began between the sample and the end of the work, or it does not know the run. This
	// is said before any other reason but Unreadable. Older work of the same run can still
	// count.
	//
	// The computer takes a fresh sample and begins another run with it. It never gives
	// refused work another date. While the Cloud does not know the time, it gives no
	// sample, so a fresh one is not stale until the next run.
	Stale Verdict = "stale"
)

// Interval is a time in the past or up to now. To is zero while it lasts.
type Interval struct{ From, To time.Time }

func (i Interval) covers(first, last time.Time) bool {
	return !first.Before(i.From) && (i.To.IsZero() || last.Before(i.To))
}

// Past gives the intervals as the Cloud's own dates have them, also those that ended.
//
// The dates that the Cloud writes never go backwards, and this holds for all of it. There
// are two kinds:
//
//   - A change of rights is the start or the end of a membership, of a link or of a term as
//     admin. Each gets a date of its own, after every date before it: the time of the
//     clock, or one millisecond after the latest date when the clock is not after that.
//   - An acceptance only gives a lower bound for later dates. Its time is not before the
//     latest date, and can be the same millisecond as that of another acceptance.
//
// So each change of rights is dated after all work that was accepted before it, whatever
// the clock shows. While the clock is behind the latest date, nobody knows the time. Then
// there is no sample, and no work is accepted.
//
// The time in a sample is only given and not written. That is why a sample has the run of
// the clock.
type Past interface {
	Membership(project, person string, generation int64) (Interval, bool, error)
	Link(project, repository string, generation int64) (Interval, bool, error)
	// Clock gives the end of a run of the Cloud's clock: the latest date that the Cloud had
	// written before the next run began. It is zero for the run that goes on, and also for
	// one in which no date was written, so only Run says which one goes on.
	//
	// Not found is an answer for good: there never was such a run, or the store removed it,
	// because it ended more than 38 days ago or because no date was written in it. No work of
	// it can count any more: without a date it ended at the latest one from before it began,
	// and each of its samples is from that date or after it. A store that
	// cannot tell at the moment gives an error, and the computer sends the same records
	// again.
	Clock(run string) (end time.Time, found bool, err error)
}

// ProjectStore keeps the records. All times in them and in the intervals are whole
// milliseconds in UTC.
type ProjectStore interface {
	// WriteProjects is as ReportStore.WriteReports. The intervals and the entries are
	// read in the same state that is written.
	WriteProjects(ctx context.Context, change func(ProjectTx) error) error
	// EachEntry gives the entries for which Question.LetsEntry is true, in any order,
	// and no others: the filter belongs in the query. take does not use the store.
	EachEntry(ctx context.Context, project string, q Question, take func(Entry)) error
	// NextWork gives the first place after this one of which EachEntry has something for the
	// question. Every place is after the zero one.
	NextWork(ctx context.Context, project string, q Question, after Place) (next Place, found bool, err error)
	// EachWork gives the tokens of the entries of one project that the filter lets through
	// whoever did the work, and that are not set aside, in parts as ReportStore.EachTokens.
	// began is the earliest start of the work in a part.
	EachWork(ctx context.Context, project string, q Question, take func(u Use, began time.Time)) error
}

// ProjectTx is one change. It sees its own writes.
type ProjectTx interface {
	RoomTx
	Past
	Entry(Source, Series) (Entry, bool, error)
	PutEntry(Entry) error
	// Latest gives the latest date that the Cloud has written for anything. SetLatest notes
	// a later one, exactly as it is, and an earlier one has no effect. It is one date for
	// the whole Cloud, and everything that writes a date reads and moves it in the same
	// change.
	//
	// Nothing else here moves it. PutEntry and BeginRun do not, and two acceptances can
	// share a millisecond. So a store that adds a millisecond with every write, as it has
	// to for a change of rights, needs another way to write these.
	Latest() (time.Time, error)
	SetLatest(at time.Time) error
	// Run gives the run of the Cloud's clock that goes on. It is empty before the first.
	// BeginRun ends it at the latest date, which stays as it is, and begins another one.
	Run() (ClockRun, error)
	BeginRun(ClockRun) error
}

// Projects has the rules for work in projects. StartProjects gives them.
type Projects struct {
	store ProjectStore
	now   func() (time.Time, error)
	run   string // of the Cloud's clock
}

// On gives the same rules over another view of the same data: that of one transaction, or
// one that asks for the rights in each write.
func (p *Projects) On(store ProjectStore) *Projects {
	on := *p
	on.store = store
	return &on
}

// Accept decides about each record that a computer sent, and keeps the accepted ones,
// in one step. What was accepted stays, whatever moves later. After an error nothing is
// kept, and the same records can come again.
//
// A record that comes again gets a new verdict, which can be another one. When all of it
// is in what is kept already, it is accepted again.
func (p *Projects) Accept(ctx context.Context, from Source, records []Record) ([]Verdict, error) {
	if from.Person == "" || from.Installation == "" {
		return nil, errNobody
	}
	verdicts := make([]Verdict, len(records))
	err := p.store.WriteProjects(ctx, func(tx ProjectTx) error {
		now, err := p.time(tx)
		if err != nil {
			return err
		}
		return within(tx, from.Person, func() error {
			for i, record := range records {
				verdicts[i] = Unreadable
				if record.Check() != nil {
					continue
				}
				if verdicts[i], err = accept(tx, now, p.run, entry(from, record), record.Sample.earliest(record.Last)); err != nil {
					return err
				}
			}
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	return verdicts, nil
}

func accept(tx ProjectTx, now time.Time, run string, e Entry, earliest time.Time) (Verdict, error) {
	kept, found, err := tx.Entry(e.Source, e.Series)
	if err != nil {
		return "", err
	}
	verdict, err := decide(tx, now, run, e, earliest)
	switch {
	case err != nil:
		return "", err
	case verdict != Accepted && found && kept.has(e):
		return Accepted, nil // It was accepted before, and only the answer got lost.
	case verdict != Accepted:
		return verdict, nil
	case !found:
		return Accepted, put(tx, now, e)
	}
	if joined := kept.join(e); !joined.same(kept) {
		return Accepted, put(tx, now, joined)
	}
	return Accepted, nil
}

// put keeps an entry. No work in it begins after now, so every later change of rights has a
// later date. Only what is kept needs this: if a request without effect moved the date, one
// while the clock is far ahead would stop everything after it is set right.
func put(tx ProjectTx, now time.Time, e Entry) error {
	if err := tx.SetLatest(cut(now)); err != nil {
		return err
	}
	return tx.PutEntry(e)
}

// decide compares the time of the last work with now by the bound that is better for the
// computer, so that a slow answer is no reason to refuse: the earliest one for work after
// now, and the latest one, which is e.Last, for work that is late. The intervals are what
// keeps the past closed, and there both bounds have to be inside.
//
// Whether the Cloud can date the work comes before all else, because the other questions
// need the date.
func decide(past Past, now time.Time, run string, e Entry, earliest time.Time) (Verdict, error) {
	switch end, found, err := past.Clock(e.Sample.Clock); {
	case err != nil:
		return "", err
	case !found || e.Sample.Clock != run && !e.Last.Before(end):
		return Stale, nil
	}
	switch {
	case earliest.After(now):
		return Ahead, nil
	case now.Sub(e.Last) > maxLate:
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

// Place is a person in a project. The rows of an answer are in the order of their places: by
// the id of the project and then of the person.
type Place struct{ Project, Person string }

// Compare goes by the order of the rows.
func (p Place) Compare(other Place) int {
	return cmp.Or(cmp.Compare(p.Project, other.Project), cmp.Compare(p.Person, other.Person))
}

// MemberUse is what one person used in a project.
type MemberUse struct {
	Place
	Tokens []Use
	// SetAside counts the series that contradict themselves. They are in no number.
	SetAside int
}

// Next gives the first row after a place of the answer about one project, or about all when
// it is empty. What the filter does not let through leaves no trace in the answer, so a
// project of which nothing passes and one that does not exist look the same. Of one row
// only what is in the answer is in memory.
func (p *Projects) Next(ctx context.Context, project string, q Question, after Place) (one MemberUse, found bool, err error) {
	if !q.In.good() {
		return MemberUse{}, false, ErrPeriod
	}
	for {
		place, found, err := p.store.NextWork(ctx, project, q, after)
		switch {
		case err != nil || !found:
			return MemberUse{}, false, err
		case place.Compare(after) <= 0:
			return MemberUse{}, false, errOrder
		}
		about := q
		about.Person = place.Person
		out, any, tokens := MemberUse{Place: place}, false, sums{}
		if q.about(place.Person) && (project == "" || project == place.Project) {
			err = p.store.EachEntry(ctx, place.Project, about, func(e Entry) {
				// The store has done this already. A store that forgets it shows nothing.
				if !about.LetsEntry(place.Project, e) {
					return
				}
				if any = true; e.SetAside {
					out.SetAside++
					return
				}
				tokens.add(Use{e.Service, e.Account, e.Counts, e.Whole()})
			})
		}
		if err = cmp.Or(err, tokens.err()); err != nil {
			return MemberUse{}, false, err
		}
		if any {
			out.Tokens = tokens.uses()
			return out, true, nil
		}
		after = place
	}
}

// Total is the sum of everybody's work in one project that somebody may see for their role
// in it. For its admin that is all of their present term, so their own work from before it
// has rows and is not here. It is not there for a project of which they see nothing.
func (p *Projects) Total(ctx context.Context, project string, q Question) (sum []Use, seen bool, err error) {
	if !q.In.good() {
		return nil, false, ErrPeriod
	}
	if _, seen, err := p.Next(ctx, project, q, Place{}); err != nil || !seen {
		return nil, false, err
	}
	var all sums
	err = p.store.EachWork(ctx, project, q, func(u Use, began time.Time) {
		if q.May.whole(project, began) { // The store has done this already too.
			all.add(u)
		}
	})
	if err = cmp.Or(err, all.err()); err != nil {
		return nil, false, err
	}
	return all.uses(), true, nil
}
