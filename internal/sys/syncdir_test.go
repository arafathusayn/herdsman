package sys

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestSyncDir(t *testing.T) {
	dir := t.TempDir()
	if err := SyncDir(dir, (*os.File).Sync); err != nil {
		t.Fatal(err)
	}
	syncFails := func(errno syscall.Errno) error {
		return SyncDir(dir, func(d *os.File) error { return &fs.PathError{Op: "sync", Path: d.Name(), Err: errno} })
	}
	for _, errno := range []syscall.Errno{syscall.EINVAL, syscall.ENOTSUP, syscall.EOPNOTSUPP, syscall.ENOSYS, syscall.ENOTTY, syscall.EBADF} {
		if err := syncFails(errno); err != nil {
			t.Errorf("a folder that cannot be synced: %v", err)
		}
	}
	// EACCES and EPERM are accepted only when the folder is opened.
	for _, errno := range []syscall.Errno{syscall.EIO, syscall.ENOSPC, syscall.EDQUOT, syscall.EACCES, syscall.EPERM} {
		if err := syncFails(errno); !errors.Is(err, errno) {
			t.Errorf("%v was dropped: %v", errno, err)
		}
	}
	if err := SyncDir(filepath.Join(dir, "gone"), (*os.File).Sync); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a missing folder: %v", err)
	}
}

func TestSyncDirAcceptsAFolderItMayNotRead(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every folder")
	}
	dir := filepath.Join(t.TempDir(), "write-only")
	if err := os.Mkdir(dir, 0o300); err != nil {
		t.Fatal(err)
	}
	if err := SyncDir(dir, func(*os.File) error { t.Error("synced"); return nil }); err != nil {
		t.Fatal(err)
	}
}
