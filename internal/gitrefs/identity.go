package gitrefs

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Identity tells one working tree from another that has the same path, branch
// and commit. Two of one tree are equal for as long as it stays where it is.
type Identity struct {
	// GitDir is the folder git keeps about the tree. It stays the same when
	// git moves the tree.
	GitDir string `json:"git_dir"`
	// Made is when git made that folder, because git gives the name of a
	// removed worktree to the next one. It is empty for a repository of its own.
	Made string `json:"made,omitempty"`
	// Root is the folder the tree stands in, with every link followed.
	Root string `json:"root"`
}

// IdentityAt reads the identity of the working tree that git lists at path. It
// fails when the folder there is not the one git means, as after a move by hand.
func IdentityAt(commonDir, path string) (Identity, error) {
	dotGit := filepath.Join(path, ".git")
	info, err := os.Stat(dotGit)
	if errors.Is(err, fs.ErrNotExist) {
		return identityOfMissing(commonDir, path)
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
		// Only what git keeps about a linked worktree says where its tree is.
		if exists(filepath.Join(gitDir, "commondir")) {
			listed, err := listedPath(gitDir)
			if err != nil {
				return Identity{}, err
			}
			if inPlace(listed) != inPlace(path) {
				return Identity{}, fmt.Errorf("the folder at %s is no longer the worktree that git lists there; run git worktree repair first", path)
			}
		}
	}
	if gitDir, err = filepath.EvalSymlinks(gitDir); err != nil {
		return Identity{}, err
	}
	root, err := filepath.EvalSymlinks(path)
	if err != nil {
		return Identity{}, err
	}
	return Identity{GitDir: gitDir, Made: madeAt(gitDir), Root: root}, nil
}

// identityOfMissing finds what git keeps about a worktree whose folder is gone.
func identityOfMissing(commonDir, path string) (Identity, error) {
	folder, err := filepath.EvalSymlinks(filepath.Join(commonDir, "worktrees"))
	if err != nil {
		return Identity{}, fmt.Errorf("no worktree is listed at %s: %w", path, err)
	}
	entries, err := os.ReadDir(folder)
	if err != nil {
		return Identity{}, err
	}
	for _, entry := range entries {
		gitDir := filepath.Join(folder, entry.Name())
		if listed, err := listedPath(gitDir); err == nil && inPlace(listed) == inPlace(path) {
			return Identity{GitDir: gitDir, Made: madeAt(gitDir), Root: inPlace(path)}, nil
		}
	}
	return Identity{}, fmt.Errorf("no worktree is listed at %s", path)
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

// madeAt reads when git made an administrative folder. Git writes its commondir
// file then and never again.
func madeAt(gitDir string) string {
	info, err := os.Stat(filepath.Join(gitDir, "commondir"))
	if err != nil {
		return ""
	}
	return info.ModTime().UTC().Format(time.RFC3339Nano)
}
