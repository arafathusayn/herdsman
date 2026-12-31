package installation

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/adapter/peoplechange"
	"github.com/arafathusayn/herdsman/internal/cloud/change"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
	"github.com/arafathusayn/herdsman/internal/cloud/privatefile"
	"github.com/arafathusayn/herdsman/internal/cloud/receipt"
	"github.com/arafathusayn/herdsman/internal/cloud/sealed"
	"github.com/arafathusayn/herdsman/internal/cloud/sqlite"
	"github.com/arafathusayn/herdsman/internal/cloud/sqlite/storetest"
)

func init() { sqlite.Calls = storetest.NoNesting }

// room is an installation with both keys, and the folder for temporary files of this test.
type room struct {
	Folder
	receipts, backups Key
	dir, tmp          string
}

func newRoom(t *testing.T) room {
	t.Helper()
	f, key := fresh(t)
	make1(t, f, key)
	dir := t.TempDir()
	r := room{Folder: f, receipts: key, backups: Key{File: write(t, filepath.Join(dir, "backup.key"), keyText(9), 0o600)}, dir: dir, tmp: t.TempDir()}
	t.Setenv("TMPDIR", r.tmp)
	r.settle(t)
	return r
}

const ada = "Ada@example.org"

// settle lets people in, these or all: ada is an admin, and so were an older account with her email, bob,
// who was removed, and dan, whose role was taken away. Eve never was one.
func (r room) settle(t *testing.T, names ...string) {
	t.Helper()
	_, store, err := r.Open(t.Context(), r.receipts, options)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	organisation, err := store.Organisation(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	port, err := peoplechange.New(store.Joined(), organisation)
	if err != nil {
		t.Fatal(err)
	}
	admins, err := peoplechange.NewAdmins(store.People(), port)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Truncate(time.Millisecond)
	all := len(names) == 0
	if all {
		names = []string{"ada", "adaold", "bob", "dan", "eve"}
	}
	for i, name := range names {
		p := people.Person{ID: "person_" + name, Identity: people.Identity{Issuer: "google", Subject: name}, Email: strings.TrimSuffix(name, "old") + "@example.org",
			Added: now, EmailFrom: now.Add(-time.Duration(i) * time.Hour), State: people.Active}
		if err := store.People().Write(t.Context(), func(ctx context.Context, tx people.Tx) error {
			if err := tx.SavePerson(p); err != nil || name == "eve" {
				return err
			}
			if err := port.MakeFirst(ctx, p, now); err != nil || name != "bob" {
				return err
			}
			p.State = people.Removed
			return tx.SavePerson(p)
		}); err != nil {
			t.Fatal(name, err)
		}
	}
	if !all {
		return
	}
	order := people.Order{Actor: "person_ada", Computer: "computer", ID: "order", Allowed: func(context.Context) (string, error) { return "test", nil }}
	if _, err := admins.Revoke(t.Context(), order, "person_dan"); err != nil {
		t.Fatal(err)
	}
}

// Backup is that of the folder, for tests that do not ask about the last date.
func (r room) Backup(ctx context.Context, key Key, o sqlite.Options, out string) error {
	_, err := r.Folder.Backup(ctx, key, o, out)
	return err
}

// restore is Restore for ada.
func (r room) restore(t *testing.T, to Folder, from string) (Restored, error) {
	t.Helper()
	return to.Restore(t.Context(), r.receipts, r.backups, options, from, ada)
}

// hidden are the names in the folder where the tests restore, without those of the test.
func hidden(t *testing.T, dir string) []string {
	t.Helper()
	all, err := filepath.Glob(filepath.Join(dir, ".*"))
	if err != nil {
		t.Fatal(err)
	}
	return all
}

func (r room) noText(t *testing.T) {
	t.Helper()
	if left, err := os.ReadDir(r.tmp); err != nil || len(left) != 0 {
		t.Errorf("in plain text there stays %v (%v)", left, err)
	}
}

func (r room) backup(t *testing.T) string {
	t.Helper()
	out := filepath.Join(r.dir, "backup")
	if err := r.Backup(t.Context(), r.backups, options, out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestABackupComesBackInANewFolder(t *testing.T) {
	r := newRoom(t)
	// A server runs, and goes on.
	_, server, err := r.Open(t.Context(), r.receipts, options)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	before, err := server.Status(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	out := r.backup(t)
	r.noText(t)
	info, err := os.Lstat(out)
	if err != nil || info.Mode() != 0o600 {
		t.Errorf("%v %v", info, err)
	}
	text, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	for _, not := range []string{before.Installation, "example.org", "SQLite format", keyText(9)[:40]} {
		if bytes.Contains(text, []byte(not)) {
			t.Errorf("%q can be read in the backup", not)
		}
	}
	to := Folder(filepath.Join(r.dir, "again"))
	got, err := r.restore(t, to, out)
	if err != nil {
		t.Fatal(err)
	}
	if got.Installation != before.Installation || got.LastReceipt != before.Last || time.Since(got.Made) > time.Minute || time.Since(got.LastChange) > time.Minute {
		t.Errorf("%+v", got)
	}
	s, store, err := to.Open(t.Context(), r.receipts, options)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	after, err := store.Status(t.Context())
	closed := good
	closed.ClosedFor = "person_ada"
	if err != nil || s != closed || after.Installation != before.Installation || after.Epoch == before.Epoch {
		t.Errorf("%+v %+v %v", s, after, err)
	}
	if _, err := server.Status(t.Context()); err != nil {
		t.Errorf("the server: %v", err)
	}
	if left := hidden(t, r.dir); len(left) > 0 {
		t.Errorf("there stays %v", left)
	}
}

// clockAt stands still.
type clockAt time.Time

func (c clockAt) Now() time.Time { return time.Time(c) }

func TestABackupSaysWhenItsLastDateHasNotCome(t *testing.T) {
	r := newRoom(t)
	last, err := r.Folder.Backup(t.Context(), r.backups, options, filepath.Join(r.dir, "sound"))
	if err != nil || !last.IsZero() {
		t.Errorf("a sound one: %v %v", last, err)
	}
	early := options
	early.Clock = clockAt(time.Now().AddDate(-1, 0, 0))
	out := filepath.Join(r.dir, "ahead")
	last, err = r.Folder.Backup(t.Context(), r.backups, early, out)
	if err != nil || time.Since(last) > time.Minute || time.Since(last) < 0 {
		t.Errorf("a date that has not come: %v %v", last, err)
	}
	if got, err := r.restore(t, Folder(filepath.Join(r.dir, "again")), out); err != nil || !got.LastChange.Equal(last) {
		t.Errorf("the backup says %v, and the restore %v (%v)", last, got.LastChange, err)
	}
}

func TestABackupWritesOverNothingAndLeavesNoText(t *testing.T) {
	r := newRoom(t)
	taken := write(t, filepath.Join(r.dir, "taken"), "mine", 0o600)
	inside := Key{File: write(t, filepath.Join(string(r.Folder), "k"), keyText(9), 0o600)}
	open := Key{File: write(t, filepath.Join(r.dir, "open.key"), keyText(9), 0o644)}
	short := Key{File: write(t, filepath.Join(r.dir, "short.key"), "hunter2", 0o600)}
	stopped, stop := context.WithCancelCause(t.Context())
	stop(errors.New("somebody stopped it"))
	full := options
	full.Limit, full.Reserve = 1<<60, 1<<58
	out := filepath.Join(r.dir, "new")
	for name, c := range map[string]struct {
		ctx  context.Context
		key  Key
		o    sqlite.Options
		out  string
		want error
	}{
		"a file is there":          {t.Context(), r.backups, options, taken, ErrExists},
		"in the installation":      {t.Context(), r.backups, options, filepath.Join(string(r.Folder), "x"), ErrOutInside},
		"no folder":                {t.Context(), r.backups, options, filepath.Join(r.dir, "none", "x"), os.ErrNotExist},
		"no key":                   {t.Context(), Key{}, options, out, ErrNoKey},
		"a key in the folder":      {t.Context(), inside, options, out, ErrKeyInside},
		"a key that all can read":  {t.Context(), open, options, out, privatefile.ErrNotPrivate},
		"no key at all in the key": {t.Context(), short, options, out, ErrKey},
		"stopped":                  {stopped, r.backups, options, out, context.Cause(stopped)},
		"no room":                  {t.Context(), r.backups, full, out, syscall.ENOSPC},
	} {
		if err := r.Backup(c.ctx, c.key, c.o, c.out); !errors.Is(err, c.want) || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%s: %v", name, err)
		}
		if _, err := os.Lstat(out); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: it leaves a file", name)
		}
		r.noText(t)
	}
	if text, err := os.ReadFile(taken); string(text) != "mine" {
		t.Errorf("%q %v", text, err)
	}
	if _, err := Folder(filepath.Join(r.dir, "nothing")).Backup(t.Context(), r.backups, options, out); !errors.Is(err, ErrNotMade) {
		t.Errorf("no installation: %v", err)
	}
	// The disk of the new file is full in the middle of it.
	why := errors.New("no room there")
	if err := writeNew(out, func(w io.Writer) error { _, err := w.Write([]byte("half")); return errors.Join(err, why) }); !errors.Is(err, why) {
		t.Error(err)
	}
	if _, err := os.Lstat(out); !errors.Is(err, os.ErrNotExist) {
		t.Error("half a backup stays")
	}
}

func TestARestoreThatFailsLeavesNoFolder(t *testing.T) {
	r := newRoom(t)
	out := r.backup(t)
	text, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	other := Key{File: write(t, filepath.Join(r.dir, "other.key"), keyText(3), 0o600)}
	sealedAs := func(plain string) string {
		var b bytes.Buffer
		key, _ := base64.StdEncoding.DecodeString(strings.TrimSpace(keyText(9)))
		w, err := sealed.NewWriter(&b, key)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(w, plain); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		return write(t, filepath.Join(t.TempDir(), "x"), b.String(), 0o600)
	}
	head := func(change func(*backupHead)) string {
		h := backupHead{Installation: "cloud_x", Settings: good}
		h.Schema.Version = backupVersion
		change(&h)
		line, err := json.Marshal(h)
		if err != nil {
			t.Fatal(err)
		}
		return string(line) + "\n"
	}
	changed := bytes.Clone(text)
	changed[len(changed)/2] ^= 1
	pipe := filepath.Join(r.dir, "pipe")
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		t.Fatal(err)
	}
	stopped, stop := context.WithCancelCause(t.Context())
	stop(errors.New("somebody stopped it"))
	to := Folder(filepath.Join(r.dir, "again"))
	for name, c := range map[string]struct {
		ctx             context.Context
		receipts, key   Key
		from            string
		want            error
		theRightMessage string
	}{
		"no file":              {t.Context(), r.receipts, r.backups, filepath.Join(r.dir, "none"), os.ErrNotExist, ""},
		"a pipe":               {t.Context(), r.receipts, r.backups, pipe, ErrBackup, ""},
		"a folder":             {t.Context(), r.receipts, r.backups, r.dir, ErrBackup, ""},
		"another backup key":   {t.Context(), r.receipts, other, out, sealed.ErrBroken, ""},
		"another receipt key":  {t.Context(), other, r.backups, out, receipt.ErrBroken, "the receipt key is not the one"},
		"cut off":              {t.Context(), r.receipts, r.backups, write(t, filepath.Join(r.dir, "cut"), string(text[:len(text)-1]), 0o600), sealed.ErrBroken, ""},
		"cut at a chunk":       {t.Context(), r.receipts, r.backups, write(t, filepath.Join(r.dir, "cut2"), string(text[:25+32+64<<10+16]), 0o600), sealed.ErrBroken, ""},
		"one bit":              {t.Context(), r.receipts, r.backups, write(t, filepath.Join(r.dir, "bit"), string(changed), 0o600), sealed.ErrBroken, ""},
		"not ours":             {t.Context(), r.receipts, r.backups, sealedAs("hello"), ErrBackup, ""},
		"an endless line":      {t.Context(), r.receipts, r.backups, sealedAs(strings.Repeat("x", 1<<20)), ErrBackup, ""},
		"another version":      {t.Context(), r.receipts, r.backups, sealedAs(head(func(h *backupHead) { h.Schema.Version = "0.2.0" })), ErrBackup, ""},
		"an unknown field":     {t.Context(), r.receipts, r.backups, sealedAs(`{"more": 1, ` + head(func(*backupHead) {})[1:]), ErrBackup, ""},
		"settings of nowhere":  {t.Context(), r.receipts, r.backups, sealedAs(head(func(h *backupHead) { h.Settings.Domain = "" })), ErrDomain, ""},
		"no data":              {t.Context(), r.receipts, r.backups, sealedAs(head(func(*backupHead) {})), nil, ""},
		"stopped":              {stopped, r.receipts, r.backups, out, context.Cause(stopped), ""},
		"no receipt key":       {t.Context(), Key{}, r.backups, out, ErrNoKey, "the receipt key"},
		"no backup key":        {t.Context(), r.receipts, Key{}, out, ErrNoKey, "the backup key"},
		"nothing above it all": {t.Context(), r.receipts, r.backups, os.DevNull, ErrBackup, ""},
	} {
		_, err := to.Restore(c.ctx, c.receipts, c.key, options, c.from, ada)
		if err == nil || c.want != nil && !errors.Is(err, c.want) || !strings.Contains(err.Error(), c.theRightMessage) {
			t.Errorf("%s: %v", name, err)
		}
		if _, err := os.Lstat(string(to)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s: it leaves a folder", name)
		}
		if left := hidden(t, r.dir); len(left) > 0 {
			t.Fatalf("%s: there stays %v", name, left)
		}
	}
	for _, who := range []string{"", "bob@example.org", "dan@example.org", "eve@example.org", "nobody@example.org", "%", "person_ada"} {
		if _, err := to.Restore(t.Context(), r.receipts, r.backups, options, out, who); !errors.Is(err, sqlite.ErrNoAdmin) {
			t.Errorf("closed for %q: %v", who, err)
		}
		if _, err := os.Lstat(string(to)); !errors.Is(err, os.ErrNotExist) || len(hidden(t, r.dir)) > 0 {
			t.Fatalf("%q: it leaves a folder", who)
		}
	}
	if _, err := r.restore(t, to+"/", out); err != nil {
		t.Errorf("the whole one: %v", err)
	}
}

func TestARestoreTakesOnlyANewFolder(t *testing.T) {
	r := newRoom(t)
	out := r.backup(t)
	empty := filepath.Join(r.dir, "empty")
	nowhere, link := filepath.Join(r.dir, "nowhere"), filepath.Join(r.dir, "link")
	if err := errors.Join(os.Mkdir(empty, 0o700), os.Symlink(nowhere, link)); err != nil {
		t.Fatal(err)
	}
	for _, to := range []string{string(r.Folder), empty, empty + "/", link, out, r.dir + "/.", "/"} {
		if _, err := r.restore(t, Folder(to), out); !errors.Is(err, ErrExists) {
			t.Errorf("%s: %v", to, err)
		}
		if _, err := os.Lstat(to); err != nil {
			t.Errorf("%s is gone: %v", to, err)
		}
	}
	opens(t, r.Folder, r.receipts)
}

// A child that is killed while it holds a stage, with text in it.
func TestStageChild(t *testing.T) {
	if os.Getenv("STAGE_CHILD") == "" {
		t.Skip("only for its parent")
	}
	s, err := newStage()
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range sqlite.CopyFiles(s.db()) {
		write(t, path, "in plain text", 0o600)
	}
	_, _ = os.Stdout.WriteString("ready\n")
	select {}
}

func TestTheNextBackupRemovesTheTextOfAKilledOne(t *testing.T) {
	r := newRoom(t)
	c := exec.Command(os.Args[0], "-test.run=^TestStageChild$")
	c.Env = append(os.Environ(), "STAGE_CHILD=1")
	said, err := c.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Process.Kill() })
	if _, err := io.ReadFull(said, make([]byte, 6)); err != nil {
		t.Fatal(err)
	}
	// Things of others with such a name, which nobody may touch.
	open := filepath.Join(r.tmp, stageHead+"open")
	if err := errors.Join(os.Mkdir(open, 0o755), os.Symlink(r.dir, filepath.Join(r.tmp, stageHead+"link"))); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(open, stageMark), stageText, 0o600)
	// Private folders without our mark, or with something else in its place.
	theirs := map[string]string{"20261229": "lock", "20261230": stageMark}
	for name, lock := range theirs {
		dir := filepath.Join(r.tmp, stageHead+name)
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		write(t, filepath.Join(dir, lock), "", 0o600)
		write(t, filepath.Join(dir, "copy.db"), "theirs", 0o600)
		write(t, filepath.Join(dir, "verified.backup"), "theirs", 0o600)
	}
	names := func() (n int) {
		all, err := filepath.Glob(filepath.Join(r.tmp, "*"))
		if err != nil || !slices.Contains(all, open) {
			t.Fatal(all, err)
		}
		return len(all)
	}
	r.backup(t)
	if n := names(); n != 5 {
		t.Errorf("%d folders beside a backup that runs, want 5", n)
	}
	running, err := filepath.Glob(filepath.Join(r.tmp, stageHead+"*", "all.db-wal"))
	if err != nil || len(running) != 1 {
		t.Fatal("the files of a backup that runs:", running, err)
	}
	_ = c.Process.Kill()
	_ = c.Wait()
	// Somebody put a file of their own there meanwhile.
	kept := write(t, filepath.Join(filepath.Dir(running[0]), "note.txt"), "mine", 0o600)
	if err := r.Backup(t.Context(), r.backups, options, filepath.Join(r.dir, "second")); err != nil {
		t.Fatal(err)
	}
	if n := names(); n != 5 {
		t.Errorf("%d folders, want the four of others and the one with a file of somebody", n)
	}
	if left, err := os.ReadDir(filepath.Dir(kept)); err != nil || len(left) != 1 || left[0].Name() != "note.txt" {
		t.Errorf("of the killed one there stays %v %v", left, err)
	}
	for name := range theirs {
		if left, err := os.ReadDir(filepath.Join(r.tmp, stageHead+name)); err != nil || len(left) != 3 {
			t.Errorf("of the folder of somebody else there stays %v %v", left, err)
		}
	}
}

