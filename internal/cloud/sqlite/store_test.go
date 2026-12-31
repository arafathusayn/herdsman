package sqlite

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/fstest"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/change"
	"github.com/arafathusayn/herdsman/internal/cloud/graph"
	"github.com/arafathusayn/herdsman/internal/cloud/operation"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
	"github.com/arafathusayn/herdsman/internal/cloud/receipt"
	"github.com/arafathusayn/herdsman/internal/cloud/sqlite/storetest"
	"github.com/arafathusayn/herdsman/internal/sqlitefile"
)

// No test makes a file of a size that a real installation can have. A mistake that would
// fill the disk of whoever runs the tests stops here.
func TestMain(m *testing.M) {
	Calls = storetest.NoNesting
	signal.Ignore(syscall.SIGXFSZ)
	var limit syscall.Rlimit
	err := syscall.Getrlimit(syscall.RLIMIT_FSIZE, &limit)
	if err == nil {
		limit.Cur = min(limit.Cur, 128<<20)
		err = syscall.Setrlimit(syscall.RLIMIT_FSIZE, &limit)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "limit the size of files:", err)
		os.Exit(1)
	}
	os.Exit(m.Run())
}

// hand is a clock that a test sets.
type hand struct{ atomic.Int64 }

func (h *hand) Now() time.Time { return time.UnixMilli(h.Load()) }

func (s *Store) setClock(at int64) { s.clock.(*hand).Store(at) }

func clockAt(at int64) *hand {
	var h hand
	h.Store(at)
	return &h
}

type kinds map[string]graph.Ends

func (k kinds) Node(kind string) bool {
	return kind == "person" || kind == "project" || kind == "repository" || kind == "organisation"
}
func (k kinds) Link(kind string) (graph.Ends, bool) { e, ok := k[kind]; return e, ok }

// The tables of a domain that no program has: a file, and an entry for each table.
const teamSQL = `
CREATE TABLE comment (tool TEXT NOT NULL, native TEXT NOT NULL, author TEXT NOT NULL, body TEXT NOT NULL,
  PRIMARY KEY (tool, native)) STRICT, WITHOUT ROWID;
CREATE TABLE fact (id INTEGER PRIMARY KEY, person TEXT NOT NULL, model TEXT NOT NULL) STRICT;
CREATE TABLE tool_key (person TEXT PRIMARY KEY, secret TEXT NOT NULL) STRICT;
CREATE TABLE project (id TEXT PRIMARY KEY, name TEXT NOT NULL, budget TEXT NOT NULL) STRICT;
`

func teamTables() []table {
	return append(append([]table(nil), register...),
		table{name: "comment", person: "author", text: []string{"body"}, tool: "tool", toolID: "native"},
		table{name: "tool_key", person: "person", kept: []string{"secret"}, secret: true},
		table{name: "project", kept: []string{"id", "name", "budget"}, node: "id", definition: []string{"id", "name"}},
		table{name: "fact", person: "person", kept: []string{"id", "model"}})
}

// ownFiles is how many schema files the program has.
func ownFiles(t *testing.T) int {
	t.Helper()
	own, err := files.ReadDir("schema/cloud")
	if err != nil || len(own) == 0 {
		t.Fatal(own, err)
	}
	return len(own)
}

// withFiles is the real schema with one more file behind it, if team is not empty.
func withFiles(t *testing.T, team string) *sqlitefile.Schema {
	t.Helper()
	m := fstest.MapFS{}
	own, err := fs.Glob(files, "schema/cloud/*.sql")
	must(t, err)
	for _, name := range own {
		b, err := files.ReadFile(name)
		must(t, err)
		m[name] = &fstest.MapFile{Data: b}
	}
	if team != "" {
		m[fmt.Sprintf("schema/cloud/%04d_team.sql", ownFiles(t)+1)] = &fstest.MapFile{Data: []byte(team)}
	}
	return &sqlitefile.Schema{Files: m}
}

var receiptKey = bytes.Repeat([]byte{7}, receipt.KeySize)

// plainActions are the changes of people as a domain without sign-ins would bring them.
func plainActions() []change.Action {
	return []change.Action{
		{Name: "person.remove", Object: "person", Restricts: true, Apply: func(t change.Things, c *receipt.Change) error {
			return errors.Join(t.EndLinks(c.IDs["person"]), t.Block(c.IDs["issuer"], c.IDs["subject"]))
		}},
		{Name: "person.purge", Object: "person", Restricts: true, Apply: func(t change.Things, c *receipt.Change) error {
			found, err := t.Purge(c.IDs["person"])
			c.Marks = append(c.Marks, found...)
			return errors.Join(err, t.Mark(c.Marks))
		}},
	}
}

