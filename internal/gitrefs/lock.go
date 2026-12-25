package gitrefs

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/arafathusayn/herdsman/internal/sys"
)

// lockName is git's file that locks a linked worktree. It has the reason.
const lockName = "locked"

// CleanLock is the reason for which the clean with this snapshot locks its
// worktree. A person can write the same, so it alone says nothing.
func CleanLock(snapshot string) string { return "herdsman clean " + snapshot }

// LockReason says whether the worktree is locked, and why. What cannot be read
// is a lock.
func LockReason(gitDir string) (reason string, locked bool) {
	raw, err := os.ReadFile(filepath.Join(gitDir, lockName))
	return strings.TrimSuffix(string(raw), "\n"), !errors.Is(err, fs.ErrNotExist)
}

// Lock locks this linked worktree as git does, for a clean that is about to take
// its tree: without its tree git takes the record for a deleted worktree's, and a
// prune removes it with the repositories of the submodules. A lock makes room
// only when isLeft says of its reason that a clean left it that was killed. No
// second clean has the worktree until done is called; the lock stays.
func (id Identity) Lock(reason string, isLeft func(reason string) bool) (done func(), err error) {
	release, err := sys.LockFolder(id.GitDir)
	if err != nil {
		return nil, fmt.Errorf("the worktree cannot be locked: %w", err)
	}
	defer func() {
		if err != nil {
			release()
		}
	}()
	lock := filepath.Join(id.GitDir, lockName)
	if now, locked := LockReason(id.GitDir); locked && isLeft(now) {
		if err := os.Remove(lock); err != nil {
			return nil, err
		}
	}
	// The file comes with its reason in it: one without is a person's.
	made, err := os.CreateTemp(id.GitDir, "herdsman-lock-")
	if err != nil {
		return nil, err
	}
	defer os.Remove(made.Name())
	_, err = made.WriteString(reason + "\n")
	if err := cmp.Or(err, made.Close()); err != nil {
		return nil, err
	}
	err = sys.RenameNew(made.Name(), lock)
	if errors.Is(err, errors.ErrUnsupported) {
		err = os.Link(made.Name(), lock)
	}
	if errors.Is(err, fs.ErrExist) {
		err = errors.New("the worktree is locked")
	}
	if err != nil {
		return nil, err
	}
	return release, nil
}

// Unlock takes away the lock with this reason, and no other. It is for who made
// the lock and still has the worktree.
func Unlock(gitDir, reason string) error {
	if now, locked := LockReason(gitDir); !locked || now != reason {
		return nil
	}
	if err := os.Remove(filepath.Join(gitDir, lockName)); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// UnlockLeft is Unlock for a lock that a killed clean left. Another clean can be
// about to replace it, so it fails while one has the worktree.
func UnlockLeft(gitDir, reason string) error {
	if now, locked := LockReason(gitDir); !locked || now != reason {
		return nil
	}
	release, err := sys.LockFolder(gitDir)
	if err == nil {
		defer release()
	} else if !errors.Is(err, sys.ErrNoLock) { // Without it no clean gets as far.
		return err
	}
	return Unlock(gitDir, reason)
}
