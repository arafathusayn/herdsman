package watchdog

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

// FlagStore keeps the flags of one command. An empty list takes them away.
type FlagStore interface {
	Write(lines []string) error
}

// flagDirOK refuses a folder that others could write or that is a link.
func flagDirOK(dir string) error {
	if !filepath.IsAbs(dir) {
		return fmt.Errorf("flag folder %q is not an absolute path", dir)
	}
	dir = filepath.Clean(dir)
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("flag folder %s is not a directory", dir)
	}
	if !ownedByUser(fi) {
		return fmt.Errorf("flag folder %s is not owned by this user", dir)
	}
	if fi.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("flag folder %s is writable by group or others", dir)
	}
	return nil
}

func ownedByUser(fi os.FileInfo) bool {
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Geteuid()
}

// openedFlag is what a flag file was when it was read.
type openedFlag struct {
	info os.FileInfo
	body []byte
}

// readFlagFile reads path without following a link or waiting for a writer. It
// refuses what is not a small regular file that only this user can write.
func readFlagFile(path string) (openedFlag, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return openedFlag{}, err
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return openedFlag{}, err
	}
	if !fi.Mode().IsRegular() || fi.Size() > maxFlagBytes || fi.Mode().Perm()&0o022 != 0 || !ownedByUser(fi) {
		return openedFlag{}, fmt.Errorf("%s is not a flag file of this user", path)
	}
	body, err := io.ReadAll(io.LimitReader(f, maxFlagBytes+1))
	if err != nil {
		return openedFlag{}, err
	}
	if len(body) > maxFlagBytes {
		return openedFlag{}, fmt.Errorf("%s is too large", path)
	}
	return openedFlag{info: fi, body: body}, nil
}

// samePath says that path still names the file that was read.
func (o openedFlag) samePath(path string) bool {
	fi, err := os.Lstat(path)
	return err == nil && os.SameFile(fi, o.info)
}

// flagFile is the flag file of this process. It replaces and removes only what
// it published itself and nobody changed since.
type flagFile struct {
	path      string // "" without a folder
	published *openedFlag
}

func newFlagFile(dir, command string) *flagFile {
	if dir == "" {
		return &flagFile{}
	}
	return &flagFile{path: filepath.Join(filepath.Clean(dir), flagFileName(command, os.Getpid()))}
}

func (f *flagFile) Write(lines []string) error {
	if len(lines) == 0 {
		return f.remove()
	}
	if f.path == "" {
		return errors.New("there is no absolute flag folder")
	}
	dir := filepath.Dir(f.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := flagDirOK(dir); err != nil {
		return err
	}
	next, tmp, err := stageFlag(dir, flagBody(lines))
	if err != nil {
		return err
	}
	defer os.Remove(tmp) // after a rename there is nothing left to remove
	if f.ours() {
		err = os.Rename(tmp, f.path)
	} else {
		err = publishNew(tmp, f.path)
	}
	if err != nil {
		return err
	}
	f.published = &next
	return nil
}

// stageFlag writes a complete file beside the flags, so that a reader never
// sees half of one.
func stageFlag(dir string, body []byte) (openedFlag, string, error) {
	tmp, err := os.CreateTemp(dir, ".watchdog-*") // mode 0600
	if err != nil {
		return openedFlag{}, "", err
	}
	_, err = tmp.Write(body)
	fi, statErr := tmp.Stat()
	if err = errors.Join(err, statErr, tmp.Close()); err != nil {
		_ = os.Remove(tmp.Name())
		return openedFlag{}, "", err
	}
	return openedFlag{info: fi, body: body}, tmp.Name(), nil
}

// publishNew never takes the place of a file that is there. That one has the
// number of this process, which lives, so not even an old one is surely left
// over.
func publishNew(tmp, path string) error {
	err := os.Link(tmp, path)
	if errors.Is(err, os.ErrExist) {
		return fmt.Errorf("%s is there already and is not of this process; it stays", path)
	}
	return err
}

// ours says that the file at the path is the one this process wrote last.
func (f *flagFile) ours() bool {
	if f.published == nil || flagDirOK(filepath.Dir(f.path)) != nil {
		return false
	}
	now, err := readFlagFile(f.path)
	return err == nil && os.SameFile(now.info, f.published.info) && bytes.Equal(now.body, f.published.body)
}

func (f *flagFile) remove() error {
	if f.published == nil {
		return nil
	}
	ours := f.ours()
	f.published = nil
	if !ours {
		return nil
	}
	return os.Remove(f.path)
}

// staleFlag reads a flag file that is older than an hour and wholly ours. The
// caller knows that its process is gone.
func staleFlag(path string, now time.Time) (openedFlag, bool) {
	command, _, ok := parseFlagName(filepath.Base(path))
	if !ok {
		return openedFlag{}, false
	}
	old, err := readFlagFile(path)
	if err != nil || now.Sub(old.info.ModTime()) <= flagLife {
		return openedFlag{}, false
	}
	_, ok = parseFlagBody(command, old.body)
	return old, ok
}

// trimStale clears away the flags of processes that are gone.
func trimStale(dir string, now time.Time) {
	for _, path := range flagPaths(dir) {
		_, pid, _ := parseFlagName(filepath.Base(path))
		if !pidGone(pid) {
			continue
		}
		if old, ok := staleFlag(path, now); ok && old.samePath(path) {
			_ = os.Remove(path)
		}
	}
}

// flagPaths are the files of a safe flag folder that have the name of a flag.
func flagPaths(dir string) []string {
	if flagDirOK(dir) != nil {
		return nil
	}
	dir = filepath.Clean(dir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var paths []string
	for _, e := range entries {
		if _, _, ok := parseFlagName(e.Name()); ok {
			paths = append(paths, filepath.Join(dir, e.Name()))
		}
	}
	return paths
}

// ReadFlags are the flags of all commands. That of a process that is gone is
// marked, and shown for an hour.
func ReadFlags(dir string) []string {
	var out []string
	for _, path := range flagPaths(dir) {
		opened, err := readFlagFile(path)
		if err != nil {
			continue
		}
		command, pid, _ := parseFlagName(filepath.Base(path))
		lines, ok := parseFlagBody(command, opened.body)
		if !ok {
			continue
		}
		mark := ""
		if !pidAlive(pid) {
			if time.Since(opened.info.ModTime()) > flagLife {
				continue
			}
			mark = " (exited)"
		}
		for _, line := range lines {
			out = append(out, line+mark)
		}
	}
	slices.SortFunc(out, strings.Compare)
	return slices.Compact(out)
}

// pidAlive checks whether pid is a live process of this user. A number that
// another process of the user has now is not told apart; one that belongs to
// another user is not ours.
func pidAlive(pid int) bool {
	return pid > 0 && syscall.Kill(pid, 0) == nil
}

// pidGone says that no process has the number. One that this process may not
// signal is there.
func pidGone(pid int) bool {
	return pid > 0 && errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
}
