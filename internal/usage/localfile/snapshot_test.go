package localfile

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/sqlitefile"
	"github.com/arafathusayn/herdsman/internal/usage"
	"github.com/arafathusayn/herdsman/internal/usage/usagetest"
)

func wanted() bool { return true }

// full is a snapshot with every field.
func full() Snapshot {
	const org = "digest" // A row of this name is one as any other.
	at := func(n int) time.Time { return time.Date(2026, 12, 27, 23, 0, 0, n, time.UTC) }
	who := usage.Person{Issuer: "i", Subject: "s", SignIn: "n"}
	state := usage.State{Key: usage.KeyOf("own"), Service: "codex", Person: who, ID: "id", Started: at(1), Written: at(2), Boot: "b", Origin: at(3),
		Accounts: map[string]usage.Account{"c": {ID: "a", At: at(4), From: at(4)}}, Counters: map[string]usage.Counter{"n": {Start: at(5), End: at(6), Count: 7}}, Intervals: map[string]time.Time{"n/1": at(8)}, Horizon: at(9),
		Outputs: map[string]usage.Output{"c": {Tokens: 10, At: at(11)}}, Companies: map[string]bool{"personal:x": true}, Series: "y", Since: at(12),
		Days: map[string]*usage.Day{"2026-12-27": {Counts: map[usage.Kind]int64{usage.KindTotal: 1 << 60}, About: map[string]bool{"personal:y": true}, Plan: "p", Last: at(13), Missed: true, Waiting: true, To: []string{address}}},
		Part: 14, Again: map[string]int{"2026-12-27": 15}, Missed: map[string]bool{"2026-12-26": true}}
	report := usage.Event{ID: "e", Name: usage.EventTokens, Time: at(0), Attributes: map[string]any{"tokens.total": json.Number("1152921504606846977")}, Personal: true, About: []string{"codex:z"}, To: []string{address},
		Origin: usage.Origin{Session: state.Key, Conversation: "c", By: 16, Replaced: true}}
	return Snapshot{Run: "the run", Orgs: map[string]Org{
		org: {SignIn: "n", Part: usage.Part{States: []usage.State{state}, Lost: at(0),
			Waiting: []usage.Handover{{Service: "codex", Binding: usage.Binding{Person: who, Series: "y"}, Events: []usage.Event{report}}}}},
		"other": {},
	}, Links: []Link{{Tool: usage.KeyOf("tool"), Execution: "x", Service: "codex", Address: "http://127.0.0.1:1", Over: true, Members: map[string]usage.SessionKey{org: state.Key}}}}
}

// place is a path in a folder for one person.
func place(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return Path(dir, "11111111-1111-4111-8111-111111111111")
}

