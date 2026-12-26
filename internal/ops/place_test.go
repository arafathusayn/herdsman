package ops_test

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/ops"
	"github.com/arafathusayn/herdsman/internal/snapshot"
)

// Another volume can be at the place by now, with files that are nobody's to
// delete here.
func TestSweepLeavesWhatIsNotKnownToBeTheSnapshot(t *testing.T) {
	for name, c := range map[string]struct {
		manifest string
		says     string
	}{
		"no manifest":                 {"", "nothing says"},
		"a manifest that is damaged":  {"{", "nothing says"},
		"one of a later version":      {`{"schema":"2.0.0","op":"ID"}`, "nothing says"},
		"one of another operation":    {`{"schema":"1.0.0","op":"another"}`, `"another"`},
		"one that names no operation": {`{"schema":"1.0.0"}`, `""`},
	} {
		t.Run(name, func(t *testing.T) {
			now := time.Unix(1_000_000, 0)
			var logged []string
			r := newRig(t, rigOptions{retention: ops.Retention{Undo: time.Hour}, now: func() time.Time { return now },
				log: func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) }})
			_, tree := dirtyWorktree(t)
			id := snapshotOf(t, r, "t1", tree)
			dir := snapshotRecord(t, r, id).Dir
			back := away(t, dir)
			theirs := filepath.Join(dir, "theirs")
			write(t, theirs, "theirs")
			if c.manifest != "" {
				write(t, filepath.Join(dir, snapshot.ManifestName), strings.Replace(c.manifest, "ID", id, 1))
			}
			now = now.Add(2 * time.Hour)
			for range 2 {
				if gone, err := r.rec.Sweep(t.Context()); err != nil || len(gone) != 0 {
					t.Errorf("pruned %v, %v", gone, err)
				}
			}
			if got, err := os.ReadFile(theirs); err != nil || string(got) != "theirs" {
				t.Fatalf("%q %v", got, err)
			}
			snapshotRecord(t, r, id)
			if len(logged) != 1 || !strings.Contains(logged[0], dir) || !strings.Contains(logged[0], c.says) {
				t.Errorf("logged %q", logged)
			}
			back()
			if gone, err := r.rec.Sweep(t.Context()); err != nil || !slices.Equal(gone, []string{id}) {
				t.Errorf("pruned %v, %v", gone, err)
			}
		})
	}
}

// A sweep that was cut off in the folder is finished by the next one, also when
// what was set aside, and is gone already, was behind a link.
func TestSweepFinishesARemovalThatWasCutOff(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	r := newRig(t, rigOptions{retention: ops.Retention{Undo: time.Hour}, now: func() time.Time { return now }})
	repo, tree := dirtyWorktree(t)
	common := filepath.Join(repo, ".git")
	mustNot(t, os.Mkdir(filepath.Join(common, "herdsman"), 0o700), os.Symlink(t.TempDir(), filepath.Join(common, "herdsman", "trash")))
	id := snapshotOf(t, r, "t1", tree)
	dir := snapshotRecord(t, r, id).Dir
	kept := snapshot.KeptGitDirs(common, "t1", id)
	mustNot(t, snapshot.Owner{Snapshot: id, Folder: dir, Repositories: []string{"git"}}.Claim(kept))
	blocked := filepath.Join(dir, "blocked")
	write(t, filepath.Join(blocked, "file"), "x")
	mustNot(t, os.Chmod(blocked, 0))
	now = now.Add(2 * time.Hour)
	gone, err := r.rec.Sweep(t.Context())
	mustNot(t, os.Chmod(blocked, 0o700))
	if err == nil || len(gone) != 0 {
		t.Fatalf("pruned %v, %v", gone, err)
	}
	if _, err := os.Stat(kept); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("it was not cut off in the folder: %v", err)
	}
	if gone, err := r.rec.Sweep(t.Context()); err != nil || !slices.Equal(gone, []string{id}) {
		t.Errorf("pruned %v, %v", gone, err)
	}
	if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the folder stayed: %v", err)
	}
}

// The way to the set-aside repositories leads elsewhere, and nothing is there. So
// the export cannot say that there are none.
func TestExportNamesAPlaceThatItCannotCheck(t *testing.T) {
	r := newRig(t, rigOptions{})
	repo, tree := dirtyWorktree(t)
	common, volume := filepath.Join(repo, ".git"), t.TempDir()
	mustNot(t, os.Mkdir(filepath.Join(common, "herdsman"), 0o700), os.Symlink(volume, filepath.Join(common, "herdsman", "trash")))
	id := snapshotOf(t, r, "t1", tree)
	kept := snapshot.KeptGitDirs(common, "t1", id)
	mustNot(t, snapshot.Owner{Snapshot: id, Folder: snapshotRecord(t, r, id).Dir, Repositories: []string{"git"}}.Claim(kept))
	makeRepositories(t, filepath.Join(kept, "git"))
	export := func(name string) []ops.NotExported {
		t.Helper()
		dest := filepath.Join(t.TempDir(), name)
		if _, err := r.rec.Export(t.Context(), dest); err != nil {
			t.Fatal(err)
		}
		got, err := ops.ExportNotExported(dest)
		mustNot(t, err)
		return got
	}
	if got := export("connected"); len(got) != 1 || got[0].Folder != filepath.Join(kept, "git") || got[0].Problem != "" {
		t.Errorf("connected: %+v", got)
	}
	away(t, volume)
	for name, there := range map[string][]string{"gone": nil, "another": {"theirs"}} {
		for _, file := range there {
			write(t, filepath.Join(volume, file), "")
		}
		if got := export(name); len(got) != 1 || got[0].Snapshot != id || got[0].Folder != kept || !strings.Contains(got[0].Problem, "cannot be checked") {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

// Only what is not there takes no room. A snapshot that waits because something
// else is missing still fills the disk.
func TestASnapshotThatIsThereTakesRoomWhileItWaits(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	limits := ops.Retention{Undo: time.Hour, Cap: 1 << 40}
	r := newRig(t, rigOptions{policy: func() (ops.Retention, error) { return limits, nil }, now: func() time.Time { return now }})
	repo, tree := dirtyWorktree(t)
	id := snapshotOf(t, r, "t1", tree)
	limits.Cap = snapshotRecord(t, r, id).Size + 512
	mustNot(t, os.Symlink(filepath.Join(t.TempDir(), "volume"), filepath.Join(repo, ".git", "herdsman", "trash")))
	now = now.Add(2 * time.Hour)
	if gone, err := r.rec.Sweep(t.Context()); err != nil || len(gone) != 0 {
		t.Fatalf("pruned %v, %v", gone, err)
	}
	if _, err := r.rec.Snapshot(t.Context(), ops.SnapshotRequest{Task: "t2", Worktree: tree}); err == nil || !strings.Contains(err.Error(), "cap full") {
		t.Errorf("one more went over the cap: %v", err)
	}
}
