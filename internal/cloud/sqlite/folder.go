package sqlite

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/id"
)

// folder is the data folder of one installation:
//
//	lock          held by the one process that uses the folder
//	installation  the installation's id; written last, so without it nothing here is used
//	unfinished    there while Init works
//	reserve       bytes that are given back when the disk is full
//	db/cloud.db   the data
type folder string

func (f folder) lock() string    { return filepath.Join(string(f), "lock") }
func (f folder) marker() string  { return filepath.Join(string(f), "installation") }
func (f folder) note() string    { return filepath.Join(string(f), "unfinished") }
func (f folder) reserve() string { return filepath.Join(string(f), "reserve") }
func (f folder) db() string      { return filepath.Join(string(f), "db", "cloud.db") }

// hold takes the folder's lock. A second process waits until the first one ends, or up to
// wait, or until ctx is done. The lock lasts until the returned file is closed.
func (f folder) hold(ctx context.Context, wait time.Duration) (*os.File, error) {
	l, err := os.OpenFile(f.lock(), os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	for {
		err := syscall.Flock(int(l.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return l, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
			return nil, errors.Join(err, l.Close())
		}
		select {
		case <-ctx.Done():
			return nil, errors.Join(fmt.Errorf("%w: %s", ErrInUse, f), l.Close())
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// holdNew takes the lock of a folder that has nothing in it yet.
func (f folder) holdNew(ctx context.Context) (*os.File, error) {
	if err := f.mustBeEmpty(); err != nil {
		return nil, err
	}
	l, err := f.hold(ctx, 0)
	if err != nil {
		return nil, err
	}
	// Another process may have filled it before the lock was ours. What a stopped one has
	// left goes, and the note is on the disk before anything new.
	err = f.mustBeEmpty()
	if err == nil {
		err = f.dropUnfinished()
	}
	if err == nil {
		err = writeFile(f.note(), func(io.Writer) error { return nil })
	}
	if err == nil {
		err = syncFolder(string(f))
	}
	if err != nil {
		return nil, errors.Join(err, l.Close())
	}
	return l, nil
}

// made are the names in the db folder that Init can leave behind when it is stopped.
func (f folder) made() (names []string) {
	for _, path := range CopyFiles(f.db()) { // Init makes a part of what Restore does.
		names = append(names, filepath.Base(path))
	}
	return names
}

// dropUnfinished removes what a stopped Init has left, when its note is there. When the db
// folder holds any other name, somebody else has used it, and nothing at all is removed.
func (f folder) dropUnfinished() error {
	st, err := os.Lstat(f.note())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || !st.Mode().IsRegular() {
		return fmt.Errorf("%w: %s (%v)", ErrNotEmpty, f.note(), err)
	}
	db := filepath.Dir(f.db())
	if st, err := os.Lstat(db); err == nil {
		if !st.IsDir() {
			return fmt.Errorf("%w: %s is not a folder", ErrNotEmpty, db)
		}
		entries, err := os.ReadDir(db)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if !slices.Contains(f.made(), e.Name()) || !e.Type().IsRegular() {
				return fmt.Errorf("%w: %s holds %s", ErrNotEmpty, db, e.Name())
			}
		}
		for _, e := range entries {
			if err := os.Remove(filepath.Join(db, e.Name())); err != nil {
				return err
			}
		}
		if err := os.Remove(db); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return errors.Join(gone(os.Remove(f.marker()+".part")), f.dropReserve())
}

// finished removes the note.
func (f folder) finished() error { return gone(os.Remove(f.note())) }

// gone forgives that there was nothing to remove.
func gone(err error) error {
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func (f folder) mustBeEmpty() error {
	entries, err := os.ReadDir(string(f))
	if err != nil {
		return err
	}
	// A new volume on Linux comes with lost+found.
	fine := []string{filepath.Base(f.lock()), "lost+found"}
	if _, err := os.Lstat(f.note()); err == nil {
		fine = append(fine, filepath.Base(f.note()), filepath.Base(f.marker())+".part", filepath.Base(f.reserve()), "db")
	}
	for _, e := range entries {
		if !slices.Contains(fine, e.Name()) {
			return fmt.Errorf("%w: %s holds %s", ErrNotEmpty, f, e.Name())
		}
	}
	return nil
}

// InstallationIn returns the id of the finished installation in a data folder, which it
// does not open. Without one, it reports ErrNoInstallation.
func InstallationIn(path string) (string, error) { return folder(path).readMarker() }

// readMarker returns the installation's id.
func (f folder) readMarker() (string, error) {
	// Without O_NONBLOCK, a named pipe in the place of the marker would hold up the start.
	file, err := os.OpenFile(f.marker(), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("%w: %s", ErrNoInstallation, f)
	}
	if errors.Is(err, syscall.ELOOP) {
		return "", fmt.Errorf("%w: %s is a link", ErrNoInstallation, f.marker())
	}
	if err != nil {
		return "", err
	}
	defer file.Close()
	// On Linux, Go would wait for what a pipe brings that somebody holds open. On macOS it
	// gives an error by itself.
	if info, err := file.Stat(); err != nil {
		return "", err
	} else if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%w: %s is no file", ErrNoInstallation, f.marker())
	}
	// More than an id can have, so a longer one is refused by its check and not cut.
	b, err := io.ReadAll(io.LimitReader(file, 1024))
	if err != nil {
		return "", err
	}
	if err := id.Check(string(b)); err != nil {
		return "", fmt.Errorf("%w: %s: %w", ErrNoInstallation, f.marker(), err)
	}
	return string(b), nil
}

// hasData refuses a folder that has lost its data. To open it would make an empty file, or
// follow a link to the data of another installation.
func (f folder) hasData() error {
	dir, err := os.Lstat(filepath.Dir(f.db()))
	if err != nil {
		return fmt.Errorf("the installation has lost its data: %w", err)
	}
	file, err := os.Lstat(f.db())
	if err != nil {
		return fmt.Errorf("the installation has lost its data: %w", err)
	}
	if !dir.IsDir() || !file.Mode().IsRegular() || file.Size() == 0 {
		return fmt.Errorf("%w: %s is empty, or a link", ErrNoInstallation, f.db())
	}
	return nil
}

func (f folder) writeMarker(installation string) error {
	part := f.marker() + ".part"
	err := writeFile(part, func(w io.Writer) error {
		_, err := io.WriteString(w, installation)
		return err
	})
	if err == nil {
		err = os.Rename(part, f.marker())
	}
	if err != nil {
		return err
	}
	return syncFolder(string(f))
}

// writeFile makes a private file and brings it to the disk.
func writeFile(path string, fill func(io.Writer) error) error {
	w, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	return errors.Join(fill(w), w.Sync(), w.Close())
}

func syncFolder(path string) error {
	d, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}

// fillReserve makes the reserve file as large as wanted. A file system may not give room
// for bytes that it can leave out, so they are random.
func (f folder) fillReserve(size int64) error {
	if st, err := os.Lstat(f.reserve()); err == nil && st.Size() == size {
		return nil
	}
	// Without this look, each refused request would first fill the disk.
	if err := f.hasRoom(size); err != nil {
		return err
	}
	err := writeFile(f.reserve(), func(w io.Writer) error {
		_, err := io.CopyN(w, rand.Reader, size)
		return err
	})
	if err != nil {
		return errors.Join(err, f.dropReserve())
	}
	return nil
}

// hasRoom reports ENOSPC when the disk has less free than size.
func (f folder) hasRoom(size int64) error {
	free, err := freeIn(string(f))
	if err != nil {
		return err
	}
	if free < uint64(size) {
		return fmt.Errorf("%d bytes are free, want %d: %w", free, size, syscall.ENOSPC)
	}
	return nil
}

// freeIn is how many bytes are free on the disk of a folder. Tests have disks of their own.
var freeIn = func(path string) (uint64, error) {
	var disk syscall.Statfs_t
	err := syscall.Statfs(path, &disk)
	return uint64(disk.Bavail) * uint64(disk.Bsize), err
}

func (f folder) dropReserve() error {
	if err := gone(os.Remove(f.reserve())); err != nil {
		return err
	}
	return syncFolder(string(f))
}