func TestASnapshotComesBackAsItWas(t *testing.T) {
	want, path := full(), place(t)
	state := want.Orgs["digest"].States[0]
	for _, f := range reflect.VisibleFields(reflect.TypeOf(state)) {
		if reflect.ValueOf(state).FieldByIndex(f.Index).IsZero() {
			t.Errorf("%s is not in this test", f.Name)
		}
	}
	if err := Write(path, "test", want, wanted); err != nil {
		t.Fatal(err)
	}
	if files, err := os.ReadDir(filepath.Dir(path)); err != nil || len(files) != 1 {
		t.Errorf("%v is beside the file, %v", files, err)
	}
	if raw, err := os.ReadFile(path); err != nil || raw[18] != 1 || raw[19] != 1 { // Else it needs a file beside it.
		t.Errorf("it is in the mode for a second file, %v", err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("%v, %v", info, err)
	}
	got, err := Read(path, "test")
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("%v\n%+v\n%+v", err, got, want)
	}
	if files, err := os.ReadDir(filepath.Dir(path)); err != nil || len(files) != 1 {
		t.Errorf("the read left %v beside the file, %v", files, err)
	}
	// Another one takes its place, also an empty one, and whatever is beside the first.
	if err := os.WriteFile(path+"-journal", []byte("of the first"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Write(path, "test", Snapshot{Run: "the next"}, wanted); err != nil {
		t.Fatal(err)
	}
	if got, err := Read(path, "test"); err != nil || got.Run != "the next" || len(got.Orgs)+len(got.Links) != 0 {
		t.Errorf("%+v, %v", got, err)
	}
}

// Another digest means other contents. Those need another version of the file.
func TestTheContentsBelongToTheVersion(t *testing.T) {
	path, got := place(t), ""
	if err := Write(path, "test", full(), wanted); err != nil {
		t.Fatal(err)
	}
	db, err := sqlitefile.Open(path, sqlitefile.Reader, schema("test"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Query("SELECT v FROM meta WHERE k = 'digest'", nil, func(r sqlitefile.Row) error { got = r.Text(0); return nil }); err != nil {
		t.Fatal(err)
	}
	if want := "f4d7e7256cd468a05a4e0752a360cc73b0e0b3d3b6ca7efc750658c1316ee34b"; got != want {
		t.Errorf("version 1 has the digest %s, and not %s", got, want)
	}
}

// A field that this version does not know is an error, and is not left out.
func TestAFieldOfAnotherVersion(t *testing.T) {
	var state usage.State
	if err := decode([]byte(`{"Unknown": 1}`), &state); err == nil {
		t.Error("no error")
	}
}

// One thing that is not right makes all of it useless, and no error quotes any of it.
func TestASnapshotCountsWholeOrNotAtAll(t *testing.T) {
	for name, sql := range map[string]string{
		"a session is missing":       "PRAGMA foreign_keys = OFF; DELETE FROM session",
		"a report is missing":        "DELETE FROM report",
		"a member is missing":        "DELETE FROM member",
		"an organisation is missing": "PRAGMA foreign_keys = OFF; DELETE FROM org WHERE org = 'other'",
		"one organisation more":      "INSERT INTO org VALUES ('one more', '', NULL)",
		"no digest":                  "DELETE FROM meta WHERE k = 'digest'",
		"another run":                "UPDATE meta SET v = 'another' WHERE k = 'run'",
		"a state is no JSON":         "UPDATE session SET state = 'private'",
		"a counter has no count":     "UPDATE session SET state = json_remove(state, '$.Counters.n.Count')",
		"a day is null":              "UPDATE session SET state = json_set(state, '$.Days.\"2026-12-27\"', NULL)",
		"a report says not whose":    "UPDATE report SET event = json_remove(event, '$.Personal')",
		"a member of another tool":   "PRAGMA foreign_keys = OFF; UPDATE member SET tool = zeroblob(32)",
		"one byte of a number":       "UPDATE session SET state = replace(state, '\"Count\":7', '\"Count\":6')",
		"one byte of a text":         "UPDATE report SET service = 'codey'",
		"another sign-in":            "UPDATE org SET sign_in = 'm' WHERE sign_in = 'n'",
		"a session goes on again":    "UPDATE link SET over = 0",
		"another second":             "UPDATE org SET lost = lost + 1 WHERE lost IS NOT NULL",
		"a newer version":            "PRAGMA user_version = 99",
	} {
		t.Run(name, func(t *testing.T) {
			path := place(t)
			if err := Write(path, "test", full(), wanted); err != nil {
				t.Fatal(err)
			}
			db, err := sqlitefile.Open(path, sqlitefile.Writer, schema("test"))
			if err != nil {
				t.Fatal(err)
			}
			for _, one := range strings.Split(sql, "; ") {
				n, err := db.Exec(one)
				if err != nil || n == 0 && !strings.HasPrefix(one, "PRAGMA") {
					t.Fatalf("%d rows, %v", n, err)
				}
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			got, err := Read(path, "test")
			if err == nil || !reflect.DeepEqual(got, Snapshot{}) {
				t.Errorf("%+v, %v", got, err)
			}
			if err != nil && strings.Contains(err.Error(), "private") {
				t.Errorf("it quotes the file: %v", err)
			}
		})
	}
}

func TestAFileThatIsNoSnapshot(t *testing.T) {
	path := place(t)
	if _, err := Read(path, "test"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("no file: %v", err)
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the look made one: %v", err)
	}
	for name, raw := range map[string]string{"empty": "", "no database": "this is no database at all"} {
		if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
		if s, err := Read(path, "test"); err == nil {
			t.Errorf("%s: %+v", name, s)
		}
	}
}

// Whoever writes for too long is not waited for, and touches nothing of the next daemon.
func TestASnapshotThatNobodyWantsAnyMore(t *testing.T) {
	path := place(t)
	if err := Write(path, "test", Snapshot{Run: "the next"}, wanted); err != nil {
		t.Fatal(err)
	}
	if err := Write(path, "test", full(), func() bool { return false }); !errors.Is(err, ErrUnwanted) {
		t.Errorf("%v", err)
	}
	if got, err := Read(path, "test"); err != nil || got.Run != "the next" {
		t.Errorf("%+v, %v", got, err)
	}
	if left, err := filepath.Glob(filepath.Join(filepath.Dir(path), temporary+"*")); err != nil || len(left) != 0 {
		t.Errorf("%v is left, %v", left, err)
	}
}

func TestARemovedSnapshotLeavesNothing(t *testing.T) {
	dir := filepath.Join(filepath.Dir(place(t)), "[a]*")
	one, other := filepath.Base(Path(dir, "00000000-0000-4000-8000-000000000000")), filepath.Base(Path(dir, "ffffffff-ffff-4fff-bfff-ffffffffffff"))
	now := "22222222-2222-4222-8222-222222222222"
	theirs := []string{filepath.Base(Path(dir, now)), ".usage-notes", ".usage-old/x", ".usage-", "another", "usage-.db", "usage-notes.db", one + ".bak", "x" + one}
	for _, name := range append([]string{one, one + "-wal", one + "-shm", one + "-journal", other, ".usage-1/" + one}, theirs...) {
		if err := errors.Join(os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o700), os.WriteFile(filepath.Join(dir, name), nil, 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	if !Any(dir) {
		t.Error("it does not find them")
	}
	for range 2 { // Also when there is nothing.
		if err := Remove(dir, "00000000-0000-4000-8000-000000000000", now); err != nil {
			t.Fatal(err)
		}
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != len(theirs) {
		t.Errorf("%v, %v", files, err)
	}
	if err := Remove(dir, "", now); err != nil { // Nobody was there before.
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "usage-.db")); err != nil {
		t.Error(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, one, "of somebody"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := Remove(dir, "00000000-0000-4000-8000-000000000000", now); err == nil {
		t.Error("it says that a folder in the place is gone")
	}
	if err := errors.Join(os.Remove(filepath.Join(dir, one, "of somebody")), os.Remove(filepath.Join(dir, one))); err != nil {
		t.Errorf("the folder in the place: %v", err)
	}
	defer func(before func(*os.File) error) { fsync = before }(fsync)
	fsync = func(*os.File) error { return errors.New("the disk does not answer") }
	if Remove(dir, "00000000-0000-4000-8000-000000000000", now) == nil || Remove(dir, "", now) == nil {
		t.Error("nobody knows whether it is gone, and it says so to nobody")
	}
}

// Nobody may take a folder that cannot be looked at for one with nothing in it.
func TestAFolderThatCannotBeListedCanHaveASnapshot(t *testing.T) {
	defer func(before func(string) ([]os.DirEntry, error)) { readDir = before }(readDir)
	readDir = func(string) ([]os.DirEntry, error) { return nil, errors.New("the disk does not answer") }
	if !Any(t.TempDir()) {
		t.Error("it says that there is none")
	}
}

// The run before can still be at its Write. Its file is not in the list then, and goes all the same.
func TestASnapshotThatComesDuringTheRemoval(t *testing.T) {
	path := place(t)
	dir, made := filepath.Dir(path), filepath.Join(filepath.Dir(path), ".usage-1", filepath.Base(path))
	if err := errors.Join(os.Mkdir(filepath.Dir(made), 0o700), os.WriteFile(made, nil, 0o600)); err != nil {
		t.Fatal(err)
	}
	defer func(before func(string) ([]os.DirEntry, error)) { readDir = before }(readDir)
	readDir = func(name string) ([]os.DirEntry, error) {
		all, err := os.ReadDir(name)
		return all, errors.Join(err, os.Rename(made, path))
	}
	if err := Remove(dir, "11111111-1111-4111-8111-111111111111", "another"); err != nil {
		t.Fatal(err)
	}
	if left, err := os.ReadDir(dir); err != nil || len(left) != 0 {
		t.Errorf("%v, %v", left, err)
	}
}

func TestTheFileHoldsNoSecretAndNoMessage(t *testing.T) {
	r := newRig(t, "claude")
	r.must(r.tracker.Line(r.session, usagetest.ClaudeLine("the-conversation", 10, r.now.Add(time.Hour))))
	r.fail["deliver"] = errFull
	r.pass(time.Second)
	_ = r.delta(5, r.now.Add(-time.Second), r.now)
	part, err := r.tracker.Leave()
	r.must(err)
	if len(part.States) != 1 || len(part.Waiting) != 1 {
		t.Fatalf("%+v", part)
	}
	r.must(Write(r.path(), "test", Snapshot{Orgs: map[string]Org{org: {Part: part}}}, wanted))
	raw, err := os.ReadFile(r.path())
	r.must(err)
	for what, private := range map[string]string{"the secret": r.secret, "the conversation": "the-conversation", "the account": "my-own-account", "the company's account": "the-company", "a value of the message": "what-the-person-wrote"} {
		if bytes.Contains(raw, []byte(private)) {
			t.Errorf("it has %s", what)
		}
	}
}
