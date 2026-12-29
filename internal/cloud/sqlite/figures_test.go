package sqlite

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/audit"
	"github.com/arafathusayn/herdsman/internal/cloud/change"
	"github.com/arafathusayn/herdsman/internal/cloud/figures"
	"github.com/arafathusayn/herdsman/internal/cloud/usage"
)

// Whoever asks for the rights to keep records reads in that transaction, and has no other
// way to write in it.
func TestAskingForTheRightsChangesNothing(t *testing.T) {
	site := newSignIns(t)
	site.reopen()
	store, asks := site.s.Figures(), 0
	var kept context.Context
	write := func(ask func(context.Context) error) error {
		return store.Asked(func(ctx context.Context) ([]audit.Entry, error) {
			asks++
			kept = ctx
			return []audit.Entry{{Actor: "ann", Action: "usage.send", Object: "ann", Rule: "owner"}}, ask(ctx)
		}).WriteProjects(t.Context(), func(tx usage.ProjectTx) error { return nil })
	}
	before, _ := site.latest(t)
	must(t, write(func(ctx context.Context) error {
		return store.Joined(ctx, func(v figures.View) error {
			_, err := v.Revision()
			facts := v.Usage()
			for _, err := range []error{facts.WriteProjects(ctx, nil), facts.WriteReports(ctx, nil)} {
				if !errors.Is(err, ErrOutside) {
					t.Errorf("a view writes: %v", err)
				}
			}
			return err
		})
	}))
	if after, last := site.latest(t); !after.Equal(before) || last.Action != "usage.send" {
		t.Errorf("the latest date went from %v to %v, and the audit has %+v", before, after, last)
	}
	if err := write(func(ctx context.Context) error {
		return site.s.Joined().Look(ctx, func(change.Tx) error { t.Error("it can write"); return nil })
	}); !errors.Is(err, ErrOutside) {
		t.Errorf("a change by the question: %v", err)
	}
	no := errors.New("no")
	if err := write(func(ctx context.Context) error {
		_ = store.Joined(ctx, func(figures.View) error { return no })
		return nil
	}); !errors.Is(err, no) {
		t.Errorf("a no that was passed over: %v", err)
	}
	if err := store.Joined(kept, func(figures.View) error { return nil }); !errors.Is(err, ErrOutside) {
		t.Errorf("after the transaction: %v", err)
	}
	if asks != 4 { // Whoever may write is asked for again after it.
		t.Errorf("it was asked %d times", asks)
	}
}

// latest gives the latest date of the store and the newest entry of its audit.
func (c *signIns) latest(t *testing.T) (at time.Time, last audit.Entry) {
	t.Helper()
	must(t, c.s.Usage().WriteProjects(t.Context(), func(tx usage.ProjectTx) (err error) { at, err = tx.Latest(); return err }))
	must(t, c.s.Read(t.Context(), func(v View) error {
		all, err := v.Audit(1)
		if len(all) > 0 {
			last = all[0]
		}
		return err
	}))
	return at, last
}
