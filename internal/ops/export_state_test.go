package ops_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/ops"
	"github.com/arafathusayn/herdsman/internal/usage/localfile"
)

const lockProbeEnv = "HERDSMAN_TEST_LOCK_PROBE"

// TestLockProbeChild is another process asking whether a writer would find the
// database free. SQLite's connections share these bytes while they are open.
func TestLockProbeChild(t *testing.T) {
	name := os.Getenv(lockProbeEnv)
	if name == "" {
		t.Skip("runs only as a child")
	}
	f, err := os.OpenFile(name, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	lock := syscall.Flock_t{Type: syscall.F_WRLCK, Start: 0x40000002, Len: 510}
	if err := syscall.FcntlFlock(f.Fd(), syscall.F_GETLK, &lock); err != nil {
		t.Fatal(err)
	}
	if lock.Type == syscall.F_UNLCK {
		t.Fatal("the database is not locked")
	}
}

func assertLockedElsewhere(t *testing.T, name string) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestLockProbeChild$", "-test.count=1")
	cmd.Env = append(os.Environ(), lockProbeEnv+"="+name)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("another process finds %s free: %v\n%s", filepath.Base(name), err, out)
	}
}

// Closing any descriptor of a file drops every lock the process holds on it.
// Without them another process that closes the database ends its log under the
// daemon, and what the daemon commits next is lost in a crash.
func TestExportKeepsTheLocksOfTheLiveDatabase(t *testing.T) {
	r := newRig(t, rigOptions{})
	db := filepath.Join(r.state, "daemon", "account.db")
	assertLockedElsewhere(t, db)
	if _, err := r.rec.Export(context.Background(), filepath.Join(t.TempDir(), "export")); err != nil {
		t.Fatal(err)
	}
	assertLockedElsewhere(t, db)
}

func TestExportCopiesAFolderNamedLikeADatabaseLog(t *testing.T) {
	r := newRig(t, rigOptions{})
	for _, folder := range []string{"repo-wal", "repo-shm", "repo-journal"} {
		write(t, filepath.Join(r.state, folder, "orch", "new", "m1.md"), folder)
	}
	dest := filepath.Join(t.TempDir(), "export")
	if _, err := r.rec.Export(context.Background(), dest); err != nil {
		t.Fatal(err)
	}
	for _, folder := range []string{"repo-wal", "repo-shm", "repo-journal"} {
		if got := read(t, filepath.Join(dest, "state", folder, "orch", "new", "m1.md")); got != folder {
			t.Errorf("%s: %q", folder, got)
		}
	}
}

// Two computers with one id would be one for a Cloud.
func TestExportLeavesTheNoteOfTheCloud(t *testing.T) {
	r := newRig(t, rigOptions{})
	write(t, filepath.Join(r.state, "daemon", "cloud.json"), "{}")
	dest := filepath.Join(t.TempDir(), "export")
	if _, err := r.rec.Export(context.Background(), dest); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(dest, "state", "daemon", "cloud.json")); !os.IsNotExist(err) {
		t.Errorf("the note is in the export: %v", err)
	}
}

// They have the secret of a running session and values of the person's own settings.
func TestExportLeavesTheSettingsOfARunningTool(t *testing.T) {
	r := newRig(t, rigOptions{})
	private := []string{
		filepath.Join("daemon", "usage-app", "one", "secret"),
		filepath.Join("daemon", "usage-app", "one", "settings.json"),
		filepath.Join("daemon", "usage-settings", "one.json"),
	}
	for _, name := range private {
		write(t, filepath.Join(r.state, name), "private")
	}
	write(t, filepath.Join(r.state, "daemon", "usage-apple"), "kept")
	dest := filepath.Join(t.TempDir(), "export")
	if _, err := r.rec.Export(context.Background(), dest); err != nil {
		t.Fatal(err)
	}
	for _, name := range private {
		if _, err := os.Lstat(filepath.Join(dest, "state", name)); !os.IsNotExist(err) {
			t.Errorf("%s is in the export: %v", name, err)
		}
	}
	if got := read(t, filepath.Join(dest, "state", "daemon", "usage-apple")); got != "kept" {
		t.Errorf("a file with a similar name: %q", got)
	}
	if err := ops.Import(context.Background(), dest, filepath.Join(t.TempDir(), "state")); err != nil {
		t.Fatal(err)
	}
}

