// Package figures answers for what people used, and takes the records of their work in
// projects. The numbers are those of package usage, which gets a filter from the rights
// here and nowhere else.
package figures

import (
	"context"
	"errors"
	"math"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/access"
	"github.com/arafathusayn/herdsman/internal/cloud/audit"
	"github.com/arafathusayn/herdsman/internal/cloud/decision"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
	"github.com/arafathusayn/herdsman/internal/cloud/usage"
)

// Facts is where the rules of usage read.
type Facts interface {
	usage.ReportStore
	usage.ProjectStore
}

// View reads in one transaction.
type View interface {
	decision.View
	// Usage reads in the same transaction, and writes nothing.
	Usage() Facts
}

// Store keeps the usage in one place with the people, their rights and the audit.
type Store interface {
	decision.Store[View]
	// Asked is the store for one request to write. Each write calls ask before it changes
	// anything and again after that, with a context that carries its transaction, for Joined.
	// An error ends it, and nothing is kept. It puts the entries that the last ask gives into
	// the audit.
	Asked(ask func(context.Context) ([]audit.Entry, error)) Facts
}

// Measure says how many bytes a surface needs for the parts of an answer, and how many an
// answer can have.
type Measure struct {
	Most   int
	Person func(usage.PersonUse) int
	Work   func(usage.MemberUse) int
	Total  func(ProjectTotal) int
	Uses   func([]usage.Use) int
}

// Options is what the use cases need. All of it is needed.
type Options struct {
	Policy  *access.Policy
	Store   Store
	SignIns decision.SignIns
	// Rules gives the rules for work in projects of the present run of the Cloud's clock.
	Rules   func() *usage.Projects
	Measure Measure
}

// Figures is the use cases. It is safe for several requests at once.
type Figures struct {
	Options
	desk  *decision.Desk[View]
	pages *decision.Pages
	turns *turns
}

// New makes Figures.
func New(ctx context.Context, o Options) (*Figures, error) {
	if m := o.Measure; o.Rules == nil || o.Store == nil || m.Most <= 0 || m.Person == nil || m.Work == nil || m.Total == nil || m.Uses == nil {
		return nil, errors.New("figures: the store, the rules and the measures are needed")
	}
	desk, err := decision.New(o.Policy, o.Store, o.SignIns)
	if err != nil {
		return nil, err
	}
	pages, err := decision.NewPages(ctx, o.Store)
	if err != nil {
		return nil, err
	}
	return &Figures{o, desk, pages, newTurns()}, nil
}

type request = decision.Request[View]

// filterOf is the one place where the terms of the rights become the filter of the usage
// rules. The terms have the first millisecond of which an admin may see the work, which is
// the one after their appointment. The filter has the appointment itself, and lets through
// what began after it.
func filterOf(t access.Terms) usage.Filter {
	if t.Type != access.Usage {
		return usage.Filter{}
	}
	f := usage.Filter{All: t.All, Owner: t.Owner, Projects: map[string]time.Time{}}
	for project, first := range t.Projects {
		if first > math.MinInt64 { // Nothing is before that one.
			f.Projects[project] = time.UnixMilli(first - 1).UTC()
		}
	}
	return f
}

// opened gives what reads with the filter of an action, as this action lets the caller have
// it. So nothing is read before the rights let it.
func opened[T any](r request, a access.Action, with func(usage.Filter) T) (T, error) {
	filter := r.Filter(a)
	return access.OpenTotal(r.Guard, a, access.SealTotal(with(filterOf(filter.Terms())), filter))
}

// openedTotal is opened for usage.total, without which an answer has no sums. That is no
// error, and found is false.
func openedTotal[T any](r request, with func(usage.Filter) T) (out T, found bool, err error) {
	out, err = opened(r, access.UsageTotal, with)
	if errors.Is(err, decision.ErrDenied) {
		return out, false, nil
	}
	return out, err == nil, err
}

const (
	// longest is the most days of a question.
	longest = 366
	// mostRecords is the most records in one request.
	mostRecords = 1000
)

// Days is a period as people write it: both days are in it.
type Days struct{ First, Last string }

