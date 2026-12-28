package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// lockWait is how long a writer waits for another one, which takes milliseconds.
var lockWait = 10 * time.Second

// locked runs an edit of a file while no other writer of this package, in any
// process, is between its reading and its replacing. The lock is on the folder:
// the file itself is replaced, and a folder needs no lock file. An edit inside an
// edit has to use the functions without a lock.
func locked(path string, edit func() error) error {
	folder, err := os.Open(filepath.Dir(path))
	if errors.Is(err, fs.ErrNotExist) {
		return edit() // It says what is wrong with the place.
	}
	if err != nil {
		return fmt.Errorf("%s: its folder cannot be locked, so nothing was written: %w", path, err)
	}
	defer folder.Close()
	for giveUp := time.Now().Add(lockWait); ; time.Sleep(5 * time.Millisecond) {
		free, err := tryLock(folder)
		switch {
		case err != nil, free: // Some filesystems have no locks, and are edited without.
			return edit()
		case !time.Now().Before(giveUp):
			return fmt.Errorf("%s: something else holds its folder; nothing was written", path)
		}
	}
}
