package sqlite

import (
	"cmp"
	"context"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/audit"
	"github.com/arafathusayn/herdsman/internal/cloud/figures"
	"github.com/arafathusayn/herdsman/internal/cloud/usage"
)

// Figures is the store for the answers about usage, and for the records of work that people
// send with a session.
func (s *Store) Figures() figures.Store {
	return figureStore{decisions[figures.View]{s, func(v View) figures.View { return figureView{v} }}}
}

type figureStore struct{ decisions[figures.View] }

// Read implements decision.Store, beside all other reading.
func (f figureStore) Read(ctx context.Context, fn func(figures.View) error) error {
	return unavailable(f.s.readOn(ctx, f.s.l, &f.s.listing, func(v View) error { return fn(f.as(v)) }))
}

type figureView struct{ View }

// Usage implements figures.View.
func (v figureView) Usage() figures.Facts { return viewUsage{v.View} }

// viewUsage reads the usage in the transaction of a view.
type viewUsage struct{ v View }

func (viewUsage) WriteReports(context.Context, func(usage.ReportTx) error) error { return ErrOutside }

func (viewUsage) WriteProjects(context.Context, func(usage.ProjectTx) error) error { return ErrOutside }

func (u viewUsage) EachReport(ctx context.Context, q usage.Question, take func(usage.Kept) error) error {
	return u.v.eachReport(ctx, q, take)
}

func (u viewUsage) NextPerson(ctx context.Context, q usage.Question, after string) (string, bool, error) {
	return u.v.nextPerson(ctx, q, after)
}

func (u viewUsage) EachTokens(ctx context.Context, q usage.Question, take func(usage.Use) error) error {
	return u.v.eachTokens(ctx, q, take)
}

func (u viewUsage) EachRoom(ctx context.Context, may usage.Filter, take func(string, int64)) error {
	return u.v.eachRoom(ctx, may, take)
}

func (u viewUsage) EachEntry(ctx context.Context, project string, q usage.Question, take func(usage.Entry) error) error {
	return u.v.eachEntry(ctx, project, q, take)
}

func (u viewUsage) NextWork(ctx context.Context, project string, q usage.Question, after usage.Place) (usage.Place, bool, error) {
	return u.v.nextWork(ctx, project, q, after)
}

func (u viewUsage) EachWork(ctx context.Context, project string, q usage.Question, take func(usage.Use, time.Time) error) error {
	return u.v.eachWork(ctx, project, q, take)
}

// Asked implements figures.Store.
func (f figureStore) Asked(ask func(context.Context) ([]audit.Entry, error)) figures.Facts {
	return askedUsage{usageStore{f.s}, ask}
}

type askedUsage struct {
	usageStore
	ask func(context.Context) ([]audit.Entry, error)
}

// WriteReports implements usage.ReportStore.
func (a askedUsage) WriteReports(ctx context.Context, change func(usage.ReportTx) error) error {
	return a.asked(ctx, func(tx *usageTx) error { return change(tx) })
}

// WriteProjects implements usage.ProjectStore.
func (a askedUsage) WriteProjects(ctx context.Context, change func(usage.ProjectTx) error) error {
	return a.asked(ctx, func(tx *usageTx) error { return change(tx) })
}

// asked makes a change of the usage. An entry in the audit gets the date of a change of
// rights, and does not move the latest one: see usage.ProjectTx.Latest.
func (a askedUsage) asked(ctx context.Context, change func(*usageTx) error) error {
	return unavailable(a.write(ctx, func(tx *usageTx) error {
		at, err := a.s.nextDate(tx.c)
		if err != nil {
			return err
		}
		on := &running{tx: peopleTx{changeTx{Tx{View: tx.View, at: at}}}, reads: true}
		defer func() { on.over = true }()
		ask := func() ([]audit.Entry, error) {
			entries, err := a.ask(context.WithValue(ctx, a.s, on))
			return entries, cmp.Or(err, on.failed) // Whoever passes over a no does not get around it.
		}
		if _, err := ask(); err != nil {
			return err
		}
		if err := change(tx); err != nil {
			return err
		}
		// The writing takes time, and a proof can run out in it.
		entries, err := ask()
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if err := on.tx.Note(entry); err != nil {
				return err
			}
		}
		return nil
	}))
}