func TestStagesAtTheSameTime(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	var all sync.WaitGroup
	for range 8 {
		all.Go(func() {
			for range 40 {
				s, err := newStage()
				if err != nil {
					t.Error("make:", err)
					return
				}
				err = os.WriteFile(s.db(), []byte("x"), 0o600)
				if text, failed := os.ReadFile(s.db()); err != nil || failed != nil || string(text) != "x" {
					t.Error("another one has touched it:", err, failed)
				}
				if err := s.remove(); err != nil {
					t.Error("remove:", err)
				}
			}
		})
	}
	all.Wait()
	if left, err := os.ReadDir(os.TempDir()); err != nil || len(left) > 0 {
		t.Errorf("there stays %v %v", left, err)
	}
}

// Whatever gets the name while a restore works belongs to somebody else.
func TestARestoreNeverTouchesAFolderOfSomebodyElse(t *testing.T) {
	r := newRoom(t)
	out, to := r.backup(t), filepath.Join(r.dir, "again")
	for name, put := range map[string]func() error{
		"an empty folder": func() error { return os.Mkdir(to, 0o700) },
		"an installation": func() error { _, err := Folder(to).Make(t.Context(), good, r.receipts, options); return err },
		"a file":          func() error { return os.WriteFile(to, []byte("mine"), 0o600) },
	} {
		read, give, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		ended := start(func() error {
			_, err := Folder(to).Restore(t.Context(), Key{Descriptor: int(read.Fd())}, r.backups, options, out, ada)
			return err
		})
		for end := time.Now().Add(10 * time.Second); len(hidden(t, r.dir)) == 0 && time.Now().Before(end); {
			time.Sleep(time.Millisecond)
		}
		if err := put(); err != nil {
			t.Fatal(name, err)
		}
		before, err := os.Lstat(to)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(give, keyText(1)); err != nil {
			t.Fatal(err)
		}
		give.Close()
		if err := <-ended; !errors.Is(err, ErrExists) {
			t.Errorf("%s: %v", name, err)
		}
		read.Close()
		if after, err := os.Lstat(to); err != nil || !os.SameFile(before, after) {
			t.Errorf("%s is not there any more: %v", name, err)
		}
		if name == "an installation" {
			opens(t, Folder(to), r.receipts)
		}
		if left := hidden(t, r.dir); len(left) > 0 {
			t.Errorf("%s: there stays %v", name, left)
		}
		if err := os.RemoveAll(to); err != nil {
			t.Fatal(err)
		}
	}
}

