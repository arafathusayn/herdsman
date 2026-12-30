package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/gitrefs/oldgittest"
	"github.com/arafathusayn/herdsman/internal/ops"
	"github.com/arafathusayn/herdsman/internal/project"
)

// A folder deep in a task's worktree names the task, on a branch or on none.
func TestTheTaskOfAFolderWithAnOlderGit(t *testing.T) {
	repo, _ := taskRepo(t)
	one, two := filepath.Join(filepath.Dir(repo), "one"), filepath.Join(filepath.Dir(repo), "two")
	fixtureGit(t, repo, "worktree", "add", "-q", "-b", "feat/one", one)
	fixtureGit(t, repo, "worktree", "add", "-q", "--detach", two)
	oldgittest.List(t, repo, map[string]string{one: "", two: ""})
	for tree, want := range map[string]string{one: "one", two: "two", repo: ""} {
		inside := filepath.Join(tree, "a", "b")
		if err := os.MkdirAll(inside, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, folder := range []string{tree, inside} {
			if task, ok, err := taskAt(folder); err != nil || task != want || ok != (want != "") {
				t.Errorf("%s: %q %v %v, want %q", folder, task, ok, err, want)
			}
		}
	}
}

// The delete of a task's record is refused while its worktree is there, and
// also when the list does not say where the worktrees are.
func TestADeleteWithAnOlderGitRefusesALiveWorktree(t *testing.T) {
	for name, c := range map[string]struct{ one, other, want string }{
		"relative":   {"", "", "still has a worktree at "},
		"two places": {"tree", "tree", "cannot look for worktrees"},
	} {
		t.Run(name, func(t *testing.T) {
			repo, _ := taskRepo(t)
			tree, other := filepath.Join(filepath.Dir(repo), "one"), filepath.Join(filepath.Dir(repo), "other")
			fixtureGit(t, repo, "worktree", "add", "-q", "--detach", tree)
			fixtureGit(t, repo, "worktree", "add", "-q", "--detach", other)
			h := newHarness(t)
			store := project.New(h.d.acctDB, h.d.ops)
			p, err := store.CreateProject(project.ProjectInput{Name: "orchard", Repos: []project.Repo{{Name: "repo", Path: repo}}})
			if err != nil {
				t.Fatal(err)
			}
			task, err := store.CreateTask(project.TaskInput{ProjectID: p.ID, Title: "One", Slug: "one"})
			if err != nil {
				t.Fatal(err)
			}
			oldgittest.List(t, repo, map[string]string{tree: c.one, other: c.other})
			err = refuseLiveWorktrees(store, task)
			if !errors.Is(err, project.ErrRefused) || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("%v, want %q", err, c.want)
			}
			if c.one == "" && !strings.Contains(err.Error(), " "+tree+";") {
				t.Errorf("%v does not name %s", err, tree)
			}
		})
	}
}

func TestTheTreeProbeReadsTheListOfAnOlderGit(t *testing.T) {
	repo, environ := taskRepo(t)
	path, other := filepath.Join(filepath.Dir(repo), "tree"), filepath.Join(filepath.Dir(repo), "other")
	fixtureGit(t, repo, "worktree", "add", "-q", "-b", "feat/t", path)
	fixtureGit(t, repo, "worktree", "add", "-q", "--detach", other)
	r, err := (&WorktreeService{}).forCaller(environ).open(context.Background(), repo)
	if err != nil {
		t.Fatal(err)
	}
	defer r.close()
	probe := func(branch string) (ops.Verdict, error) {
		got, _, err := probeTree(context.Background(), r, treeSpec{Main: r.main, Task: "t", Branch: branch, Path: path}, "")
		return got, err
	}
	oldgittest.List(t, repo, map[string]string{path: "", other: ""})
	for branch, want := range map[string]ops.Verdict{"feat/t": ops.Matches, "feat/other": ops.Different} {
		if got, err := probe(branch); err != nil || got != want {
			t.Errorf("%s: %v %v, want %v", branch, got, err, want)
		}
	}
	oldgittest.List(t, repo, map[string]string{path: "tree", other: "tree"})
	if got, err := probe("feat/t"); err == nil || got != ops.Unknown {
		t.Errorf("two places: %v %v", got, err)
	}
}
