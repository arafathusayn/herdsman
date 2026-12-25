package ops_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/ops"
	"github.com/arafathusayn/herdsman/internal/snapshot"
)

// The row names a whole snapshot at every moment, whenever the process dies.
func TestRehomeIsSafeWhenKilled(t *testing.T) {
	for _, at := range []string{"rehome:copied", "rehome:kept"} {
		t.Run(at, func(t *testing.T) {
			r := newRig(t, rigOptions{fault: func(point string) {
				if point == at {
					panic("killed")
				}
			}})
			repo, tree := dirtyWorktree(t)
			other, _ := dirtyWorktree(t)
			id, common := snapshotOf(t, r, "t1", tree), filepath.Join(other, ".git")
			from := snapshotRecord(t, r, id).Dir
			func() {
				defer func() { _ = recover() }()
				_ = r.rec.Rehome(context.Background(), common, repo)
			}()
			if now := snapshotRecord(t, r, id); now.Dir != from {
				t.Fatalf("the row names %s before the step ended", now.Dir)
			}
			var logged []string
			r = openRig(t, r.state, rigOptions{log: func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) }})
			if err := r.eng.Recover(context.Background()); err != nil {
				t.Fatal(err)
			}
			for range 2 { // Again changes nothing.
				if err := r.rec.Rehome(context.Background(), common, repo); err != nil {
					t.Fatal(err)
				}
			}
			now := snapshotRecord(t, r, id)
			if now.Dir != snapshot.Folder(common, id) || now.Repo != "" {
				t.Errorf("%+v", now)
			}
			if _, err := snapshot.Verify(context.Background(), now.Dir); err != nil {
				t.Error(err)
			}
			// A copy that was cut off stays, and is named.
			left, _ := filepath.Glob(filepath.Join(common, "herdsman", "snapshots", "*.partial-*"))
			if cut := at == "rehome:copied"; (len(left) == 1) != cut || cut && !strings.Contains(strings.Join(logged, "\n"), left[0]) {
				t.Errorf("left %v, logged %q", left, logged)
			}
		})
	}
}

// Someone can have a folder next to where the copy goes, whatever it is called.
func TestRehomeRemovesNothingItDidNotMake(t *testing.T) {
	r := newRig(t, rigOptions{})
	repo, tree := dirtyWorktree(t)
	other, _ := dirtyWorktree(t)
	id, common := snapshotOf(t, r, "t1", tree), filepath.Join(other, ".git")
	var mine []string
	for _, name := range []string{".partial", ".partial-1"} {
		mine = append(mine, filepath.Join(snapshot.Folder(common, id)+name, "mine"))
		write(t, mine[len(mine)-1], "mine")
	}
	if err := r.rec.Rehome(t.Context(), common, repo); err != nil {
		t.Fatal(err)
	}
	for _, file := range mine {
		if read(t, file) != "mine" {
			t.Errorf("%s is gone", file)
		}
	}
	if left, _ := filepath.Glob(filepath.Join(common, "herdsman", "snapshots", "*")); len(left) != 3 {
		t.Errorf("left %v", left)
	}
}

// Links out of the tree go with the tree, and then nothing leads to the snapshot.
func TestRehomeKeepsASnapshotThatALinkLeadsTo(t *testing.T) {
	for _, linked := range []string{"all snapshots", "this snapshot"} {
		t.Run(linked, func(t *testing.T) {
			r := newRig(t, rigOptions{})
			repo, tree := dirtyWorktree(t)
			other, _ := dirtyWorktree(t)
			id, common := snapshotOf(t, r, "t1", tree), filepath.Join(other, ".git")
			at := snapshotRecord(t, r, id).Dir
			if linked == "all snapshots" {
				at = filepath.Dir(at)
			}
			outside := filepath.Join(t.TempDir(), "outside")
			if err := errors.Join(os.Rename(at, outside), os.Symlink(outside, at)); err != nil {
				t.Fatal(err)
			}
			if err := r.rec.Rehome(t.Context(), common, repo); err != nil {
				t.Fatal(err)
			}
			if err := errors.Join(os.RemoveAll(repo), os.RemoveAll(outside)); err != nil {
				t.Fatal(err)
			}
			now := snapshotRecord(t, r, id)
			if _, err := snapshot.Verify(t.Context(), now.Dir); err != nil || now.Dir != snapshot.Folder(common, id) {
				t.Errorf("%+v %v", now, err)
			}
		})
	}
}

