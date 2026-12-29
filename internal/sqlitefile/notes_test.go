package sqlitefile

import (
	"errors"
	"fmt"
	"os"
	osexec "os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"testing/fstest"
)

// notes and links are two kinds of database that no program has.
var (
	v1    = &fstest.MapFile{Data: []byte("CREATE TABLE meta (k TEXT PRIMARY KEY, v TEXT NOT NULL) STRICT;\nCREATE TABLE note (a INTEGER) STRICT;\n")}
	v2    = &fstest.MapFile{Data: []byte("ALTER TABLE note ADD COLUMN b TEXT;\nUPDATE note SET b = (SELECT 'fresh ' || fresh FROM temp.migration_run);\n")}
	v2bad = &fstest.MapFile{Data: []byte("ALTER TABLE note ADD COLUMN b TEXT;\nCREATE TABLE note (a INTEGER);\n")}

	notes = schemaOf(map[string]*fstest.MapFile{"0001_init.sql": v1, "0002_b.sql": v2})
	links = Schema{Kind: "links", Files: fstest.MapFS{"schema/links/0001_init.sql": v1}, Program: "v1.0.0", Remedy: "start the clerk"}
)

func schemaOf(files map[string]*fstest.MapFile) Schema {
	m := fstest.MapFS{"schema/notes": &fstest.MapFile{Mode: os.ModeDir | 0o755}}
	for name, f := range files {
		m["schema/notes/"+name] = f
	}
	return Schema{Kind: "notes", Files: m, Program: "v1.0.0", Remedy: "start the clerk"}
}

func dir(t *testing.T) string {
	t.Helper()
	d := filepath.Join(t.TempDir(), "db")
	if err := os.Mkdir(d, 0o700); err != nil {
		t.Fatal(err)
	}
	return d
}

