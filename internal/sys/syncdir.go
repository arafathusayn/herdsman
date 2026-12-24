package sys

import (
	"errors"
	"os"
	"slices"
	"syscall"
)

// noFolderSync are the answers of a filesystem that cannot sync a folder, as
// some network and FUSE filesystems cannot.
var noFolderSync = []error{syscall.EINVAL, syscall.ENOTSUP, syscall.EOPNOTSUPP, syscall.ENOSYS, syscall.ENOTTY, syscall.EBADF}

// noFolderRead are the answers for a folder that may be written and not read:
// it cannot be opened, so it cannot be synced either.
var noFolderRead = []error{syscall.EACCES, syscall.EPERM}

// SyncDir makes a rename, a link or a removal in dir durable where that is
// possible. The change itself has happened by then, so a folder that cannot be
// synced at all is no error; a disk that fails or is full is one. It is not for
// a write whose success lets another copy be deleted. sync is (*os.File).Sync,
// or what a caller's tests put in its place.
func SyncDir(dir string, sync func(*os.File) error) error {
	d, err := os.Open(dir)
	if err != nil {
		if isAny(err, noFolderSync) || isAny(err, noFolderRead) {
			return nil
		}
		return err
	}
	defer d.Close()
	if err := sync(d); err != nil && !isAny(err, noFolderSync) {
		return err
	}
	return nil
}

func isAny(err error, targets []error) bool {
	return slices.ContainsFunc(targets, func(target error) bool { return errors.Is(err, target) })
}
