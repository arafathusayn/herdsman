package gitrefs

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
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

	refused := func(what, path string) {
		t.Helper()
		if got, err := IdentityAt(filepath.Join(repo, ".git"), path); err == nil {
			t.Errorf("%s: %+v", what, got)
		}
	}
	if err := os.Rename(one, one+"-moved"); err != nil {
		t.Fatal(err)
	}
	refused("a folder that is gone", one)
	refused("a tree git lists elsewhere", one+"-moved")
	if err := os.Mkdir(one, 0o755); err != nil {
		t.Fatal(err)
	}
	refused("a folder with no checkout", one)
	runGit(t, one, "init", "-q")
	refused("another repository", one)
	if err := os.RemoveAll(one); err != nil {
		t.Fatal(err)
	}
	other := newRepo(t, "sha1")
	runGit(t, other, "worktree", "add", "-q", "--detach", one)
	refused("another repository's worktree", one)
	runGit(t, other, "worktree", "remove", one)
	// A tree that was put elsewhere and linked is still the one listed here.
	if err := os.Symlink(one+"-moved", one); err != nil {
		t.Fatal(err)
	}
	if linked := identityOf(t, repo, one); linked.GitDir != made.GitDir || linked.Root != one+"-moved" {
		t.Errorf("%+v", linked)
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
}

// A clone has no file that tells one from the next, only its folders.
func TestIdentityOfACloneIsNotThatOfTheNextOne(t *testing.T) {
	repo := newRepo(t, "sha1")
	clone := filepath.Join(realPath(t, t.TempDir()), "clone")
	runGit(t, repo, "clone", "-q", repo, clone)
	made := identityOf(t, repo, clone)
	if again := identityOf(t, repo, clone); again != made || made.GitDirID == "" || made.RootID == "" {
		t.Fatalf("%+v became %+v", made, again)
	}
	if err := made.Check(filepath.Join(repo, ".git"), clone); err != nil {
		t.Error(err)
	}
	if err := os.Rename(clone, clone+"-saved"); err != nil {
		t.Fatal(err)
	}
	runGit(t, repo, "clone", "-q", repo, clone)
	if err := made.Check(filepath.Join(repo, ".git"), clone); err == nil {
		t.Error("the next clone is taken for the first one")
	}
}

func TestSameTreeFollowsAMoveAndNothingElse(t *testing.T) {
	repo := newRepo(t, "sha1")
	tree := filepath.Join(realPath(t, t.TempDir()), "one")
	add := func() Identity {
		runGit(t, repo, "worktree", "add", "-q", "--detach", tree)
		return identityOf(t, repo, tree)
	}
	made := add()
	runGit(t, repo, "worktree", "move", tree, tree+"-moved")
	if moved := identityOf(t, repo, tree+"-moved"); !moved.SameTree(made) {
		t.Errorf("%+v became %+v", made, moved)
	}
	runGit(t, repo, "worktree", "remove", tree+"-moved")
	if again := add(); again.SameTree(made) {
		t.Errorf("%+v is taken for %+v", again, made)
	}
	if (Identity{}).SameTree(Identity{}) {
		t.Error("two trees that nothing is known of are the same")
	}
}

// Retire moves the folder aside that git keeps about one tree, and only while
// that folder is still about the tree that was at the path.
func TestRetireTakesOnlyTheRecordOfTheTreeThatWasTaken(t *testing.T) {
	for name, test := range map[string]struct {
		change func(t *testing.T, repo, tree string, made Identity)
		want   string // Why the record stays; empty when it goes.
	}{
		"the folder was taken": {func(*testing.T, string, string, Identity) {}, ""},
		"another repository is at the path": {func(t *testing.T, repo, tree string, _ Identity) {
			runGit(t, repo, "clone", "-q", repo, tree)
		}, ""},
		"it was moved by hand and repaired": {func(t *testing.T, _, tree string, _ Identity) {
			runGit(t, tree+"-taken", "worktree", "repair")
		}, "it is about the worktree at"},
		"it is locked": {func(t *testing.T, repo, tree string, _ Identity) {
			runGit(t, repo, "worktree", "lock", tree)
		}, "it is locked"},
		"its own clean locked it": {func(t *testing.T, repo, tree string, _ Identity) {
			runGit(t, repo, "worktree", "lock", "--reason", CleanLock("one"), tree)
		}, ""},
		"another clean locked it": {func(t *testing.T, repo, tree string, _ Identity) {
			runGit(t, repo, "worktree", "lock", "--reason", CleanLock("two"), tree)
		}, "it is locked: herdsman clean two"},
		"the folder is back": {func(t *testing.T, _, tree string, _ Identity) {
			if err := os.Rename(tree+"-taken", tree); err != nil {
				t.Fatal(err)
			}
		}, "a checkout there uses it"},
		"a new worktree took the path and the record's name": {func(t *testing.T, repo, tree string, made Identity) {
			runGit(t, repo, "worktree", "add", "-q", "-f", "--detach", tree)
			if now := identityOf(t, repo, tree); now.GitDir != made.GitDir {
				t.Fatalf("%+v has another folder than %+v", now, made)
			}
		}, "a checkout there uses it"},
		"so did one whose folder is gone": {func(t *testing.T, repo, tree string, _ Identity) {
			runGit(t, repo, "worktree", "add", "-q", "-f", "--detach", tree)
			if err := os.Rename(tree, tree+"-second"); err != nil {
				t.Fatal(err)
			}
		}, "another worktree's by now"},
		"it is gone": {func(t *testing.T, repo, tree string, _ Identity) {
			runGit(t, repo, "worktree", "remove", tree)
		}, "no such file"},
	} {
		t.Run(name, func(t *testing.T) {
			repo := newRepo(t, "sha1")
			tree := filepath.Join(realPath(t, t.TempDir()), "one")
			runGit(t, repo, "worktree", "add", "-q", "--detach", tree)
			made := identityOf(t, repo, tree)
			if err := os.Rename(tree, tree+"-taken"); err != nil {
				t.Fatal(err)
			}
			test.change(t, repo, tree, made)
			before, _ := os.ReadDir(filepath.Join(repo, ".git"))
			kept := exists(made.GitDir)
			aside := filepath.Join(t.TempDir(), "kept", "git")
			err := made.Retire(tree, aside, CleanLock("one"))
			if test.want == "" {
				if now, asideErr := IdentityOf(aside); err != nil || asideErr != nil || exists(made.GitDir) || !now.SameTree(made) {
					t.Errorf("the record was not moved aside: %v %v", err, asideErr)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), test.want) || exists(made.GitDir) != kept || exists(aside) {
				t.Errorf("%v, want %q", err, test.want)
			}
			if after, _ := os.ReadDir(filepath.Join(repo, ".git")); len(after) != len(before) {
				t.Errorf("%v became %v", before, after)
			}
		})
	}
}

func TestMadeAfterCountsWholeSeconds(t *testing.T) {
	moment := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	for made, want := range map[string]bool{
		"": false, "2026-12-01T09:59:59.9Z": false, "2026-12-01T10:00:00.9Z": false, "2026-12-01T10:00:01Z": true,
	} {
		if got := (Identity{Made: made}).MadeAfter(moment); got != want {
			t.Errorf("%q: %t", made, got)
		}
	}
}
