package wtree

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/gitrefs"
)

// newSubmoduleRig lands a tree with the submodule dep, which has one of its own
// named inner. It returns the folders the two are checked out in.
func newSubmoduleRig(t *testing.T) (r *cleanRig, dep, inner string) {
	t.Helper()
	r = newCleanRig(t)
	root := filepath.Dir(r.tree)
	origin := func(name string) string {
		path := filepath.Join(root, name)
		rigGit(t, r.main, "init", "-q", "-b", "main", path)
		write(t, filepath.Join(path, name+".txt"), "base\n")
		rigGit(t, path, "add", ".")
		rigGit(t, path, "commit", "-qm", "base")
		return path
	}
	add := []string{"-c", "protocol.file.allow=always", "submodule", "add", "-q"}
	outer := origin("dep")
	rigGit(t, outer, append(add, origin("inner"), "inner")...)
	rigGit(t, outer, "commit", "-qm", "inner")
	rigGit(t, r.tree, append(add, outer, "dep")...)
	rigGit(t, r.tree, "-c", "protocol.file.allow=always", "submodule", "update", "-q", "--init", "--recursive")
	rigGit(t, r.tree, "commit", "-qm", "dep")
	r.req.Head = rigGit(t, r.tree, "rev-parse", "HEAD")
	r.land()
	dep = filepath.Join(r.tree, "dep")
	return r, dep, filepath.Join(dep, "inner")
}

// commitAside commits in a submodule and leaves it as it was recorded.
func commitAside(t *testing.T, repo string, leave ...string) string {
	t.Helper()
	at := rigGit(t, repo, "rev-parse", "HEAD")
	rigGit(t, repo, "switch", "-q", "--detach")
	write(t, filepath.Join(repo, "work.txt"), "only here\n")
	rigGit(t, repo, "add", ".")
	rigGit(t, repo, "commit", "-qm", "work")
	tip := rigGit(t, repo, "rev-parse", "HEAD")
	rigGit(t, repo, append(leave, tip)...)
	rigGit(t, repo, "switch", "-q", "--detach", at)
	return tip
}

// The repository of a submodule goes with the worktree, and a snapshot holds
// none of it.
func TestCleanKeepsWorkThatOnlyASubmodulesRepositoryHas(t *testing.T) {
	for name, test := range map[string]struct {
		leave func(t *testing.T, r *cleanRig, dep, inner string) (tip, repo string)
		want  []string
	}{
		"a branch": {func(t *testing.T, _ *cleanRig, dep, _ string) (string, string) {
			return commitAside(t, dep, "branch", "personal"), "dep"
		}, []string{"dep", "refs/heads/personal"}},
		"a tag": {func(t *testing.T, _ *cleanRig, dep, _ string) (string, string) {
			return commitAside(t, dep, "tag", "mine"), "dep"
		}, []string{"dep", "refs/tags/mine"}},
		"a stash": {func(t *testing.T, _ *cleanRig, dep, _ string) (string, string) {
			write(t, filepath.Join(dep, "dep.txt"), "put aside\n")
			rigGit(t, dep, "stash", "-q")
			return rigGit(t, dep, "rev-parse", "refs/stash"), "dep"
		}, []string{"dep", "refs/stash"}},
		"a branch of a nested one": {func(t *testing.T, _ *cleanRig, _, inner string) (string, string) {
			return commitAside(t, inner, "branch", "deeper"), "dep/modules/inner"
		}, []string{"dep/inner", "refs/heads/deeper"}},
		"a branch of one that is no longer checked out": {func(t *testing.T, r *cleanRig, dep, _ string) (string, string) {
			tip := commitAside(t, dep, "branch", "personal")
			rigGit(t, r.tree, "submodule", "deinit", "-q", "-f", "dep")
			return tip, "dep"
		}, []string{"dep", "refs/heads/personal"}},
	} {
		t.Run(name, func(t *testing.T) {
			r, dep, inner := newSubmoduleRig(t)
			tip, repo := test.leave(t, r, dep, inner)
			_, err := Clean(t.Context(), r.deps, r.req)
			r.assertKept(err)
			for _, want := range append(test.want, "--force") {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("%q does not say %q", err, want)
				}
			}
			r.req.Force = true
			report, err := Clean(t.Context(), r.deps, r.req)
			if err != nil || r.exists(r.tree) || r.exists(r.req.Tree.GitDir) {
				t.Fatalf("%+v %v", report, err)
			}
			kept, err := filepath.Glob(filepath.Join(TrashDir(r.common), "*-repositories"))
			if err != nil || len(kept) != 1 {
				t.Fatalf("%v %v", kept, err)
			}
			if got := rigGit(t, filepath.Join(kept[0], repo), "--git-dir=.", "--work-tree=.", "cat-file", "-t", tip); got != "commit" {
				t.Errorf("%s is a %q", tip, got)
			}
			if len(report.Warnings) != 1 || !strings.Contains(report.Warnings[0], kept[0]) {
				t.Errorf("warnings %q do not say where %s is", report.Warnings, kept[0])
			}
		})
	}
}

func TestCleanRemovesASubmodulesRepositoryThatIsPublished(t *testing.T) {
	r, _, _ := newSubmoduleRig(t)
	report, err := Clean(t.Context(), r.deps, r.req)
	if err != nil || r.exists(r.req.Tree.GitDir) || len(report.Warnings) != 0 {
		t.Fatalf("%+v %v", report, err)
	}
	if kept, _ := filepath.Glob(filepath.Join(TrashDir(r.common), "*-repositories")); len(kept) != 0 {
		t.Errorf("kept %v", kept)
	}
}