func options(t *testing.T) Options {
	return Options{
		Kinds: kinds{
			"member_of":         {From: "person", To: "project"},
			"includes":          {From: "project", To: "repository"},
			"tracks":            {From: "project", To: "repository", OneTo: true},
			"admin":             {From: "person", To: "project", OneFrom: true},
			"admin_of":          {From: "person", To: "project"},
			"platform_admin_of": {From: "person", To: "organisation", OneFrom: true},
		},
		Actions: plainActions(), Clock: clockAt(day), ReceiptKey: receiptKey, Program: "v1.0.0", Limit: 10 * smallestReserve, Reserve: smallestReserve,
		tables: teamTables(), schema: withFiles(t, teamSQL),
	}
}

const day = int64(24 * time.Hour / time.Millisecond)

func at(d int64) time.Time { return time.UnixMilli(d * day).UTC() }

func newFolder(t *testing.T, o Options) string {
	t.Helper()
	path := t.TempDir()
	if _, err := Init(t.Context(), path, o); err != nil {
		t.Fatal(err)
	}
	return path
}

func openAt(t *testing.T, path string, o Options) *Store {
	t.Helper()
	s, err := Open(t.Context(), path, o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// team is an installation with ada and bob in one project, and what they wrote.
func team(t *testing.T) *Store {
	t.Helper()
	o := options(t)
	s := openAt(t, newFolder(t, o), o)
	members(t, s)
	return s
}

func addNode(t *testing.T, s *Store, id, kind string) {
	t.Helper()
	must(t, s.Write(t.Context(), func(tx Tx) error { return tx.AddNode(graph.Node{ID: id, Kind: kind}) }))
}

func members(t *testing.T, s *Store) {
	t.Helper()
	must(t, s.Write(t.Context(), func(tx Tx) error {
		for _, n := range []graph.Node{{ID: "ada", Kind: "person"}, {ID: "bob", Kind: "person"}, {ID: "orchard", Kind: "project"}, {ID: "api", Kind: "repository"}} {
			if err := tx.AddNode(n); err != nil {
				return err
			}
		}
		for _, q := range []string{
			"INSERT INTO comment(tool, native, author, body) VALUES ('clickup', 'c1', 'ada', '" + longSecret + "'), ('clickup', 'c2', 'bob', 'from bob')",
			"INSERT INTO fact(person, model) VALUES ('ada', 'm'), ('bob', 'm')",
		} {
			if _, err := tx.c.Exec(q); err != nil {
				return err
			}
		}
		return nil
	}))
	do(t, s, "link.add", 2, "link", "l1", "kind", "member_of", "from", "ada", "to", "orchard")
	do(t, s, "link.add", 2, "link", "l2", "kind", "member_of", "from", "bob", "to", "orchard")
}

const secretText = "ada wrote a very private sentence here"

// longSecret needs pages of its own, which a purge leaves free.
var longSecret = strings.Repeat(secretText+". ", 500)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func changeOf(action string, d int64, ids ...string) receipt.Change {
	c := receipt.Change{Action: action, Actor: "root", Rule: "platform-admin", IDs: map[string]string{}, At: d * day}
	for i := 0; i < len(ids); i += 2 {
		c.IDs[ids[i]] = ids[i+1]
	}
	return c
}

func opOf(t *testing.T, name, request string) operation.Operation {
	t.Helper()
	o, err := operation.New("root", "laptop", name, []byte(request))
	must(t, err)
	return o
}

func try(t *testing.T, s *Store, c receipt.Change) (change.Result, error) {
	t.Helper()
	s.setClock(c.At)
	name := strings.NewReplacer("[", "", "]", "", " ", "/").Replace(fmt.Sprintf("%s/%d/%v", c.Action, c.At, c.IDs))
	return s.Changes().Do(t.Context(), opOf(t, name, name), c)
}

func do(t *testing.T, s *Store, action string, d int64, ids ...string) change.Result {
	t.Helper()
	r, err := try(t, s, changeOf(action, d, ids...))
	if err != nil {
		t.Fatalf("%s: %v", action, err)
	}
	return r
}

func receipts(s *Store) (rs []receipt.Receipt, err error) {
	err = s.Read(context.Background(), func(v View) error { rs, err = v.receipts("ORDER BY number"); return err })
	return rs, err
}

func who(t *testing.T, s *Store, when time.Time) string {
	t.Helper()
	var names []string
	must(t, s.Read(t.Context(), func(v View) error {
		links, err := v.Links(graph.Query{Pair: graph.Pair{Kind: "member_of", To: "orchard"}, At: when})
		for _, l := range links {
			names = append(names, fmt.Sprint(l.From, l.Generation))
		}
		return err
	}))
	return strings.Join(names, " ")
}

// dump is every row of the file, so that two states can be compared.
func dump(t *testing.T, c sqlitefile.Conn) string {
	t.Helper()
	var tables []string
	must(t, c.Query("SELECT name FROM sqlite_schema WHERE type = 'table' ORDER BY name", nil, func(r sqlitefile.Row) error {
		tables = append(tables, r.Text(0))
		return nil
	}))
	if len(tables) < len(register) {
		t.Fatalf("only %v", tables)
	}
	var b strings.Builder
	for _, name := range tables {
		n := 0
		must(t, c.Query("SELECT count(*) FROM pragma_table_info(?)", []any{name}, func(r sqlitefile.Row) error { n = int(r.Int64(0)); return nil }))
		must(t, c.Query("SELECT * FROM "+name, nil, func(r sqlitefile.Row) error {
			b.WriteString(name)
			for i := range n {
				fmt.Fprintf(&b, "|%q", r.Text(i))
			}
			b.WriteByte('\n')
			return nil
		}))
	}
	check := ""
	must(t, c.Query("PRAGMA integrity_check", nil, func(r sqlitefile.Row) error { check += r.Text(0); return nil }))
	if check != "ok" {
		t.Fatalf("integrity_check: %s", check)
	}
	return b.String()
}

func TestAFolderWithoutAnInstallationIsRefused(t *testing.T) {
	o := options(t)
	empty := t.TempDir()
	if _, err := Open(t.Context(), empty, o); !errors.Is(err, ErrNoInstallation) {
		t.Errorf("an empty folder: %v", err)
	}
	if entries, _ := os.ReadDir(empty); len(entries) != 0 {
		t.Errorf("a refused folder got %v", entries)
	}
	must(t, os.WriteFile(filepath.Join(empty, "photo.jpg"), nil, 0o600))
	if _, err := Init(t.Context(), empty, o); !errors.Is(err, ErrNotEmpty) {
		t.Errorf("a strange folder: %v", err)
	}
	used := newFolder(t, o)
	if _, err := Init(t.Context(), used, o); !errors.Is(err, ErrNotEmpty) {
		t.Errorf("a second init: %v", err)
	}
	other := newFolder(t, o)
	must(t, os.Rename(filepath.Join(used, "db"), filepath.Join(t.TempDir(), "db")))
	must(t, os.Rename(filepath.Join(other, "db"), filepath.Join(used, "db")))
	if _, err := Open(t.Context(), used, o); !errors.Is(err, ErrNoInstallation) {
		t.Errorf("the file of another installation: %v", err)
	}
	if _, err := Open(t.Context(), other, o); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a lost file: %v", err)
	}
	must(t, os.Mkdir(filepath.Join(other, "db"), 0o700))
	must(t, os.WriteFile(folder(other).db(), nil, 0o600))
	if _, err := Open(t.Context(), other, o); !errors.Is(err, ErrNoInstallation) {
		t.Errorf("an empty file: %v", err)
	}
	must(t, os.RemoveAll(filepath.Join(other, "db")))
	if _, err := os.Lstat(folder(other).db()); !errors.Is(err, os.ErrNotExist) {
		t.Error("a lost file was made anew, empty")
	}
}

func TestAFailedInitLeavesTheFolderEmpty(t *testing.T) {
	o := options(t)
	o.schema = withFiles(t, "CREATE TABLE broken (")
	path := t.TempDir()
	if _, err := Init(t.Context(), path, o); !errors.Is(err, sqlitefile.ErrMigration) {
		t.Fatal(err)
	}
	if _, err := Open(t.Context(), path, o); !errors.Is(err, ErrNoInstallation) {
		t.Errorf("half an installation: %v", err)
	}
	if _, err := Init(t.Context(), path, options(t)); err != nil {
		t.Errorf("a second try: %v", err)
	}
}

func TestOneProcessUsesTheFolder(t *testing.T) {
	o := options(t)
	path := newFolder(t, o)
	s := openAt(t, path, o)
	if _, err := Open(t.Context(), path, o); !errors.Is(err, ErrInUse) {
		t.Fatalf("a second one: %v", err)
	}
	running, end := make(chan struct{}), make(chan struct{})
	worker := make(chan error, 1)
	go func() {
		worker <- s.Write(context.Background(), func(Tx) error { close(running); <-end; return nil })
	}()
	<-running
	closed := make(chan error, 1)
	go func() { closed <- s.Close() }()
	// The lock lasts as long as the worker, not only until Close is called.
	o.Wait = 150 * time.Millisecond
	if _, err := Open(t.Context(), path, o); !errors.Is(err, ErrInUse) {
		t.Errorf("while a worker runs: %v", err)
	}
	close(end)
	o.Wait = time.Minute
	next := openAt(t, path, o)
	if err := errors.Join(<-worker, <-closed); err != nil {
		t.Error(err)
	}
	if err := s.Write(t.Context(), func(Tx) error { return nil }); !errors.Is(err, os.ErrClosed) {
		t.Errorf("a write after Close: %v", err)
	}
	must(t, next.Close())
}

func TestOnlyTheHolderOfTheFolderMigrates(t *testing.T) {
	old := options(t)
	old.schema, old.tables = withFiles(t, ""), register
	path := newFolder(t, old)
	s := openAt(t, path, old)
	if _, err := Open(t.Context(), path, options(t)); !errors.Is(err, ErrInUse) {
		t.Fatalf("a newer program beside it: %v", err)
	}
	version := func(want int64) {
		must(t, s.Read(t.Context(), func(v View) error {
			_, err := v.one("PRAGMA user_version", nil, func(r sqlitefile.Row) {
				if r.Int64(0) != want {
					t.Errorf("version %d, want %d", r.Int64(0), want)
				}
			})
			return err
		}))
	}
	version(int64(ownFiles(t)))
	must(t, s.Close())
	s = openAt(t, path, options(t))
	version(int64(ownFiles(t)) + 1)
	must(t, s.Close())
	if left, _ := filepath.Glob(filepath.Join(path, "db", "*.bak")); len(left) != 0 {
		t.Errorf("old copies stay, with all that a purge would delete: %v", left)
	}
	if _, err := Open(t.Context(), path, old); !errors.Is(err, sqlitefile.ErrSchemaNewer) {
		t.Errorf("an older program: %v", err)
	}
}

func TestLinksKeepTheirPast(t *testing.T) {
	s := team(t)
	do(t, s, "link.end", 4, "kind", "member_of", "from", "ada", "to", "orchard")
	if _, err := try(t, s, changeOf("link.end", 5, "kind", "member_of", "from", "ada", "to", "orchard")); !errors.Is(err, graph.ErrUnknown) {
		t.Errorf("a second end: %v", err)
	}
	do(t, s, "link.add", 5, "link", "l3", "kind", "member_of", "from", "ada", "to", "orchard")
	for when, want := range map[time.Time]string{
		at(1): "", at(3): "ada1 bob1", at(4).Add(-time.Millisecond): "ada1 bob1", at(4): "bob1", at(5): "bob1 ada2", {}: "bob1 ada2",
	} {
		if got := who(t, s, when); got != want {
			t.Errorf("at %v: %q, want %q", when, got, want)
		}
	}
	for q, want := range map[string]string{
		"DELETE FROM link WHERE id = 'l1'":                                                                            "never deleted",
		"UPDATE link SET to_at = NULL WHERE id = 'l1'":                                                                "only be ended",
		"UPDATE link SET dst = 'api' WHERE id = 'l2'":                                                                 "only be ended",
		"UPDATE link SET to_at = 99 * 86400000, generation = 7 WHERE id = 'l2'":                                       "only be ended",
		"INSERT INTO link(id, kind, src, dst, from_at, generation) VALUES ('x', 'member_of', 'bob', 'orchard', 0, 9)": "UNIQUE",
	} {
		err := s.Write(t.Context(), func(tx Tx) error { _, err := tx.c.Exec(q); return err })
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", q, err)
		}
	}
}

