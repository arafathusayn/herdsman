package ops_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/gitrefs/oldgittest"
	"github.com/arafathusayn/herdsman/internal/ops"
)

// The tree that is gone had the branch, so it is free for the restored one, also
// when git lists that tree at a relative path.
func TestUndoFreesTheBranchOfAGoneTreeWithAnOlderGit(t *testing.T) {
	r := newRig(t, rigOptions{})
	repo, tree := dirtyWorktree(t)
	one, two := filepath.Join(filepath.Dir(repo), "one"), filepath.Join(filepath.Dir(repo), "two")
	git(t, repo, "worktree", "add", "-q", "--detach", one)
	git(t, repo, "worktree", "add", "-q", "--detach", two)
	id := snapshotOf(t, r, "t1", tree)
	// Where those two are does not matter: neither has the branch.
	oldgittest.List(t, repo, map[string]string{tree: "", one: "tree", two: "tree"})
	if err := os.RemoveAll(tree); err != nil {
		t.Fatal(err)
	}
	if res := undo(t, r, id, ""); res.Target != tree {
		t.Fatalf("%+v", res)
	}
	assertRestored(t, tree)
}

func TestUndoRefusesABranchWhoseTreeCanBeTwoPlaces(t *testing.T) {
	r := newRig(t, rigOptions{})
	repo, tree := dirtyWorktree(t)
	other := filepath.Join(filepath.Dir(repo), "other")
	git(t, repo, "worktree", "add", "-q", "--detach", other)
	id := snapshotOf(t, r, "t1", tree)
	oldgittest.List(t, repo, map[string]string{tree: "tree", other: "tree"})
	target := filepath.Join(filepath.Dir(repo), "copy")
	if res, err := r.rec.Undo(soon(t), ops.UndoRequest{Snapshot: id, Target: target}); err == nil || !strings.Contains(err.Error(), `relative path "tree"`) {
		t.Fatalf("%+v %v", res, err)
	}
	if _, err := os.Lstat(target); !os.IsNotExist(err) {
		t.Fatalf("the refused undo left %s: %v", target, err)
	}
}