// The sessions that a stop left belong to this computer and to its tools.
func TestExportLeavesTheUsageSessions(t *testing.T) {
	r := newRig(t, rigOptions{})
	run := filepath.Join(r.state, "run")
	if err := os.MkdirAll(run, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := localfile.Write(localfile.Path(run, "11111111-1111-4111-8111-111111111111"), "test", localfile.Snapshot{}, func() bool { return true }); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "export")
	if _, err := r.rec.Export(context.Background(), dest); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(dest, "state", "run")); !os.IsNotExist(err) {
		t.Errorf("the sessions are in the export: %v", err)
	}
	if err := ops.Import(context.Background(), dest, filepath.Join(t.TempDir(), "state")); err != nil {
		t.Fatal(err)
	}
}

// An upgrade leaves a copy of the old account database beside the new one.
func TestExportCopiesADatabaseBackup(t *testing.T) {
	r := newRig(t, rigOptions{})
	backup := filepath.Join(r.state, "daemon", "account.db.v1.bak")
	if err := os.WriteFile(backup, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := r.db.Exec("VACUUM INTO ?", backup); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "export")
	if _, err := r.rec.Export(context.Background(), dest); err != nil {
		t.Fatal(err)
	}
	if read(t, filepath.Join(dest, "state", "daemon", "account.db.v1.bak")) != read(t, backup) {
		t.Error("the backup was changed by its copy")
	}
	if err := ops.Import(context.Background(), dest, filepath.Join(t.TempDir(), "state")); err != nil {
		t.Fatal(err)
	}
}

func TestExportRefusesADestinationThatALinkPutsInsideTheState(t *testing.T) {
	r := newRig(t, rigOptions{})
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(r.state, link); err != nil {
		t.Fatal(err)
	}
	for _, dest := range []string{filepath.Join(link, "backup"), filepath.Join(link, "new", "backup")} {
		_, err := r.rec.Export(context.Background(), dest)
		if err == nil || !strings.Contains(err.Error(), "is inside the state directory") {
			t.Errorf("%s: %.200v", dest, err)
		}
	}
	entries, err := os.ReadDir(r.state)
	if err != nil || len(entries) != 1 {
		t.Errorf("the state changed: %v, %v", entries, err)
	}
	if list, err := r.eng.List(); err != nil || len(list) != 0 {
		t.Errorf("operations: %v, %v", list, err)
	}
}

// refused is an effect that leaves its operation to a person.
type refused struct{}

func (refused) Apply(context.Context, ops.Step) error { return os.ErrPermission }
func (refused) Probe(context.Context, ops.Step) (ops.Verdict, string, error) {
	return ops.Unknown, "", nil
}

// A name like a backup's says nothing about a database that is still written:
// its newest rows are in the log beside it.
func TestExportCopiesTheLogOfADatabaseNamedLikeABackup(t *testing.T) {
	r := newRig(t, rigOptions{})
	rel := filepath.Join("routes", "one", "route.db.v1.bak")
	if err := os.MkdirAll(filepath.Join(r.state, filepath.Dir(rel)), 0o700); err != nil {
		t.Fatal(err)
	}
	live, err := store.Open(filepath.Join(r.state, rel), store.Writer, store.KindRoute)
	if err != nil {
		t.Fatal(err)
	}
	defer live.Close()
	if _, err := live.Exec("INSERT INTO meta(k, v) VALUES ('saved', 'only here')"); err != nil {
		t.Fatal(err)
	}
	dest, state := filepath.Join(t.TempDir(), "export"), filepath.Join(t.TempDir(), "imported")
	if _, err := r.rec.Export(context.Background(), dest); err != nil {
		t.Fatal(err)
	}
	if err := ops.Import(context.Background(), dest, state); err != nil {
		t.Fatal(err)
	}
	copied, err := store.Open(filepath.Join(state, rel), store.Writer, store.KindRoute)
	if err != nil {
		t.Fatal(err)
	}
	defer copied.Close()
	got := ""
	if err := copied.Query("SELECT v FROM meta WHERE k = 'saved'", nil, func(row store.Row) error { got = row.Text(0); return nil }); err != nil || got != "only here" {
		t.Fatalf("%q, %v", got, err)
	}
}

