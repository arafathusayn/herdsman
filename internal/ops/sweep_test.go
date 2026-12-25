package ops_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/ops"
	"github.com/arafathusayn/herdsman/internal/snapshot"
)

const snapshotRefs = "refs/herdsman/snapshot"

func refsOf(t *testing.T, repo string) string {
	t.Helper()
	return git(t, repo, "for-each-ref", "--format=%(refname)", snapshotRefs)
}

// The row is what a later sweep finds the ref by, so it stays while the ref
// does.
func TestSweepKeepsASnapshotWhoseRefCannotBeDeleted(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	r := newRig(t, rigOptions{retention: ops.Retention{Undo: time.Hour}, now: func() time.Time { return now }})
	repo, tree := dirtyWorktree(t)
	stuck := snapshotOf(t, r, "t1", tree)
	other := snapshotOf(t, r, "t2", tree)
	kept := snapshot.KeptGitDirs(filepath.Join(repo, ".git"), "t1", stuck)
	if err := (snapshot.Owner{Snapshot: stuck, Folder: snapshotRecord(t, r, stuck).Dir, Repositories: []string{"git"}}).Claim(kept); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(kept, "git", "HEAD"), "")
	now = now.Add(3 * time.Hour)
	lock := filepath.Join(repo, ".git", snapshotRefs, "t1", stuck+".lock")
	write(t, lock, "")
	pruned, err := r.rec.Sweep(context.Background())
	if err == nil || !slices.Equal(pruned, []string{other}) {
		t.Fatalf("pruned %v, %v; want %s and an error", pruned, err, other)
	}
	if _, err := os.Stat(snapshotRecord(t, r, stuck).Dir); err != nil {
		t.Errorf("the snapshot lost its files: %v", err)
	}
	if _, err := os.Stat(filepath.Join(kept, "git", "HEAD")); err != nil {
		t.Errorf("the snapshot lost what is kept for it: %v", err)
	}
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	if pruned, err := r.rec.Sweep(context.Background()); err != nil || !slices.Equal(pruned, []string{stuck}) {
		t.Fatalf("the next sweep: %v, %v", pruned, err)
	}
	if refs := refsOf(t, repo); refs != "" {
		t.Errorf("refs left behind: %s", refs)
	}
}

func TestSweepPrunesASnapshotWhoseRepositoryIsGone(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	r := newRig(t, rigOptions{retention: ops.Retention{Undo: time.Hour}, now: func() time.Time { return now }})
	repo, tree := dirtyWorktree(t)
	id := snapshotOf(t, r, "t1", tree)
	now = now.Add(3 * time.Hour)
	if err := os.RemoveAll(repo); err != nil {
		t.Fatal(err)
	}
	if pruned, err := r.rec.Sweep(context.Background()); err != nil || !slices.Equal(pruned, []string{id}) {
		t.Fatalf("pruned %v, %v", pruned, err)
	}
}

