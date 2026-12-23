package gitrefs

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/arafathusayn/herdsman/internal/sys"
)

// Identity tells one working tree from another that has the same path, branch
// and commit. Two of one tree are equal for as long as it stays where it is.
type Identity struct {
	// GitDir is the folder git keeps about the tree. It stays the same when
	// git moves the tree.
	GitDir string `json:"git_dir"`
	// GitDirID is what the file system knows that folder by, because another
	// one can come to have its path.
	GitDirID string `json:"git_dir_id"`
	// Made is when git made that folder, if that can be told.
	Made string `json:"made,omitempty"`
	// Root is the folder the tree stands in, with every link followed.
	Root string `json:"root,omitempty"`
	// RootID is what the file system knows Root by.
	RootID string `json:"root_id,omitempty"`
}

// IdentityAt reads the identity of the working tree that git lists at path. It
// fails when no checkout stands there and when the one there is not the one git
// means, as after a move by hand.
func IdentityAt(commonDir, path string) (Identity, error) {
	dotGit := filepath.Join(path, ".git")
	info, err := os.Stat(dotGit)
	if errors.Is(err, fs.ErrNotExist) {
		return Identity{}, fmt.Errorf("no checkout stands at %s", path)
	}
	if err != nil {
		return Identity{}, err
	}
	gitDir := dotGit
	if !info.IsDir() {
		data, err := os.ReadFile(dotGit)
		if err != nil {
			return Identity{}, err
		}
		target, ok := strings.CutPrefix(string(data), "gitdir:")
		if !ok {
			return Identity{}, fmt.Errorf("gitrefs: %s names no git directory", dotGit)
		}
		gitDir = joinFrom(path, trimGitSpace(target))
	}
	if gitDir, err = filepath.EvalSymlinks(gitDir); err != nil {
		return Identity{}, err
	}
	means, err := listsAt(commonDir, gitDir, path)
	if err != nil {
		return Identity{}, err
	}
	if !means {
		return Identity{}, fmt.Errorf("the folder at %s is no longer the worktree that git lists there; run git worktree repair first", path)
	}
	root, err := filepath.EvalSymlinks(path)
	if err != nil {
		return Identity{}, err
	}
	identity, err := IdentityOf(gitDir)
	if err != nil {
		return Identity{}, err
	}
	identity.Root = root
	if identity.RootID, err = fileID(root); err != nil {
		return Identity{}, err
	}
	return identity, nil
}

// IdentityOf reads what the folder that git keeps about a tree says alone. That
// part stays the same when git moves the tree, and when the tree is gone.
func IdentityOf(gitDir string) (Identity, error) {
	id, err := fileID(gitDir)
	return Identity{GitDir: gitDir, GitDirID: id, Made: madeAt(gitDir)}, err
}

// SameTree says whether two identities are of one tree, wherever it stands and
// wherever its repository was moved to.
func (id Identity) SameTree(other Identity) bool {
	return id.GitDirID != "" && id.GitDirID == other.GitDirID && id.Made == other.Made
}

// IsRoot says whether the folder at path is the one the tree stood in, wherever
// it was moved to.
func (id Identity) IsRoot(path string) bool {
	now, err := fileID(path)
	return err == nil && now == id.RootID
}

// ModulesDir is the folder in a git directory that holds the repositories of
// its submodules.
const ModulesDir = "modules"

// Retire removes what git keeps about this linked worktree, once its checkout
// was taken from path. It removes nothing else: git's own command goes by the
// path, where another checkout can stand by now. With modules set, the
// repositories of the submodules are moved there first, if there are any.
func (id Identity) Retire(path, modules string) error {
	kept := func(reason string) error {
		return fmt.Errorf("git's record %s of the worktree that was at %s stays: %s", id.GitDir, path, reason)
	}
	listed, err := listedPath(id.GitDir)
	switch {
	case err != nil:
		return kept(err.Error())
	case !SamePlace(listed, path):
		return kept("it is about the worktree at " + listed)
	case exists(filepath.Join(id.GitDir, "locked")):
		return kept("it is locked")
	}
	if now, ok := FindGitDir(path); ok && SamePlace(now, id.GitDir) {
		return kept("a checkout there uses it")
	}
	// Out of git's sight first, so that what is removed is what was looked at.
	aside, err := os.MkdirTemp(filepath.Dir(filepath.Dir(id.GitDir)), "retired-")
	if err != nil {
		return kept(err.Error())
	}
	defer os.Remove(aside)
	moved := filepath.Join(aside, filepath.Base(id.GitDir))
	if err := os.Rename(id.GitDir, moved); err != nil {
		return kept(err.Error())
	}
	if now, err := IdentityOf(moved); err != nil || !now.SameTree(id) {
		return errors.Join(kept("it is another worktree's by now"), os.Rename(moved, id.GitDir))
	}
	if modules != "" {
		if err := os.Rename(filepath.Join(moved, ModulesDir), modules); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return errors.Join(kept(err.Error()), os.Rename(moved, id.GitDir))
		}
	}
	return os.RemoveAll(moved)
}

