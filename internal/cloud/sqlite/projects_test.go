package sqlite

import (
	"slices"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/sqlitefile"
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
