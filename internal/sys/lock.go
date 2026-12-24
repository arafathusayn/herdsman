package sys

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

var (
	// ErrLocked means that another call or process has the lock.
	ErrLocked = errors.New("it is in use")
	// ErrNoLock means that nobody can lock the folder, because its filesystem
	// has no such lock.
	ErrNoLock = errors.New("its filesystem cannot lock a folder")

	flock = syscall.Flock
)

// LockFolder locks a folder for one, and does not wait. The lock leaves no file
// behind, and the kernel drops it when the process dies.
func LockFolder(path string) (unlock func(), err error) {
	folder, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	err = syscall.EINTR
	for errors.Is(err, syscall.EINTR) {
		err = flock(int(folder.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	}
	if err == nil {
		return func() { folder.Close() }, nil
	}
	folder.Close()
	switch {
	case errors.Is(err, syscall.EWOULDBLOCK):
		err = ErrLocked
	case isAny(err, noFolderSync): // It has the same answers for this.
		err = fmt.Errorf("%w: %w", ErrNoLock, err)
	}
	return nil, fmt.Errorf("%s: %w", path, err)
}
