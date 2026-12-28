package ops_test

import (
	"context"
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

// away takes a folder out of sight, as a volume that is disconnected, and
// returns the call that brings it back.
func away(t *testing.T, folder string) (back func()) {
	t.Helper()
	aside := filepath.Join(t.TempDir(), "disconnected")
	mustNot(t, os.Rename(folder, aside))
	return func() {
		t.Helper()
		mustNot(t, os.RemoveAll(folder), os.Rename(aside, folder))
	}
}

func operations(t *testing.T, r *rig) int {
	t.Helper()
	list, err := r.eng.List()
	mustNot(t, err)
	return len(list)
}

// While nobody can tell whether a snapshot is gone or on a volume that is not
// connected, its record stays: nothing else knows what is to be removed there.
func TestSweepWaitsForAVolumeThatIsNotConnected(t *testing.T) {
	type place struct{ base, repo, volume string }
	link := func(name string) func(*testing.T, place) {
		return func(t *testing.T, at place) {
			mustNot(t, os.MkdirAll(filepath.Join(at.repo, ".git", "herdsman"), 0o700), os.Symlink(at.volume, filepath.Join(at.repo, ".git", "herdsman", name)))
		}
	}
	leave := func(t *testing.T, folder string, files ...string) func() {
		back := away(t, folder)
		mustNot(t, os.Mkdir(folder, 0o700))
		for _, file := range files {
			write(t, filepath.Join(folder, file), "")
		}
		return back
	}
	for name, c := range map[string]struct {
		before     func(*testing.T, place)
		disconnect func(*testing.T, place) func()
	}{
		"nothing is left of the volume": {nil, func(t *testing.T, at place) func() { return away(t, at.base) }},
		"an empty mount point":          {nil, func(t *testing.T, at place) func() { return leave(t, at.base) }},
		"a hidden file in the mount point": {nil, func(t *testing.T, at place) func() {
			return leave(t, at.base, ".DS_Store")
		}},
		"another empty mount point beside the project": {nil, func(t *testing.T, at place) func() {
			back := leave(t, at.base)
			mustNot(t, os.Mkdir(filepath.Join(at.base, "other"), 0o700))
			return back
		}},
		"the project is the volume": {nil, func(t *testing.T, at place) func() { return leave(t, at.repo) }},
		"a link leads the snapshots to the volume": {link("snapshots"), func(t *testing.T, at place) func() {
			return away(t, at.volume)
		}},
		"a link leads the set-aside repositories to the volume": {link("trash"), func(t *testing.T, at place) func() {
			return away(t, at.volume)
		}},
		"a link leads the snapshots to an empty mount point": {link("snapshots"), func(t *testing.T, at place) func() {
			return leave(t, at.volume)
		}},
		"a link leads the snapshots to another volume": {link("snapshots"), func(t *testing.T, at place) func() {
			return leave(t, at.volume, "theirs")
		}},
		"a link leads the set-aside repositories to an empty mount point": {link("trash"), func(t *testing.T, at place) func() {
			return leave(t, at.volume)
		}},
		"a link leads the set-aside repositories to another volume": {link("trash"), func(t *testing.T, at place) func() {
			return leave(t, at.volume, "theirs")
		}},
		"the snapshots are the volume": {nil, func(t *testing.T, at place) func() {
			return leave(t, filepath.Join(at.repo, ".git", "herdsman", "snapshots"))
		}},
	} {
		t.Run(name, func(t *testing.T) {
			now := time.Unix(1_000_000, 0)
			var logged []string
			r := newRig(t, rigOptions{retention: ops.Retention{Undo: time.Hour}, now: func() time.Time { return now },
				log: func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) }})
			ctx := context.Background()
			repo, tree := dirtyWorktree(t)
			at := place{filepath.Dir(repo), repo, t.TempDir()}
			if c.before != nil {
				c.before(t, at)
			}
			id := snapshotOf(t, r, "t1", tree)
			dir, common := snapshotRecord(t, r, id).Dir, filepath.Join(repo, ".git")
			kept := snapshot.KeptGitDirs(common, "t1", id)
			mustNot(t, snapshot.Owner{Snapshot: id, Folder: dir, Repositories: []string{"git/modules/dep"}}.Claim(kept))
			makeRepositories(t, filepath.Join(kept, "git/modules/dep"))
			_, other := dirtyWorktree(t)
			reachable := snapshotOf(t, r, "t2", other)
			now = now.Add(2 * time.Hour)

			connect := c.disconnect(t, at)
			if gone, err := r.rec.Sweep(ctx); err != nil || !slices.Equal(gone, []string{reachable}) {
				t.Fatalf("pruned %v, %v; want only %s", gone, err, reachable)
			}
			before := operations(t, r)
			if gone, err := r.rec.Sweep(ctx); err != nil || len(gone) != 0 {
				t.Fatalf("pruned %v, %v", gone, err)
			}
			if got := operations(t, r); got != before {
				t.Errorf("a sweep with nothing to do made %d operations", got-before)
			}
			if snapshotRecord(t, r, id).Dir != dir {
				t.Error("the record changed")
			}
			if len(logged) != 1 || !strings.Contains(logged[0], id) || !strings.Contains(logged[0], "t1") || !strings.Contains(logged[0], "connect") {
				t.Errorf("logged %q", logged)
			}
			// The volume can go after the sweep has looked.
			prune := r.rec.Effects()["snapshot.prune"]
			if err := prune.Apply(ctx, ops.Step{StepSpec: ops.StepSpec{Spec: id}}); err == nil {
				t.Error("the step removed the record")
			}

			connect()
			if _, err := os.Stat(filepath.Join(kept, "git/modules/dep/objects")); err != nil {
				t.Errorf("what was set aside went before the snapshot: %v", err)
			}
			if gone, err := r.rec.Sweep(ctx); err != nil || !slices.Equal(gone, []string{id}) {
				t.Fatalf("pruned %v, %v; want %s", gone, err, id)
			}
			for _, path := range []string{dir, kept} {
				if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("%s stayed: %v", path, err)
				}
			}
			if refs := refsOf(t, repo); refs != "" {
				t.Errorf("refs left behind: %s", refs)
			}
		})
	}
}

