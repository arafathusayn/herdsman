// Package keyfile reads the master key from where the owner of a server put it: a private
// file away from the data, or a descriptor that the caller opened. There is no way to give
// it in an argument, in the environment or in a setting, because others can read those.
package keyfile

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"syscall"

	"github.com/arafathusayn/herdsman/internal/cloud/vault"
)

// maxText leaves room for a line end, and is enough to see that a file is a wrong one.
const maxText = 256

var (
	// ErrNotPrivate says what the file has to be.
	ErrNotPrivate = errors.New("the file with the master key has to be a regular file and no link, belong to this user or to root, and be closed to everybody else (chmod 600)")
	// ErrBesideData says why the place is wrong.
	ErrBesideData = errors.New("the master key lies in the folder of the data; a copy of that folder would open every key in it")
	// ErrUnread hides the reason, which could name a file.
	ErrUnread = errors.New("the master key cannot be read")
)

// Read reads the master key from a file outside the folder of the data.
func Read(path, data string) (vault.MasterKey, error) {
	// Without O_NONBLOCK, a named pipe would hold up the start.
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC|syscall.O_NONBLOCK, 0)
	if errors.Is(err, syscall.ELOOP) {
		return vault.MasterKey{}, ErrNotPrivate
	}
	if err != nil {
		return vault.MasterKey{}, ErrUnread
	}
	file := os.NewFile(uintptr(fd), "master key")
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return vault.MasterKey{}, ErrUnread
	}
	if !private(info) {
		return vault.MasterKey{}, ErrNotPrivate
	}
	beside, err := within(path, data)
	if err != nil {
		return vault.MasterKey{}, ErrUnread
	}
	if beside {
		return vault.MasterKey{}, ErrBesideData
	}
	return parse(file)
}

// ReadDescriptor reads the master key from an open descriptor to its end, and closes it.
func ReadDescriptor(fd int) (vault.MasterKey, error) {
	if fd < 0 || fd == syscall.Stdout || fd == syscall.Stderr {
		return vault.MasterKey{}, ErrUnread
	}
	file := os.NewFile(uintptr(fd), "master key")
	defer file.Close()
	return parse(file)
}

func parse(r io.Reader) (vault.MasterKey, error) {
	text, err := io.ReadAll(io.LimitReader(r, maxText+1))
	if err != nil {
		return vault.MasterKey{}, ErrUnread
	}
	if len(text) > maxText {
		return vault.MasterKey{}, vault.ErrMasterKey
	}
	return vault.ParseMasterKey(text)
}

func private(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && info.Mode().IsRegular() && info.Mode().Perm()&0o077 == 0 &&
		(stat.Uid == 0 || int(stat.Uid) == os.Geteuid())
}

// within compares folders by identity, so that a link or another spelling does not hide
// that one is in the other.
func within(path, data string) (bool, error) {
	top, err := os.Stat(data)
	if err != nil {
		return false, err
	}
	dir, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil {
		return false, err
	}
	if dir, err = filepath.Abs(dir); err != nil {
		return false, err
	}
	for {
		info, err := os.Stat(dir)
		if err != nil {
			return false, err
		}
		if os.SameFile(info, top) {
			return true, nil
		}
		if dir == filepath.Dir(dir) {
			return false, nil
		}
		dir = filepath.Dir(dir)
	}
}
