package wtree

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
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

// repositoryWork is what only the repository of a submodule has, or the tree's
// own when it names none.
type repositoryWork struct{ submodule, work string }

func (w repositoryWork) String() string {
	if w.submodule == "" {
		return "its own repository has " + w.work
	}
	return "the submodule " + w.submodule + " has " + w.work
}

// notInTheSnapshot lists the submodules with work that the snapshot of a tree
// does not hold, in their folders and in their repositories.
func notInTheSnapshot(ctx context.Context, git *gitrun.Runner, req CleanRequest, m *snapshot.Manifest) ([]UnsavedSubmodule, error) {
	unsaved, err := UnsavedSubmodules(ctx, git, req.Path, m.Rebuildable)
	if err != nil {
		return nil, err
	}
	dirs, err := req.gitDirs(m)
	if err != nil {
		return nil, err
	}
	names := map[string]string{}
	if err := checkouts(ctx, git, "", req.Path, names); err != nil {
		return nil, err
	}
	repositories, err := repositoriesWithWork(ctx, git, req.Path, req.Head, dirs, names)
	if err != nil {
		return nil, err
	}
	// These are elsewhere. They do not go with the tree, and are in no snapshot.
	for _, repo := range slices.Sorted(maps.Keys(names)) {
		work, err := onlyHere(ctx, git, repo, "")
		if err != nil {
			return nil, err
		}
		repositories = append(repositories, workOf(names[repo], work)...)
	}
	for _, repository := range repositories {
		if repository.submodule == "" {
			continue
		}
		at := slices.IndexFunc(unsaved, func(u UnsavedSubmodule) bool { return u.Submodule == repository.submodule })
		if at < 0 {
			at, unsaved = len(unsaved), append(unsaved, UnsavedSubmodule{Submodule: repository.submodule})
		}
		// This one also says on which ref they are.
		rest := slices.DeleteFunc(unsaved[at].Work, func(work string) bool { return work == headOnlyHere })
		unsaved[at].Work = append(rest, "it has "+repository.work)
	}
	return unsaved, nil
}

// repositoriesWithWork names what only the repositories are known to have that
// go with a tree: those of its submodules, checked out or not, and its own when
// it is a clone. The commit head is judged with the tree itself. This tells a
// person of work to publish. It finds not all, and nothing depends on it,
// because the git directories are kept. It takes each that it looked at out of
// names, which has the checkouts.
func repositoriesWithWork(ctx context.Context, git *gitrun.Runner, tree, head string, dirs []snapshot.GitDir, names map[string]string) ([]repositoryWork, error) {
	var found []repositoryWork
	for _, dir := range dirs {
		name, besides := "", ""
		if dir.Place == snapshot.KeptOwn {
			besides = head
		} else {
			rel, err := filepath.Rel(tree, filepath.Dir(dir.Path))
			if err != nil {
				return nil, err
			}
			name = takeName(names, dir.Path, filepath.ToSlash(rel))
		}
		if dir.Path == filepath.Join(tree, ".git") || name != "" {
			work, err := onlyHere(ctx, git, dir.Path, besides)
			if err != nil {
				return nil, err
			}
			found = append(found, workOf(name, work)...)
		}
		nested, err := submodulesWithWork(ctx, git, filepath.Join(dir.Path, gitrefs.ModulesDir), name, names)
		if err != nil {
			return nil, err
		}
		found = append(found, nested...)
	}
	return found, nil
}

func workOf(submodule string, work []string) []repositoryWork {
	var found []repositoryWork
	for _, one := range work {
		found = append(found, repositoryWork{submodule, one})
	}
	return found
}