func open(t *testing.T, path string, m Mode, s ...Schema) Conn {
	t.Helper()
	c, err := Open(path, m, append(s, notes)[0])
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// writerAt is a writer without the schema step.
func writerAt(t *testing.T, p string) Conn {
	t.Helper()
	f, err := openRegular(p, true)
	if err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	c, err := openDriver(p, Writer)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// ask is the first column of the first row, or "" without one.
func ask(t *testing.T, c Conn, q string) string {
	t.Helper()
	got := ""
	if err := c.Query(q, nil, func(r Row) error { got = r.Text(0); return nil }); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return got
}

func readPragma(t *testing.T, c Conn, name string) string { return ask(t, c, "PRAGMA "+name) }

func userVersion(t *testing.T, c Conn) int {
	n := 0
	_, _ = fmt.Sscan(readPragma(t, c, "user_version"), &n)
	return n
}

func listing(t *testing.T, d string) []string {
	t.Helper()
	ents, err := os.ReadDir(d)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range ents {
		names = append(names, e.Name())
	}
	return names
}

func first(files Schema) Schema {
	files.Files = fstest.MapFS{"schema/notes/0001_init.sql": v1}
	return files
}

func TestAFreshFileReachesTheNewestVersion(t *testing.T) {
	var ran []string
	s := notes
	s.After = func(_ Conn, file string, fresh bool) error {
		ran = append(ran, fmt.Sprint(file, " ", fresh))
		return nil
	}
	p := filepath.Join(dir(t), "n.db")
	c := open(t, p, Writer, s)
	if userVersion(t, c) != 2 || ask(t, c, "SELECT v FROM meta WHERE k = 'kind'") != "notes" ||
		ask(t, c, "SELECT v FROM meta WHERE k = 'created_by'") != "v1.0.0" || ask(t, c, "SELECT v FROM meta WHERE k = 'migrated_by.2'") != "v1.0.0" {
		t.Errorf("version %d", userVersion(t, c))
	}
	if got := strings.Join(ran, ", "); got != "0001_init.sql true, 0002_b.sql true" {
		t.Errorf("After ran for %s", got)
	}
	if st, err := os.Lstat(p); err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("file %v %v", st, err)
	}
	if _, err := os.Lstat(backupPath(p, 1)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a new file has a backup: %v", err)
	}
}

func TestAnUpgradeKeepsTheRowsAndACopy(t *testing.T) {
	p := filepath.Join(dir(t), "n.db")
	c := open(t, p, Writer, first(notes))
	if _, err := c.Exec("INSERT INTO note(a) VALUES (7)"); err != nil {
		t.Fatal(err)
	}
	_ = c.Close()
	if _, err := Open(p, Reader, notes); !errors.Is(err, ErrSchemaOlder) || !strings.Contains(err.Error(), "; start the clerk to migrate it") {
		t.Errorf("a reader of an older file: %v", err)
	}
	c = open(t, p, Writer)
	if got := ask(t, c, "SELECT a || ' ' || b FROM note"); got != "7 fresh 0" || userVersion(t, c) != 2 {
		t.Errorf("row %q at version %d", got, userVersion(t, c))
	}
	old := open(t, backupPath(p, 1), Writer, first(notes))
	if ask(t, old, "SELECT a FROM note") != "7" || !IsBackup(backupPath(p, 1)) || IsBackup(p) {
		t.Error("the copy does not hold the row, or its name is not a backup's")
	}
	_ = old.Close()
	if err := DropBackups(p, notes); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(backupPath(p, 1)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the copy is still there: %v", err)
	}
}

func TestAFailedFileChangesNothing(t *testing.T) {
	stop := errors.New("no")
	refused := notes
	refused.After = func(Conn, string, bool) error { return stop }
	for name, s := range map[string]Schema{
		"in its script": schemaOf(map[string]*fstest.MapFile{"0001_init.sql": v1, "0002_b.sql": v2bad}),
		"after it":      refused,
	} {
		p := filepath.Join(dir(t), "n.db")
		_ = open(t, p, Writer, first(notes)).Close()
		if _, err := Open(p, Writer, s); !errors.Is(err, ErrMigration) || !strings.Contains(err.Error(), "notes 0002_b.sql") {
			t.Errorf("%s: %v", name, err)
		}
		c := open(t, p, Writer, first(notes))
		if n := ask(t, c, "SELECT count(*) FROM pragma_table_info('note')"); n != "1" || userVersion(t, c) != 1 {
			t.Errorf("%s: %s columns at version %d", name, n, userVersion(t, c))
		}
	}
}

// Open closes the connection of a failed migration, which would also undo what the
// migration had left open. So this looks on the connection itself.
func TestAFailedFileLeavesNothingOnItsConnection(t *testing.T) {
	p := filepath.Join(dir(t), "n.db")
	_ = open(t, p, Writer, first(notes)).Close()
	c := writerAt(t, p)
	bad := schemaOf(map[string]*fstest.MapFile{"0001_init.sql": v1, "0002_b.sql": v2bad})
	if err := migrate(c, p, bad); !errors.Is(err, ErrMigration) {
		t.Fatalf("a broken file: %v", err)
	}
	if n := ask(t, c, "SELECT count(*) FROM pragma_table_info('note')"); n != "1" || userVersion(t, c) != 1 {
		t.Errorf("%s columns at version %d", n, userVersion(t, c))
	}
	if c.(*sqlConn).InTransaction() || c.Tx(func(Conn) error { return nil }) != nil {
		t.Error("the transaction is still open")
	}
}

// The check before a writer opens is not the only one: migrate has its own.
func TestMigrateRefusesANewerFile(t *testing.T) {
	p := filepath.Join(dir(t), "n.db")
	_ = open(t, p, Writer).Close()
	c := writerAt(t, p)
	if err := migrate(c, p, first(notes)); !errors.Is(err, ErrSchemaNewer) {
		t.Errorf("migrate of a newer file: %v", err)
	}
	if userVersion(t, c) != 2 || len(listing(t, filepath.Dir(p))) != 3 {
		t.Errorf("version %d, files %v", userVersion(t, c), listing(t, filepath.Dir(p)))
	}
}

func TestAPanicInATransactionUndoesItAndGoesOn(t *testing.T) {
	c := open(t, filepath.Join(dir(t), "n.db"), Writer)
	func() {
		defer func() {
			if got := recover(); got != "stop" {
				t.Errorf("recovered %v", got)
			}
		}()
		_ = c.Tx(func(tx Conn) error {
			if _, err := tx.Exec("INSERT INTO note(a) VALUES (1)"); err != nil {
				t.Error(err)
			}
			return tx.Query("SELECT a FROM note", nil, func(Row) error { panic("stop") })
		})
	}()
	if n := ask(t, c, "SELECT count(*) FROM note"); n != "0" {
		t.Errorf("%s rows stay", n)
	}
	if err := c.Tx(func(tx Conn) error { _, err := tx.Exec("INSERT INTO note(a) VALUES (2)"); return err }); err != nil {
		t.Errorf("the next transaction: %v", err)
	}
}

// Check decides before a migration and its backup, on an open log and without one.
func TestCheckRefusesAFileBeforeItIsChanged(t *testing.T) {
	no := errors.New("not mine")
	for _, sides := range []bool{true, false} {
		p := filepath.Join(dir(t), "n.db")
		c := open(t, p, Writer, first(notes))
		if _, err := c.Exec("PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
			t.Fatal(err)
		}
		_ = c.Close()
		if !sides {
			for _, end := range []string{"-wal", "-shm"} {
				if err := os.Remove(p + end); err != nil {
					t.Fatal(err)
				}
			}
		}
		before, _ := os.ReadFile(p)
		s := notes
		s.Check = func(Conn) error { return no }
		if _, err := Open(p, Writer, s); !errors.Is(err, no) {
			t.Fatalf("sides %v: %v", sides, err)
		}
		after, _ := os.ReadFile(p)
		if _, err := os.Lstat(backupPath(p, 1)); !errors.Is(err, os.ErrNotExist) || string(before) != string(after) {
			t.Errorf("sides %v: a refused file was changed or copied (%v)", sides, err)
		}
	}
	fresh := notes
	fresh.Check = func(Conn) error { return no }
	_ = open(t, filepath.Join(dir(t), "new.db"), Writer, fresh)
}

func TestASchemaCanAskForALargerCache(t *testing.T) {
	p := filepath.Join(dir(t), "n.db")
	large := notes
	large.CacheKiB = 2048
	for _, m := range []Mode{Writer, Reader} {
		if got := readPragma(t, open(t, p, m, large), "cache_size"); got != "-2048" {
			t.Errorf("%v: cache %s", m, got)
		}
		if got := readPragma(t, open(t, p, m), "cache_size"); got != "-512" {
			t.Errorf("%v without a wish: cache %s", m, got)
		}
	}
	large.CacheKiB = -1
	if _, err := Open(p, Writer, large); err == nil {
		t.Error("a negative cache was taken")
	}
}

func TestIsFullKnowsAFileAtItsLimit(t *testing.T) {
	c := open(t, filepath.Join(dir(t), "n.db"), Writer)
	if _, err := c.Exec("PRAGMA max_page_count = 1"); err != nil {
		t.Fatal(err)
	}
	_, err := c.Exec("INSERT INTO note(b) VALUES (?)", strings.Repeat("x", 1<<20))
	if !IsFull(fmt.Errorf("wrapped: %w", err)) || IsFull(errors.New("disk is full")) || IsFull(nil) {
		t.Errorf("%v", err)
	}
}

// TestHelperKilledMigration kills its own process inside the second file's
// transaction, after the script ran.
func TestHelperKilledMigration(t *testing.T) {
	p := os.Getenv("HERDSMAN_KILLED_MIGRATION")
	if p == "" {
		t.Skip("killed migration helper")
	}
	s := notes
	s.After = func(Conn, string, bool) error { return syscall.Kill(os.Getpid(), syscall.SIGKILL) }
	_, err := Open(p, Writer, s)
	t.Fatalf("still alive: %v", err)
}

func TestAProcessKilledInAMigrationLosesNothing(t *testing.T) {
	p := filepath.Join(dir(t), "n.db")
	c := open(t, p, Writer, first(notes))
	if _, err := c.Exec("INSERT INTO note(a) VALUES (7)"); err != nil {
		t.Fatal(err)
	}
	_ = c.Close()
	cmd := osexec.Command(os.Args[0], "-test.run=^TestHelperKilledMigration$", "-test.count=1")
	cmd.Env = append(os.Environ(), "HERDSMAN_KILLED_MIGRATION="+p)
	out, err := cmd.CombinedOutput()
	var exit *osexec.ExitError
	if !errors.As(err, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
		t.Fatalf("the helper was not killed: %v\n%s", err, out)
	}
	c = open(t, p, Reader, first(notes))
	if ask(t, c, "SELECT a FROM note") != "7" || userVersion(t, c) != 1 {
		t.Errorf("version %d after the kill", userVersion(t, c))
	}
	_ = c.Close()
	c = open(t, p, Writer)
	if ask(t, c, "SELECT a FROM note") != "7" || userVersion(t, c) != 2 {
		t.Errorf("version %d after the next start", userVersion(t, c))
	}
}

func TestOtherFilesAreRefused(t *testing.T) {
	p := filepath.Join(dir(t), "n.db")
	newer := notes
	newer.Program = "v7.0.0"
	_ = open(t, p, Writer, newer).Close()
	for _, m := range []Mode{Writer, Reader} {
		if _, err := Open(p, m, first(notes)); !errors.Is(err, ErrSchemaNewer) || !strings.Contains(err.Error(), "install herdsman v7.0.0 or newer") {
			t.Errorf("%v of a newer file: %v", m, err)
		}
		if _, err := Open(p, m, Schema{Kind: "links", Files: fstest.MapFS{"schema/links/0001_a.sql": v1, "schema/links/0002_b.sql": v2}}); !errors.Is(err, ErrSchemaCorrupt) {
			t.Errorf("%v of another kind: %v", m, err)
		}
		if _, err := Open(p, m, Schema{Kind: "none", Files: fstest.MapFS{}}); err == nil {
			t.Errorf("%v without files opened", m)
		}
	}
	if err := os.WriteFile(p+".txt", []byte(strings.Repeat("text ", 40)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(p+".txt", Writer, notes); !errors.Is(err, ErrSchemaCorrupt) {
		t.Errorf("a text file: %v", err)
	}
	for file, want := range map[string]bool{p: true, p + ".txt": false} {
		if got, err := IsDatabase(file); got != want || err != nil {
			t.Errorf("IsDatabase(%s) = %v, %v", file, got, err)
		}
	}
}

// Two writers of one file share it, but not a transaction: the second is
// refused at once, and nobody reads what is not committed.
func TestTwoOpenersOfOneFile(t *testing.T) {
	p := filepath.Join(dir(t), "n.db")
	a, b, r := open(t, p, Writer), open(t, p, Writer), open(t, p, Reader)
	add := func(c Conn) error {
		return c.Tx(func(tx Conn) error { _, err := tx.Exec("INSERT INTO note(a) VALUES (1)"); return err })
	}
	if err := a.Tx(func(tx Conn) error {
		if _, err := tx.Exec("INSERT INTO note(a) VALUES (1)"); err != nil {
			return err
		}
		if err := add(b); err == nil || !strings.Contains(err.Error(), "locked") {
			t.Errorf("a second transaction: %v", err)
		}
		if n := ask(t, r, "SELECT count(*) FROM note"); n != "0" {
			t.Errorf("a reader sees %s rows of an open transaction", n)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	_ = a.Close()
	if err := add(b); err != nil {
		t.Errorf("the second writer after the first: %v", err)
	}
	if n := ask(t, r, "SELECT count(*) FROM note"); n != "2" {
		t.Errorf("%s rows, want 2", n)
	}
}

// The files of a schema are the only DDL (design section 1.1).
func TestNoDDLInGo(t *testing.T) {
	ddl := regexp.MustCompile(`\b(CREATE|ALTER|DROP)\s+(TABLE|INDEX|UNIQUE|TRIGGER|VIEW|VIRTUAL)\b`)
	files, _ := filepath.Glob("*.go")
	for _, f := range files {
		if b, err := os.ReadFile(f); err != nil || (!strings.HasSuffix(f, "_test.go") && ddl.Match(b)) {
			t.Errorf("%s: DDL in Go, or not readable (%v)", f, err)
		}
	}
}

func TestAnExistingFileIsNotMade(t *testing.T) {
	s := first(notes)
	s.Existing = true
	d := dir(t)
	missing, empty := filepath.Join(d, "missing.db"), filepath.Join(d, "empty.db")
	if _, err := Open(missing, Writer, s); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a missing file: %v", err)
	}
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(empty, Writer, s); !errors.Is(err, ErrSchemaNone) {
		t.Errorf("an empty file: %v", err)
	}
	if left, _ := os.ReadDir(d); len(left) != 1 {
		t.Errorf("files were made: %v", left)
	}
	p := filepath.Join(d, "n.db")
	_ = open(t, p, Writer, first(notes)).Close()
	next := notes
	next.Existing = true
	_ = open(t, p, Writer, next).Close()
}
