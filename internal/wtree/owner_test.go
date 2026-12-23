package wtree

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/gitrefs"
)

// A record that names its tree is asked before one that only has a path and a
// branch, in whatever order they are, and one tree is never two tasks'.
func TestOneWorktreeIsNeverTwoTasks(t *testing.T) {
	root := t.TempDir()
	gitDir, link := filepath.Join(root, "admin"), filepath.Join(root, "link")
	if err := os.Mkdir(gitDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(root, link); err != nil {
		t.Fatal(err)
	}
	tree, err := gitrefs.IdentityOf(gitDir)
	if err != nil {
		t.Fatal(err)
	}
	path, after := filepath.Join(root, "foo"), time.Now().Add(time.Second)
	known := func(task, at string) Worktree {
		return Worktree{Task: task, Branch: "b", Path: at, CreatedAt: after, Tree: tree}
	}
	earlier := func(task, at string) Worktree {
		return Worktree{Task: task, Branch: "b", Path: at, CreatedAt: after}
	}
	for name, test := range map[string]struct {
		recorded []Worktree
		task     string // Empty when the worktree is in doubt.
	}{
		"the earlier record comes last":  {[]Worktree{known("alpha", "/elsewhere"), earlier("zulu", path)}, "alpha"},
		"the earlier record comes first": {[]Worktree{earlier("alpha", path), known("zulu", "/elsewhere")}, "zulu"},
		"two earlier records":            {[]Worktree{earlier("alpha", path), earlier("zulu", filepath.Join(link, "foo"))}, ""},
		"two records that name it":       {[]Worktree{known("alpha", "/elsewhere"), known("zulu", path)}, ""},
		"and an earlier one":             {[]Worktree{known("alpha", "/elsewhere"), earlier("mike", path), known("zulu", "/other")}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			rows := []Row{{Task: "foo", Branch: "b", Path: path, GitDir: gitDir}}
			claim(rows, test.recorded)
			row := rows[0]
			if test.task != "" {
				if row.Task != test.task || row.Record == nil || row.Record.Task != test.task || row.Doubt != nil {
					t.Errorf("%+v", row)
				}
				return
			}
			if row.Record != nil || row.Doubt == nil || !strings.Contains(row.Doubt.Reason, "alpha") || !strings.Contains(row.Doubt.Reason, "zulu") {
				t.Errorf("%+v %v", row, row.Doubt)
			}
		})
	}
}