// checkouts adds the git directory of every submodule that is checked out in the
// repository, and in those below it, with its path in the tree. Git's own name
// for a submodule can be another one, and its git directory can be anywhere.
func checkouts(ctx context.Context, git *gitrun.Runner, name, full string, names map[string]string) error {
	links, err := gitlinks(ctx, git, full)
	if err != nil {
		return err
	}
	for _, link := range links {
		folder := filepath.Join(full, link.path)
		if _, err := os.Lstat(filepath.Join(folder, ".git")); err != nil {
			continue
		}
		at, err := git.Run(ctx, folder, "rev-parse", "--absolute-git-dir")
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			continue // The look at the folders says so.
		}
		real, err := filepath.EvalSymlinks(strings.TrimSuffix(string(at.Stdout), "\n"))
		if err != nil {
			return err
		}
		if _, known := names[real]; known {
			continue
		}
		names[real] = path.Join(name, link.path)
		if err := checkouts(ctx, git, names[real], folder, names); err != nil {
			return err
		}
	}
	return nil
}

// takeName returns the path of the submodule that has the git directory, and
// takes it out. It is otherwise when that is not checked out.
func takeName(names map[string]string, gitDir, otherwise string) string {
	real, err := filepath.EvalSymlinks(gitDir)
	if name, ok := names[real]; err == nil && ok {
		delete(names, real)
		return name
	}
	return otherwise
}

// submodulesWithWork looks through a folder of submodule repositories. A name
// can have slashes, and each repository can have such a folder of its own.
func submodulesWithWork(ctx context.Context, git *gitrun.Runner, folder, name string, names map[string]string) ([]repositoryWork, error) {
	entries, err := os.ReadDir(folder)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	var found []repositoryWork
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		below, module := filepath.Join(folder, entry.Name()), path.Join(name, entry.Name())
		if _, err := os.Lstat(filepath.Join(below, "HEAD")); err == nil {
			module = takeName(names, below, module)
			work, err := onlyHere(ctx, git, below, "")
			if err != nil {
				return nil, err
			}
			found = append(found, workOf(module, work)...)
			below = filepath.Join(below, gitrefs.ModulesDir)
		}
		nested, err := submodulesWithWork(ctx, git, below, module, names)
		if err != nil {
			return nil, err
		}
		found = append(found, nested...)
	}
	return found, nil
}

// onlyHere says what a repository has that no remote is known to have: a stash,
// and commits on its other refs or its HEAD, but not the commit besides and what
// leads to it.
func onlyHere(ctx context.Context, git *gitrun.Runner, repo, besides string) ([]string, error) {
	// The recorded working tree can be gone, and git needs one to exist.
	run := func(args ...string) (string, error) {
		out, err := git.Run(ctx, repo, append([]string{"--git-dir=.", "--work-tree=."}, args...)...)
		return strings.TrimSpace(string(out.Stdout)), err
	}
	not := []string{"--not", "--remotes"}
	if besides != "" {
		not = append(not, besides)
	}
	var work []string
	stash, err := run("for-each-ref", "--format=%(refname)", stashRef)
	if err == nil && stash != "" {
		// In this folder the ref is a file too, and the end of the revisions says
		// which one is meant.
		stash, err = run(append(append([]string{"rev-list", "-n", "1", stashRef}, not...), "--")...)
	}
	if err != nil {
		work = append(work, "a stash that cannot be read: "+err.Error())
	} else if stash != "" {
		work = append(work, "commits on no remote, on "+stashRef)
	}
	commit, err := run(append([]string{"rev-list", "-n", "1", "--exclude=" + ownRefs + "*", "--exclude=" + stashRef, "--all"}, not...)...)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		return append(work, "commits that cannot be read: "+err.Error()), nil
	}
	if commit == "" {
		return work, nil
	}
	refs, err := run("for-each-ref", "--contains", commit, "--format=%(refname)")
	if err != nil {
		return nil, err
	}
	at := "a detached HEAD"
	for _, ref := range strings.Fields(refs) {
		if !strings.HasPrefix(ref, "refs/remotes/") && !strings.HasPrefix(ref, ownRefs) && ref != stashRef {
			at = ref
			break
		}
	}
	return append(work, "commits on no remote, on "+at), nil
}

const stashRef = "refs/stash"

// ownRefs are the refs herdsman makes for itself, as for a snapshot.
const ownRefs = "refs/herdsman/"
