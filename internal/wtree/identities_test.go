package wtree

import (
	"context"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/gitrefs"
)

// Version 0.7.0-rc.4 knows two migrations and refuses a file of a later version.
// It must still open this state, and what it writes with its own statements must
// not leave the identity of one tree with the record of another.
func TestAnEarlierVersionOpensTheStateAndLeavesNoStaleIdentity(t *testing.T) {
	const (
		earlierMigrations = 2
		earlierPut        = `INSERT INTO worktrees (task, branch, path, created_at) VALUES (?, ?, ?, ?)
		ON CONFLICT(task) DO UPDATE SET branch = excluded.branch, path = excluded.path`
		earlierDelete = `DELETE FROM worktrees WHERE task = ?`
	)
	ctx := context.Background()
	st, common := openState(t)
	tree := gitrefs.Identity{GitDir: "/r/.git/worktrees/a", GitDirID: "7:8", Made: "2026-12-01T10:00:00Z"}
	recorded := Worktree{Task: "a", Branch: "feat/a", Path: "/a", Tree: tree}
	known := func() gitrefs.Identity {
		t.Helper()
		rows, err := st.Worktrees(ctx)
		if err != nil || len(rows) != 1 {
			t.Fatalf("%+v %v", rows, err)
		}
		return rows[0].Tree
	}
	for name, write := range map[string]func() error{
		"another tree": func() error { _, err := st.db.Exec(earlierPut, "a", "feat/b", "/b", 5); return err },
		"another tree at the same path": func() error {
			_, err := st.db.Exec(earlierPut, "a", "feat/a", "/a", 5)
			return err
		},
		"a record made anew": func() error {
			if _, err := st.db.Exec(earlierDelete, "a"); err != nil {
				return err
			}
			_, err := st.db.Exec(earlierPut, "a", "feat/a", "/a", 5)
			return err
		},
	} {
		if err := st.PutWorktree(ctx, recorded); err != nil {
			t.Fatal(err)
		}
		if got := known(); got != tree {
			t.Fatalf("%+v was stored as %+v", tree, got)
		}
		if err := migrate(ctx, st.db, migrations[:earlierMigrations]); err != nil {
			t.Fatalf("an earlier version refuses the state: %v", err)
		}
		if err := write(); err != nil {
			t.Fatal(err)
		}
		if got := known(); got != (gitrefs.Identity{}) {
			t.Errorf("%s has the identity of the first one: %+v", name, got)
		}
	}
	if version, err := st.SchemaVersion(ctx); err != nil || version != earlierMigrations {
		t.Errorf("version %d %v", version, err)
	}
	st.Close()
	if again, err := OpenState(common); err != nil {
		t.Error(err)
	} else {
		again.Close()
	}
}

// An identity is added only to the record it was read for, and never replaces
// one that is there.
func TestIdentifyWorktreeAddsOnlyWhatIsMissing(t *testing.T) {
	ctx := context.Background()
	st, _ := openState(t)
	first, second := gitrefs.Identity{GitDir: "/1", GitDirID: "1"}, gitrefs.Identity{GitDir: "/2", GitDirID: "2"}
	if err := st.PutWorktree(ctx, Worktree{Task: "a", Branch: "feat/a", Path: "/a"}); err != nil {
		t.Fatal(err)
	}
	rows, err := st.Worktrees(ctx)
	if err != nil {
		t.Fatal(err)
	}
	made := rows[0].CreatedAt
	for _, step := range []struct {
		record Worktree
		want   gitrefs.Identity
	}{
		{Worktree{Task: "a", Branch: "feat/a", Path: "/earlier", CreatedAt: made, Tree: first}, gitrefs.Identity{}},
		{Worktree{Task: "gone", Branch: "feat/a", Path: "/a", CreatedAt: made, Tree: first}, gitrefs.Identity{}},
		{Worktree{Task: "a", Branch: "feat/a", Path: "/a", CreatedAt: made.Add(-10 * time.Second), Tree: first}, gitrefs.Identity{}},
		{Worktree{Task: "a", Branch: "feat/a", Path: "/a", CreatedAt: made, Tree: first}, first},
		{Worktree{Task: "a", Branch: "feat/a", Path: "/a", CreatedAt: made, Tree: second}, first},
	} {
		if err := st.IdentifyWorktree(ctx, step.record); err != nil {
			t.Fatal(err)
		}
		if rows, err := st.Worktrees(ctx); err != nil || len(rows) != 1 || rows[0].Tree != step.want {
			t.Errorf("after %+v: %+v %v", step.record, rows, err)
		}
	}
}

// What one record's tree is known by is never stored for a second record, even
// where the first one's tree stands at the second one's path.
func TestOneIdentityIsNeverStoredTwice(t *testing.T) {
	ctx := context.Background()
	st, _ := openState(t)
	tree := gitrefs.Identity{GitDir: "/1", GitDirID: "1", Made: "2026-12-01T10:00:00Z"}
	for _, record := range []Worktree{
		{Task: "a", Branch: "feat/a", Path: "/a", Tree: tree},
		{Task: "made", Branch: "feat/b", Path: "/b", Tree: tree},
		{Task: "earlier", Branch: "feat/c", Path: "/c"},
	} {
		if err := st.PutWorktree(ctx, record); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := st.Worktrees(ctx)
	if err != nil || len(rows) != 3 {
		t.Fatalf("%+v %v", rows, err)
	}
	rows[1].Tree = tree
	if err := st.IdentifyWorktree(ctx, rows[1]); err != nil {
		t.Fatal(err)
	}
	if rows, err = st.Worktrees(ctx); err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if (row.Tree.GitDirID != "") != (row.Task == "a") {
			t.Errorf("%+v", row)
		}
	}
	// The record it belongs to can still be written again.
	if err := st.PutWorktree(ctx, Worktree{Task: "a", Branch: "feat/a", Path: "/moved", Tree: tree}); err != nil {
		t.Fatal(err)
	}
	if rows, err = st.Worktrees(ctx); err != nil || rows[0].Tree != tree {
		t.Errorf("%+v %v", rows, err)
	}
}