func TestRehomeRefusesWhatItCannotKeep(t *testing.T) {
	r := newRig(t, rigOptions{})
	repo, tree := dirtyWorktree(t)
	other, _ := dirtyWorktree(t)
	common := filepath.Join(other, ".git")
	id := snapshotOf(t, r, "t1", tree)
	from := snapshotRecord(t, r, id).Dir

	// What a clean keeps for it is in the same repository.
	kept := snapshot.KeptGitDirs(filepath.Join(repo, ".git"), "t1", id)
	if err := (snapshot.Owner{Snapshot: id, Folder: from}).Claim(kept); err != nil {
		t.Fatal(err)
	}
	if err := r.rec.Rehome(context.Background(), common, repo); err == nil || !strings.Contains(err.Error(), "what a clean kept for it") || !strings.Contains(err.Error(), "restore it with herdsman undo "+id) {
		t.Error(err)
	}
	if err := os.RemoveAll(kept); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(snapshot.Folder(common, id), "other"), "other")
	if err := r.rec.Rehome(context.Background(), common, repo); err == nil || !strings.Contains(err.Error(), "not a copy") {
		t.Error(err)
	}
	if now := snapshotRecord(t, r, id); now.Dir != from {
		t.Errorf("%+v", now)
	}
	// One that is elsewhere, or lost already, stops nothing.
	if err := r.rec.Rehome(context.Background(), common, tree); err != nil {
		t.Error(err)
	}
	if err := os.RemoveAll(from); err != nil {
		t.Fatal(err)
	}
	if err := r.rec.Rehome(context.Background(), common, repo); err != nil {
		t.Error(err)
	}
}

// What is missing in the tree is gone, because the tree is there to look at.
func TestRehomeGoesOnWithoutWhatIsMissing(t *testing.T) {
	for _, gone := range []func(dir string) string{func(dir string) string { return dir }, filepath.Dir, func(dir string) string { return filepath.Dir(filepath.Dir(dir)) }} {
		r := newRig(t, rigOptions{})
		repo, tree := dirtyWorktree(t)
		other, _ := dirtyWorktree(t)
		dir := snapshotRecord(t, r, snapshotOf(t, r, "t1", tree)).Dir
		if err := os.RemoveAll(gone(dir)); err != nil {
			t.Fatal(err)
		}
		if err := r.rec.Rehome(context.Background(), filepath.Join(other, ".git"), repo); err != nil {
			t.Errorf("without %s: %v", gone(dir), err)
		}
	}
}

// A link in the tree can lead to a volume that is not connected. It stops only
// the clean of that tree.
func TestRehomeOfASnapshotOutOfReach(t *testing.T) {
	r := newRig(t, rigOptions{})
	repo, tree := dirtyWorktree(t)
	other, _ := dirtyWorktree(t)
	id, common := snapshotOf(t, r, "t1", tree), filepath.Join(other, ".git")
	from := snapshotRecord(t, r, id).Dir
	// Its folder is on a volume that is not connected.
	store, volume := filepath.Dir(filepath.Dir(from)), filepath.Join(t.TempDir(), "volume")
	if err := errors.Join(os.Rename(store, volume), os.Symlink(volume, store), os.Rename(volume, volume+"-gone")); err != nil {
		t.Fatal(err)
	}
	if err := r.rec.Rehome(context.Background(), common, other); err != nil {
		t.Errorf("the clean of another tree: %v", err)
	}
	if err := r.rec.Rehome(context.Background(), common, repo); err == nil || !strings.Contains(err.Error(), id) || !strings.Contains(err.Error(), "connect the volume") {
		t.Errorf("the clean of its own tree: %v", err)
	}
	// The place that a volume is connected at stays when it is not.
	if err := os.Mkdir(volume, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := r.rec.Rehome(context.Background(), common, repo); err == nil || !strings.Contains(err.Error(), "connect the volume") {
		t.Errorf("with an empty folder at the end of the link: %v", err)
	}
	if err := os.Remove(volume); err != nil {
		t.Fatal(err)
	}
	if now := snapshotRecord(t, r, id); now.Dir != from {
		t.Errorf("%+v", now)
	}
	if err := os.Rename(volume+"-gone", volume); err != nil {
		t.Fatal(err)
	}
	if err := r.rec.Rehome(context.Background(), common, store); err != nil {
		t.Fatal(err)
	}
	if now := snapshotRecord(t, r, id); now.Dir != snapshot.Folder(common, id) {
		t.Errorf("once it is there: %+v", now)
	}
}

// The export follows a snapshot to where it is kept now, and the import needs
// neither the old folder nor the new one.
func TestExportOfARehomedSnapshot(t *testing.T) {
	r := newRig(t, rigOptions{})
	repo, tree := dirtyWorktree(t)
	other, _ := dirtyWorktree(t)
	id, common := snapshotOf(t, r, "t1", tree), filepath.Join(other, ".git")
	if err := r.rec.Rehome(context.Background(), common, repo); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(os.RemoveAll(tree), os.RemoveAll(repo)); err != nil {
		t.Fatal(err)
	}
	dest, state := filepath.Join(t.TempDir(), "export"), filepath.Join(t.TempDir(), "imported")
	if _, err := r.rec.Export(context.Background(), dest); err != nil {
		t.Fatal(err)
	}
	if lost, err := ops.ExportLost(dest); err != nil || len(lost) != 0 {
		t.Fatalf("lost %v, %v", lost, err)
	}
	if err := errors.Join(os.RemoveAll(other), ops.Import(context.Background(), dest, state)); err != nil {
		t.Fatal(err)
	}
	imported := openRig(t, state, rigOptions{})
	if rec := snapshotRecord(t, imported, id); rec.Repo != "" || !strings.HasPrefix(rec.Dir, state) {
		t.Errorf("%+v", rec)
	}
	if _, err := imported.rec.Undo(context.Background(), ops.UndoRequest{Snapshot: id, Target: tree}); err != nil {
		t.Fatal(err)
	}
	assertRestored(t, tree)
}