// Somebody moves api to another project, and the clock was put back in between.
func TestAnEndHasOneLinkAtAnyTime(t *testing.T) {
	for _, c := range []struct {
		kind       string
		first, two [2]string
		at         graph.Pair
	}{
		{"tracks", [2]string{"orchard", "api"}, [2]string{"field", "api"}, graph.Pair{Kind: "tracks", To: "api"}},
		{"admin", [2]string{"ada", "orchard"}, [2]string{"ada", "field"}, graph.Pair{Kind: "admin", From: "ada"}},
	} {
		s := team(t)
		addNode(t, s, "field", "project")
		do(t, s, "link.add", 2, "link", "a", "kind", c.kind, "from", c.first[0], "to", c.first[1])
		do(t, s, "link.end", 4, "kind", c.kind, "from", c.first[0], "to", c.first[1])
		do(t, s, "link.add", 3, "link", "b", "kind", c.kind, "from", c.two[0], "to", c.two[1])
		must(t, s.Read(t.Context(), func(v View) error {
			for hour := int64(49); hour < 24*6; hour++ {
				// The next one begins a millisecond behind the end of the first.
				links, err := v.Links(graph.Query{Pair: c.at, At: at(0).Add(time.Duration(hour)*time.Hour + time.Millisecond)})
				if err != nil || len(links) != 1 {
					t.Fatalf("%s: %d links at hour %d (%v)", c.kind, len(links), hour, err)
				}
				if want := map[bool]string{true: "a", false: "b"}[hour < 96]; links[0].ID != want || links[0].Generation != 1 {
					t.Fatalf("%s: %+v at hour %d", c.kind, links[0], hour)
				}
			}
			return nil
		}))
	}
}

