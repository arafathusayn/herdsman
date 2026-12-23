package gitrefs

import (
	"os"
	"path/filepath"
	"testing"
)

func identityOf(t *testing.T, repo, path string) Identity {
	t.Helper()
	identity, err := IdentityAt(filepath.Join(repo, ".git"), path)
	if err != nil {
		t.Fatal(err)
	}
	return identity
}

func realPath(t *testing.T, path string) string {
	t.Helper()
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	return real
}

func TestIdentityStaysWithItsWorktree(t *testing.T) {
	repo := newRepo(t, "sha1")
	root := realPath(t, t.TempDir())
	tree := filepath.Join(root, "one")
	runGit(t, repo, "worktree", "add", "-q", "--detach", tree)
	made := identityOf(t, repo, tree)
	if want := filepath.Join(realPath(t, repo), ".git", "worktrees", "one"); made.GitDir != want || made.Made == "" || made.Root != tree {
		t.Fatalf("%+v, want the git directory %s", made, want)
	}

	runGit(t, repo, "worktree", "move", tree, tree+"-moved")
	moved := identityOf(t, repo, tree+"-moved")
	if moved.GitDir != made.GitDir || moved.Made != made.Made || moved.Root != tree+"-moved" {
		t.Errorf("%+v became %+v", made, moved)
	}

	runGit(t, repo, "worktree", "remove", tree+"-moved")
	runGit(t, repo, "worktree", "add", "-q", "--detach", tree)
	if again := identityOf(t, repo, tree); again.GitDir != made.GitDir || again == made {
		t.Errorf("a new worktree is taken for the removed one: %+v", again)
	}

	if main := identityOf(t, repo, repo); main.GitDir != filepath.Join(realPath(t, repo), ".git") || main.Root != realPath(t, repo) {
		t.Errorf("%+v", main)
	}
}

func TestIdentityOfAFolderThatIsGoneOrNotTheListedOne(t *testing.T) {
	repo := newRepo(t, "sha1")
	root := realPath(t, t.TempDir())
	one, two := filepath.Join(root, "one"), filepath.Join(root, "two")
	runGit(t, repo, "worktree", "add", "-q", "--detach", one)
	runGit(t, repo, "worktree", "add", "-q", "--detach", two)
	made := identityOf(t, repo, one)

	if err := os.Rename(one, one+"-moved"); err != nil {
		t.Fatal(err)
	}
	if gone := identityOf(t, repo, one); gone != made {
		t.Errorf("%+v became %+v", made, gone)
	}
	// A tree that was put elsewhere and linked is still the one listed here.
	if err := os.Symlink(one+"-moved", one); err != nil {
		t.Fatal(err)
	}
	if linked := identityOf(t, repo, one); linked.GitDir != made.GitDir || linked.Root != one+"-moved" {
		t.Errorf("%+v", linked)
	}

	refused := func(what, path string) {
		t.Helper()
		if got, err := IdentityAt(filepath.Join(repo, ".git"), path); err == nil {
			t.Errorf("%s: %+v", what, got)
		}
	}
	for _, put := range []struct {
		what string
		do   func(from, to string) error
	}{{"a link to another worktree", os.Symlink}, {"another worktree's folder", os.Rename}} {
		if err := os.Remove(one); err != nil {
			t.Fatal(err)
		}
		if err := put.do(two, one); err != nil {
			t.Fatal(err)
		}
		refused(put.what, one)
	}
	refused("a path git does not list", filepath.Join(root, "never"))
}