// A repository that a submodule holds in its own folder is deleted with the
// files, so there the loss has to be named.
func TestCleanRefusesWorkInARepositoryInsideASubmodulesFolder(t *testing.T) {
	r, dep, inner := newSubmoduleRig(t)
	admin := rigGit(t, inner, "rev-parse", "--absolute-git-dir")
	rigGit(t, dep, "submodule", "deinit", "-q", "-f", "inner")
	if err := os.RemoveAll(admin); err != nil {
		t.Fatal(err)
	}
	rigGit(t, dep, "clone", "-q", filepath.Join(filepath.Dir(r.tree), "inner"), "inner")
	commitAside(t, inner, "branch", "personal")
	r.req.Force = true
	_, err := Clean(t.Context(), r.deps, r.req)
	r.assertKept(err)
	if !strings.Contains(err.Error(), "refs/heads/personal") {
		t.Errorf("%v", err)
	}
}

// What stands at the path can change between the last question and the rename.
func TestCleanPutsBackAFolderThatIsNotThePlannedTree(t *testing.T) {
	r := newCleanRig(t)
	r.land()
	asked := 0
	r.deps.StillPlanned = func(context.Context) error {
		if asked++; asked < 2 {
			return nil
		}
		if err := os.Rename(r.tree, r.tree+"-saved"); err != nil {
			return err
		}
		write(t, filepath.Join(r.tree, ".git"), "gitdir: "+r.req.Tree.GitDir+"\n")
		write(t, filepath.Join(r.tree, "other.txt"), "another folder\n")
		return nil
	}
	r.deps.Drain = func(string) error { t.Error("something was drained"); return nil }
	_, err := Clean(t.Context(), r.deps, r.req)
	if err == nil || !r.exists(filepath.Join(r.tree, "other.txt")) || !r.exists(filepath.Join(r.req.Tree.GitDir, "HEAD")) || !r.branchExists() {
		t.Errorf("%v", err)
	}
	if rows, err := r.state.Worktrees(t.Context()); err != nil || len(rows) != 1 {
		t.Errorf("%+v %v", rows, err)
	}
}

// Once the tree is gone its task's name is free, so what is recorded under it
// can be another tree's before the clean is done.
func TestCleanForgetsOnlyTheRecordItPlannedFor(t *testing.T) {
	ctx := t.Context()
	for name, test := range map[string]struct {
		earlier bool
		remake  func(t *testing.T, r *cleanRig) error
		kept    bool
	}{
		"nothing came": {false, func(*testing.T, *cleanRig) error { return nil }, false},
		"another tree": {false, func(t *testing.T, r *cleanRig) error {
			rigGit(t, r.main, "worktree", "add", "-q", "-b", "next", r.tree)
			tree, err := gitrefs.IdentityAt(r.common, r.tree)
			if err != nil {
				return err
			}
			return r.state.PutWorktree(ctx, Worktree{Task: "a", Branch: "next", Path: r.tree, Tree: tree})
		}, true},
		"an earlier version's record of the same path and branch": {false, func(_ *testing.T, r *cleanRig) error {
			if _, err := r.state.DB().Exec(`DELETE FROM worktrees`); err != nil {
				return err
			}
			_, err := r.state.DB().Exec(`INSERT INTO worktrees (task, branch, path, created_at) VALUES ('a', 'feat/a', ?, 5)`, r.tree)
			return err
		}, true},
		"nothing came to an earlier version's record": {true, func(*testing.T, *cleanRig) error { return nil }, false},
		"another tree came to an earlier version's record": {true, func(_ *testing.T, r *cleanRig) error {
			return r.state.PutWorktree(ctx, Worktree{Task: "a", Branch: "feat/a", Path: r.tree, Tree: gitrefs.Identity{GitDir: "/n", GitDirID: "9"}})
		}, true},
	} {
		t.Run(name, func(t *testing.T) {
			r := newCleanRig(t)
			r.land()
			if test.earlier {
				if err := r.state.PutWorktree(ctx, Worktree{Task: "a", Branch: "feat/a", Path: r.tree}); err != nil {
					t.Fatal(err)
				}
			}
			r.deps.Drain = func(string) error {
				if err := test.remake(t, r); err != nil {
					t.Error(err)
				}
				_, err := r.state.DB().Exec(`INSERT INTO resources (task, execution, kind, id, registered_at) VALUES ('a', 'new', 'process', '5', 1)`)
				return err
			}
			report, err := Clean(ctx, r.deps, r.req)
			if err != nil {
				t.Fatal(err)
			}
			rows, err := r.state.Worktrees(ctx)
			if err != nil {
				t.Fatal(err)
			}
			resources, err := r.state.Resources(ctx, "a")
			if err != nil {
				t.Fatal(err)
			}
			if (len(rows) == 1) != test.kept || (len(resources) == 1) != test.kept {
				t.Errorf("records %+v, resources %+v", rows, resources)
			}
			if said := strings.Contains(strings.Join(report.Warnings, " "), "recorded"); said != test.kept {
				t.Errorf("warnings %q", report.Warnings)
			}
		})
	}
}