func start(do func() error) chan error {
	ended := make(chan error, 1)
	go func() { ended <- do() }()
	return ended
}

// Another file gets the name while this one is written.
func TestANewFileNeverTouchesOneOfSomebodyElse(t *testing.T) {
	path := filepath.Join(t.TempDir(), "backup")
	why := errors.New("stopped")
	for _, result := range []error{nil, why} {
		err := writeNew(path, func(w io.Writer) error {
			if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the name is there before the file is whole: %v", err)
			}
			write(t, path, "of somebody else", 0o600)
			_, err := w.Write([]byte("half"))
			return errors.Join(err, result)
		})
		if result == nil && !errors.Is(err, ErrExists) || result != nil && !errors.Is(err, why) {
			t.Errorf("%v behind %v", err, result)
		}
		if text, err := os.ReadFile(path); err != nil || string(text) != "of somebody else" {
			t.Errorf("%q %v", text, err)
		}
		if left := hidden(t, filepath.Dir(path)); len(left) > 0 {
			t.Errorf("there stays %v", left)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
}

// The disk of the new file is looked at when the copy is there, for all that will be written.
func TestTheDiskOfTheNewFileKeepsItsRoom(t *testing.T) {
	r := newRoom(t)
	out := filepath.Join(r.dir, "backup")
	real := hasRoom
	defer func() { hasRoom = real }()
	var asked int64
	hasRoom = func(path string, size int64, _ sqlite.Options) error {
		if want, _ := privatefile.Resolve(r.dir); path != want {
			t.Errorf("it looks at %s", path)
		}
		if copies, err := filepath.Glob(filepath.Join(r.tmp, "*", "copy.db")); err != nil || len(copies) != 1 {
			t.Errorf("the copy is not there yet: %v %v", copies, err)
		}
		asked = size
		return syscall.ENOSPC
	}
	if err := r.Backup(t.Context(), r.backups, options, out); !errors.Is(err, syscall.ENOSPC) {
		t.Error(err)
	}
	if left := hidden(t, r.dir); len(left) > 0 {
		t.Errorf("there stays %v", left)
	}
	r.noText(t)
	hasRoom = real
	info, err := os.Lstat(r.backup(t))
	if err != nil || asked < info.Size() {
		t.Errorf("it asked for %d bytes and wrote %d (%v)", asked, info.Size(), err)
	}
	hasRoom = func(_ string, size int64, _ sqlite.Options) error { asked = size; return syscall.ENOSPC }
	if _, err := r.restore(t, Folder(filepath.Join(r.dir, "again")), out); !errors.Is(err, syscall.ENOSPC) || asked < 2*info.Size() {
		t.Errorf("a restore asks for %d: %v", asked, err)
	}
}

func TestTwoBackupsAtOnceDoNotShareTheRoom(t *testing.T) {
	r := newRoom(t)
	real := hasRoom
	defer func() { hasRoom = real }()
	here, go1 := make(chan struct{}), make(chan struct{})
	hasRoom = func(string, int64, sqlite.Options) error { close(here); <-go1; return nil }
	first := start(func() error { return r.Backup(t.Context(), r.backups, options, filepath.Join(r.dir, "first")) })
	<-here
	hasRoom = real
	second := filepath.Join(r.dir, "second")
	if err := r.Backup(t.Context(), r.backups, options, second); !errors.Is(err, ErrBackingUp) {
		t.Errorf("beside another one: %v", err)
	}
	if _, err := os.Lstat(second); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("it made a file: %v", err)
	}
	opens(t, r.Folder, r.receipts) // The server does not mind.
	close(go1)
	if err := <-first; err != nil {
		t.Error(err)
	}
	if err := r.Backup(t.Context(), r.backups, options, second); err != nil {
		t.Errorf("after the first one: %v", err)
	}
	r.noText(t)
}

