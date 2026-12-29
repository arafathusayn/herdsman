package sqlite

import (
	"cmp"
	"context"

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

type figureView struct{ View }

// Usage implements figures.View.
func (v figureView) Usage() figures.Facts { return viewUsage{v.View} }

// viewUsage reads the usage in the transaction of a view.
type viewUsage struct{ v View }

func (viewUsage) WriteReports(context.Context, func(usage.ReportTx) error) error { return ErrOutside }

func (viewUsage) WriteProjects(context.Context, func(usage.ProjectTx) error) error { return ErrOutside }

func (u viewUsage) EachReport(ctx context.Context, q usage.Question, take func(usage.Kept)) error {
	return u.v.eachReport(ctx, q, take)
}

func (u viewUsage) EachRoom(ctx context.Context, may usage.Filter, take func(string, int64)) error {
	return u.v.eachRoom(ctx, may, take)
}

func (u viewUsage) EachEntry(ctx context.Context, project string, q usage.Question, take func(usage.Entry)) error {
	return u.v.eachEntry(ctx, project, q, take)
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
		entries, err := a.ask(context.WithValue(ctx, a.s, on))
		if err = cmp.Or(err, on.failed); err != nil { // Whoever passes over a no does not get around it.
			return err
		}
		if err := change(tx); err != nil {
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