func TestLinksJoinOnlyWhatTheirKindAllows(t *testing.T) {
	s := team(t)
	addNode(t, s, "field", "project")
	do(t, s, "link.add", 2, "link", "t1", "kind", "tracks", "from", "orchard", "to", "api")
	do(t, s, "link.add", 2, "link", "a1", "kind", "admin", "from", "ada", "to", "orchard")
	for _, c := range []struct {
		kind, from, to string
		want           error
	}{
		{"member_of", "api", "orchard", graph.ErrNotAllowed},
		{"member_of", "nobody", "orchard", graph.ErrNotAllowed},
		{"owns", "ada", "orchard", graph.ErrUnknown},
		{"member_of", "ada", "orchard", graph.ErrExists},
		{"tracks", "field", "api", graph.ErrExists},
		{"admin", "ada", "field", graph.ErrExists},
	} {
		_, err := try(t, s, changeOf("link.add", 3, "link", "new", "kind", c.kind, "from", c.from, "to", c.to))
		if !errors.Is(err, c.want) {
			t.Errorf("%+v: %v", c, err)
		}
	}
	must(t, s.Write(t.Context(), func(tx Tx) error {
		if err := tx.AddNode(graph.Node{ID: "x", Kind: "wish"}); !errors.Is(err, graph.ErrUnknown) {
			t.Errorf("an unknown kind of node: %v", err)
		}
		return nil
	}))
}