// interrupted is a snapshot whose process ended during its step, and an
// operation that must not go on without it.
func interrupted(t *testing.T, r *rig, tree string) *ops.Operation {
	t.Helper()
	op, err := r.eng.Submit(context.Background(), ops.Spec{Kind: "snapshot", Plan: "snapshot t1", Steps: []ops.StepSpec{
		ops.SnapshotStep(ops.SnapshotRequest{Task: "t1", Worktree: tree}), {Name: "remove", Effect: "remove", Key: "remove"}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.eng.MarkIntendedForTest(op.ID, 0); err != nil {
		t.Fatal(err)
	}
	return op
}

// removal is a destructive step that counts how often it ran.
type removal struct{ ran *int }

func (e removal) Apply(context.Context, ops.Step) error { *e.ran++; return nil }
func (removal) Probe(context.Context, ops.Step) (ops.Verdict, string, error) {
	return ops.Absent, "", nil
}

// A process can end between the end of a snapshot and its record. What it saved
// may be nowhere else by then, so another attempt neither removes it nor takes
// a snapshot of what the tree has become.
func TestAnInterruptedSnapshotIsKept(t *testing.T) {
	for _, folder := range []string{"whole", "gone"} {
		t.Run(folder, func(t *testing.T) {
			ran := 0
			r := newRig(t, rigOptions{extra: map[string]ops.Effect{"remove": removal{&ran}}})
			repo, tree := dirtyWorktree(t)
			op := interrupted(t, r, tree)
			dest := filepath.Join(repo, ".git", "herdsman", "snapshots", op.ID)
			write(t, filepath.Join(tree, "a.txt"), "only the first attempt saw this\n")
			m, err := snapshot.Take(context.Background(), snapshot.Options{Task: "t1", Op: op.ID, Worktree: tree, Dest: dest})
			if err != nil {
				t.Fatal(err)
			}
			if folder == "gone" {
				if err := os.RemoveAll(dest); err != nil {
					t.Fatal(err)
				}
			}
			write(t, filepath.Join(tree, "a.txt"), "changed since\n")
			if err := r.eng.Recover(context.Background()); err != nil {
				t.Fatal(err)
			}
			got, err := r.eng.Get(op.ID)
			if err != nil || got.State == ops.OpDone || got.State == ops.OpRunning || ran != 0 {
				t.Fatalf("state %+v, %v; the next step ran %d times", got, err, ran)
			}
			if !strings.Contains(got.Reason, "git branch") || !strings.Contains(got.Reason, m.SnapshotRef) {
				t.Errorf("the reason does not say how to save it: %s", got.Reason)
			}
			if tip := git(t, repo, "rev-parse", m.SnapshotRef); tip != m.SnapshotCommit {
				t.Errorf("the ref moved from %s to %s", m.SnapshotCommit, tip)
			}
			if _, err := snapshot.Verify(context.Background(), dest); folder == "whole" && err != nil {
				t.Errorf("the folder is damaged: %v", err)
			}
		})
	}
}

// A name of a snapshot that leads to another ref is not one that a snapshot
// made. Nothing is written or deleted through it.
func TestASymbolicSnapshotRefMovesNoBranch(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	for _, target := range []string{"refs/heads/keep", "refs/heads/none"} {
		t.Run(filepath.Base(target), func(t *testing.T) {
			ran := 0
			r := newRig(t, rigOptions{retention: ops.Retention{Undo: time.Hour}, now: func() time.Time { return now }, extra: map[string]ops.Effect{"remove": removal{&ran}}})
			repo, tree := dirtyWorktree(t)
			git(t, repo, "branch", "keep", "HEAD")
			heads := git(t, repo, "for-each-ref", "refs/heads")
			op := interrupted(t, r, tree)
			git(t, repo, "symbolic-ref", snapshotRefs+"/t1/"+op.ID, target)
			if err := r.eng.Recover(context.Background()); err != nil {
				t.Fatal(err)
			}
			if got, err := r.eng.Get(op.ID); err != nil || got.State == ops.OpDone || ran != 0 {
				t.Errorf("a snapshot was taken through the ref: %+v, %v, %d", got, err, ran)
			}

			id := snapshotOf(t, r, "t2", tree)
			ref := snapshotRefs + "/t2/" + id
			git(t, repo, "symbolic-ref", ref, target)
			now = now.Add(3 * time.Hour)
			if pruned, err := r.rec.Sweep(context.Background()); err == nil || len(pruned) != 0 || !strings.Contains(err.Error(), "symbolic") {
				t.Errorf("pruned %v, %v", pruned, err)
			}
			if got := git(t, repo, "symbolic-ref", ref); got != target {
				t.Errorf("the ref leads to %s", got)
			}
			if got := git(t, repo, "for-each-ref", "refs/heads"); got != heads {
				t.Errorf("the branches changed from\n%s\nto\n%s", heads, got)
			}
		})
	}
}

// The fetch of an undo would move the branch, and a prune delete it.
func TestAnUndoAndAPruneFollowNoSymbolicRef(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	r := newRig(t, rigOptions{retention: ops.Retention{Undo: time.Hour}, now: func() time.Time { return now }})
	repo, tree := dirtyWorktree(t)
	git(t, repo, "branch", "keep", "HEAD")
	heads := git(t, repo, "for-each-ref", "refs/heads")
	id := snapshotOf(t, r, "t1", tree)
	ref := snapshotRefs + "/t1/" + id
	commit := git(t, repo, "rev-parse", ref)
	git(t, repo, "symbolic-ref", ref, "refs/heads/keep")
	if _, err := r.rec.Undo(context.Background(), ops.UndoRequest{Snapshot: id, Target: filepath.Join(t.TempDir(), "back")}); err == nil || !strings.Contains(err.Error(), "symbolic") {
		t.Errorf("undo: %v", err)
	}
	// So do the refs of the work that a restored tree made room for.
	git(t, repo, "update-ref", "--no-deref", ref, commit)
	git(t, repo, "symbolic-ref", ref+"-work-"+commit, "refs/heads/keep")
	now = now.Add(3 * time.Hour)
	if pruned, err := r.rec.Sweep(context.Background()); err == nil || len(pruned) != 0 || !strings.Contains(err.Error(), "symbolic") {
		t.Errorf("pruned %v, %v", pruned, err)
	}
	if got := git(t, repo, "for-each-ref", "refs/heads"); got != heads {
		t.Errorf("the branches changed from\n%s\nto\n%s", heads, got)
	}
}

// The ref for the work of a replaced record has a name that can be known before.
func TestAnUndoKeepsWorkThroughNoSymbolicRef(t *testing.T) {
	r := newRig(t, rigOptions{})
	repo, tree := dirtyWorktree(t)
	git(t, tree, "switch", "-q", "--detach")
	id := snapshotOf(t, r, "t1", tree)
	git(t, tree, "commit", "-q", "-m", "after the snapshot")
	made := exec.Command("git", "commit-tree", git(t, tree, "write-tree"), "-p", "HEAD", "-m", "herdsman: what the replaced worktree had staged")
	made.Dir = tree
	made.Env = append(os.Environ(), "GIT_AUTHOR_NAME=herdsman", "GIT_AUTHOR_EMAIL=herdsman@localhost", "GIT_AUTHOR_DATE=@1 +0000",
		"GIT_COMMITTER_NAME=herdsman", "GIT_COMMITTER_EMAIL=herdsman@localhost", "GIT_COMMITTER_DATE=@1 +0000")
	work, err := made.Output()
	if err != nil {
		t.Fatal(err)
	}
	ref := snapshotRefs + "/t1/" + id + "-work-" + strings.TrimSpace(string(work))
	git(t, repo, "branch", "keep")
	at := git(t, repo, "rev-parse", "keep")
	git(t, repo, "symbolic-ref", ref, "refs/heads/keep")
	if err := os.Rename(tree, tree+"-aside"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.rec.Undo(context.Background(), ops.UndoRequest{Snapshot: id}); err == nil || !strings.Contains(err.Error(), "symbolic") {
		t.Errorf("%v", err)
	}
	if got := git(t, repo, "rev-parse", "keep"); got != at {
		t.Errorf("the branch moved from %s to %s", at, got)
	}
	git(t, repo, "symbolic-ref", "--delete", ref)
	if _, err := r.rec.Undo(context.Background(), ops.UndoRequest{Snapshot: id}); err != nil {
		t.Fatal(err)
	}
	if got := git(t, repo, "rev-parse", ref); got != strings.TrimSpace(string(work)) {
		t.Errorf("the work is at %s", got)
	}
}

// Somebody else's commit under the name stays, and so does the record.
func TestSweepKeepsARefThatMoved(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	r := newRig(t, rigOptions{retention: ops.Retention{Undo: time.Hour}, now: func() time.Time { return now }})
	repo, tree := dirtyWorktree(t)
	id := snapshotOf(t, r, "t1", tree)
	ref := snapshotRefs + "/t1/" + id
	git(t, repo, "update-ref", ref, "HEAD")
	now = now.Add(3 * time.Hour)
	if pruned, err := r.rec.Sweep(context.Background()); err == nil || len(pruned) != 0 {
		t.Errorf("pruned %v, %v", pruned, err)
	}
	if git(t, repo, "rev-parse", ref) != git(t, repo, "rev-parse", "HEAD") {
		t.Error("the ref is gone")
	}
}

// An answer of git that does not say whether the ref is there is no permission
// to drop its record.
func TestSweepKeepsASnapshotWhoseRefCannotBeRead(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	r := newRig(t, rigOptions{retention: ops.Retention{Undo: time.Hour}, now: func() time.Time { return now }})
	repo, tree := dirtyWorktree(t)
	id := snapshotOf(t, r, "t1", tree)
	config := filepath.Join(repo, ".git", "config")
	whole := read(t, config)
	write(t, config, "[broken")
	now = now.Add(3 * time.Hour)
	if pruned, err := r.rec.Sweep(context.Background()); err == nil || len(pruned) != 0 {
		t.Errorf("pruned %v, %v", pruned, err)
	}
	write(t, config, whole)
	if pruned, err := r.rec.Sweep(context.Background()); err != nil || !slices.Equal(pruned, []string{id}) {
		t.Errorf("once git answers: pruned %v, %v", pruned, err)
	}
}