// A backup that no restore would take is none.
func TestABackupThatNobodyCouldRestoreIsRefused(t *testing.T) {
	r := newRoom(t)
	out := filepath.Join(r.dir, "backup")
	none := func(what string, err, want error) {
		t.Helper()
		if !errors.Is(err, want) {
			t.Errorf("%s: %v", what, err)
		}
		if _, err := os.Lstat(out); !errors.Is(err, os.ErrNotExist) || len(hidden(t, r.dir)) > 0 {
			t.Errorf("%s: there is a file", what)
		}
		r.noText(t)
	}
	fewer := options
	fewer.Actions = nil
	none("a program that does not know the changes", r.Backup(t.Context(), r.backups, fewer, out), change.ErrUnknownAction)

	f, key := fresh(t)
	make1(t, f, key)
	_, err := f.Backup(t.Context(), r.backups, options, out)
	none("right after init", err, sqlite.ErrNoAdminYet)
	r.Folder, r.receipts = f, key
	for _, who := range []string{"eve", "bob"} { // One who never was an admin, and one who was removed.
		r.settle(t, who)
		none(who+" alone", r.Backup(t.Context(), r.backups, options, out), sqlite.ErrNoAdminYet)
	}
	r.settle(t, "ada")
	if _, err := r.restore(t, Folder(filepath.Join(r.dir, "again")), r.backup(t)); err != nil {
		t.Error(err)
	}
}

