// Package privatefile reads small files that nobody but their owner may read or change,
// and descriptors that the caller has opened. Its errors never name a file.
package privatefile

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

var (
	// ErrNotPrivate says what a file has to be.
	ErrNotPrivate = errors.New("the file has to be a regular file and no link, belong to this user or to root, and be closed to everybody else (chmod 600)")
	// ErrUnread hides the reason, which could name a file.
	ErrUnread = errors.New("the file cannot be read")
	// ErrTooLong reports more content than such a file can have.
	ErrTooLong = errors.New("the file is too long")
	// ErrNoEnd reports a descriptor whose writer did not close it.
	ErrNoEnd = errors.New("the descriptor did not come to its end; what writes to it has to close it")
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

// descriptorTime is how long a writer has to come to its end.
const descriptorTime = 30 * time.Second

// ReadDescriptor reads at most limit bytes from an open descriptor to its end, and closes it.
// It gives up when ctx is done, or when the end does not come.
func ReadDescriptor(ctx context.Context, fd, limit int) ([]byte, error) {
	return readDescriptor(ctx, fd, limit, descriptorTime)
}

func readDescriptor(ctx context.Context, fd, limit int, wait time.Duration) ([]byte, error) {
	if fd < 0 || fd == syscall.Stdout || fd == syscall.Stderr {
		return nil, ErrUnread
	}
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	type result struct {
		text []byte
		err  error
	}
	done := make(chan result, 1)
	// Nothing wakes a read of every kind of descriptor. Who gives up here ends the process,
	// and the read with it.
	go func() {
		file := os.NewFile(uintptr(fd), "private descriptor")
		text, err := read(file, limit)
		_ = file.Close()
		done <- result{text, err}
	}()
	select {
	case r := <-done:
		return r.text, r.err
	case <-ctx.Done():
		return nil, ErrNoEnd
	}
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

// Resolve gives the absolute path without links of what the system opens under this name.
// The whole name is read from left to right. filepath.Abs and filepath.Join would take
// "link/.." away first, but the system reads it as the folder above the target of the link.
// That holds for the working directory too, which a shell can name through a link. Its
// errors do name the path.
func Resolve(path string) (string, error) {
	if path == "" {
		return "", os.ErrNotExist
	}
	if !filepath.IsAbs(path) {
		dir, err := os.Getwd()
		if err != nil {
			return "", err
		}
		path = dir + "/" + path
	}
	return filepath.EvalSymlinks(path)
}

// Within says whether a file lies in a folder. It compares folders by identity, so that a
// link or another spelling does not hide that one is in the other.
func Within(path, folder string) (bool, error) {
	top, err := os.Stat(folder)
	if err != nil {
		return false, ErrUnread
	}
	// filepath.Dir would take "link/.." away. See Resolve.
	dir, err := Resolve(path[:strings.LastIndexByte(path, '/')+1] + ".")
	if err != nil {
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
