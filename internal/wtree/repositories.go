package wtree

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/arafathusayn/herdsman/internal/gitrefs"
	"github.com/arafathusayn/herdsman/internal/gitrun"
	"github.com/arafathusayn/herdsman/internal/snapshot"
)

// checkMovable refuses a git directory that does not stay whole and usable when
// it is moved into the common folder and the tree is deleted. It returns its
// size.
func checkMovable(gitDir, tree, common string) (int64, error) {
	to, err := os.Stat(common)
	if err != nil {
		return 0, err
	}
	var leave []fs.FileInfo // What is not where it was afterwards.
	for _, folder := range []string{gitDir, tree} {
		info, err := os.Stat(folder)
		if err != nil {
			return 0, err
		}
		leave = append(leave, info)
	}
	var size int64
	err = filepath.WalkDir(gitDir, func(p string, d fs.DirEntry, err error) error {
		var info fs.FileInfo
		if err == nil {
			info, err = d.Info()
		}
		if errors.Is(err, fs.ErrNotExist) && p != gitDir {
			return nil
		}
		if err != nil {
			return fmt.Errorf("%w; the git directory %s has to be readable to be kept", err, gitDir)
		}
		if d.Name() == "objects" {
			// Git reads the file through a link too, and through one in its path.
			if err := checkAlternates(filepath.Join(p, "info", "alternates"), gitDir, leave, 0); err != nil {
				return err
			}
		}
		switch {
		case info.Sys().(*syscall.Stat_t).Dev != to.Sys().(*syscall.Stat_t).Dev:
			return fmt.Errorf("%s is on another volume than %s, where it is to be kept; move it to that volume first", p, common)
		case d.IsDir() && d.Name() == "worktrees":
			trees, err := gitrefs.LinkedTrees(filepath.Dir(p))
			for _, linked := range trees {
				if _, gone := os.Lstat(linked.Path); gone == nil {
					return fmt.Errorf("the worktree at %s needs %s, which goes with the tree; remove that worktree first", linked.Path, filepath.Dir(p))
				}
			}
			return err
		case d.Type()&fs.ModeSymlink != 0 && filepath.Base(filepath.Dir(p)) == "hooks":
			// It leads to a script in the tree as a rule, and has nothing itself.
		case d.Type()&fs.ModeSymlink != 0:
			target, err := os.Readlink(p)
			if err == nil && breaks(filepath.Dir(p), target, gitDir, leave) {
				err = fmt.Errorf("%s is a link to %s, which it would lose; put what it leads to in its place first", p, target)
			}
			return err
		case d.Type().IsRegular():
			size += info.Size()
		}
		return nil
	})
	return size, err
}

// breaks says whether a path that is written down in a folder of the git
// directory leads to nothing once that was moved and the tree is gone.
func breaks(folder, target, gitDir string, leave []fs.FileInfo) bool {
	if !filepath.IsAbs(target) {
		target = filepath.Join(folder, target)
		rel, err := filepath.Rel(gitDir, target)
		return err != nil || !filepath.IsLocal(rel)
	}
	paths := []string{target}
	if real, err := filepath.EvalSymlinks(target); err == nil {
		paths = append(paths, real)
	}
	for _, at := range paths {
		for ; ; at = filepath.Dir(at) {
			info, err := os.Stat(at)
			if err == nil && slices.ContainsFunc(leave, func(folder fs.FileInfo) bool { return os.SameFile(folder, info) }) {
				return true
			}
			if at == filepath.Dir(at) {
				break
			}
		}
	}
	return false
}

// checkAlternates follows the other object folders that a repository reads.
// Git follows them five deep.
func checkAlternates(file, gitDir string, leave []fs.FileInfo, depth int) error {
	data, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) || depth > 5 {
		return nil
	}
	if err != nil {
		return err
	}
	objects := filepath.Dir(filepath.Dir(file))
	for line := range strings.Lines(string(data)) {
		line = strings.TrimSuffix(line, "\n")
		if line == "" || line[0] == '#' {
			continue
		}
		if name, err := strconv.Unquote(line); err == nil {
			line = name
		}
		if breaks(objects, line, gitDir, leave) {
			return fmt.Errorf("%s borrows objects from %s, which it would lose; run git repack -a -d in that repository and remove the file first", file, line)
		}
		if !filepath.IsAbs(line) {
			line = filepath.Join(objects, line)
		}
		if err := checkAlternates(filepath.Join(line, "info", "alternates"), gitDir, leave, depth+1); err != nil {
			return err
		}
	}
	return nil
}