// The mark of a closed installation comes on top of the longest settings that init takes.
func TestTheLongestSettingsComeBackToo(t *testing.T) {
	r := newRoom(t)
	long := good
	text, err := long.encode()
	if err != nil {
		t.Fatal(err)
	}
	long.ClientID = strings.Repeat("a", maxSettings-len(text)) + long.ClientID
	id, err := sqlite.InstallationIn(place(r.Folder).data())
	if err != nil {
		t.Fatal(err)
	}
	if err := place(r.Folder).replaceSettings(id, long); err != nil {
		t.Fatal(err)
	}
	to := Folder(filepath.Join(r.dir, "again"))
	if _, err := r.restore(t, to, r.backup(t)); err != nil {
		t.Fatal(err)
	}
	if s := opens(t, to, r.receipts); s.ClosedFor != "person_ada" || s.ClientID != long.ClientID {
		t.Errorf("it is closed for %q", s.ClosedFor)
	}
	long.ClosedFor = strings.Repeat("a", maxPerson+1)
	if _, err := long.Checked(); !errors.Is(err, ErrSettings) {
		t.Errorf("an id that is too long: %v", err)
	}
}

// The server waits for its key, and somebody opens the installation meanwhile.
func TestAServerReadsTheSettingsBehindTheLock(t *testing.T) {
	r := newRoom(t)
	to := Folder(filepath.Join(r.dir, "again"))
	if _, err := r.restore(t, to, r.backup(t)); err != nil {
		t.Fatal(err)
	}
	stopped, stop := context.WithCancelCause(t.Context())
	why := errors.New("somebody stopped it")
	stop(why)
	if _, err := to.LetIn(stopped, r.receipts, options); !errors.Is(err, why) {
		t.Errorf("a command that was stopped: %v", err)
	}
	if s := opens(t, to, r.receipts); s.ClosedFor == "" {
		t.Error("a command that was stopped has opened it")
	}
	read, give, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer read.Close()
	var got Settings
	server := start(func() error {
		s, store, err := to.Open(t.Context(), Key{Descriptor: int(read.Fd())}, options)
		if err != nil {
			return err
		}
		got = s
		return store.Close()
	})
	time.Sleep(100 * time.Millisecond) // It has read the settings once by now, and waits for the key.
	if closed, err := to.LetIn(t.Context(), r.receipts, options); err != nil || !closed {
		t.Fatal(closed, err)
	}
	if _, err := io.WriteString(give, keyText(1)); err != nil {
		t.Fatal(err)
	}
	give.Close()
	if err := <-server; err != nil || got != good {
		t.Errorf("the server has %+v (%v)", got, err)
	}
}