func TestARepeatedOperationChangesNothing(t *testing.T) {
	s := team(t)
	end := changeOf("link.end", 4, "kind", "member_of", "from", "ada", "to", "orchard")
	first, err := s.Changes().Do(t.Context(), opOf(t, "op1", "end ada"), end)
	if err != nil || first.Repeated || first.Number != 4 {
		t.Fatalf("%+v, %v", first, err)
	}
	before := dump(t, s.w)
	again, err := s.Changes().Do(t.Context(), opOf(t, "op1", "end ada"), end)
	if err != nil || !again.Repeated || again.Number != first.Number || dump(t, s.w) != before {
		t.Errorf("a repeat: %+v, %v", again, err)
	}
	if _, err := s.Changes().Do(t.Context(), opOf(t, "op1", "end bob"), end); !errors.Is(err, operation.ErrReused) {
		t.Errorf("another request: %v", err)
	}
	must(t, s.Write(t.Context(), func(tx Tx) error {
		_, _, err := operation.Once(tx, opOf(t, "op2", "x"), func() ([]string, error) { return []string{"a title of a task"}, nil })
		if err == nil {
			t.Error("text was kept as a result")
		}
		return nil
	}))
}

// A request can have a title or a name in it. Whoever gets the data or the receipts could
// guess it, and a plain digest would say that the guess is right.
func TestNoPlainDigestOfARequestIsStored(t *testing.T) {
	s := team(t)
	const request = "end the work of bob in orchard"
	end := changeOf("link.end", 9, "kind", "member_of", "from", "bob", "to", "orchard")
	for _, id := range []string{"op1", "op2"} { // the second one has no receipt
		op := opOf(t, id, request)
		if id == "op1" {
			_, err := s.Changes().Do(t.Context(), op, end)
			must(t, err)
			continue
		}
		must(t, s.Write(t.Context(), func(tx Tx) error {
			_, _, err := operation.Once(tx, op, func() ([]string, error) { return []string{"made"}, nil })
			return err
		}))
	}
	var digests [][]byte
	must(t, s.w.Query("SELECT digest FROM operation WHERE id IN ('op1', 'op2') ORDER BY id", nil, func(r sqlitefile.Row) error {
		digests = append(digests, bytes.Clone(r.Bytes(0)))
		return nil
	}))
	var last []receipt.Receipt
	must(t, s.Read(t.Context(), func(v View) (err error) { last, err = v.receipts("ORDER BY number DESC LIMIT 1"); return err }))
	if len(digests) != 2 || bytes.Equal(digests[0], digests[1]) || last[0].Request == nil || !bytes.Equal(last[0].Request.Digest, digests[0]) {
		t.Fatalf("%x, and in the receipt %+v", digests, last[0].Request)
	}
	path := s.folder.db()
	must(t, s.Close())
	plain := sha256.Sum256([]byte(request))
	forms := map[string][]byte{"bytes": plain[:], "base64": []byte(base64.StdEncoding.EncodeToString(plain[:])), "hex": []byte(hex.EncodeToString(plain[:]))}
	seen := 0
	for _, end := range []string{"", "-wal"} {
		text, err := os.ReadFile(path + end)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		must(t, err)
		if bytes.Contains(text, digests[0]) {
			seen++
		}
		for form, digest := range forms {
			if bytes.Contains(text, digest) {
				t.Errorf("the plain digest is in cloud.db%s as %s", end, form)
			}
		}
	}
	if seen == 0 {
		t.Error("the digest that is stored is not found either, so this shows nothing")
	}
}

