//go:build darwin || linux

package config

import (
	"errors"
	"os"
	"syscall"
)

// tryLock takes the lock when it is free. The kernel drops it when the folder is
// closed or the process dies.
func tryLock(folder *os.File) (free bool, err error) {
	for {
		switch err = syscall.Flock(int(folder.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); {
		case err == nil:
			return true, nil
		case errors.Is(err, syscall.EWOULDBLOCK):
			return false, nil
		case !errors.Is(err, syscall.EINTR):
			return false, err
		}
	}
}
