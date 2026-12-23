package ops_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
			r = openRig(t, r.state, rigOptions{})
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
			if left, _ := filepath.Glob(filepath.Join(common, "herdsman", "snapshots", "*")); len(left) != 1 {
				t.Errorf("left %v", left)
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
