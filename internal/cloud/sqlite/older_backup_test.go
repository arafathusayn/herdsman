package sqlite_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	cloudkinds "github.com/arafathusayn/herdsman/internal/cloud/adapter/kinds"
	"github.com/arafathusayn/herdsman/internal/cloud/adapter/peoplechange"
	"github.com/arafathusayn/herdsman/internal/cloud/installation"
	"github.com/arafathusayn/herdsman/internal/cloud/ontology"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
	"github.com/arafathusayn/herdsman/internal/cloud/sqlite"
	"github.com/arafathusayn/herdsman/internal/sqlitefile"
)

const adasEmail = "ada@example.org"

type wallClock struct{}

func (wallClock) Now() time.Time { return time.Now() }

func wholeOptions() sqlite.Options {
	return sqlite.Options{Kinds: cloudkinds.Of(ontology.Builtin()), Actions: peoplechange.Actions(), Clock: wallClock{}, Program: "test", Reserve: 4 << 20, Limit: 32 << 20, Wait: 10 * time.Second}
}

// olderCloud is a whole installation of this program with ada as its admin. A newer program
// takes its backups for older ones.
type olderCloud struct {
	installation.Folder
	dir               string
	receipts, backups installation.Key
}

func newOlderCloud(t *testing.T) olderCloud {
	t.Helper()
	ok := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	dir := t.TempDir()
	c := olderCloud{Folder: installation.Folder(filepath.Join(dir, "cloud")), dir: dir}
	for i, key := range []*installation.Key{&c.receipts, &c.backups} {
		key.File = filepath.Join(dir, "key"+string(rune('0'+i)))
		ok(os.WriteFile(key.File, []byte(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{byte(i + 1)}, 32))), 0o600))
	}
	settings := installation.Settings{Address: "https://cloud.example.org", ClientID: "123-abc.apps.googleusercontent.com", Domain: "example.org", FirstAdmin: adasEmail}
	_, err := c.Make(t.Context(), settings, c.receipts, wholeOptions())
	ok(err)
	_, store, err := c.Open(t.Context(), c.receipts, wholeOptions())
	ok(err)
	organisation, err := store.Organisation(t.Context())
	ok(err)
	changes, err := peoplechange.New(store.Joined(), organisation)
	ok(err)
	now := time.Now().Truncate(time.Millisecond)
	ada := people.Person{ID: "person_ada", Identity: people.Identity{Issuer: "google", Subject: "ada"}, Email: adasEmail, Added: now, EmailFrom: now, State: people.Active}
	ok(store.People().Write(t.Context(), func(ctx context.Context, tx people.Tx) error {
		return errors.Join(tx.SavePerson(ada), changes.MakeFirst(ctx, ada, now))
	}))
	ok(store.Close())
	return c
}

// filesIn gives every file below a folder with its text, but not the locks of readers.
func filesIn(t *testing.T, dir string) map[string]string {
	t.Helper()
	all := map[string]string{}
	if err := filepath.WalkDir(dir, func(path string, e fs.DirEntry, err error) error {
		if err != nil || !e.Type().IsRegular() || strings.HasSuffix(path, "-shm") {
			return err
		}
		text, err := os.ReadFile(path)
		all[path] = string(text)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return all
}

// A backup only reads, so it brings nothing up to date and makes no copy from before that.
func TestABackupOfAnOlderDatabaseIsRefusedAndLeavesNothing(t *testing.T) {
	c := newOlderCloud(t)
	temporary := t.TempDir()
	t.Setenv("TMPDIR", temporary)
	before := filesIn(t, c.dir)
	if _, err := c.Backup(t.Context(), c.backups, sqlite.Newer(t, wholeOptions()), filepath.Join(c.dir, "backup")); !errors.Is(err, sqlitefile.ErrSchemaOlder) {
		t.Fatal(err)
	}
	if after := filesIn(t, c.dir); !maps.Equal(after, before) {
		t.Errorf("there is %v, and before %v", slices.Sorted(maps.Keys(after)), slices.Sorted(maps.Keys(before)))
	}
	if left, err := os.ReadDir(temporary); err != nil || len(left) > 0 {
		t.Errorf("in plain text there stays %v %v", left, err)
	}
	if _, err := c.Backup(t.Context(), c.backups, wholeOptions(), filepath.Join(c.dir, "backup")); err != nil {
		t.Errorf("the program that made it: %v", err)
	}
}

// restore restores the backup in the folder of c with a newer program.
func (c olderCloud) restore(t *testing.T, to string) error {
	_, err := installation.Folder(to).Restore(t.Context(), c.receipts, c.backups, sqlite.Newer(t, wholeOptions()), filepath.Join(c.dir, "backup"), adasEmail)
	return err
}

func TestRestoreChild(t *testing.T) {
	dir := os.Getenv("HERDSMAN_RESTORE_CHILD")
	if dir == "" {
		t.Skip("only for its parent")
	}
	sqlite.KillAtDropBackups()
	c := olderCloud{dir: dir, receipts: installation.Key{File: filepath.Join(dir, "key0")}, backups: installation.Key{File: filepath.Join(dir, "key1")}}
	t.Fatal("it was not stopped", c.restore(t, filepath.Join(dir, "new")))
}

func TestWhatAKilledRestoreOfAnOlderBackupLeaves(t *testing.T) {
	c := newOlderCloud(t)
	if _, err := c.Backup(t.Context(), c.backups, wholeOptions(), filepath.Join(c.dir, "backup")); err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithTimeout(t.Context(), time.Minute) // It never outlives the test.
	defer stop()
	child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestRestoreChild$")
	child.Env = append(os.Environ(), "HERDSMAN_RESTORE_CHILD="+c.dir)
	if out, err := child.CombinedOutput(); !sqlite.Killed(err) || ctx.Err() != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	to := installation.Folder(filepath.Join(c.dir, "new"))
	left := to.Restores()
	if len(left) != 1 {
		t.Fatalf("it leaves %v", left)
	}
	copies, err := filepath.Glob(filepath.Join(left[0], "data", "db", "all.db.v*.bak"))
	if err != nil || len(copies) != 1 {
		t.Fatalf("the copy from before the upgrade is not there: %v %v in %v", copies, err, slices.Sorted(maps.Keys(filesIn(t, left[0]))))
	}
	if text, err := os.ReadFile(copies[0]); err != nil || !strings.Contains(string(text), adasEmail) {
		t.Errorf("it is no text without encryption: %v", err)
	}
	before := filesIn(t, c.dir)
	if err := c.restore(t, string(to)); err != nil {
		t.Fatal("the next restore:", err)
	}
	if again := to.Restores(); !slices.Equal(again, left) {
		t.Errorf("behind the next one there is %v, want %v", again, left)
	}
	after := filesIn(t, c.dir)
	for path, text := range before {
		if after[path] != text {
			t.Errorf("%s was changed", path)
		}
	}
	_, store, err := to.Open(t.Context(), c.receipts, sqlite.Newer(t, wholeOptions()))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Error(err)
	}
}