func TestAnOperationBelongsToItsPersonAndComputer(t *testing.T) {
	s := team(t)
	for i, who := range [][2]string{{"ada", "laptop"}, {"bob", "laptop"}, {"ada", "desk"}} {
		request := fmt.Sprint("request ", i)
		for try := range 2 {
			must(t, s.Write(t.Context(), func(tx Tx) error {
				op, err := operation.New(who[0], who[1], "op1", []byte(request))
				must(t, err)
				ids, repeated, err := operation.Once(tx, op, func() ([]string, error) { return []string{fmt.Sprint("made-", i)}, nil })
				if err != nil || repeated != (try == 1) || len(ids) != 1 || ids[0] != fmt.Sprint("made-", i) {
					t.Errorf("%v, try %d: %v, %v, %v", who, try, ids, repeated, err)
				}
				return nil
			}))
		}
	}
	good := opOf(t, "op2", "x")
	for name, spoil := range map[string]func(*operation.Operation){
		"an email":    func(o *operation.Operation) { o.Person = "ada@example.com" },
		"no computer": func(o *operation.Operation) { o.Computer = "" },
		"no id":       func(o *operation.Operation) { o.ID = "" },
		"no digest":   func(o *operation.Operation) { o.Digest = []byte{} },
		"half of it":  func(o *operation.Operation) { o.Digest = o.Digest[:16] },
	} {
		bad := good
		spoil(&bad)
		before := dump(t, s.w)
		err := s.Write(t.Context(), func(tx Tx) error {
			_, _, err := operation.Once(tx, bad, func() ([]string, error) { t.Errorf("%s was done", name); return []string{"x"}, nil })
			return err
		})
		if err == nil || dump(t, s.w) != before {
			t.Errorf("%s was kept (%v)", name, err)
		}
	}
}

// What changes links or purges is reached through change.Actions only, and what lets
// people in or ends them through the port of people.
func TestAnOrdinaryWriteCannotRestrict(t *testing.T) {
	s := team(t)
	reads := reflect.TypeFor[View]()
	var writes []string
	for m := range reflect.TypeFor[Tx]().Methods() {
		if _, ok := reads.MethodByName(m.Name); !ok {
			writes = append(writes, m.Name)
		}
	}
	if want := []string{"AddNode", "At", "KeepOperation", "Operation"}; !slices.Equal(writes, want) {
		t.Errorf("an ordinary write has %q, want %q", writes, want)
	}
	for _, port := range []reflect.Type{reflect.TypeFor[people.Tx](), reflect.TypeFor[change.Things]()} {
		for m := range port.Methods() {
			_, reading := reads.MethodByName(m.Name)
			if _, ok := reflect.TypeFor[Tx]().MethodByName(m.Name); ok && !reading {
				t.Errorf("an ordinary write has %s", m.Name)
			}
		}
	}
	must(t, s.Write(t.Context(), func(tx Tx) error {
		if _, ok := any(tx).(change.Things); ok {
			t.Error("a write can change links without a receipt")
		}
		if _, ok := any(tx).(change.Tx); ok {
			t.Error("a write can make receipts")
		}
		return nil
	}))
	if _, ok := any(s).(change.Store); ok {
		t.Error("the store itself takes changes")
	}
}

func TestAPanicChangesNothingAndStopsNobody(t *testing.T) {
	s := team(t)
	before := dump(t, s.w)
	stop := func(run func()) {
		t.Helper()
		defer func() {
			if got := recover(); got != "stop" {
				t.Errorf("recovered %v", got)
			}
		}()
		run()
	}
	stop(func() {
		_ = s.Write(t.Context(), func(tx Tx) error {
			must(t, tx.AddNode(graph.Node{ID: "half", Kind: "project"}))
			panic("stop")
		})
	})
	stop(func() { _ = s.Read(t.Context(), func(View) error { panic("stop") }) })
	if dump(t, s.w) != before {
		t.Error("half a write stays")
	}
	do(t, s, "person.remove", 4, "person", "ada", "issuer", "i", "subject", "s")
	if got := who(t, s, time.Time{}); got != "bob1" {
		t.Errorf("after it: %s", got)
	}
	done := make(chan error, 1)
	go func() { done <- s.Close() }()
	select {
	case err := <-done:
		must(t, err)
	case <-time.After(20 * time.Second):
		t.Fatal("Close waits for a call that has ended")
	}
}

func TestAReaderThatWritesDoesNotStopClose(t *testing.T) {
	s := team(t)
	in, goOn := make(chan struct{}), make(chan struct{})
	read, closed := make(chan error, 1), make(chan error, 1)
	go func() {
		read <- s.Read(context.Background(), func(View) error {
			close(in)
			<-goOn
			return s.Write(context.Background(), func(Tx) error { return nil })
		})
	}()
	<-in
	go func() { closed <- s.Close() }()
	for closing := false; !closing; time.Sleep(time.Millisecond) {
		s.admit.Lock()
		closing = s.closing
		s.admit.Unlock()
	}
	close(goOn)
	for name, c := range map[string]struct {
		done chan error
		want error
	}{"the reader": {read, os.ErrClosed}, "Close": {closed, nil}} {
		select {
		case err := <-c.done:
			if !errors.Is(err, c.want) {
				t.Errorf("%s: %v", name, err)
			}
		case <-time.After(20 * time.Second):
			t.Fatalf("%s never ends", name)
		}
	}
}

