package ops_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/ops"
	"github.com/arafathusayn/herdsman/internal/snapshot"
)

func undos(t *testing.T, r *rig) (list []*ops.Operation) {
	t.Helper()
	all, err := r.eng.List()
	if err != nil {
		t.Fatal(err)
	}
	for _, op := range all {
		if op.Kind == ops.KindUndo {
			list = append(list, op)
		}
	}
	return list
}

func undo(t *testing.T, r *rig, id, target string) *ops.UndoResult {
	t.Helper()
	res, err := r.rec.Undo(soon(t), ops.UndoRequest{Snapshot: id, Target: target})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// wantRepeat checks that an undo without a target is refused, that it names the
// earlier one, and that it left nothing behind.
func wantRepeat(t *testing.T, r *rig, id string, earlier *ops.UndoResult) string {
	t.Helper()
	before := len(undos(t, r))
	_, err := r.rec.Undo(soon(t), ops.UndoRequest{Snapshot: id})
	if err == nil {
		t.Fatal("the snapshot was restored again")
	}
	for _, part := range []string{id, earlier.Op.ID, earlier.Target, "herdsman undo " + id + " --to <new path>"} {
		if !strings.Contains(err.Error(), part) {
			t.Errorf("%q does not name %q", err, part)
		}
	}
	if after := len(undos(t, r)); after != before {
		t.Errorf("the refused undo was journaled: %d operations, then %d", before, after)
	}
	if held, err := r.eng.HeldLocks(); err != nil || len(held) != 0 {
		t.Errorf("locks: %v, %v", held, err)
	}
	return err.Error()
}

func TestASecondUndoNamesTheFirstAndTakesNoLock(t *testing.T) {
	r := newRig(t, rigOptions{})
	repo, tree := dirtyWorktree(t)
	id := snapshotOf(t, r, "t1", tree)
	removeWorktree(t, repo, tree)
	first := undo(t, r, id, "")
	wantRepeat(t, r, id, first)
	target := filepath.Join(t.TempDir(), "copy")
	if res := undo(t, r, id, target); res.Target != target {
		t.Fatalf("%+v", res)
	}
	// The one that brought the original back counts, and not the newest.
	wantRepeat(t, r, id, first)
}

func TestASecondUndoAfterTheTreeIsGoneNamesTheFirst(t *testing.T) {
	r := newRig(t, rigOptions{})
	repo, tree := dirtyWorktree(t)
	id := snapshotOf(t, r, "t1", tree)
	removeWorktree(t, repo, tree)
	first := undo(t, r, id, "")
	if err := os.RemoveAll(tree); err != nil {
		t.Fatal(err)
	}
	wantRepeat(t, r, id, first)
	git(t, repo, "worktree", "prune")
	if res := undo(t, r, id, tree); !res.Original {
		t.Fatalf("%+v", res)
	}
	assertRestored(t, tree)
}

func TestASecondUndoBesideTheOriginalNamesTheFirst(t *testing.T) {
	r := newRig(t, rigOptions{})
	_, tree := dirtyWorktree(t)
	id := snapshotOf(t, r, "t1", tree)
	first := undo(t, r, id, "")
	if first.Original {
		t.Fatalf("%+v", first)
	}
	if text := wantRepeat(t, r, id, first); !strings.Contains(text, tree+" is taken") {
		t.Errorf("%q does not say why the original path is not used", text)
	}
}

// A copy somewhere else does not bring the original back.
func TestACopyElsewhereDoesNotKeepTheOriginalFromComingBack(t *testing.T) {
	r := newRig(t, rigOptions{})
	repo, tree := dirtyWorktree(t)
	id := snapshotOf(t, r, "t1", tree)
	copied := undo(t, r, id, filepath.Join(t.TempDir(), "copy"))
	text := wantRepeat(t, r, id, copied) // The tree still stands.
	if strings.Contains(text, "back") {
		t.Errorf("%q says that the original is back", text)
	}
	git(t, repo, "worktree", "remove", "--force", tree)
	if err := os.RemoveAll(copied.Target); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "worktree", "prune")
	res := undo(t, r, id, "")
	if !res.Original {
		t.Fatalf("%+v", res)
	}
	assertRestored(t, tree)
	wantRepeat(t, r, id, res)
}

