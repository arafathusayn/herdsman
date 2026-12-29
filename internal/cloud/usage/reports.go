package usage

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"slices"
	"time"
)

// Report is a fact about a person, as their computer sent it. It names nobody: the
// person comes from the credential that it was sent with.
type Report struct {
	// ID is the computer's own name for the fact. The same id again is the same fact,
	// which can have grown.
	ID   string
	Time time.Time
	Fact Fact
}

// Fact is what a report says: Active, Limit or Tokens, and not a pointer to one.
type Fact interface {
	good(at time.Time) bool
	// join adds another copy of the fact, and says whether it can be one.
	join(Fact) (Fact, bool)
}

// Active says that the person started a session on a day.
type Active struct{}

// Limit is a reading of one limit of an account. Nothing in it changes: another
// percentage is another fact.
type Limit struct {
	Service string
	Account Account
	// Name is empty when not given. It can be of any length, because rc.1 takes it from
	// the AI tool as it is, and would lose a reading that is refused.
	Name   string
	Window time.Duration // 0 when not given
	Used   *float64      // percentage; nil when not given
	// ResetsAt is when the limit begins anew, and zero when not given.
	ResetsAt time.Time
	// Applies is false when the service says that the account does not have this limit.
	Applies bool
}

// Tokens is what one session used so far on a day. The service and the account never
// change, and the numbers grow.
type Tokens struct {
	Service string
	Account Account
	Tally
}

func (Active) good(time.Time) bool { return true }

func (l Limit) good(at time.Time) bool {
	return name(l.Service) && l.Account.good() && shown(l.Name) && l.Window >= 0 &&
		(l.Used == nil || *l.Used >= 0 && *l.Used <= maxPercent) &&
		(l.ResetsAt.IsZero() || l.ResetsAt.After(at) && l.ResetsAt.UTC().Year() <= 9999)
}

func (t Tokens) good(time.Time) bool {
	return name(t.Service) && t.Account.good() && t.Counts.good() && t.Tops == nil
}

func (a Active) join(other Fact) (Fact, bool) { _, ok := other.(Active); return a, ok }

func (l Limit) join(other Fact) (Fact, bool) {
	o, ok := other.(Limit)
	if !ok || (l.Used == nil) != (o.Used == nil) || l.Used != nil && *l.Used != *o.Used || !l.ResetsAt.Equal(o.ResetsAt) {
		return l, false
	}
	o.Used, o.ResetsAt = l.Used, l.ResetsAt
	return l, l == o
}

func (t Tokens) join(other Fact) (Fact, bool) {
	o, ok := other.(Tokens)
	if !ok || t.Service != o.Service || t.Account != o.Account {
		return t, false
	}
	t.Tally = t.Tally.join(o.Tally)
	return t, true
}

// maxPercent is above every real reading, and small enough for a table.
const maxPercent = 1e6

// ErrFact is a report or a record that can never be right.
var ErrFact = errors.New("usage: this cannot be right")

// Check says whether the report can be right.
func (r Report) Check() error {
	switch r.Fact.(type) {
	case Active, Limit, Tokens:
	default:
		return ErrFact
	}
	if !name(r.ID) || !r.Time.After(time.Unix(0, 0)) || r.Time.UTC().Year() > 9999 || !r.Fact.good(r.Time) {
		return ErrFact
	}
	return nil
}

// cut keeps a reset in the next whole millisecond, whenever it was read: rc.1 gives any
// part of a second, and two readings of one limit have to stay one. So a reset after its
// reading also stays after it.
func (r Report) cut() Report {
	r.Time = cut(r.Time)
	if l, is := r.Fact.(Limit); is && !l.ResetsAt.IsZero() {
		at := l.ResetsAt
		l.ResetsAt = cut(at)
		if up := l.ResetsAt.Add(time.Millisecond); l.ResetsAt.Before(at) && up.Year() <= 9999 {
			l.ResetsAt = up
		}
		r.Fact = l
	}
	return r
}