// content is every byte of a folder.
func content(t *testing.T, dir string) string {
	t.Helper()
	all := ""
	entries, err := os.ReadDir(dir)
	must(t, err)
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), "-shm") {
			continue // the locks of readers
		}
		body, err := os.ReadFile(filepath.Join(dir, e.Name()))
		must(t, err)
		all += fmt.Sprintf("%s %x\n", e.Name(), body)
	}
	return all
}

func TestAnotherInstallationIsLeftAsItIs(t *testing.T) {
	old := options(t)
	old.schema, old.tables = withFiles(t, ""), register
	a, b := newFolder(t, options(t)), newFolder(t, old)
	must(t, os.RemoveAll(filepath.Join(a, "db")))
	must(t, os.WriteFile(folder(b).db()+".v1.bak", []byte("its backup"), 0o600))
	before := content(t, filepath.Join(b, "db"))
	for name, put := range map[string]func(from, to string) error{"a link to it": os.Symlink, "its folder": os.Rename} {
		must(t, put(filepath.Join(b, "db"), filepath.Join(a, "db")))
		if _, err := Open(t.Context(), a, options(t)); !errors.Is(err, ErrNoInstallation) {
			t.Errorf("%s: %v", name, err)
		}
		if after := content(t, filepath.Join(a, "db")); after != before {
			t.Errorf("%s: files were changed", name)
		}
		if name == "a link to it" {
			must(t, os.Remove(filepath.Join(a, "db")))
		} else {
			must(t, os.Rename(filepath.Join(a, "db"), filepath.Join(b, "db")))
		}
	}
	must(t, os.Remove(folder(b).db()+".v1.bak"))
	must(t, openAt(t, b, old).Close())
}

// The file was copied from a running process, and without its -shm. Its last changes are in
// the log only, and stay there.
func TestALogOfAnotherInstallationIsLeftAsItIs(t *testing.T) {
	a, s := newFolder(t, options(t)), team(t)
	mine, its := folder(a).db(), s.folder.db()
	for _, end := range []string{"-wal", "-shm"} {
		must(t, gone(os.Remove(mine+end)))
	}
	for _, end := range []string{"", "-wal"} {
		body, err := os.ReadFile(its + end)
		must(t, err)
		must(t, os.WriteFile(mine+end, body, 0o600))
	}
	if st, err := os.Stat(mine + "-wal"); err != nil || st.Size() == 0 {
		t.Fatal("the log is empty, so this shows nothing", err)
	}
	before := content(t, filepath.Dir(mine))
	if _, err := Open(t.Context(), a, options(t)); !errors.Is(err, ErrNoInstallation) {
		t.Errorf("%v", err)
	}
	if content(t, filepath.Dir(mine)) != before {
		t.Error("it was changed")
	}
}

// A database that is no Cloud has version 0, as a new one has. Only Init builds in one.
func TestADatabaseThatIsNoCloudIsLeftAsItIs(t *testing.T) {
	foreign := sqlitefile.Schema{Kind: "notes", Program: "v1.0.0", Remedy: "do so", Files: fstest.MapFS{"schema/notes/0001_a.sql": &fstest.MapFile{
		Data: []byte("CREATE TABLE meta (k TEXT PRIMARY KEY, v TEXT NOT NULL) STRICT; CREATE TABLE notes (a TEXT) STRICT;"),
	}}}
	for _, sides := range []bool{true, false} {
		path := newFolder(t, options(t))
		must(t, os.RemoveAll(filepath.Join(path, "db")))
		must(t, os.Mkdir(filepath.Join(path, "db"), 0o700))
		file := folder(path).db()
		c, err := sqlitefile.Open(file, sqlitefile.Writer, foreign)
		must(t, err)
		_, err = c.Exec("PRAGMA user_version = 0")
		must(t, err)
		must(t, c.Query("PRAGMA wal_checkpoint(TRUNCATE)", nil, func(sqlitefile.Row) error { return nil }))
		must(t, c.Close())
		if !sides {
			for _, end := range []string{"-wal", "-shm"} {
				must(t, gone(os.Remove(file+end)))
			}
		}
		before := content(t, filepath.Dir(file))
		if _, err := Open(t.Context(), path, options(t)); !errors.Is(err, ErrNoInstallation) {
			t.Errorf("side files %v: %v", sides, err)
		}
		if content(t, filepath.Dir(file)) != before {
			t.Errorf("side files %v: it was changed", sides)
		}
	}
}

// A start that fails behind the migration keeps the copy from before it.
func TestTheOldCopyGoesOnlyBehindAWholeStart(t *testing.T) {
	old := options(t)
	old.schema, old.tables = withFiles(t, ""), register
	path := newFolder(t, old)
	bad := options(t)
	bad.tables = register
	if _, err := Open(t.Context(), path, bad); err == nil {
		t.Fatal("opened without the entries")
	}
	if _, err := os.Lstat(fmt.Sprintf("%s.v%d.bak", folder(path).db(), ownFiles(t))); err != nil {
		t.Errorf("the copy is gone: %v", err)
	}
}

