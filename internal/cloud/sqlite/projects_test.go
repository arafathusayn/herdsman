package sqlite

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/sqlitefile"
	"github.com/arafathusayn/herdsman/sdk/cloud"
)

func TestTheQuestionsAboutProjectsHaveAnIndex(t *testing.T) {
	site := newSignIns(t)
	site.reopen()
	for name, c := range map[string]struct {
		query string
		args  int
	}{
		"one project": {qProject + `AND n.id = ?`, 1}, "projects": {qProjects, 4}, "members": {qMembers, 6}, "one repository": {qRepository + `AND n.id = ?`, 1},
		"repositories": {qRepositories, 5}, "mine": {qMine, 6}, "by name": {qProjectNamed, 1}, "by address": {qRepositoryAt, 1},
	} {
		must(t, site.s.w.Query("EXPLAIN QUERY PLAN "+c.query, slices.Repeat([]any{nil}, c.args), func(r sqlitefile.Row) error {
			if step := r.Text(3); strings.Contains(step, "SCAN") && !strings.Contains(step, "json_each") || strings.Contains(step, "AUTOMATIC") {
				t.Errorf("%s: %s", name, step)
			}
			return nil
		}))
	}
}

// Whoever hears that nothing was done can send another order. So an order is over with its
// answer: when that cannot be read or noted in the audit, nothing of the order is kept.
func TestAnOrderIsKeptOnlyWithItsAnswer(t *testing.T) {
	path := t.TempDir()
	_, err := Init(t.Context(), path, officeOptions(&siteClock{func() time.Time { return at(1) }}))
	must(t, err)
	o, ctx := openOffice(t, path), t.Context()
	admin := o.Who(signInFirst(t, o.World, "first"))
	old, err := o.Create(ctx, admin, cloud.NewOperation(), "Old")
	must(t, err)
	// kept is everything but the audit, which says of a refused order that it was not done.
	kept := func() string {
		t.Helper()
		var b strings.Builder
		for line := range strings.Lines(dump(t, o.s.w)) {
			if !strings.HasPrefix(line, "audit|") && !strings.HasPrefix(line, "installation|") && !strings.HasPrefix(line, "sqlite_") {
				b.WriteString(line)
			}
		}
		return b.String()
	}
	for name, order := range map[string]func(operation string) error{
		"create": func(op string) error { _, err := o.Create(ctx, admin, op, "New"); return err },
		"rename": func(op string) error { _, err := o.Rename(ctx, admin, op, old.ID, "Older"); return err },
		"add": func(op string) error {
			_, err := o.AddRepository(ctx, admin, op, old.ID, "git.example.org/new")
			return err
		},
	} {
		w, r, before, stopped, done := o.s.w, o.s.r, kept(), 0, false
		for step := 1; !done && step < 1000; step++ {
			count, op := 0, cloud.NewOperation()
			o.s.w, o.s.r = flaky{Conn: w, at: step, count: &count}, flaky{Conn: r, at: step, count: &count}
			err := order(op)
			o.s.w, o.s.r = w, r
			if done = count < step; done {
				must(t, err)
				break
			}
			if stopped++; err == nil {
				t.Fatalf("%s: step %d failed, and the order did not", name, step)
			}
			if after := kept(); after != before {
				t.Fatalf("%s: step %d failed with %v, and something was done", name, step, err)
			}
		}
		if !done || stopped < 20 || kept() == before {
			t.Errorf("%s: %d stops, and at the end done: %v", name, stopped, done)
		}
	}
}
