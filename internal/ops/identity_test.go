package ops_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/ops"
	"github.com/arafathusayn/herdsman/internal/snapshot"
)

// Two folders can be exchanged. Each is a whole snapshot, and not the one that
// was asked for.
func TestNothingUsesAnotherSnapshotThanTheOneNamed(t *testing.T) {
	r := newRig(t, rigOptions{})
	ctx := t.Context()
	repo, tree := dirtyWorktree(t)
	one, two := snapshotOf(t, r, "one", tree), snapshotOf(t, r, "two", tree)
	from, to := snapshotRecord(t, r, one).Dir, snapshotRecord(t, r, two).Dir
	exchange := func(from, to string) {
		t.Helper()
		mustNot(t, os.Rename(from, from+"-old"), os.Rename(to, from), os.Rename(from+"-old", to))
	}
	refused := func(what string, err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), one) || !strings.Contains(err.Error(), two) {
			t.Errorf("%s: %v does not name both", what, err)
		}
	}
	good := filepath.Join(t.TempDir(), "good")
	_, err := r.rec.Export(ctx, good)
	mustNot(t, err)
	exchange(filepath.Join(good, "snapshots", one), filepath.Join(good, "snapshots", two))
	state := filepath.Join(t.TempDir(), "imported")
	refused("import", ops.Import(ctx, good, state))
	if _, err := os.Lstat(state); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the import made a state: %v", err)
	}

	exchange(from, to)
	bad, target := filepath.Join(t.TempDir(), "bad"), filepath.Join(t.TempDir(), "target")
	_, err = r.rec.Export(ctx, bad)
	refused("export", err)
	_, err = r.rec.Undo(ctx, ops.UndoRequest{Snapshot: one, Target: target})
	refused("undo", err)
	other, _ := dirtyWorktree(t)
	refused("rehome", r.rec.Rehome(ctx, filepath.Join(other, ".git"), repo))
	for _, path := range []string{bad, target, snapshot.Folder(filepath.Join(other, ".git"), one)} {
		if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s was made: %v", path, err)
		}
	}
}