func TestTheKeyForReceiptsIsBoundAtInit(t *testing.T) {
	o := options(t)
	path := newFolder(t, o)
	other := o
	other.ReceiptKey = bytes.Repeat([]byte{8}, receipt.KeySize)
	if _, err := Open(t.Context(), path, other); !errors.Is(err, receipt.ErrBroken) {
		t.Errorf("another key: %v", err)
	}
	o.ReceiptKey = bytes.Clone(receiptKey)
	s := openAt(t, path, o)
	clear(o.ReceiptKey)
	members(t, s)
	rs, err := receipts(s)
	if err != nil || len(rs) != 3 || rs[0].Action != change.Begin {
		t.Fatalf("%+v, %v", rs, err)
	}
	if _, err := receipt.Check(receiptKey, s.installation, receipt.Head{}, rs); err != nil {
		t.Errorf("the store uses the caller's memory: %v", err)
	}
	if _, err := change.New(change.Action{Name: change.Begin, Apply: func(change.Things, *receipt.Change) error { return nil }}); err == nil {
		t.Error("somebody can ask for the first receipt")
	}
}

func TestTheLimitsAreReadBack(t *testing.T) {
	s := team(t)
	for name, want := range map[string]int64{"secure_delete": 1, "max_page_count": options(t).Limit / pageSize} {
		if got, err := s.pragma(name); err != nil || got != want {
			t.Errorf("%s = %d, want %d (%v)", name, got, want, err)
		}
	}
}

// The limit was set below the size of the file. Removals get their room once, and not once
// more with each start.
func TestTheFileDoesNotGrowWithEachStart(t *testing.T) {
	s := team(t)
	path := string(s.folder)
	must(t, addText(t, s, 100, 3*smallestReserve))
	pages, err := s.pragma("page_count")
	must(t, err)
	must(t, s.Close())
	o := options(t)
	o.Limit = 2 * smallestReserve
	most := pages + o.Reserve/pageSize
	start := func(want int64) {
		t.Helper()
		s = openAt(t, path, o)
		if got, err := s.pragma("max_page_count"); err != nil || got != want {
			t.Errorf("limit %d: %d pages at most, want %d (%v)", o.Limit, got, want, err)
		}
	}
	for n := range 3 {
		start(most)
		if err := addText(t, s, n, 10); !errors.Is(err, ErrFull) {
			t.Errorf("new content above the limit: %v", err)
		}
		// Each start uses a good part of the room for removals.
		must(t, s.write(t.Context(), true, func(tx changeTx) error {
			_, err := tx.c.Exec("INSERT INTO fact(person, model) VALUES ('ada', hex(zeroblob(?)))", smallestReserve/8)
			return err
		}))
		do(t, s, "person.remove", int64(5+n), "person", "ada", "issuer", "i", "subject", fmt.Sprint(n))
		must(t, s.Close())
	}
	o.Limit = 3 * smallestReserve // still less than there is
	start(most)
	must(t, s.Close())
	o.Limit = 9 * smallestReserve
	start(o.Limit / pageSize)
	must(t, addText(t, s, 7, 10))
}

func TestAuditAndReceiptsHoldNoText(t *testing.T) {
	s := team(t)
	for _, spoil := range []func(*receipt.Change){
		func(c *receipt.Change) { c.Actor = "ada@example.com" },
		func(c *receipt.Change) { c.Rule = "because I say so" },
		func(c *receipt.Change) { c.IDs["note"] = "she left us" },
		func(c *receipt.Change) { c.Marks = []receipt.Mark{{Tool: "clickup", ID: "a title"}} },
	} {
		c := changeOf("link.end", 4, "kind", "member_of", "from", "ada", "to", "orchard")
		spoil(&c)
		before := dump(t, s.w)
		if _, err := try(t, s, c); err == nil || dump(t, s.w) != before {
			t.Errorf("%+v was stored (%v)", c, err)
		}
	}
	must(t, s.Read(t.Context(), func(v View) error {
		entries, err := v.Audit(1)
		if err != nil || len(entries) != 1 || entries[0].Actor != "root" || entries[0].Action != "link.add" || entries[0].Object != "orchard" ||
			entries[0].Rule != "platform-admin" || entries[0].At != 2*day+1 {
			t.Errorf("%+v, %v", entries, err)
		}
		return nil
	}))
}

func TestTheStoreNeedsItsOptions(t *testing.T) {
	for name, spoil := range map[string]func(*Options){
		"no kinds": func(o *Options) { o.Kinds = nil }, "no clock": func(o *Options) { o.Clock = nil }, "no version": func(o *Options) { o.Program = "" },
		"a short key": func(o *Options) { o.ReceiptKey = o.ReceiptKey[1:] }, "a small reserve": func(o *Options) { o.Reserve-- },
	} {
		o := options(t)
		spoil(&o)
		if _, err := Init(t.Context(), t.TempDir(), o); err == nil {
			t.Errorf("%s: taken", name)
		}
	}
}
