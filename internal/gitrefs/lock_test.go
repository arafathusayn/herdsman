package gitrefs

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/sys"
)

func TestOnlyTheLockOfAKilledCleanMakesRoom(t *testing.T) {
	repo := newRepo(t, "sha1")
	tree := filepath.Join(realPath(t, t.TempDir()), "one")
	runGit(t, repo, "worktree", "add", "-q", "--detach", tree)
	made := identityOf(t, repo, tree)
	left := func(reason string) bool { return reason == CleanLock("one") }
	is := func(want string) {
		t.Helper()
		raw, _ := os.ReadFile(filepath.Join(made.GitDir, "locked"))
		if got := strings.TrimSpace(string(raw)); got != want {
			t.Errorf("locked for %q, want %q", got, want)
		}
		if temporary, _ := filepath.Glob(filepath.Join(made.GitDir, "herdsman-*")); len(temporary) != 0 {
			t.Errorf("left %v", temporary)
		}
	}
	unlock := func(reason string) {
		t.Helper()
		if err := errors.Join(UnlockLeft(made.GitDir, reason), Unlock(made.GitDir, reason)); err != nil {
			t.Fatal(err)
		}
	}

	for _, reason := range []string{"", "a person's", "herdsman clean must wait for release", "herdsman clean one more day"} {
		runGit(t, repo, "worktree", "lock", "--reason", reason, tree)
		if _, err := made.Lock(CleanLock("two"), left); err == nil {
			t.Errorf("took a worktree locked for %q", reason)
		}
		unlock(CleanLock("one"))
		is(reason)
		runGit(t, repo, "worktree", "unlock", tree)
	}

	done, err := made.Lock(CleanLock("one"), left)
	if err != nil {
		t.Fatal(err)
	}
	is("herdsman clean one")
	if _, err := made.Lock(CleanLock("two"), left); !errors.Is(err, sys.ErrLocked) {
		t.Errorf("two cleans have one worktree: %v", err)
	}
	// Another clean can be replacing the lock at this moment.
	if err := UnlockLeft(made.GitDir, CleanLock("one")); !errors.Is(err, sys.ErrLocked) {
		t.Error(err)
	}
	is("herdsman clean one")
	done()

	// The first was killed: nothing holds the worktree, and its lock is there.
	done, err = made.Lock(CleanLock("two"), left)
	if err != nil {
		t.Fatal(err)
	}
	done()
	unlock(CleanLock("one"))
	is("herdsman clean two")
	unlock(CleanLock("two"))
	if exists(filepath.Join(made.GitDir, "locked")) {
		t.Error("still locked")
	}
}

func TestLockSaysWhyItCannotLock(t *testing.T) {
	id := Identity{GitDir: t.TempDir()}
	if err := os.Chmod(id.GitDir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(id.GitDir, 0o700) })
	for range 2 { // The first must not keep the folder locked.
		if _, err := id.Lock(CleanLock("one"), nil); !errors.Is(err, os.ErrPermission) {
			t.Error(err)
		}
	}
}
