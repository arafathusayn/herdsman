package update

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
)

// SmokeFunc runs a candidate binary and returns what `version` printed.
type SmokeFunc func(ctx context.Context, path string) (string, error)

// Smoke runs `<path> version` with a time limit.
func Smoke(ctx context.Context, path string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var out bytes.Buffer
	cmd := exec.CommandContext(ctx, path, "version")
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return "", err
	}
	return out.String(), nil
}

// managedDirs are folders owned by a package manager: replacing a file there
// would leave the manager's records wrong.
var managedDirs = []string{"Caskroom", "Cellar", "nix", ".nix-profile"}

func managed(path string) bool {
	return slices.ContainsFunc(strings.Split(filepath.ToSlash(path), "/"), func(p string) bool {
		return slices.Contains(managedDirs, p)
	})
}

// caskOf names the Homebrew cask that installed the file: the stable or the
// preview one.
func caskOf(path string) string {
	_, rest, _ := strings.Cut(filepath.ToSlash(path), "/Caskroom/")
	if cask, _, ok := strings.Cut(rest, "/"); ok {
		return cask
	}
	return "herdsman"
}

// candidateFile is the part of *os.File that writing a new binary uses.
type candidateFile interface {
	Write([]byte) (int, error)
	Chmod(os.FileMode) error
	Sync() error
	Close() error
	Name() string
}

// dirSyncer is the part of *os.File that makes a rename durable.
type dirSyncer interface {
	Sync() error
	Close() error
}

// These are replaced by tests: the failures they stand for cannot be caused
// on demand on a healthy disk.
var (
	statFile   = os.Stat
	createTemp = func(dir, pattern string) (candidateFile, error) {
		f, err := os.CreateTemp(dir, pattern)
		if err != nil {
			return nil, err
		}
		return f, nil
	}
	openDir = func(dir string) (dirSyncer, error) {
		f, err := os.Open(dir)
		if err != nil {
			return nil, err
		}
		return f, nil
	}
)

// Replace installs binary over the file at exe, following links to the real
// file. The candidate is written beside it and must report version before an
// atomic rename, so a failure at any step leaves the old binary in place.
func Replace(ctx context.Context, exe string, binary []byte, version string, smoke SmokeFunc) (err error) {
	target, err := filepath.EvalSymlinks(exe)
	if err != nil {
		return fmt.Errorf("find the running binary: %w", err)
	}
	if managed(target) {
		return fmt.Errorf("%w (%s): upgrade it there, for example with brew upgrade --cask %s", ErrManaged, target, caskOf(target))
	}
	st, err := statFile(target)
	if err != nil {
		return fmt.Errorf("find the running binary: %w", err)
	}
	tmp, err := createTemp(filepath.Dir(target), ".herdsman-update-*")
	if err != nil {
		return fmt.Errorf("write beside the binary: %w", err)
	}
	defer func() {
		if err != nil {
			os.Remove(tmp.Name())
		}
	}()
	_, err = tmp.Write(binary)
	if err == nil {
		err = tmp.Chmod(st.Mode().Perm())
	}
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("write the new binary: %w", err)
	}
	out, err := smoke(ctx, tmp.Name())
	if err != nil {
		return fmt.Errorf("the new binary does not run: %w", err)
	}
	if !reportsVersion(out, version) {
		err = fmt.Errorf("the new binary reports %q, not version %s", strings.TrimSpace(out), version)
		return err
	}
	if err = os.Rename(tmp.Name(), target); err != nil {
		return fmt.Errorf("replace the binary: %w", err)
	}
	return syncDir(filepath.Dir(target))
}

// sameBinary says whether the file was neither replaced nor written between
// two looks at it.
func sameBinary(before, now os.FileInfo) bool {
	return os.SameFile(before, now) && before.Size() == now.Size() && before.ModTime().Equal(now.ModTime())
}

// lockBinary holds the folder of the real binary, so that the last look at the
// binary and its replacement are one step among updates. The lock leaves no
// file behind and the kernel drops it if the process dies. A filesystem that
// cannot lock a folder does not stop an update: the look alone stays. The only
// error is that ctx ended while another update held the folder.
func lockBinary(ctx context.Context, exe string) (unlock func(), err error) {
	target, err := filepath.EvalSymlinks(exe)
	if err != nil {
		return func() {}, nil
	}
	dir, err := os.Open(filepath.Dir(target))
	if err != nil {
		return func() {}, nil
	}
	for {
		err := syscall.Flock(int(dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
			return func() { dir.Close() }, nil
		}
		select {
		case <-ctx.Done():
			dir.Close()
			return nil, fmt.Errorf("another update holds %s: %w", filepath.Dir(target), ctx.Err())
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func reportsVersion(out, version string) bool {
	return regexp.MustCompile(`(^|\s)` + regexp.QuoteMeta(version) + `(\s|$)`).MatchString(out)
}

// syncDir makes the rename durable. Some filesystems refuse to sync a folder;
// the rename has happened by then, so only a real I/O error counts.
func syncDir(dir string) error {
	d, err := openDir(dir)
	if err != nil {
		return nil
	}
	defer d.Close()
	if err := d.Sync(); err != nil && !errors.Is(err, os.ErrInvalid) {
		return fmt.Errorf("sync %s: %w", dir, err)
	}
	return nil
}