func (d Days) period() (usage.Period, error) {
	from, errFrom := time.Parse(time.DateOnly, d.First)
	last, errLast := time.Parse(time.DateOnly, d.Last)
	to := last.AddDate(0, 0, 1)
	if errFrom != nil || errLast != nil || last.Before(from) || to.After(from.AddDate(0, 0, longest)) {
		return usage.Period{}, decision.FieldError{Field: "period"}
	}
	return usage.Period{From: from, To: to}, nil
}

// Page is which part of a list is wanted: at most so many rows, after the mark that the page
// before gave.
type Page struct {
	Size int
	Mark string
}

// fill reads the rows of a page, one after the other, and one more to know whether there is
// another page. Those that do not fit into the answer are on the next one, so weigh gives
// the bytes that one more row takes. One that is too large by itself is an error of the
// question: no page could ever have it.
func fill[R any](size, room int, next func() (R, bool, error), weigh func(R) (int, error)) (rows []R, more bool, err error) {
	for {
		row, found, err := next()
		if err != nil || !found {
			return rows, false, tooMuch(err)
		}
		if len(rows) == size {
			return rows, true, nil
		}
		bytes, err := weigh(row)
		if err != nil {
			return nil, false, err
		}
		if room -= bytes; room < 0 {
			if len(rows) == 0 {
				return nil, false, decision.FieldError{Field: "period"}
			}
			return rows, true, nil
		}
		rows = append(rows, row)
	}
}

// tooMuch says for an answer that is too large what is wrong with the question.
func tooMuch(err error) error {
	if errors.Is(err, usage.ErrTooMuch) {
		return decision.FieldError{Field: "period"}
	}
	return err
}

// Send takes records of the caller's own work. It gives a verdict for each, and after an
// error none is kept.
func (f *Figures) Send(ctx context.Context, who people.Subject, records []usage.Record) (verdicts []usage.Verdict, err error) {
	if len(records) > mostRecords {
		return nil, decision.FieldError{Field: "records"}
	}
	me := who.Person()
	err = f.desk.Change(ctx, who, func(r request) error { return mayAdd(r.Guard, me) }, func(allowed decision.Allowed) (bool, error) {
		store := f.Store.Asked(func(ctx context.Context) ([]audit.Entry, error) {
			rule, err := allowed(ctx)
			return []audit.Entry{{Actor: me, Action: string(access.UsageSend), Object: me, Rule: rule}}, err
		})
		verdicts, err = f.Rules().On(store).Accept(ctx, usage.Source{Person: me, Installation: who.Computer()}, records)
		return false, err
	})
	if err != nil {
		return nil, err
	}
	return verdicts, nil
}

// mayAdd asks whether somebody may add to their own usage. That is about all of it, so it is
// in no project and has no time. Each record is held against the memberships by the rules
// of usage.
func mayAdd(g *access.Guard, me string) error {
	_, err := g.Permit(access.UsageSend, access.UsageResource(me, me, "", 0))
	return err
}

// Reports is the store for the usage reports of one person, whose computer brings a token of
// the identity provider and no session. It only writes. Each write asks for the person and
// for their rights again, because the request can have begun before their access ended.
func (f *Figures) Reports(who people.Subject) usage.ReportStore { return reports{f, who} }

type reports struct {
	f   *Figures
	who people.Subject
}

func (r reports) WriteReports(ctx context.Context, change func(usage.ReportTx) error) error {
	permit := func(g *access.Guard) error { return mayAdd(g, r.who.Person()) }
	return r.f.desk.Report(ctx, r.who, permit, func(allowed func(context.Context) error) error {
		return r.f.Store.Asked(func(ctx context.Context) ([]audit.Entry, error) { return nil, allowed(ctx) }).WriteReports(ctx, change)
	})
}

func (reports) EachReport(context.Context, usage.Question, func(usage.Kept) error) error {
	return decision.ErrDenied
}

func (reports) NextPerson(context.Context, usage.Question, string) (string, bool, error) {
	return "", false, decision.ErrDenied
}

func (reports) EachTokens(context.Context, usage.Question, func(usage.Use) error) error {
	return decision.ErrDenied
}

func (reports) EachRoom(context.Context, usage.Filter, func(string, int64)) error {
	return decision.ErrDenied
}