// Kept is what is known of one report of one person, however often and in whatever
// order it came. The same id from somebody else is another one.
type Kept struct {
	Person, ID string
	Fact       Fact
	// Seen has the latest time of each day in UTC on which it was read, in order. Of
	// what is not set aside, only a limit can have more than one.
	Seen []time.Time
	// SetAside says that it also came as another fact. Nobody can say which one is
	// right, so neither counts, and the one that is here is not overwritten.
	SetAside bool
}

// add returns the report with one more copy, and whether that changed anything.
func (k Kept) add(r Report) (Kept, bool) {
	seen, changed := see(k.Seen, r.Time)
	k.Seen = seen
	if k.SetAside {
		return k, changed
	}
	fact, ok := k.Fact.join(r.Fact)
	if _, limit := k.Fact.(Limit); !ok || !limit && len(seen) > 1 {
		k.SetAside = true
		return k, true
	}
	if t, is := k.Fact.(Tokens); is && !t.same(fact.(Tokens).Tally) {
		changed = true
	}
	k.Fact = fact
	return k, changed
}

func see(seen []time.Time, at time.Time) ([]time.Time, bool) {
	i, found := slices.BinarySearchFunc(seen, at, func(a, b time.Time) int {
		return a.Truncate(day).Compare(b.Truncate(day))
	})
	switch {
	case !found:
		return slices.Insert(slices.Clone(seen), i, at), true
	case at.After(seen[i]):
		seen = slices.Clone(seen)
		seen[i] = at
		return seen, true
	}
	return seen, false
}

// ReportStore keeps the reports. All times in them are whole milliseconds in UTC, and
// a Window is a whole length of time in nanoseconds.
type ReportStore interface {
	// WriteReports runs one change: all of it is kept, or nothing. When it returns nil,
	// a stop of the machine loses nothing. Every error means that the same can be tried
	// again later.
	WriteReports(ctx context.Context, change func(ReportTx) error) error
	// EachReport gives the reports for which Question.LetsReport is true, in any order,
	// and no others: the filter belongs in the query. take does not use the store.
	EachReport(ctx context.Context, q Question, take func(Kept)) error
	// EachRoom gives RoomTx.Used for each person of whom anything is kept and whom the
	// filter lets through, in any order, and for no others. A leave for projects lets
	// nobody through here. take does not use the store.
	EachRoom(ctx context.Context, may Filter, take func(person string, used int64)) error
}

// ReportTx is one change. It sees its own writes.
type ReportTx interface {
	RoomTx
	Report(person, id string) (Kept, bool, error)
	PutReport(Kept) error
}

// Reports has the rules for what is about a person.
type Reports struct{ store ReportStore }

// NewReports returns the rules over a store.
func NewReports(store ReportStore) *Reports { return &Reports{store} }

var errNobody = errors.New("usage: a report without a person")

// Keep adds the reports that a person's computer sent, in one step. It counts those
// that can never be right, which are left out. After an error, also ErrNoRoom, nothing is
// kept, and the same reports can come again.
func (r *Reports) Keep(ctx context.Context, person string, reports []Report) (refused int, err error) {
	if person == "" {
		return 0, errNobody
	}
	good := make([]Report, 0, len(reports))
	for _, report := range reports {
		// What it says is judged as it was sent, and what a store gets has to be right too.
		if report.Check() != nil {
			continue
		}
		if report = report.cut(); report.Check() == nil {
			good = append(good, report)
		}
	}
	if len(good) > 0 {
		err = r.store.WriteReports(ctx, func(tx ReportTx) error {
			return within(tx, person, func() error {
				for _, report := range good {
					if err := keep(tx, person, report); err != nil {
						return err
					}
				}
				return nil
			})
		})
	}
	return len(reports) - len(good), err
}

func keep(tx ReportTx, person string, report Report) error {
	kept, found, err := tx.Report(person, report.ID)
	if err != nil {
		return err
	}
	changed := !found
	if found {
		kept, changed = kept.add(report)
	} else {
		kept = Kept{Person: person, ID: report.ID, Fact: report.Fact, Seen: []time.Time{report.Time}}
	}
	if !changed {
		return nil
	}
	return tx.PutReport(kept)
}