// What is gone for good stands in nobody's way: the place it was in shows that.
func TestSweepForgetsASnapshotThatIsGone(t *testing.T) {
	for name, lose := range map[string]func(t *testing.T, repo, dir string){
		"its folder":           func(t *testing.T, _, dir string) { mustNot(t, os.RemoveAll(dir)) },
		"all that was kept":    func(t *testing.T, _, dir string) { mustNot(t, os.RemoveAll(filepath.Dir(filepath.Dir(dir)))) },
		"the git folder":       func(t *testing.T, repo, _ string) { mustNot(t, os.RemoveAll(filepath.Join(repo, ".git"))) },
		"the project":          func(t *testing.T, repo, _ string) { mustNot(t, os.RemoveAll(repo)) },
		"a file in its place":  func(t *testing.T, repo, _ string) { mustNot(t, os.RemoveAll(repo)); write(t, repo, "") },
		"the project, by hand": func(t *testing.T, repo, _ string) { mustNot(t, os.Rename(repo, repo+"-moved")) },
	} {
		t.Run(name, func(t *testing.T) {
			now := time.Unix(1_000_000, 0)
			r := newRig(t, rigOptions{retention: ops.Retention{Undo: time.Hour}, now: func() time.Time { return now }})
			repo, tree := dirtyWorktree(t)
			id := snapshotOf(t, r, "t1", tree)
			now = now.Add(2 * time.Hour)
			snapshotOf(t, r, "t2", tree) // An empty folder could be a mount point.
			lose(t, repo, snapshotRecord(t, r, id).Dir)
			if gone, err := r.rec.Sweep(context.Background()); err != nil || !slices.Equal(gone, []string{id}) {
				t.Errorf("pruned %v, %v; want %s", gone, err, id)
			}
		})
	}
}

// Whoever leaves a snapshot out of an export says that it is gone for good.
func TestAnExportThatLeavesASnapshotOutLetsTheSweepForgetIt(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	r := newRig(t, rigOptions{retention: ops.Retention{Undo: time.Hour}, now: func() time.Time { return now }})
	ctx := context.Background()
	repo, tree := dirtyWorktree(t)
	said, unsaid := snapshotOf(t, r, "t1", tree), snapshotOf(t, r, "t2", tree)
	away(t, filepath.Dir(repo))
	parent := t.TempDir()
	if _, err := r.rec.Export(ctx, filepath.Join(parent, "one"), said); err == nil {
		t.Fatal("exported without a snapshot that nobody named")
	}
	now = now.Add(2 * time.Hour)
	if gone, err := r.rec.Sweep(ctx); err != nil || len(gone) != 0 {
		t.Fatalf("an export that was refused forgot %v, %v", gone, err)
	}
	if _, err := r.rec.Export(ctx, filepath.Join(parent, "two"), said, unsaid); err != nil {
		t.Fatal(err)
	}
	snapshotRecord(t, r, said)
	if gone, err := r.rec.Sweep(ctx); err != nil || len(gone) != 2 || !slices.Contains(gone, said) || !slices.Contains(gone, unsaid) {
		t.Errorf("pruned %v, %v", gone, err)
	}
}

// One that waits holds nothing that can be removed here, so it takes no room
// from a new snapshot. One that has not expired does, as before.
func TestASnapshotThatWaitsTakesNoRoom(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	limits := ops.Retention{Undo: time.Hour, Cap: 1 << 40}
	r := newRig(t, rigOptions{policy: func() (ops.Retention, error) { return limits, nil }, now: func() time.Time { return now }})
	ctx := context.Background()
	repo, tree := dirtyWorktree(t)
	id := snapshotOf(t, r, "t1", tree)
	limits.Cap = snapshotRecord(t, r, id).Size + 1
	away(t, filepath.Dir(repo))
	_, other := dirtyWorktree(t)
	if _, err := r.rec.Snapshot(ctx, ops.SnapshotRequest{Task: "t2", Worktree: other}); err == nil || !strings.Contains(err.Error(), "cap full") {
		t.Errorf("before it expires: %v", err)
	}
	now = now.Add(2 * time.Hour)
	limits.Cap += 1 << 10
	if _, err := r.rec.Snapshot(ctx, ops.SnapshotRequest{Task: "t3", Worktree: other}); err != nil {
		t.Errorf("after it expired: %v", err)
	}
	snapshotRecord(t, r, id)
}