// repositoriesWithWork names what only the repositories are known to have that
// go with a tree: those of its submodules, checked out or not, and its own when
// it is a clone. The commit head is judged with the tree itself. This tells a
// person of work to publish. It finds not all, and nothing depends on it,
// because the git directories are kept.
func repositoriesWithWork(ctx context.Context, git *gitrun.Runner, tree, head string, dirs []snapshot.GitDir) ([]string, error) {
	var found []string
	for _, dir := range dirs {
		name, besides := "", ""
		if dir.Place == snapshot.KeptOwn {
			besides = head
		} else {
			rel, err := filepath.Rel(tree, filepath.Dir(dir.Path))
			if err != nil {
				return nil, err
			}
			name = filepath.ToSlash(rel)
		}
		if dir.Path == filepath.Join(tree, ".git") || name != "" {
			work, err := onlyHere(ctx, git, dir.Path, besides)
			if err != nil {
				return nil, err
			}
			if work != "" && name == "" {
				found = append(found, "its own repository has "+work)
			} else if work != "" {
				found = append(found, "the submodule "+name+" has "+work)
			}
		}
		nested, err := submodulesWithWork(ctx, git, filepath.Join(dir.Path, gitrefs.ModulesDir), name)
		if err != nil {
			return nil, err
		}
		found = append(found, nested...)
	}
	return found, nil
}

// submodulesWithWork looks through a folder of submodule repositories. A name
// can have slashes, and each repository can have such a folder of its own.
func submodulesWithWork(ctx context.Context, git *gitrun.Runner, folder, name string) ([]string, error) {
	entries, err := os.ReadDir(folder)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	var found []string
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		below, module := filepath.Join(folder, entry.Name()), path.Join(name, entry.Name())
		if _, err := os.Lstat(filepath.Join(below, "HEAD")); err == nil {
			work, err := onlyHere(ctx, git, below, "")
			if err != nil {
				return nil, err
			}
			if work != "" {
				found = append(found, "the submodule "+module+" has "+work)
			}
			below = filepath.Join(below, gitrefs.ModulesDir)
		}
		nested, err := submodulesWithWork(ctx, git, below, module)
		if err != nil {
			return nil, err
		}
		found = append(found, nested...)
	}
	return found, nil
}

// onlyHere says what a repository has that no remote is known to have, or "".
// All its refs count, with its stash and its HEAD, but not the commit besides
// and what leads to it.
func onlyHere(ctx context.Context, git *gitrun.Runner, repo, besides string) (string, error) {
	// The recorded working tree can be gone, and git needs one to exist.
	run := func(args ...string) (string, error) {
		out, err := git.Run(ctx, repo, append([]string{"--git-dir=.", "--work-tree=."}, args...)...)
		return strings.TrimSpace(string(out.Stdout)), err
	}
	list := []string{"rev-list", "-n", "1", "--exclude=" + ownRefs + "*", "--all", "--not", "--remotes"}
	if besides != "" {
		list = append(list, besides)
	}
	commit, err := run(list...)
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil {
		return "commits that cannot be read: " + err.Error(), nil
	}
	if commit == "" {
		return "", nil
	}
	refs, err := run("for-each-ref", "--contains", commit, "--format=%(refname)")
	if err != nil {
		return "", err
	}
	at := "a detached HEAD"
	for _, ref := range strings.Fields(refs) {
		if !strings.HasPrefix(ref, "refs/remotes/") && !strings.HasPrefix(ref, ownRefs) {
			at = ref
			break
		}
	}
	return "commits on no remote, on " + at, nil
}

// ownRefs are the refs herdsman makes for itself, as for a snapshot.
const ownRefs = "refs/herdsman/"
