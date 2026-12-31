package sqlite

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/cloud/graph"
	"github.com/arafathusayn/herdsman/internal/cloud/receipt"
	"github.com/arafathusayn/herdsman/internal/cloud/sqlite/storetest"
	"github.com/arafathusayn/herdsman/internal/sqlitefile"
)

// The real schema and the real register. A new table or column without an entry fails here.
func TestEveryTableHasAnEntryInThePurgeRegister(t *testing.T) {
	o := options(t)
	o.schema, o.tables = nil, nil
	s := openAt(t, newFolder(t, o), o)
	must(t, checkRegister(s.w, register))
}

func TestATableWithoutAnEntryIsRefused(t *testing.T) {
	s := team(t)
	must(t, checkRegister(s.w, teamTables()))
	last := len(teamTables()) - 1
	for name, c := range map[string]struct {
		spoil func([]table) []table
		want  string
	}{
		"no entry":         {func(ts []table) []table { return ts[:last] }, "table fact has no entry"},
		"two entries":      {func(ts []table) []table { return append(ts, ts[last]) }, "two entries"},
		"no such table":    {func(ts []table) []table { return append(ts, table{name: "ghost"}) }, "ghost"},
		"a new column":     {func(ts []table) []table { ts[last].kept = []string{"id"}; return ts }, "table fact"},
		"text of nobody":   {func(ts []table) []table { ts[last].person, ts[last].text = "", []string{"person"}; return ts }, "not complete"},
		"half a tool's id": {func(ts []table) []table { ts[last].kept, ts[last].tool = []string{"id"}, "model"; return ts }, "not complete"},
		"exports a secret": {func(ts []table) []table {
			ts[last-2].node, ts[last-2].definition = "secret", []string{"secret"}
			return ts
		}, "exports secret of table tool_key"},
		"exports a secret of nobody": {func(ts []table) []table { ts[last-1].secret = true; return ts }, "exports id of table project"},
		"exports people":             {func(ts []table) []table { ts[last].node, ts[last].definition = "id", []string{"model"}; return ts }, "exports model"},
		"exports no node":            {func(ts []table) []table { ts[last-1].node = ""; return ts }, "exports id of table project"},
		"exports text":               {func(ts []table) []table { ts[last].definition = []string{"person"}; return ts }, "exports person"},
	} {
		if err := checkRegister(s.w, c.spoil(teamTables())); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	path := string(s.folder)
	must(t, s.Close())
	o := options(t)
	o.tables = o.tables[:last]
	if _, err := Open(t.Context(), path, o); err == nil || !strings.Contains(err.Error(), "fact") {
		t.Errorf("opened without the entry: %v", err)
	}
}

// logHolds reports whether the text itself is in the write-ahead log.
func logHolds(t *testing.T, path string) bool {
	t.Helper()
	b, err := os.ReadFile(folder(path).db() + "-wal")
	must(t, err)
	return bytes.Contains(b, []byte(secretText))
}

// A reader from before the purge keeps the log. Its end is enough to empty it.
func TestThePurgedTextGoesWithTheLastOldReader(t *testing.T) {
	storetest.AllowNesting(t) // Two connections, and nobody else.
	list := func(s *Store, fn func(View) error) error {
		return s.readOn(t.Context(), s.l, s.listing, fn)
	}
	read := func(s *Store, fn func(View) error) error { return s.Read(t.Context(), fn) }
	for name, readers := range map[string][2]func(*Store, func(View) error) error{"the list ends last": {list, read}, "the list ends first": {read, list}} {
		s := team(t)
		path := string(s.folder)
		must(t, readers[0](s, func(v View) error {
			if _, err := v.Audit(1); err != nil {
				return err
			}
			must(t, readers[1](s, func(v View) error {
				if _, err := v.Audit(1); err != nil {
					return err
				}
				do(t, s, "person.purge", 5, "person", "ada")
				return nil
			}))
			if !logHolds(t, path) {
				t.Errorf("%s: the reader did not keep the log, so this shows nothing", name)
			}
			return nil
		}))
		if logHolds(t, path) {
			t.Errorf("%s: the text stays in the log behind the readers", name)
		}
	}
}

func TestCloseEmptiesTheLog(t *testing.T) {
	s := team(t)
	path := string(s.folder)
	// A reader of somebody else, such as a tool of the owner, which this process cannot see end.
	other, err := sqlitefile.Open(folder(path).db(), sqlitefile.Reader, s.schema)
	must(t, err)
	must(t, other.Tx(func(c sqlitefile.Conn) error {
		must(t, c.Query("SELECT count(*) FROM audit", nil, func(sqlitefile.Row) error { return nil }))
		do(t, s, "person.purge", 5, "person", "ada")
		return nil
	}))
	must(t, other.Close())
	if !logHolds(t, path) {
		t.Fatal("the reader did not keep the log, so this shows nothing")
	}
	must(t, s.Close())
	if logHolds(t, path) {
		t.Error("the text stays in the log behind Close")
	}
}

// A draft that no tool knows has no id. A row without text may not take a marked id either.
func TestMarksOfRowsWithoutATool(t *testing.T) {
	o := options(t)
	o.schema = withFiles(t, teamSQL+`
CREATE TABLE draft (n INTEGER PRIMARY KEY, person TEXT NOT NULL, tool TEXT, native TEXT) STRICT;`)
	o.tables = append(o.tables, table{name: "draft", person: "person", tool: "tool", toolID: "native", kept: []string{"n"}})
	s := openAt(t, newFolder(t, o), o)
	members(t, s)
	exec := func(q string) error {
		return s.Write(t.Context(), func(tx Tx) error { _, err := tx.c.Exec(q); return err })
	}
	must(t, exec("INSERT INTO draft(person, tool, native) VALUES ('ada', NULL, NULL), ('ada', '', ''), ('ada', 'linear', NULL), ('ada', 'linear', 'x1'), ('ada', 'linear', 'x1'), ('bob', NULL, NULL)"))
	do(t, s, "person.purge", 5, "person", "ada")
	rs, err := receipts(s)
	must(t, err)
	if marks := rs[len(rs)-1].Marks; len(marks) != 2 || marks[0].ID != "c1" || marks[1].ID != "x1" {
		t.Errorf("marks %+v", marks)
	}
	if rows := dump(t, s.w); strings.Count(rows, "draft|") != 1 {
		t.Errorf("drafts:\n%s", rows)
	}
	for _, q := range []string{
		"UPDATE draft SET tool = 'linear', native = 'x1' WHERE person = 'bob'",
		"INSERT INTO draft(person, tool, native) VALUES ('bob', 'linear', 'x1')",
	} {
		if err := exec(q); !errors.Is(err, ErrPurged) {
			t.Errorf("%s: %v", q, err)
		}
	}
	must(t, exec("UPDATE draft SET tool = 'linear', native = 'x2' WHERE person = 'bob'"))
}

func TestAPurgeLeavesNoTextAndLetsNoneBackIn(t *testing.T) {
	s := team(t)
	do(t, s, "person.remove", 4, "person", "ada", "issuer", "https://accounts.google.com", "subject", "1234")
	do(t, s, "person.purge", 5, "person", "ada")
	left := dump(t, s.w)
	for _, want := range []string{`comment|"clickup"|"c1"|"ada"|""`, `mark|"clickup"|"c1"|`, "from bob", `blocked|"https://accounts.google.com"|"1234"`} {
		if !strings.Contains(left, want) {
			t.Errorf("missing %s in\n%s", want, left)
		}
	}
	if strings.Contains(left, `|"ada"|"m"`) || who(t, s, at(3)) != "ada1 bob1" || who(t, s, at(4)) != "bob1" {
		t.Errorf("facts stay, or the past is lost:\n%s", left)
	}
	must(t, s.Read(t.Context(), func(v View) error {
		blocked, err := v.IsBlocked("https://accounts.google.com", "1234")
		marked, err2 := v.IsMarked(receipt.Mark{Tool: "clickup", ID: "c1"})
		if !blocked || !marked {
			t.Errorf("blocked %v, marked %v", blocked, marked)
		}
		return errors.Join(err, err2)
	}))
	rs, err := receipts(s)
	if err != nil || len(rs) != 5 || len(rs[4].Marks) != 1 || rs[4].Marks[0].ID != "c1" {
		t.Errorf("the receipt does not name the comment: %+v, %v", rs, err)
	}
	for _, q := range []string{
		"UPDATE comment SET body = 'again' WHERE native = 'c1'",
		"INSERT OR REPLACE INTO comment(tool, native, author, body) VALUES ('clickup', 'c1', 'ada', 'again')",
	} {
		if err := s.Write(t.Context(), func(tx Tx) error { _, err := tx.c.Exec(q); return err }); !errors.Is(err, ErrPurged) {
			t.Errorf("%s: %v", q, err)
		}
	}
	// Not in a free page, and not in the log either.
	path := string(s.folder)
	files, err := filepath.Glob(filepath.Join(path, "db", "*"))
	if err != nil || len(files) < 2 {
		t.Fatal(files, err)
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		must(t, err)
		if bytes.Contains(b, []byte(secretText)) {
			t.Errorf("%s still holds the text", filepath.Base(f))
		}
	}
}

// behind is a disk whose error comes when the transaction is in the file already.
type behind struct{ sqlitefile.Conn }

func (b behind) Tx(fn func(sqlitefile.Conn) error) error { return errors.Join(b.Conn.Tx(fn), errDisk) }

// The purge says that it failed, but the change is there.
func TestAPurgeWithAnErrorBehindItLeavesNoTextInTheLog(t *testing.T) {
	for name, beside := range map[string]bool{"alone": false, "beside a reader": true} {
		t.Run(name, func(t *testing.T) {
			s := team(t)
			end := func() {}
			if beside {
				end = stay(t, s, readR)
			}
			real := s.w
			s.w = behind{real}
			_, err := try(t, s, changeOf("person.purge", 5, "person", "ada"))
			s.w = real
			if !errors.Is(err, errDisk) || strings.Contains(dump(t, s.w), secretText) {
				t.Fatalf("this shows nothing: %v", err)
			}
			if beside && !logHolds(t, string(s.folder)) {
				t.Error("the reader did not keep the log, so this shows nothing")
			}
			end()
			noText(t, s)
		})
	}
}

// deaf is a writer that cannot empty the log.
type deaf struct{ sqlitefile.Conn }

func (d deaf) Query(query string, args []any, fn func(sqlitefile.Row) error) error {
	if strings.Contains(query, "wal_checkpoint") {
		return errDisk
	}
	return d.Conn.Query(query, args, fn)
}

// Only an emptied log takes the note of purged text away. What changes nothing makes none.
func TestTheNoteOfPurgedTextStaysUntilTheLogIsEmpty(t *testing.T) {
	wrong := errors.New("wrong")
	add := func(tx changeTx) error { return tx.AddNode(graph.Node{ID: "new", Kind: "person"}) }
	for name, c := range map[string]struct {
		restricts bool
		do        func(changeTx) error
	}{
		"a refused purge":            {true, func(changeTx) error { return wrong }},
		"a repeated purge":           {true, func(changeTx) error { return nil }},
		"a purge that is taken back": {true, func(tx changeTx) error { return errors.Join(add(tx), wrong) }},
		"a refused write":            {false, func(changeTx) error { return wrong }},
		"a write":                    {false, add},
	} {
		t.Run(name, func(t *testing.T) {
			s := team(t)
			tries := watchLog(t, s, nil, nil)
			run := func() {
				if err := s.write(t.Context(), c.restricts, c.do); err != nil && !errors.Is(err, wrong) {
					t.Error(err)
				}
			}
			if run(); *tries != 0 {
				t.Errorf("%d tries to empty a log without purged text", *tries)
			}
			must(t, s.write(t.Context(), true, func(tx changeTx) error { _, err := tx.c.Exec("DELETE FROM node WHERE id = 'new'"); return err }))
			real := s.w
			s.w = deaf{real}
			purgeAda(t, s)
			if !s.oldLog.Load() {
				t.Error("the purge left no note")
			}
			if run(); !s.oldLog.Load() {
				t.Error("the note is gone, and the text is still in the log")
			}
			s.w = real
			must(t, s.Write(t.Context(), func(Tx) error { return nil }))
			noText(t, s)
		})
	}
}

// fullAtOnce is a full disk that lets no transaction begin while the reserve is there.
type fullAtOnce struct {
	sqlitefile.Conn
	reserve string
	err     error
}

func (f fullAtOnce) Tx(fn func(sqlitefile.Conn) error) error {
	if _, err := os.Lstat(f.reserve); err == nil {
		return f.err
	}
	return f.Conn.Tx(fn)
}

// The second run, with the reserve, leaves the note too.
func TestAPurgeOnAFullDiskLeavesNoTextInTheLog(t *testing.T) {
	full := realFull(t)
	s := team(t)
	end, real := stay(t, s, readR), s.w
	s.w = fullAtOnce{real, s.folder.reserve(), full}
	purgeAda(t, s)
	s.w = real
	if !logHolds(t, string(s.folder)) {
		t.Error("the reader did not keep the log, so this shows nothing")
	}
	end()
	noText(t, s)
}