// PersonUse is what one person used in a period.
type PersonUse struct {
	Person string
	Days   int // on how many days, in UTC
	Tokens []Use
	Limits []Reading
	// SetAside counts the reports that contradict themselves. They are in no number.
	SetAside int
}

// Everybody is the answer about people, in the order of their names.
type Everybody struct {
	People []PersonUse
	// Tokens is the sum over the people here. It is there only for somebody who may see all.
	Tokens []Use
}

// Ask answers a question about people. What the filter does not let through leaves no
// trace in the answer.
func (r *Reports) Ask(ctx context.Context, q Question) (Everybody, error) {
	if !q.In.good() {
		return Everybody{}, ErrPeriod
	}
	facts := map[string][]Kept{}
	err := r.store.EachReport(ctx, q, func(k Kept) {
		// The store has done this already. A store that forgets it shows nothing.
		if q.LetsReport(k) {
			facts[k.Person] = append(facts[k.Person], k)
		}
	})
	if err != nil {
		return Everybody{}, err
	}
	var out Everybody
	var all []used
	for _, person := range slices.Sorted(maps.Keys(facts)) {
		one := PersonUse{Person: person}
		days, tokens := map[time.Time]bool{}, []used(nil)
		var limits []Reading
		for _, k := range facts[person] {
			if k.SetAside {
				one.SetAside++
				continue
			}
			for _, at := range k.Seen {
				if q.In.Has(at) {
					days[at.Truncate(day)] = true
				}
			}
			switch f := k.Fact.(type) {
			case Tokens:
				tokens = append(tokens, used{f.Service, f.Account, f.Tally})
			case Limit:
				limits = append(limits, Reading(f))
			}
		}
		one.Days, one.Tokens, one.Limits = len(days), sum(tokens), readings(limits)
		out.People, all = append(out.People, one), append(all, tokens...)
	}
	if q.May.All {
		out.Tokens = sum(all)
	}
	return out, nil
}

// Reading is the highest reading of one limit before one reset.
type Reading struct {
	Service  string
	Account  Account
	Name     string        // empty when not given
	Window   time.Duration // 0 when not given
	Used     *float64      // nil when not given
	ResetsAt time.Time     // zero when not given
	Applies  bool          // false when any reading says that the account does not have it
}

// drift is how far apart two resets can be and still be the same one. No report says
// which account it is about, so nothing else tells them apart.
const drift = 2 * time.Minute

// readings joins the readings of one limit whose resets are nearly the same. The
// distance is to the earliest of them, so that small steps do not add up. Readings
// without a reset are a period of their own.
func readings(limits []Reading) (out []Reading) {
	slices.SortFunc(limits, func(a, b Reading) int {
		return cmp.Or(cmp.Compare(a.Service, b.Service), cmp.Compare(a.Account, b.Account),
			cmp.Compare(a.Name, b.Name), cmp.Compare(a.Window, b.Window), a.ResetsAt.Compare(b.ResetsAt))
	})
	var first Reading // of the period, with its earliest reset
	for _, r := range limits {
		near := drift
		if r.Window > 0 {
			near = min(near, r.Window/2)
		}
		same := len(out) > 0 && r.Service == first.Service && r.Account == first.Account && r.Name == first.Name && r.Window == first.Window
		if !same || !r.ResetsAt.Equal(first.ResetsAt) && (first.ResetsAt.IsZero() || r.ResetsAt.Sub(first.ResetsAt) > near) {
			out, first = append(out, r), r
			continue
		}
		p := &out[len(out)-1]
		if r.Used != nil && (p.Used == nil || *r.Used > *p.Used) {
			p.Used = r.Used
		}
		p.ResetsAt, p.Applies = r.ResetsAt, p.Applies && r.Applies // They come in the order of the resets.
	}
	return out
}
