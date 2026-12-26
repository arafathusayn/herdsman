// Package drills is the real-platform gate for moving an account to a clean
// machine: a real export, a real import into absent state, a real snapshot
// restore, and a real SIGKILL in the middle of the export followed by a fresh
// engine's recovery.
package drills

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/arafathusayn/herdsman/acceptance/internal/modelcheck"
	"github.com/arafathusayn/herdsman/internal/agenttest"
	"github.com/arafathusayn/herdsman/internal/daemon"
	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/ops"
	"github.com/arafathusayn/herdsman/internal/snapshot"
)

const killEnv = "HERDSMAN_DRILL_EXPORT_KILL"

func TestMain(m *testing.M) {
	os.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	os.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	os.Setenv("GIT_CONFIG_SYSTEM", os.DevNull)
	os.Setenv("GIT_AUTHOR_NAME", "t")
	os.Setenv("GIT_AUTHOR_EMAIL", "t@example.invalid")
	os.Setenv("GIT_COMMITTER_NAME", "t")
	os.Setenv("GIT_COMMITTER_EMAIL", "t@example.invalid")
	if spec := os.Getenv(killEnv); spec != "" {
		os.Exit(killChild(spec))
	}
	os.Exit(agenttest.Main(m))
}

// killChild is the re-executed test binary: it journals a real export and
// dies by SIGKILL at the named fault point, so the parent can prove nothing
// was published and that a fresh engine finishes the work.
func killChild(spec string) int {
	parts := strings.SplitN(spec, "|", 3)
	if len(parts) != 3 {
		fmt.Fprintln(os.Stderr, "bad kill spec:", spec)
		return 2
	}
	state, dest, point := parts[0], parts[1], parts[2]
	db, err := store.Open(filepath.Join(state, "daemon", "account.db"), store.Writer, store.KindAccount)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	rec := ops.NewRecovery(ops.RecoveryOptions{StateDir: state})
	eng := ops.NewEngine(db, ops.Options{Effects: rec.Effects(), Fault: func(got string) {
		if got == point {
			_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
			select {}
		}
	}})
	rec.Attach(eng)
	if _, err := rec.Export(context.Background(), dest); err != nil {
		fmt.Fprintln(os.Stderr, "export failed after the kill point:", err)
		return 1
	}
	fmt.Fprintln(os.Stderr, "export returned after the kill point")
	return 1
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.invalid",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.invalid",
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func put(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func copyTree(t *testing.T, from, to string) {
	t.Helper()
	err := filepath.WalkDir(from, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(from, path)
		if err != nil {
			return err
		}
		target := filepath.Join(to, rel)
		info, err := entry.Info()
		if err != nil {
			return err
		}
		switch {
		case entry.IsDir():
			return os.MkdirAll(target, info.Mode().Perm())
		case entry.Type()&fs.ModeSymlink != 0:
			link, err := os.Readlink(path)
			if err != nil {
				return err
			}
			return os.Symlink(link, target)
		case entry.Type().IsRegular():
			body, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			return os.WriteFile(target, body, info.Mode().Perm())
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

type manifest struct {
	Schema    string   `json:"schema"`
	Created   int64    `json:"created"`
	Op        string   `json:"op"`
	Digest    string   `json:"digest"`
	StateRoot string   `json:"state_root"`
	Snapshots []string `json:"snapshots"`
}

// importable is the rule of ops.Import: it reads every 1.x export.
func importable(schema string) bool { return strings.HasPrefix(schema, "1.") }

// driver replays the export and import model against real production calls.
type driver struct {
	t          *testing.T
	root       string
	repo       string
	tree       string
	stateA     string
	exportDir  string
	stateB     string
	head       string
	snapshotID string
	snapDir    string

	dbA  store.Conn
	recA *ops.Recovery
	engA *ops.Engine

	faultHook      func(string)
	barrierRecords []store.Record
	barrierDigest  string
	barrierSnaps   []string

	phase           string
	renameCount     int
	memoryLocks     string
	links           string
	target          string
	targetState     string
	targetTouched   string
	targetBytes     string
	snapshotsForced string
	effects         []string
}

func (d *driver) closeDB() {
	if d.dbA != nil {
		_ = d.dbA.Close()
	}
	d.dbA, d.recA, d.engA = nil, nil, nil
}

func (d *driver) Reset(t *testing.T, config modelcheck.Config) {
	t.Helper()
	d.t = t
	d.closeDB()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	d.root = root
	d.repo = filepath.Join(root, "repo")
	d.tree = filepath.Join(root, "tree")
	d.stateA = filepath.Join(root, "stateA")
	d.exportDir = filepath.Join(root, "export")
	d.stateB = filepath.Join(root, "clean", "stateB")
	d.snapshotID, d.snapDir = "", ""
	d.faultHook = nil
	d.barrierRecords, d.barrierSnaps = nil, nil
	d.barrierDigest = ""
	d.phase = string(config.State)
	d.renameCount = 0
	d.memoryLocks = "no"
	d.links = "safe"
	d.target, d.targetState = "", "absent"
	d.targetTouched = "no"
	d.targetBytes = "none"
	d.snapshotsForced = ""
	d.effects = nil
	d.buildSource(t)
	d.openStateA(t)
	d.takeSnapshot(t)
	d.writeRoutes(t)
	switch config.State {
	case "emptySource":
	case "wiped":
		d.exportNow(t)
		d.effects = nil
		d.memoryLocks = d.locksReleasedIn(t, d.stateA)
		if d.memoryLocks != "yes" {
			t.Fatalf("the completed export left locks: %s", d.memoryLocks)
		}
		d.closeDB()
		for _, path := range []string{d.repo, d.tree, d.stateA} {
			if err := os.RemoveAll(path); err != nil {
				t.Fatal(err)
			}
		}
	default:
		t.Fatalf("driver has no starting state %q", config.State)
	}
}

func (d *driver) buildSource(t *testing.T) {
	t.Helper()
	if err := os.Mkdir(d.repo, 0o755); err != nil {
		t.Fatal(err)
	}
	git(t, d.repo, "init", "-q", "-b", "main")
	put(t, filepath.Join(d.repo, ".gitignore"), ".env\ndata.db\n")
	put(t, filepath.Join(d.repo, "app.txt"), "committed\n")
	put(t, filepath.Join(d.repo, "staged.txt"), "base\n")
	git(t, d.repo, "add", ".")
	git(t, d.repo, "commit", "-q", "-m", "base")
	git(t, d.repo, "worktree", "add", "-q", "-b", "feat/x", d.tree)
	d.head = git(t, d.tree, "rev-parse", "HEAD")
	put(t, filepath.Join(d.tree, "app.txt"), "modified\n")
	put(t, filepath.Join(d.tree, "staged.txt"), "staged\n")
	git(t, d.tree, "add", "staged.txt")
	put(t, filepath.Join(d.tree, "staged.txt"), "worktree\n")
	put(t, filepath.Join(d.tree, "new.txt"), "new\n")
	put(t, filepath.Join(d.tree, ".env"), "SECRET=1\n")
	put(t, filepath.Join(d.tree, "data.db"), "db\n")
	if got := git(t, d.tree, "show", ":staged.txt"); got != "staged" {
		t.Fatalf("staged blob = %q", got)
	}
	if got := git(t, d.tree, "show", "HEAD:staged.txt"); got != "base" {
		t.Fatalf("committed blob = %q", got)
	}
}

func (d *driver) openStateA(t *testing.T) {
	t.Helper()
	if err := os.MkdirAll(d.stateA, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(d.stateA, 0o700); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(d.stateA)
	if err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("stateA mode %v, %v", info, err)
	}
	if err := os.MkdirAll(filepath.Join(d.stateA, "daemon"), 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(filepath.Join(d.stateA, "daemon", "account.db"), store.Writer, store.KindAccount)
	if err != nil {
		t.Fatalf("open the source account: %v", err)
	}
	d.dbA = db
	d.recA = ops.NewRecovery(ops.RecoveryOptions{StateDir: d.stateA})
	d.engA = ops.NewEngine(db, ops.Options{Effects: d.recA.Effects(), Fault: func(point string) {
		if d.faultHook != nil {
			d.faultHook(point)
		}
	}})
	d.recA.Attach(d.engA)
}

func (d *driver) takeSnapshot(t *testing.T) {
	t.Helper()
	op, err := d.recA.Snapshot(context.Background(), ops.SnapshotRequest{Task: "t", Worktree: d.tree})
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	d.snapshotID = op.ID
	list, err := d.recA.Snapshots()
	if err != nil {
		t.Fatal(err)
	}
	for _, record := range list {
		if record.ID == d.snapshotID {
			d.snapDir = record.Dir
		}
	}
	if d.snapDir == "" {
		t.Fatalf("snapshot %s has no record", d.snapshotID)
	}
	if _, err := snapshot.Verify(context.Background(), d.snapDir); err != nil {
		t.Fatalf("verify the source snapshot: %v", err)
	}
}

func (d *driver) writeRoutes(t *testing.T) {
	t.Helper()
	body := fmt.Sprintf("{\n  \"version\": 1,\n  \"routes\": {\n    \"a\": {\"inbox\": %q, \"repo\": \"acme/repo\", \"herdr_socket\": \"\", \"created\": 1}\n  }\n}\n",
		filepath.Join(d.stateA, "routes", "a"))
	if err := os.WriteFile(filepath.Join(d.stateA, "daemon", "routes.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (d *driver) captureBarrier(point string) {
	if point != "export:barrier" {
		return
	}
	if err := d.engA.Read(func(c store.Conn) error {
		records, err := store.AccountRecords(c)
		if err != nil {
			return err
		}
		d.barrierRecords = records
		return nil
	}); err != nil {
		panic(fmt.Sprintf("barrier records: %v", err))
	}
	d.barrierDigest = store.Digest(d.barrierRecords)
	list, err := d.recA.Snapshots()
	if err != nil {
		panic(fmt.Sprintf("barrier snapshots: %v", err))
	}
	ids := make([]string, 0, len(list))
	for _, record := range list {
		ids = append(ids, record.ID)
	}
	d.barrierSnaps = ids
}

func (d *driver) exportNow(t *testing.T) {
	t.Helper()
	d.faultHook = d.captureBarrier
	op, err := d.recA.Export(context.Background(), d.exportDir)
	d.faultHook = nil
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	if op.State != ops.OpDone {
		t.Fatalf("export ended %s", op.State)
	}
	d.renameCount++
	m, state := d.readManifest(t)
	if state != "written" {
		t.Fatalf("export manifest state %q", state)
	}
	if !importable(m.Schema) {
		t.Fatalf("export schema %q", m.Schema)
	}
	if m.Digest != d.barrierDigest {
		t.Fatalf("manifest digest %s, the barrier saw %s", m.Digest, d.barrierDigest)
	}
	if !slices.Equal(m.Snapshots, d.barrierSnaps) {
		t.Fatalf("manifest snapshots %v, the barrier saw %v", m.Snapshots, d.barrierSnaps)
	}
	if left, err := filepath.Glob(d.exportDir + ".tmp-*"); err != nil || len(left) != 0 {
		t.Fatalf("staging left beside the destination: %v %v", left, err)
	}
	info, err := os.Stat(d.exportDir)
	if err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("export mode %v, %v", info, err)
	}
}

func (d *driver) recoverNow(t *testing.T) {
	t.Helper()
	d.closeDB()
	db, err := store.Open(filepath.Join(d.stateA, "daemon", "account.db"), store.Writer, store.KindAccount)
	if err != nil {
		t.Fatalf("reopen the source account: %v", err)
	}
	d.dbA = db
	d.recA = ops.NewRecovery(ops.RecoveryOptions{StateDir: d.stateA})
	d.engA = ops.NewEngine(db, ops.Options{Effects: d.recA.Effects(), Fault: func(point string) {
		if d.faultHook != nil {
			d.faultHook(point)
		}
	}})
	d.recA.Attach(d.engA)
	d.faultHook = d.captureBarrier
	err = d.engA.Recover(context.Background())
	d.faultHook = nil
	if err != nil {
		t.Fatalf("recover: %v", err)
	}
	held, err := d.engA.HeldLocks()
	if err != nil || len(held) != 0 {
		t.Fatalf("locks left after recovery: %v %v", held, err)
	}
	d.renameCount++
	d.exportChecks(t)
}

func (d *driver) exportChecks(t *testing.T) {
	t.Helper()
	m, state := d.readManifest(t)
	if state != "written" || !importable(m.Schema) {
		t.Fatalf("recovered manifest state %q schema %q", state, m.Schema)
	}
	if m.Digest != d.barrierDigest {
		t.Fatalf("recovered digest %s, the barrier saw %s", m.Digest, d.barrierDigest)
	}
	if !slices.Equal(m.Snapshots, d.barrierSnaps) {
		t.Fatalf("recovered snapshots %v, the barrier saw %v", m.Snapshots, d.barrierSnaps)
	}
	if left, err := filepath.Glob(d.exportDir + ".tmp-*"); err != nil || len(left) != 0 {
		t.Fatalf("staging left beside the destination: %v %v", left, err)
	}
}

func (d *driver) crashChild(t *testing.T, point string) {
	t.Helper()
	d.closeDB()
	cmd := exec.Command(os.Args[0], "-test.run=^TestRestoreFromExportOnACleanMachine$")
	cmd.Env = append(os.Environ(), killEnv+"="+d.stateA+"|"+d.exportDir+"|"+point)
	err := cmd.Run()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
		t.Fatalf("the child did not die by the kill at %s: %v", point, err)
	}
	if exists(d.exportDir) {
		t.Fatalf("a destination exists after the kill at %s", point)
	}
}

func (d *driver) Apply(t *testing.T, ev modelcheck.Event, effect string) {
	t.Helper()
	if d.root == "" {
		t.Fatal("driver applied before Reset")
	}
	ctx := context.Background()
	switch ev {
	case "ExportOK":
		d.exportNow(t)
		d.phase = "exported"
		d.effects = append(d.effects, "export")
	case "ExportBuildFail":
		if err := os.RemoveAll(d.snapDir); err != nil {
			t.Fatal(err)
		}
		d.faultHook = nil
		if _, err := d.recA.Export(ctx, d.exportDir); err == nil {
			t.Fatal("an export with a missing snapshot succeeded")
		}
		if exists(d.exportDir) {
			t.Fatal("a failed export published a destination")
		}
		if left, err := filepath.Glob(d.exportDir + ".tmp-*"); err != nil || len(left) != 0 {
			t.Fatalf("staging left after a failed build: %v %v", left, err)
		}
		d.phase = "exportFailed"
	case "ExportRenameFail":
		d.faultHook = func(point string) {
			if point != "export:staged" {
				return
			}
			if err := os.MkdirAll(d.exportDir, 0o755); err != nil {
				panic(err)
			}
			if err := os.WriteFile(filepath.Join(d.exportDir, "keep"), []byte("keep\n"), 0o644); err != nil {
				panic(err)
			}
		}
		_, err := d.recA.Export(ctx, d.exportDir)
		d.faultHook = nil
		if err == nil {
			t.Fatal("an export over an occupied destination succeeded")
		}
		if exists(filepath.Join(d.exportDir, ops.ExportManifestName)) {
			t.Fatal("a failed rename published an export manifest")
		}
		if got := read(t, filepath.Join(d.exportDir, "keep")); got != "keep\n" {
			t.Fatalf("the obstruction changed: %q", got)
		}
		if left, err := filepath.Glob(d.exportDir + ".tmp-*"); err != nil || len(left) != 0 {
			t.Fatalf("staging left after a failed rename: %v %v", left, err)
		}
		d.phase = "exportFailed"
	case "ExportCrashBarrier":
		d.crashChild(t, "export:barrier")
		d.phase = "exportCrashed"
	case "ExportCrashStaged":
		d.crashChild(t, "export:staged")
		d.phase = "exportCrashed"
	case "RecoverExport":
		d.recoverNow(t)
		d.phase = "exported"
		d.effects = append(d.effects, "export")
	case "WipeSource":
		d.memoryLocks = d.locksReleasedIn(t, d.stateA)
		if d.memoryLocks != "yes" {
			t.Fatalf("the export left locks before the wipe: %s", d.memoryLocks)
		}
		d.closeDB()
		for _, path := range []string{d.repo, d.tree, d.stateA} {
			if err := os.RemoveAll(path); err != nil {
				t.Fatal(err)
			}
		}
		d.phase = "wiped"
		d.effects = append(d.effects, "wipe")
	case "ImportOK":
		state, err := daemon.ImportAccount(ctx, d.exportDir, d.stateB)
		if err != nil {
			t.Fatalf("import: %v", err)
		}
		if state != d.stateB {
			t.Fatalf("ImportAccount returned %q, want %q", state, d.stateB)
		}
		if !exists(filepath.Join(d.exportDir, ops.ExportManifestName)) {
			t.Fatal("the import consumed the export")
		}
		if err := ops.Import(ctx, d.exportDir, d.stateB); !errors.Is(err, ops.ErrStateNotEmpty) {
			t.Fatalf("a second import into the same state = %v", err)
		}
		if left, err := filepath.Glob(filepath.Join(filepath.Dir(d.stateB), ".herdsman-import-*")); err != nil || len(left) != 0 {
			t.Fatalf("private staging left beside the state: %v %v", left, err)
		}
		d.assertImported(t)
		d.phase = "imported"
		d.effects = append(d.effects, "import")
	case "ImportDigestMismatch":
		copyDir := filepath.Join(d.root, "fault-digest")
		copyTree(t, d.exportDir, copyDir)
		c, err := store.Open(filepath.Join(copyDir, "state", "daemon", "account.db"), store.Writer, store.KindAccount)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.Exec(`INSERT INTO operations(id, kind, plan, spec_sha256, preconditions, state, created, updated) VALUES ('X','k','p','s','[]','done',1,1)`); err != nil {
			t.Fatal(err)
		}
		if err := c.Close(); err != nil {
			t.Fatal(err)
		}
		err = ops.Import(ctx, copyDir, d.stateB)
		if err == nil || !strings.Contains(err.Error(), "digest") {
			t.Fatalf("an altered database was imported: %v", err)
		}
		d.assertImportRefused(t)
		d.phase = "importFailed"
	case "ImportLeavingLink":
		copyDir := filepath.Join(d.root, "fault-link")
		copyTree(t, d.exportDir, copyDir)
		outside := filepath.Join(d.root, "outside")
		put(t, outside, "outside\n")
		if err := os.Symlink(outside, filepath.Join(copyDir, "state", "escape")); err != nil {
			t.Fatal(err)
		}
		err := ops.Import(ctx, copyDir, d.stateB)
		if err == nil || !strings.Contains(err.Error(), "leaves the state") {
			t.Fatalf("an escaping link was imported: %v", err)
		}
		d.links = "escaping"
		d.assertImportRefused(t)
		d.phase = "importFailed"
	case "ImportBadManifest":
		copyDir := filepath.Join(d.root, "fault-manifest")
		copyTree(t, d.exportDir, copyDir)
		if err := os.Remove(filepath.Join(copyDir, ops.ExportManifestName)); err != nil {
			t.Fatal(err)
		}
		err := ops.Import(ctx, copyDir, d.stateB)
		if err == nil || !strings.Contains(err.Error(), "not an export") {
			t.Fatalf("a folder without a manifest was imported: %v", err)
		}
		d.assertImportRefused(t)
		d.phase = "importFailed"
	case "ImportSnapshotCorrupt":
		copyDir := filepath.Join(d.root, "fault-snapshot")
		copyTree(t, d.exportDir, copyDir)
		if err := os.WriteFile(filepath.Join(copyDir, "snapshots", d.snapshotID, snapshot.BundleName), []byte("corrupt"), 0o600); err != nil {
			t.Fatal(err)
		}
		err := ops.Import(ctx, copyDir, d.stateB)
		if err == nil || !strings.Contains(err.Error(), d.snapshotID) {
			t.Fatalf("a corrupt snapshot was imported: %v", err)
		}
		d.assertImportRefused(t)
		d.phase = "importFailed"
	case "ImportNonEmpty":
		if err := os.MkdirAll(d.stateB, 0o755); err != nil {
			t.Fatal(err)
		}
		put(t, filepath.Join(d.stateB, "marker"), "keep\n")
		if err := ops.Import(ctx, d.exportDir, d.stateB); !errors.Is(err, ops.ErrStateNotEmpty) {
			t.Fatalf("an import over occupied state = %v", err)
		}
		if got := read(t, filepath.Join(d.stateB, "marker")); got != "keep\n" {
			t.Fatalf("the import changed occupied state: %q", got)
		}
		d.phase = "importFailed"
	case "RestoreOK":
		target := filepath.Join(d.root, "restored")
		if err := snapshot.Restore(ctx, filepath.Join(d.stateB, "snapshots", d.snapshotID), target); err != nil {
			t.Fatalf("restore: %v", err)
		}
		d.target = target
		d.targetState = "absent"
		d.targetTouched = "yes"
		d.targetBytes = "ok"
		d.assertRestored(t, target)
		d.phase = "restored"
		d.effects = append(d.effects, "restore")
	case "RestoreOccupied":
		target := filepath.Join(d.root, "occupied")
		if err := os.MkdirAll(target, 0o755); err != nil {
			t.Fatal(err)
		}
		put(t, filepath.Join(target, "marker"), "keep\n")
		err := snapshot.Restore(ctx, filepath.Join(d.stateB, "snapshots", d.snapshotID), target)
		if !errors.Is(err, snapshot.ErrTargetOccupied) {
			t.Fatalf("restore over an occupied target = %v", err)
		}
		if got := read(t, filepath.Join(target, "marker")); got != "keep\n" {
			t.Fatalf("the restore changed the occupant: %q", got)
		}
		d.target = target
		d.targetState = "occupied"
		d.targetTouched = "no"
		d.targetBytes = "none"
		d.phase = "restoreFailed"
	case "RestoreVerifyFail":
		dir := filepath.Join(d.stateB, "snapshots", d.snapshotID)
		if err := os.WriteFile(filepath.Join(dir, snapshot.BundleName), []byte("corrupt"), 0o600); err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(d.root, "restored")
		if err := snapshot.Restore(ctx, dir, target); err == nil {
			t.Fatal("a corrupt snapshot was restored")
		}
		if exists(target) {
			t.Fatal("a failed restore published the target")
		}
		d.target = target
		d.targetState = "absent"
		d.targetTouched = "no"
		d.targetBytes = "none"
		d.snapshotsForced = "no"
		d.phase = "restoreFailed"
	default:
		t.Fatalf("driver has no scenario for %q", ev)
	}
}

func (d *driver) Supports(ev modelcheck.Event) bool {
	switch ev {
	case "ExportOK", "ExportBuildFail", "ExportRenameFail", "ExportCrashBarrier", "ExportCrashStaged",
		"RecoverExport", "WipeSource", "ImportOK", "ImportDigestMismatch", "ImportLeavingLink",
		"ImportBadManifest", "ImportSnapshotCorrupt", "ImportNonEmpty", "RestoreOK",
		"RestoreOccupied", "RestoreVerifyFail":
		return true
	}
	return false
}

func (d *driver) readManifest(t *testing.T) (manifest, string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(d.exportDir, ops.ExportManifestName))
	if errors.Is(err, fs.ErrNotExist) {
		return manifest{}, "none"
	}
	if err != nil {
		t.Fatal(err)
	}
	var m manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return manifest{}, "corrupt"
	}
	return m, "written"
}

func (d *driver) destState(t *testing.T) string {
	t.Helper()
	if !exists(d.exportDir) {
		return "absent"
	}
	if exists(filepath.Join(d.exportDir, ops.ExportManifestName)) {
		return "complete"
	}
	return "occupiedUntouched"
}

func (d *driver) stateBState(t *testing.T) string {
	t.Helper()
	if !exists(d.stateB) {
		return "absent"
	}
	if exists(filepath.Join(d.stateB, "daemon", "account.db")) {
		return "complete"
	}
	return "occupiedUntouched"
}

func (d *driver) artifactVars(t *testing.T) (string, string, string) {
	t.Helper()
	m, state := d.readManifest(t)
	if state != "written" {
		return "none", "none", "no"
	}
	c, err := store.Open(filepath.Join(d.exportDir, "state", "daemon", "account.db"), store.Reader, store.KindAccount)
	if err != nil {
		t.Fatalf("read the exported account: %v", err)
	}
	defer c.Close()
	records, err := store.AccountRecords(c)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	if err := c.Query("SELECT id FROM snapshots ORDER BY created, id", nil, func(row store.Row) error {
		ids = append(ids, row.Text(0))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	digest := "match"
	if store.Digest(records) != m.Digest {
		digest = "mismatch"
	}
	snapshotIDs := "match"
	if !slices.Equal(ids, m.Snapshots) {
		snapshotIDs = "mismatch"
	}
	verified := "yes"
	for _, id := range m.Snapshots {
		if _, err := snapshot.Verify(context.Background(), filepath.Join(d.exportDir, "snapshots", id)); err != nil {
			verified = "no"
			break
		}
	}
	return digest, snapshotIDs, verified
}

func (d *driver) locksReleasedIn(t *testing.T, stateDir string) string {
	t.Helper()
	c, err := store.Open(filepath.Join(stateDir, "daemon", "account.db"), store.Reader, store.KindAccount)
	if err != nil {
		t.Fatalf("read locks in %s: %v", stateDir, err)
	}
	defer c.Close()
	var exports, locks int64
	if err := c.Query("SELECT COUNT(*) FROM operations WHERE kind = 'export'", nil, func(row store.Row) error {
		exports = row.Int64(0)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := c.Query("SELECT COUNT(*) FROM operation_locks", nil, func(row store.Row) error {
		locks = row.Int64(0)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if exports == 0 || locks != 0 {
		return "no"
	}
	return "yes"
}

func (d *driver) locksReleased(t *testing.T) string {
	t.Helper()
	if exists(filepath.Join(d.stateB, "daemon", "account.db")) {
		return d.locksReleasedIn(t, d.stateB)
	}
	if exists(filepath.Join(d.stateA, "daemon", "account.db")) {
		return d.locksReleasedIn(t, d.stateA)
	}
	return d.memoryLocks
}

func (d *driver) Observe(t *testing.T) modelcheck.Observation {
	t.Helper()
	if d.root == "" {
		t.Fatal("driver observed before Reset")
	}
	dest := d.destState(t)
	_, manifestState := d.readManifest(t)
	published := "no"
	if dest == "complete" && manifestState == "written" {
		published = "yes"
	}
	digest, snapshotIDs, verified := "none", "none", "no"
	if manifestState == "written" {
		digest, snapshotIDs, verified = d.artifactVars(t)
	}
	if d.snapshotsForced != "" {
		verified = d.snapshotsForced
	}
	source := "gone"
	if exists(d.repo) {
		source = "present"
	}
	vars := modelcheck.Vars{
		"dest":              dest,
		"manifest":          manifestState,
		"published":         published,
		"source":            source,
		"stateB":            d.stateBState(t),
		"links":             d.links,
		"digest":            digest,
		"snapshotIDs":       snapshotIDs,
		"snapshotsVerified": verified,
		"locksReleased":     d.locksReleased(t),
		"target":            d.targetState,
		"targetTouched":     d.targetTouched,
		"targetBytes":       d.targetBytes,
		"renameCount":       strconv.Itoa(d.renameCount),
	}
	return modelcheck.Observation{
		Config:  modelcheck.Config{State: modelcheck.State(d.phase), Vars: vars},
		Effects: append([]string{}, d.effects...),
	}
}

func (d *driver) assertImported(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	m, state := d.readManifest(t)
	if state != "written" {
		t.Fatalf("manifest state %q after import", state)
	}
	c, err := store.Open(filepath.Join(d.stateB, "daemon", "account.db"), store.Reader, store.KindAccount)
	if err != nil {
		t.Fatalf("open the imported account: %v", err)
	}
	records, err := store.AccountRecords(c)
	if err != nil {
		c.Close()
		t.Fatal(err)
	}
	if got := store.Digest(records); got != d.barrierDigest {
		c.Close()
		t.Fatalf("imported digest %s, the barrier saw %s", got, d.barrierDigest)
	}
	if !reflect.DeepEqual(records, d.barrierRecords) {
		c.Close()
		t.Fatalf("imported %d records, the barrier saw %d", len(records), len(d.barrierRecords))
	}
	var ids, dirs []string
	if err := c.Query("SELECT id, dir FROM snapshots ORDER BY created, id", nil, func(row store.Row) error {
		ids = append(ids, row.Text(0))
		dirs = append(dirs, row.Text(1))
		return nil
	}); err != nil {
		c.Close()
		t.Fatal(err)
	}
	if !slices.Equal(ids, d.barrierSnaps) {
		c.Close()
		t.Fatalf("imported snapshots %v, the barrier saw %v", ids, d.barrierSnaps)
	}
	var opState string
	if err := c.Query("SELECT state FROM operations WHERE id = ?", []any{m.Op}, func(row store.Row) error {
		opState = row.Text(0)
		return nil
	}); err != nil {
		c.Close()
		t.Fatal(err)
	}
	if opState != string(ops.OpDone) {
		c.Close()
		t.Fatalf("export operation %s is %q after import", m.Op, opState)
	}
	var openSteps int64
	if err := c.Query("SELECT COUNT(*) FROM operation_steps WHERE op_id = ? AND state <> 'done'", []any{m.Op}, func(row store.Row) error {
		openSteps = row.Int64(0)
		return nil
	}); err != nil {
		c.Close()
		t.Fatal(err)
	}
	if openSteps != 0 {
		c.Close()
		t.Fatalf("export operation %s has %d unfinished steps after import", m.Op, openSteps)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	for i, dir := range dirs {
		if !strings.HasPrefix(dir, d.stateB+string(filepath.Separator)) {
			t.Fatalf("snapshot %s is recorded at %s, outside the imported state", ids[i], dir)
		}
		if _, err := snapshot.Verify(ctx, dir); err != nil {
			t.Fatalf("imported snapshot %s: %v", ids[i], err)
		}
	}
	if got := d.locksReleasedIn(t, d.stateB); got != "yes" {
		t.Fatalf("imported state locks released %q", got)
	}
	raw := read(t, filepath.Join(d.stateB, "daemon", "routes.json"))
	if !strings.Contains(raw, d.stateB) || strings.Contains(raw, d.stateA) {
		t.Fatalf("routes.json was not rebased to the new state:\n%s", raw)
	}
}

func (d *driver) assertImportRefused(t *testing.T) {
	t.Helper()
	if exists(filepath.Join(d.stateB, "daemon", "account.db")) {
		t.Fatal("a refused import published an account")
	}
	if left, err := filepath.Glob(filepath.Join(filepath.Dir(d.stateB), ".herdsman-import-*")); err != nil || len(left) != 0 {
		t.Fatalf("private staging left after a refused import: %v %v", left, err)
	}
}

func (d *driver) assertRestored(t *testing.T, target string) {
	t.Helper()
	want := map[string]string{
		".gitignore": ".env\ndata.db\n",
		"app.txt":    "modified\n",
		"staged.txt": "worktree\n",
		"new.txt":    "new\n",
		".env":       "SECRET=1\n",
		"data.db":    "db\n",
	}
	for name, body := range want {
		if got := read(t, filepath.Join(target, name)); got != body {
			t.Fatalf("%s = %q, want %q", name, got, body)
		}
	}
	if got := git(t, target, "rev-parse", "HEAD"); got != d.head {
		t.Fatalf("HEAD = %s, want %s", got, d.head)
	}
	if got := git(t, target, "show", ":staged.txt"); got != "staged" {
		t.Fatalf("index blob = %q", got)
	}
	if got := git(t, target, "show", "HEAD:staged.txt"); got != "base" {
		t.Fatalf("committed blob = %q", got)
	}
	git(t, target, "fsck", "--full", "--strict")
	if _, err := os.Stat(filepath.Join(target, ".git", "objects", "info", "alternates")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the restored repository borrows objects: %v", err)
	}
}

func emptySourceConfig() modelcheck.Config {
	return modelcheck.Config{State: "emptySource", Vars: drillsInitialVars()}
}

func wipedConfig() modelcheck.Config {
	return modelcheck.Config{State: "wiped", Vars: drillsWipedVars()}
}

func drillsInitialVars() modelcheck.Vars {
	return modelcheck.Vars{
		"dest":              "absent",
		"manifest":          "none",
		"published":         "no",
		"source":            "present",
		"stateB":            "absent",
		"links":             "safe",
		"digest":            "none",
		"snapshotIDs":       "none",
		"snapshotsVerified": "no",
		"locksReleased":     "no",
		"target":            "absent",
		"targetTouched":     "no",
		"targetBytes":       "none",
		"renameCount":       "0",
	}
}

func drillsWipedVars() modelcheck.Vars {
	vars := drillsInitialVars()
	for key, value := range map[string]string{
		"dest":              "complete",
		"manifest":          "written",
		"published":         "yes",
		"source":            "gone",
		"digest":            "match",
		"snapshotIDs":       "match",
		"snapshotsVerified": "yes",
		"locksReleased":     "yes",
		"renameCount":       "1",
	} {
		vars[key] = value
	}
	return vars
}

func drillsUpdate(overrides map[string]string) modelcheck.Update {
	return func(in modelcheck.Vars) modelcheck.Vars {
		out := make(modelcheck.Vars, len(in)+len(overrides))
		for key, value := range in {
			out[key] = value
		}
		for key, value := range overrides {
			out[key] = value
		}
		return out
	}
}

func drillsTransition(name string, from, to modelcheck.State, effect string, overrides map[string]string) modelcheck.Transition {
	return modelcheck.Transition{
		Name: name, From: from, To: to, On: modelcheck.Event(name),
		Effect: effect, Update: drillsUpdate(overrides),
	}
}

func drillsIgnored() map[modelcheck.State]map[modelcheck.Event]bool {
	// Terminal states need no entries because Explore skips their events.
	return map[modelcheck.State]map[modelcheck.Event]bool{
		// emptySource: only export outcomes leave this state; import, restore, and wipe need an export first.
		"emptySource": {
			"RecoverExport": true, "WipeSource": true, "ImportOK": true,
			"ImportDigestMismatch": true, "ImportLeavingLink": true, "ImportBadManifest": true,
			"ImportSnapshotCorrupt": true, "ImportNonEmpty": true, "RestoreOK": true,
			"RestoreOccupied": true, "RestoreVerifyFail": true, "CrashImportStaged": true,
			"CrashRestorePopulate": true,
		},
		// exportCrashed: only recovery is allowed; a fresh export or later import/restore would bypass recovery.
		"exportCrashed": {
			"ExportOK": true, "ExportBuildFail": true, "ExportRenameFail": true,
			"ExportCrashBarrier": true, "ExportCrashStaged": true, "WipeSource": true,
			"ImportOK": true, "ImportDigestMismatch": true, "ImportLeavingLink": true,
			"ImportBadManifest": true, "ImportSnapshotCorrupt": true, "ImportNonEmpty": true,
			"RestoreOK": true, "RestoreOccupied": true, "RestoreVerifyFail": true,
			"CrashImportStaged": true, "CrashRestorePopulate": true,
		},
		// exported: only wiping the source is next; export is complete and import/restore need a wipe.
		"exported": {
			"ExportOK": true, "ExportBuildFail": true, "ExportRenameFail": true,
			"ExportCrashBarrier": true, "ExportCrashStaged": true, "RecoverExport": true,
			"ImportOK": true, "ImportDigestMismatch": true, "ImportLeavingLink": true,
			"ImportBadManifest": true, "ImportSnapshotCorrupt": true, "ImportNonEmpty": true,
			"RestoreOK": true, "RestoreOccupied": true, "RestoreVerifyFail": true,
			"CrashImportStaged": true, "CrashRestorePopulate": true,
		},
		// wiped: only import outcomes leave this state; export, wipe, restore, and restore crash need a published import.
		"wiped": {
			"ExportOK": true, "ExportBuildFail": true, "ExportRenameFail": true,
			"ExportCrashBarrier": true, "ExportCrashStaged": true, "RecoverExport": true,
			"WipeSource": true, "RestoreOK": true, "RestoreOccupied": true,
			"RestoreVerifyFail": true, "CrashRestorePopulate": true,
		},
		// imported: only restore outcomes remain; export, wipe, import, and import crash are behind this state.
		"imported": {
			"ExportOK": true, "ExportBuildFail": true, "ExportRenameFail": true,
			"ExportCrashBarrier": true, "ExportCrashStaged": true, "RecoverExport": true,
			"WipeSource": true, "ImportOK": true, "ImportDigestMismatch": true,
			"ImportLeavingLink": true, "ImportBadManifest": true, "ImportSnapshotCorrupt": true,
			"ImportNonEmpty": true, "CrashImportStaged": true,
		},
	}
}

func drillsMachine() modelcheck.Machine {
	states := []modelcheck.State{
		"emptySource", "exportFailed", "exportCrashed", "exported", "wiped",
		"imported", "importFailed", "restored", "restoreFailed",
	}
	events := []modelcheck.Event{
		"ExportOK", "ExportBuildFail", "ExportRenameFail", "ExportCrashBarrier", "ExportCrashStaged",
		"RecoverExport", "WipeSource", "ImportOK", "ImportDigestMismatch", "ImportLeavingLink",
		"ImportBadManifest", "ImportSnapshotCorrupt", "ImportNonEmpty", "RestoreOK",
		"RestoreOccupied", "RestoreVerifyFail", "CrashImportStaged", "CrashRestorePopulate",
	}
	exported := map[string]string{
		"dest": "complete", "manifest": "written", "published": "yes",
		"digest": "match", "snapshotIDs": "match", "snapshotsVerified": "yes",
		"locksReleased": "yes", "renameCount": "1",
	}
	transitions := []modelcheck.Transition{
		drillsTransition("ExportOK", "emptySource", "exported", "export", exported),
		drillsTransition("ExportBuildFail", "emptySource", "exportFailed", "", map[string]string{
			"dest": "absent", "manifest": "none", "published": "no", "digest": "none",
			"snapshotIDs": "none", "snapshotsVerified": "no", "locksReleased": "yes", "renameCount": "0",
		}),
		drillsTransition("ExportRenameFail", "emptySource", "exportFailed", "", map[string]string{
			"dest": "occupiedUntouched", "manifest": "none", "published": "no", "digest": "none",
			"snapshotIDs": "none", "snapshotsVerified": "no", "locksReleased": "no", "renameCount": "0",
		}),
		drillsTransition("ExportCrashBarrier", "emptySource", "exportCrashed", "", map[string]string{
			"dest": "absent", "manifest": "none", "published": "no", "digest": "none",
			"snapshotIDs": "none", "snapshotsVerified": "no", "locksReleased": "no", "renameCount": "0",
		}),
		drillsTransition("ExportCrashStaged", "emptySource", "exportCrashed", "", map[string]string{
			"dest": "absent", "manifest": "none", "published": "no", "digest": "none",
			"snapshotIDs": "none", "snapshotsVerified": "no", "locksReleased": "no", "renameCount": "0",
		}),
		drillsTransition("RecoverExport", "exportCrashed", "exported", "export", exported),
		drillsTransition("WipeSource", "exported", "wiped", "wipe", map[string]string{"source": "gone"}),
		drillsTransition("ImportOK", "wiped", "imported", "import", map[string]string{
			"stateB": "complete", "links": "safe", "digest": "match", "snapshotIDs": "match",
			"snapshotsVerified": "yes", "locksReleased": "yes",
		}),
		drillsTransition("ImportDigestMismatch", "wiped", "importFailed", "", map[string]string{"stateB": "absent"}),
		drillsTransition("ImportLeavingLink", "wiped", "importFailed", "", map[string]string{"stateB": "absent", "links": "escaping"}),
		drillsTransition("ImportBadManifest", "wiped", "importFailed", "", map[string]string{"stateB": "absent"}),
		drillsTransition("ImportSnapshotCorrupt", "wiped", "importFailed", "", map[string]string{"stateB": "absent"}),
		drillsTransition("ImportNonEmpty", "wiped", "importFailed", "", map[string]string{"stateB": "occupiedUntouched"}),
		drillsTransition("RestoreOK", "imported", "restored", "restore", map[string]string{
			"target": "absent", "targetTouched": "yes", "targetBytes": "ok", "links": "safe",
		}),
		drillsTransition("RestoreOccupied", "imported", "restoreFailed", "", map[string]string{
			"target": "occupied", "targetTouched": "no", "targetBytes": "none",
		}),
		drillsTransition("RestoreVerifyFail", "imported", "restoreFailed", "", map[string]string{
			"target": "absent", "targetTouched": "no", "targetBytes": "none", "snapshotsVerified": "no",
		}),
		drillsTransition("CrashImportStaged", "wiped", "importFailed", "", map[string]string{"stateB": "absent"}),
		drillsTransition("CrashRestorePopulate", "imported", "restoreFailed", "", map[string]string{
			"target": "absent", "targetTouched": "no", "targetBytes": "none",
		}),
		{
			Name: "AssertExportPublishedWhole", From: "exported", To: "exported", On: "WipeSource", Forbidden: true,
			Guard: func(v modelcheck.Vars) bool { return v["manifest"] != "written" || v["published"] != "yes" },
		},
		{
			Name: "AssertWipedHasNoDestinationState", From: "wiped", To: "wiped", On: "ImportOK", Forbidden: true,
			Guard: func(v modelcheck.Vars) bool { return v["stateB"] != "absent" },
		},
		{
			Name: "AssertImportedIsCompleteAndContained", From: "imported", To: "imported", On: "RestoreOK", Forbidden: true,
			Guard: func(v modelcheck.Vars) bool { return v["stateB"] != "complete" || v["links"] != "safe" },
		},
		{
			Name: "AssertCrashPublishedNothing", From: "exportCrashed", To: "exportCrashed", On: "RecoverExport", Forbidden: true,
			Guard: func(v modelcheck.Vars) bool { return v["published"] == "yes" },
		},
	}
	return modelcheck.Machine{
		Name:        "drill-export-restore",
		States:      states,
		Initial:     []modelcheck.Config{emptySourceConfig(), wipedConfig()},
		Events:      events,
		Transitions: transitions,
		Terminal: map[modelcheck.State]bool{
			"exportFailed": true, "importFailed": true, "restored": true, "restoreFailed": true,
		},
		Ignored: drillsIgnored(),
		ModelOnly: map[string]string{
			"CrashImportStaged":    "ops.Import exposes no fault hook; a crash before its single os.Rename leaves absent or old state exactly like the replayed pre-rename refusals, and atomicity is structural via the private staging folder, the empty-state check and one rename (import.go:44-78)",
			"CrashRestorePopulate": "snapshot.Restore exposes no mid-populate fault hook; a crash leaves the target absent or old because it populates a private temporary folder and publishes by one rename (restore.go:19-51); its preconditions and refusals are replayed above",
		},
		Invariants: []modelcheck.Invariant{
			{Name: "ExportNeverWritesDest", Check: func(state modelcheck.State, v modelcheck.Vars) error {
				if state == "exported" && (v["dest"] != "complete" || v["published"] != "yes" || v["manifest"] != "written") {
					return fmt.Errorf("exported with dest=%s published=%s manifest=%s", v["dest"], v["published"], v["manifest"])
				}
				if (state == "exportFailed" || state == "exportCrashed") && v["dest"] != "absent" && v["dest"] != "occupiedUntouched" {
					return fmt.Errorf("%s wrote dest=%s", state, v["dest"])
				}
				if v["published"] == "yes" && v["dest"] != "complete" {
					return fmt.Errorf("published=%s with dest=%s", v["published"], v["dest"])
				}
				return nil
			}},
			{Name: "ManifestWrittenLast", Check: func(state modelcheck.State, v modelcheck.Vars) error {
				if v["dest"] == "complete" && v["manifest"] != "written" {
					return fmt.Errorf("a complete destination has manifest=%s", v["manifest"])
				}
				return nil
			}},
			{Name: "ManifestDigestAndSnapshotsMatch", Check: func(state modelcheck.State, v modelcheck.Vars) error {
				if v["manifest"] != "written" || v["published"] != "yes" {
					return nil
				}
				if v["digest"] != "match" || v["snapshotIDs"] != "match" {
					return fmt.Errorf("manifest written with digest=%s snapshotIDs=%s", v["digest"], v["snapshotIDs"])
				}
				return nil
			}},
			{Name: "SnapshotsVerifiedAtExport", Check: func(state modelcheck.State, v modelcheck.Vars) error {
				if state == "exported" && v["snapshotsVerified"] != "yes" {
					return fmt.Errorf("exported with snapshotsVerified=%s", v["snapshotsVerified"])
				}
				return nil
			}},
			{Name: "ExportCrashRecoverable", Check: func(state modelcheck.State, v modelcheck.Vars) error {
				if state == "exportCrashed" && v["published"] != "no" {
					return fmt.Errorf("crashed export published=%s", v["published"])
				}
				return nil
			}},
			{Name: "ImportOnlyEmptyState", Check: func(state modelcheck.State, v modelcheck.Vars) error {
				if v["stateB"] != "absent" && v["stateB"] != "occupiedUntouched" && v["stateB"] != "complete" {
					return fmt.Errorf("stateB is %s", v["stateB"])
				}
				if state == "imported" && (v["stateB"] != "complete" || v["links"] != "safe") {
					return fmt.Errorf("imported with stateB=%s links=%s", v["stateB"], v["links"])
				}
				if state == "importFailed" && v["stateB"] == "complete" {
					return fmt.Errorf("a failed import published a complete state")
				}
				return nil
			}},
			{Name: "ImportRejectsEscapingLinks", Check: func(state modelcheck.State, v modelcheck.Vars) error {
				if v["links"] == "escaping" && (state == "imported" || v["stateB"] == "complete") {
					return fmt.Errorf("an escaping link was imported")
				}
				return nil
			}},
			{Name: "ImportDigestMatchesRecords", Check: func(state modelcheck.State, v modelcheck.Vars) error {
				if state == "imported" && v["digest"] != "match" {
					return fmt.Errorf("imported with digest=%s", v["digest"])
				}
				return nil
			}},
			{Name: "ImportSnapshotsRepointedAndRebased", Check: func(state modelcheck.State, v modelcheck.Vars) error {
				if state == "imported" && v["snapshotsVerified"] != "yes" {
					return fmt.Errorf("imported with snapshotsVerified=%s", v["snapshotsVerified"])
				}
				return nil
			}},
			{Name: "RestoreTargetAbsentOrEmpty", Check: func(state modelcheck.State, v modelcheck.Vars) error {
				if state == "restoreFailed" && v["targetTouched"] != "no" {
					return fmt.Errorf("a failed restore touched its target: %s", v["targetTouched"])
				}
				return nil
			}},
			{Name: "RestoreByteEqualNoAlternates", Check: func(state modelcheck.State, v modelcheck.Vars) error {
				if state == "restored" && (v["targetBytes"] != "ok" || v["links"] != "safe") {
					return fmt.Errorf("restored with targetBytes=%s links=%s", v["targetBytes"], v["links"])
				}
				return nil
			}},
			{Name: "EndExportOperation", Check: func(state modelcheck.State, v modelcheck.Vars) error {
				switch state {
				case "exported", "wiped", "imported", "restored", "restoreFailed":
					if v["locksReleased"] != "yes" {
						return fmt.Errorf("%s with locksReleased=%s", state, v["locksReleased"])
					}
				}
				return nil
			}},
			{Name: "CrashAtEachBoundaryConvergesToAbsentOrOld", Check: func(state modelcheck.State, v modelcheck.Vars) error {
				if state == "exportCrashed" && (v["dest"] != "absent" || v["published"] != "no") {
					return fmt.Errorf("crash left dest=%s published=%s", v["dest"], v["published"])
				}
				return nil
			}},
		},
	}
}

func TestRestoreFromExportOnACleanMachine(t *testing.T) {
	d := &driver{}

	d.Reset(t, emptySourceConfig())
	if d.destState(t) != "absent" {
		t.Fatalf("destination before export = %s", d.destState(t))
	}
	d.Apply(t, "ExportOK", "export")
	if got := d.Observe(t).Config.State; got != "exported" {
		t.Fatalf("after export = %s", got)
	}
	m, state := d.readManifest(t)
	if state != "written" || !importable(m.Schema) {
		t.Fatalf("manifest state %s schema %q", state, m.Schema)
	}
	if m.Digest != d.barrierDigest || !slices.Equal(m.Snapshots, d.barrierSnaps) {
		t.Fatalf("manifest does not describe the barrier's records")
	}
	if m.StateRoot != d.stateA {
		t.Fatalf("manifest state root %s, want %s", m.StateRoot, d.stateA)
	}

	d.Apply(t, "WipeSource", "wipe")
	for _, gone := range []string{d.repo, d.tree, d.stateA} {
		if exists(gone) {
			t.Fatalf("%s survived the wipe", gone)
		}
	}

	d.Apply(t, "ImportOK", "import")
	if got := d.Observe(t).Config.State; got != "imported" {
		t.Fatalf("after import = %s", got)
	}
	raw := read(t, filepath.Join(d.stateB, "daemon", "routes.json"))
	if !strings.Contains(raw, filepath.Join(d.stateB, "routes", "a")) {
		t.Fatalf("routes.json inbox was not rebased:\n%s", raw)
	}

	d.Apply(t, "RestoreOK", "restore")
	if got := d.Observe(t).Config.State; got != "restored" {
		t.Fatalf("after restore = %s", got)
	}
	if _, err := os.Stat(filepath.Join(d.target, ".git", "objects", "info", "alternates")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the restored tree borrows objects: %v", err)
	}

	for _, ev := range []modelcheck.Event{"ExportBuildFail", "ExportRenameFail"} {
		d.Reset(t, emptySourceConfig())
		d.Apply(t, ev, "")
		if got := d.Observe(t).Config.State; got != "exportFailed" {
			t.Fatalf("%s left %s", ev, got)
		}
		if exists(d.exportDir) && ev == "ExportBuildFail" {
			t.Fatalf("a failed build published %s", d.exportDir)
		}
	}

	for _, ev := range []modelcheck.Event{"ImportDigestMismatch", "ImportLeavingLink", "ImportBadManifest", "ImportSnapshotCorrupt", "ImportNonEmpty"} {
		d.Reset(t, wipedConfig())
		d.Apply(t, ev, "")
		if got := d.Observe(t).Config.State; got != "importFailed" {
			t.Fatalf("%s left %s", ev, got)
		}
	}

	for _, ev := range []modelcheck.Event{"RestoreOccupied", "RestoreVerifyFail"} {
		d.Reset(t, wipedConfig())
		d.Apply(t, "ImportOK", "import")
		d.Apply(t, ev, "")
		if got := d.Observe(t).Config.State; got != "restoreFailed" {
			t.Fatalf("%s left %s", ev, got)
		}
	}

	for _, point := range []struct {
		event modelcheck.Event
		kill  string
	}{{"ExportCrashBarrier", "export:barrier"}, {"ExportCrashStaged", "export:staged"}} {
		d.Reset(t, emptySourceConfig())
		d.Apply(t, point.event, "")
		if got := d.Observe(t).Config.State; got != "exportCrashed" {
			t.Fatalf("%s left %s", point.event, got)
		}
		if exists(d.exportDir) {
			t.Fatalf("a destination exists after the kill at %s", point.kill)
		}
		d.Apply(t, "RecoverExport", "export")
		if got := d.Observe(t).Config.State; got != "exported" {
			t.Fatalf("after recovery at %s = %s", point.kill, got)
		}
		d.Apply(t, "WipeSource", "wipe")
		d.Apply(t, "ImportOK", "import")
		if got := d.Observe(t).Config.State; got != "imported" {
			t.Fatalf("import after recovery at %s = %s", point.kill, got)
		}
	}

	t.Run("modelcheck", func(t *testing.T) {
		modelcheck.Conform(t, drillsMachine(), &driver{})
	})
}
