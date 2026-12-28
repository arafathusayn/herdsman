package installation

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// ErrOpenFolder reports a folder that others can reach. The error with it has the command
// that repairs it, because the rights of a folder that was there before are its owner's.
var ErrOpenFolder = errors.New("the folder has to be a real one, belong to this user and be closed to everybody else")

// place is the real folder behind the name that the owner gave.
type place string

func (p place) data() string     { return filepath.Join(string(p), "data") }
func (p place) settings() string { return filepath.Join(string(p), "settings.json") }

// part is where the settings are written before they get their name. The id in it is
// random, so a file of this name is ours.
func (p place) part(installation string) string {
	return filepath.Join(string(p), "settings-"+installation+".part")
}

// find follows the links in the name once, as the system does. All that comes after uses
// the result, so that nothing is checked in one folder and written to another.
func (f Folder) find() (place, error) {
	path, err := filepath.EvalSymlinks(string(f))
	if err != nil {
		return "", err
	}
	if path, err = filepath.Abs(path); err != nil {
		return "", err
	}
	return place(path), checkFolder(path)
}

func checkFolder(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%w: %s is none", ErrOpenFolder, path)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	return checkAccess(path, info.Mode(), ok && int(stat.Uid) == os.Geteuid())
}

func checkAccess(path string, mode os.FileMode, own bool) error {
	if !own {
		return fmt.Errorf("%w; it belongs to somebody else. Run as root: chown %d %s && chmod 700 %[3]s", ErrOpenFolder, os.Geteuid(), quote(path))
	}
	if mode.Perm()&0o077 != 0 {
		return fmt.Errorf("%w. Run: chmod 700 %s", ErrOpenFolder, quote(path))
	}
	return nil
}

// quote writes a path as one word for a shell.
func quote(path string) string { return "'" + strings.ReplaceAll(path, "'", `'\''`) + "'" }