// A step runs again from its text, when a person resolves it or a later
// operation reads it, so an imported one must not name the original's inbox.
// Everything else in it, a prompt above all, is what it was, byte for byte.
func TestImportMovesOnlyThePathsOfAStep(t *testing.T) {
	r := newRig(t, rigOptions{extra: map[string]ops.Effect{"route.brief": refused{}, "core.spawn": refused{}, "project.config": refused{}}})
	ctx := context.Background()
	state := filepath.Join(t.TempDir(), "imported")
	inbox := r.state + "/repo-r1"
	prompt := r.state + "/repo holds the reference file. Keep the original. Compare it with ./../new"
	text := func(root string) string {
		return `{ "prompt": "` + prompt + `","inbox" : "` + root + `/repo-r1", "z":"<&>", "n": 9007199254740993,
 "env":{"HERDSMAN_INBOX":"` + root + `/repo-r1","HERDSMAN_PREFLIGHT":"` + root + `/repo-r1/setup.json","NOTES":"` + inbox + `/a"},
 "args":["--file","` + inbox + `/x"], "folder":"/srv/elsewhere", "launch":{"Command":{"Argv":["` + inbox + `"]}},
 "sandbox":{"root":"/srv/clone","grants":["/srv/folder","` + root + `/repo-r1"],"protected":["` + root + `","` + r.state + `-other/x"]},
 "core":{"brief":"` + inbox + `","service":{"inbox":"` + root + `/repo-r1","args":["` + inbox + `"]},
  "launch":{"wrapper":["/bin/herdsman","launch","--socket","` + root + `/run/launch.sock"],
   "descriptor":{"harness":["claude","` + inbox + `"],"notice_socket":"` + root + `/run/notice.sock","env":{"HERDSMAN_INBOX":"` + root + `/repo-r1"}}}} }`
	}
	config := `{"path":"/srv/p/herdsman.config.json","before":"` + inbox + `","after":"` + inbox + `"}`
	steps := []struct{ effect, before, after string }{
		{"route.brief", text(r.state), text(state)},
		{"core.spawn", text(r.state), text(state)},
		{"project.config", config, config},
		{"route.brief", "not json " + inbox, "not json " + inbox},
		{"route.brief", text(r.state) + " and more", text(r.state) + " and more"},
	}
	spec := ops.Spec{Kind: "route.up", Plan: "start"}
	for i, st := range steps {
		spec.Steps = append(spec.Steps, ops.StepSpec{Name: "step", Effect: st.effect, Key: strconv.Itoa(i), Spec: st.before})
	}
	op, err := r.eng.Submit(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	if op, err = r.eng.Drive(ctx, op.ID); err != nil || op.State != ops.OpStopped {
		t.Fatalf("%+v, %v", op, err)
	}
	dest := filepath.Join(t.TempDir(), "export")
	if _, err := r.rec.Export(ctx, dest); err != nil {
		t.Fatal(err)
	}
	if err := ops.Import(ctx, dest, state); err != nil {
		t.Fatal(err)
	}
	got, err := openRig(t, state, rigOptions{}).eng.Get(op.ID)
	if err != nil {
		t.Fatal(err)
	}
	for i, st := range steps {
		if got.Steps[i].Spec != st.after {
			t.Errorf("step %d, %s:\n%s\nwant\n%s", i, st.effect, got.Steps[i].Spec, st.after)
		}
	}
}
