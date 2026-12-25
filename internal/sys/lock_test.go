package sys

import (
	"errors"
	"io/fs"
	"path/filepath"
	"syscall"
	"testing"
)

func TestLockFolder(t *testing.T) {
	folder := t.TempDir()
	unlock, err := LockFolder(folder)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := LockFolder(folder); !errors.Is(err, ErrLocked) {
		t.Error(err)
	}
	unlock()
	if unlock, err = LockFolder(folder); err != nil {
		t.Fatal(err)
	}
	unlock()
	if _, err := LockFolder(filepath.Join(folder, "none")); !errors.Is(err, fs.ErrNotExist) {
		t.Error(err)
	}
}

// Who has no lock must know that.
func TestLockFolderSaysThatThereIsNoLock(t *testing.T) {
	defer func() { flock = syscall.Flock }()
	for answer, none := range map[error]bool{syscall.ENOTSUP: true, syscall.ENOSYS: true, syscall.EBADF: true, syscall.ENOLCK: false, syscall.EIO: false} {
		flock = func(int, int) error { return answer }
		if _, err := LockFolder(t.TempDir()); !errors.Is(err, answer) || errors.Is(err, ErrNoLock) != none {
			t.Errorf("%v: %v", answer, err)
		}
	}
}
