package ops_test

import (
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/arafathusayn/herdsman/internal/gitrefs"
	"github.com/arafathusayn/herdsman/internal/ops"
)

// markOf is the mark of an unfinished undo in its tree.
func markOf(t *testing.T, undo *ops.UndoResult) string {
	t.Helper()
	gitDir, ok := gitrefs.FindGitDir(undo.Target)
	if !ok {
		t.Fatalf("no git directory at %s", undo.Target)
	}
	return filepath.Join(gitDir, ops.UndoUnfinishedName)
}

// The mark or its whole tree can go away while an undo is finished: then there
// is nothing left to drop.
func TestAMarkThatIsGoneIsNoError(t *testing.T) {
	r := newRig(t, rigOptions{})
	repo, tree := dirtyWorktree(t)
	id := snapshotOf(t, r, "t1", tree)
	removeWorktree(t, repo, tree)
	res := undo(t, r, id, "")
	mark := markOf(t, res)
	for range 300 {
		write(t, mark, res.Op.ID+"\n")
		var start, both sync.WaitGroup
		start.Add(1)
		errs := make([]error, 2)
		for i := range errs {
			both.Go(func() { start.Wait(); errs[i] = ops.FinishOneForTest(res) })
		}
		start.Done()
		both.Wait()
		for _, err := range errs {
			if err != nil {
				t.Fatal(err)
			}
		}
		if _, err := os.Lstat(mark); !os.IsNotExist(err) {
			t.Fatalf("the mark stays: %v", err)
		}
	}
	if err := os.RemoveAll(tree); err != nil {
		t.Fatal(err)
	}
	if err := ops.FinishOneForTest(res); err != nil {
		t.Fatalf("without the tree: %v", err)
	}
}

// Only a mark of this undo is dropped, and one that cannot be is an error.
func TestOnlyTheOwnMarkIsDropped(t *testing.T) {
	r := newRig(t, rigOptions{})
	repo, tree := dirtyWorktree(t)
	id := snapshotOf(t, r, "t1", tree)
	removeWorktree(t, repo, tree)
	res := undo(t, r, id, "")
	mark := markOf(t, res)
	write(t, mark, "another\n")
	if err := ops.FinishOneForTest(res); err != nil || read(t, mark) != "another\n" {
		t.Fatalf("%v", err)
	}
	write(t, mark, res.Op.ID+"\n")
	if os.Getuid() == 0 {
		return // Nothing keeps root from it.
	}
	folder := filepath.Dir(mark)
	if err := os.Chmod(folder, 0o500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(folder, 0o700)
	if err := r.rec.Finish(id); !os.IsPermission(errorsOne(err)) {
		t.Fatalf("a mark that stays: %v", err)
	}
}

// errorsOne takes the one error out of a joined one.
func errorsOne(err error) error {
	if joined, ok := err.(interface{ Unwrap() []error }); ok && len(joined.Unwrap()) == 1 {
		return joined.Unwrap()[0]
	}
	return err
}