func TestAnUndoThatFailedIsNotAnEarlierOne(t *testing.T) {
	r := newRig(t, rigOptions{})
	repo, tree := dirtyWorktree(t)
	head := git(t, tree, "rev-parse", "HEAD")
	id := snapshotOf(t, r, "t1", tree)
	git(t, repo, "worktree", "remove", "--force", tree)
	git(t, repo, "commit", "-q", "--allow-empty", "-m", "second")
	git(t, repo, "branch", "-f", "feat/x", "main")
	if _, err := r.rec.Undo(soon(t), ops.UndoRequest{Snapshot: id}); err == nil {
		t.Fatal("it restored onto a branch that moved")
	}
	git(t, repo, "branch", "-f", "feat/x", head)
	if res := undo(t, r, id, ""); !res.Original {
		t.Fatalf("%+v", res)
	}
}

// A person ends a conflict with "done" to free the task, so that says nothing
// about whether the tree is there.
func TestAnUndoThatAPersonEndedIsNotAnEarlierOne(t *testing.T) {
	var repo, tree string
	armed := false
	r := newRig(t, rigOptions{fault: func(p string) {
		if armed && p == "step:0:intended" {
			armed = false
			write(t, filepath.Join(tree, "occupant.txt"), "someone else's work")
		}
	}})
	repo, tree = dirtyWorktree(t)
	id := snapshotOf(t, r, "t1", tree)
	removeWorktree(t, repo, tree)
	armed = true
	_, err := r.rec.Undo(soon(t), ops.UndoRequest{Snapshot: id})
	var opErr *ops.OperationError
	if !errors.As(err, &opErr) || opErr.Op.State != ops.OpConflict {
		t.Fatalf("err = %v", err)
	}
	if err := r.eng.Resolve(opErr.Op.ID, 0, ops.ResolveDone); err != nil {
		t.Fatal(err)
	}
	drive(t, r.eng, opErr.Op.ID, ops.OpDone)
	if res := undo(t, r, id, ""); res.Original {
		t.Fatalf("%+v", res)
	}
}

func TestUndoRefusesATakenPathBesideTheOriginalBeforeItSubmits(t *testing.T) {
	r := newRig(t, rigOptions{})
	_, tree := dirtyWorktree(t)
	id := snapshotOf(t, r, "t1", tree)
	beside := tree + ".undo-" + strings.ToLower(id[len(id)-6:])
	write(t, filepath.Join(beside, "x"), "keep me")
	_, err := r.rec.Undo(soon(t), ops.UndoRequest{Snapshot: id})
	if !errors.Is(err, snapshot.ErrTargetOccupied) || !strings.Contains(err.Error(), beside) {
		t.Errorf("err = %v", err)
	}
	if list := undos(t, r); len(list) != 0 {
		t.Errorf("operations: %+v", list)
	}
	if held, err := r.eng.HeldLocks(); err != nil || len(held) != 0 {
		t.Errorf("locks: %v, %v", held, err)
	}
	if got := read(t, filepath.Join(beside, "x")); got != "keep me" {
		t.Errorf("the occupant changed: %q", got)
	}
}

// Both undos have made every check when they wait for the task, so only the
// look inside the transaction can tell the second that the first was there.
func TestOneOfTwoUndosAtTheSameMomentIsRefused(t *testing.T) {
	for name, tc := range map[string]struct {
		stands bool // The original tree is still there.
		target string
		want   string
	}{
		"to the original path": {want: "--to <new path>"},
		"beside the original":  {stands: true, want: "--to <new path>"},
		"to one named path":    {stands: true, target: "copy", want: "holds other files"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, rigOptions{extra: map[string]ops.Effect{"ok": &scripted{}, "fx": &scripted{}}})
			repo, tree := dirtyWorktree(t)
			id := snapshotOf(t, r, "t1", tree)
			if !tc.stands {
				removeWorktree(t, repo, tree)
			}
			request := ops.UndoRequest{Snapshot: id}
			if tc.target != "" {
				request.Target = filepath.Join(t.TempDir(), tc.target)
			}
			holder := submit(t, r.eng, holding(ops.TaskLock("t1")))
			ended := make(chan error, 2)
			for range 2 {
				go func() { _, err := r.rec.Undo(soon(t), request); ended <- err }()
			}
			select {
			case err := <-ended:
				t.Fatalf("an undo did not wait: %v", err)
			case <-time.After(1500 * time.Millisecond): // Both come to the lock in this time.
			}
			drive(t, r.eng, holder.ID, ops.OpDone)
			first, second := <-ended, <-ended
			if first != nil {
				first, second = second, first
			}
			if first != nil || second == nil || !strings.Contains(second.Error(), tc.want) {
				t.Errorf("one ended with %v, the other with %v", first, second)
			}
			if list := undos(t, r); len(list) != 1 || list[0].State != ops.OpDone {
				t.Errorf("operations: %+v", list)
			}
			if held, err := r.eng.HeldLocks(); err != nil || len(held) != 0 {
				t.Errorf("locks: %v, %v", held, err)
			}
		})
	}
}
