package coreview

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestWriteCountsOnlyARealFolderSyncError(t *testing.T) {
	t.Cleanup(func() { fsyncDir = (*os.File).Sync })
	for errno, reported := range map[syscall.Errno]bool{syscall.EIO: true, syscall.EINVAL: false} {
		fsyncDir = func(*os.File) error { return errno }
		path := filepath.Join(t.TempDir(), "mirrors", "one.json")
		if err := write(path, Entry{Label: "one"}); reported != errors.Is(err, errno) || !reported && err != nil {
			t.Errorf("%v: got %v", errno, err)
		}
		var got Entry
		if err := read(path, &got); err != nil || got.Label != "one" {
			t.Errorf("%v: %+v %v", errno, got, err)
		}
	}
}