func TestARestoredInstallationIsClosedUntilSomebodyOpensIt(t *testing.T) {
	r := newRoom(t)
	closed := Folder(filepath.Join(r.dir, "closed"))
	if _, err := r.restore(t, closed, r.backup(t)); err != nil {
		t.Fatal(err)
	}
	if s := opens(t, closed, r.receipts); s.ClosedFor != "person_ada" {
		t.Errorf("it is closed for %q", s.ClosedFor)
	}
	// A backup of it is closed too.
	second, again := filepath.Join(r.dir, "second"), room{Folder: closed, receipts: r.receipts, backups: r.backups, dir: r.dir, tmp: r.tmp}
	if err := again.Backup(t.Context(), r.backups, options, second); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(second)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	key, _ := base64.StdEncoding.DecodeString(strings.TrimSpace(keyText(9)))
	plain, err := sealed.NewReader(file, key)
	if err != nil {
		t.Fatal(err)
	}
	if head, err := readHead(bufio.NewReaderSize(plain, 2*maxSettings)); err != nil || head.Settings.ClosedFor != "person_ada" {
		t.Errorf("the backup of a closed one is closed for %q (%v)", head.Settings.ClosedFor, err)
	}

	quick := options
	quick.Wait = 0
	_, server, err := closed.Open(t.Context(), r.receipts, options)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := closed.LetIn(t.Context(), r.receipts, quick); !errors.Is(err, ErrServed) {
		t.Errorf("beside a server: %v", err)
	}
	if err := server.Close(); err != nil {
		t.Fatal(err)
	}
	other := Key{File: write(t, filepath.Join(r.dir, "other.key"), keyText(3), 0o600)}
	if _, err := closed.LetIn(t.Context(), other, quick); !errors.Is(err, receipt.ErrBroken) {
		t.Errorf("with another key: %v", err)
	}
	if s := opens(t, closed, r.receipts); s.ClosedFor != "person_ada" {
		t.Error("it was opened by a refused command")
	}
	for i, want := range []bool{true, false} {
		was, err := closed.LetIn(t.Context(), r.receipts, quick)
		if err != nil || was != want {
			t.Errorf("time %d: %v %v", i, was, err)
		}
		if s := opens(t, closed, r.receipts); s != good {
			t.Errorf("time %d: %+v", i, s)
		}
	}
	if text, err := os.ReadFile(place(closed).settings()); err != nil || strings.Contains(string(text), "closed") {
		t.Errorf("an older program could not read %s (%v)", text, err)
	}
	if _, err := Folder(filepath.Join(r.dir, "none")).LetIn(t.Context(), r.receipts, quick); !errors.Is(err, ErrNotMade) {
		t.Error(err)
	}
}