// Check refuses when the tree that stands at path is not the one with this
// identity.
func (id Identity) Check(commonDir, path string) error {
	now, err := IdentityAt(commonDir, path)
	if err != nil {
		return err
	}
	if now != id {
		return fmt.Errorf("%s is no longer the same worktree, but another one", path)
	}
	return nil
}

// listsAt says whether the repository means the tree of gitDir when it speaks of
// path. Only what git keeps about a linked worktree says where its tree is; a
// repository of its own is meant where no linked worktree is listed.
func listsAt(commonDir, gitDir, path string) (bool, error) {
	folder, err := filepath.EvalSymlinks(filepath.Join(commonDir, "worktrees"))
	if errors.Is(err, fs.ErrNotExist) {
		return !exists(filepath.Join(gitDir, "commondir")), nil
	}
	if err != nil {
		return false, err
	}
	if exists(filepath.Join(gitDir, "commondir")) {
		listed, err := listedPath(gitDir)
		return filepath.Dir(gitDir) == folder && inPlace(listed) == inPlace(path), err
	}
	linked, err := LinkedTrees(commonDir)
	return !slices.ContainsFunc(linked, func(tree LinkedTree) bool { return SamePlace(tree.Path, path) }), err
}

// LinkedTree is a linked worktree as git lists it, whether or not it stands.
type LinkedTree struct {
	Path   string
	GitDir string // The folder git keeps about it.
}

// LinkedTrees lists a repository's linked worktrees.
func LinkedTrees(commonDir string) ([]LinkedTree, error) {
	folder := filepath.Join(commonDir, "worktrees")
	entries, err := os.ReadDir(folder)
	if isAbsent(err) {
		return nil, nil
	}
	var trees []LinkedTree
	for _, entry := range entries {
		gitDir := filepath.Join(folder, entry.Name())
		if path, err := listedPath(gitDir); err == nil {
			trees = append(trees, LinkedTree{Path: path, GitDir: gitDir})
		}
	}
	return trees, err
}

// listedPath is where git expects the tree of an administrative folder.
func listedPath(gitDir string) (string, error) {
	data, err := os.ReadFile(filepath.Join(gitDir, "gitdir"))
	if err != nil {
		return "", err
	}
	return joinFrom(gitDir, strings.TrimSuffix(strings.TrimRight(string(data), gitSpace), "/.git")), nil
}

// inPlace follows the links that lead to a path, but not the path itself, so
// that a link is told from the folder it leads to.
func inPlace(path string) string {
	folder, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil {
		return filepath.Clean(path)
	}
	return filepath.Join(folder, filepath.Base(path))
}

// SamePlace says whether two paths name one place, whatever stands there.
func SamePlace(a, b string) bool { return inPlace(a) == inPlace(b) }

// fileID is what the file system knows a folder by: its number and, because a
// number is given again, when it was made where that is kept. Its device is left
// out, because a device can have another number after a restart.
func fileID(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Ino == 0 {
		return "", fmt.Errorf("gitrefs: the file system does not identify %s", path)
	}
	id := fmt.Sprint(stat.Ino)
	if born := sys.BornAt(path); !born.IsZero() {
		id += fmt.Sprintf(":%d", born.UnixNano())
	}
	return id, nil
}

// madeAt reads when git made the folder it keeps about a tree. Of a linked
// worktree that is its commondir file, which git writes then and never again.
func madeAt(gitDir string) string {
	made := sys.BornAt(gitDir)
	if info, err := os.Stat(filepath.Join(gitDir, "commondir")); err == nil {
		made = info.ModTime()
	}
	if made.IsZero() {
		return ""
	}
	return made.UTC().Format(time.RFC3339Nano)
}

// MadeAfter says whether the tree is known to be younger than a moment that was
// kept in whole seconds.
func (id Identity) MadeAfter(moment time.Time) bool {
	made, err := time.Parse(time.RFC3339Nano, id.Made)
	return err == nil && made.Truncate(time.Second).After(moment)
}
