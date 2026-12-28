// Package privatefile reads small files that nobody but their owner may read or change,
// and descriptors that the caller has opened. Its errors never name a file.
package privatefile

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"syscall"
)

var (
	// ErrNotPrivate says what a file has to be.
	ErrNotPrivate = errors.New("the file has to be a regular file and no link, belong to this user or to root, and be closed to everybody else (chmod 600)")
	// ErrUnread hides the reason, which could name a file.
	ErrUnread = errors.New("the file cannot be read")
	// ErrTooLong reports more content than such a file can have.
	ErrTooLong = errors.New("the file is too long")
)

// Read reads a private file of at most limit bytes.
func Read(path string, limit int) ([]byte, error) {
	// Without O_NONBLOCK, a named pipe would hold up the start.
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC|syscall.O_NONBLOCK, 0)
	if errors.Is(err, syscall.ELOOP) {
		return nil, ErrNotPrivate
	}
	if err != nil {
		return nil, ErrUnread
	}
	file := os.NewFile(uintptr(fd), "private file")
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, ErrUnread
	}
	if !private(info) {
		return nil, ErrNotPrivate
	}
	return read(file, limit)
}

// ReadDescriptor reads at most limit bytes from an open descriptor to its end, and closes it.
func ReadDescriptor(fd, limit int) ([]byte, error) {
	if fd < 0 || fd == syscall.Stdout || fd == syscall.Stderr {
		return nil, ErrUnread
	}
	file := os.NewFile(uintptr(fd), "private descriptor")
	defer file.Close()
	return read(file, limit)
}

func read(r io.Reader, limit int) ([]byte, error) {
	text, err := io.ReadAll(io.LimitReader(r, int64(limit)+1))
	if err != nil {
		return nil, ErrUnread
	}
	if len(text) > limit {
		return nil, ErrTooLong
	}
	return text, nil
}

func private(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && info.Mode().IsRegular() && info.Mode().Perm()&0o077 == 0 &&
		(stat.Uid == 0 || int(stat.Uid) == os.Geteuid())
}

// Within says whether a file lies in a folder. It compares folders by identity, so that a
// link or another spelling does not hide that one is in the other.
func Within(path, folder string) (bool, error) {
	top, err := os.Stat(folder)
	if err != nil {
		return false, ErrUnread
	}
	dir, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil {
		return false, ErrUnread
	}
	if dir, err = filepath.Abs(dir); err != nil {
		return false, ErrUnread
	}
	for {
		info, err := os.Stat(dir)
		if err != nil {
			return false, ErrUnread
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