func TestWhatLooksLikeAnotherRestore(t *testing.T) {
	dir, err := privatefile.Resolve(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	at := func(name string) string { return filepath.Join(dir, name) }
	one, two, link := at(restoreHead+"1"), at(restoreHead+"2"), at("link")
	if err := errors.Join(os.Mkdir(two, 0o700), os.Mkdir(one, 0o755), os.Mkdir(at("other"), 0o700), os.Mkdir(at("x"+restoreHead+"3"), 0o700), os.MkdirAll(filepath.Join(at("other"), restoreHead+"4"), 0o700),
		os.Symlink(at("other"), at(restoreHead+"link")), os.Symlink(one, link)); err != nil {
		t.Fatal(err)
	}
	write(t, at(restoreHead+"file"), "mine", 0o600)
	t.Chdir(dir)
	for to, want := range map[string][]string{
		at("new"):               {one, two},
		at("new") + "/":         {one, two},
		"new":                   {one, two},
		at("other"):             {one, two},
		one:                     {two},
		one + "/":               {two},
		link:                    {one, two}, // The link is asked for, and not what it leads to.
		at(restoreHead + "new"): {one, two},
		at("none/new"):          nil,
		at("other/new"):         {at("other/" + restoreHead + "4")},
	} {
		if got := Folder(to).Restores(); !slices.Equal(got, want) {
			t.Errorf("beside %s: %v, want %v", to, got, want)
		}
	}
	if err := os.Chmod(dir, 0o300); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(dir, 0o700) }()
	if _, err := os.ReadDir(dir); err == nil {
		t.Skip("this user can list every folder")
	}
	if got := Folder(at("new")).Restores(); got != nil {
		t.Errorf("in a folder that nobody can list: %v", got)
	}
}
