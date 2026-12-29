package sqlite

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/adapter/peoplechange"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
	"github.com/arafathusayn/herdsman/internal/cloud/people/peopletest"
	"github.com/arafathusayn/herdsman/internal/sqlitefile"
)

// Whoever is signed in at a terminal stays so when the server gets the version that knows
// browsers, and after it the one that knows AI tools.
func TestTheSignInsOfAnOlderFileGoOn(t *testing.T) {
	t.Run("browsers", func(t *testing.T) { goesOn(t, "_browser.sql", false) })
	t.Run("AI tools", func(t *testing.T) { goesOn(t, "_mcp.sql", true) })
}

// goesOn takes the rows of people who are signed in into a file that lacks this step and
// those after it, and opens that with all of them. The step before AI tools has browsers.
func goesOn(t *testing.T, step string, hasBrowsers bool) {
	clock := &siteClock{func() time.Time { return at(1) }}
	now := Options{Kinds: cloudKinds{}, Actions: peoplechange.Actions(), Clock: clock, ReceiptKey: receiptKey, Program: "v1.0.0", Limit: 10 * smallestReserve, Reserve: smallestReserve, schema: withFiles(t, "")}
	files := maps.Clone(now.schema.Files.(fstest.MapFS))
	names := slices.Sorted(maps.Keys(files))
	first := slices.IndexFunc(names, func(name string) bool { return strings.HasSuffix(name, step) })
	if first < 1 {
		t.Fatal("no such file in", names)
	}
	for _, name := range names[first:] {
		delete(files, name)
	}

	path := t.TempDir()
	_, err := Init(t.Context(), path, now)
	must(t, err)
	open := func(o Options) (*Store, peopletest.Fixture) {
		s, err := Open(t.Context(), path, o)
		must(t, err)
		port, err := peoplechange.New(s.Joined(), home)
		must(t, err)
		return s, peopletest.Fixture{Store: s.People(), Changes: port, Rights: s,
			Note: func(context.Context, string) error { return nil }, Notes: func() []string { return nil }}
	}
	s, on := open(now)
	w := peopletest.NewWorld(t, on)
	clock.now = w.Clock.Now
	ann, bob := w.SignIn("ann"), w.SignIn("bob")
	var here people.Subject
	if hasBrowsers {
		here = w.InBrowser("ann")
	}
	must(t, s.Close())
	older, err := Options{Kinds: now.Kinds, Actions: now.Actions, Clock: clock, ReceiptKey: receiptKey, Program: now.Program, schema: &sqlitefile.Schema{Files: files}}.withDefaults()
	must(t, err)
	asOlder(t, folder(path).db(), *older.schema)

	s, on = open(now)
	defer func() { must(t, s.Close()) }()
	w.Restart(on)
	who := w.Who(ann)
	next, err := w.Renew(t.Context(), ann.Renewal)
	w.OK(err)
	w.Who(next)
	v := w.Visit("ann")
	session, err := w.FinishBrowser(t.Context(), v.Secret, v.Back)
	w.OK(err)
	if _, err := w.AuthenticateBrowser(t.Context(), session.Secret); err != nil {
		t.Error(err)
	}
	if !hasBrowsers {
		here = w.InBrowser("ann")
	}
	tool, err := w.Redeem(t.Context(), w.Agree(here).Secret, peopletest.Tool, peopletest.Verifier)
	w.OK(err)
	w.WhoOf(tool)
	_, err = w.Service.EndAccess(t.Context(), w.Order(), who.Person())
	w.OK(err)
	_, err = w.AuthenticateBrowser(t.Context(), session.Secret)
	_, err2 := w.Authenticate(t.Context(), next.Access)
	_, err3 := w.AuthenticateMCP(t.Context(), tool.Access, peopletest.Tool.Resource)
	if people.ReasonOf(err) != people.NoToken || people.ReasonOf(err2) != people.NoToken || people.ReasonOf(err3) != people.NoToken {
		t.Error(errors.Join(err, err2, err3))
	}
	w.Who(bob)
}

// asOlder puts the rows of a file into one that an older version makes, in its place.
func asOlder(t *testing.T, path string, schema sqlitefile.Schema) {
	t.Helper()
	dir := t.TempDir()
	must(t, os.Chmod(dir, 0o700))
	older := filepath.Join(dir, filepath.Base(path))
	c, err := sqlitefile.Open(older, sqlitefile.Writer, schema)
	must(t, err)
	columns := map[string][]string{}
	must(t, c.Query(`SELECT t.name, c.name FROM sqlite_schema t, pragma_table_info(t.name) c
		WHERE t.type = 'table' AND t.name NOT LIKE 'sqlite_%' AND t.name <> 'meta'`, nil, func(r sqlitefile.Row) error {
		columns[r.Text(0)] = append(columns[r.Text(0)], r.Text(1))
		return nil
	}))
	_, err = c.Exec("ATTACH ? AS now", path)
	must(t, err)
	must(t, c.Tx(func(tx sqlitefile.Conn) error {
		_, err := tx.Exec("PRAGMA defer_foreign_keys = ON")
		for name, all := range columns {
			_, one := tx.Exec("INSERT INTO main." + name + "(" + strings.Join(all, ", ") + ") SELECT " + strings.Join(all, ", ") + " FROM now." + name)
			err = errors.Join(err, one)
		}
		return err
	}))
	_, err = c.Exec("DETACH now")
	must(t, errors.Join(err, c.Close()))
	b, err := os.ReadFile(older)
	must(t, err)
	must(t, os.WriteFile(path, b, 0o600))
}
