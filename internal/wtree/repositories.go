package wtree

import (
	"context"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/arafathusayn/herdsman/internal/gitrefs"
	"github.com/arafathusayn/herdsman/internal/gitrun"
)

// repositoriesWithWork names what only the repositories have that go with a
// tree: those of its submodules, checked out or not, and its own when it is a
// clone. The commit head is judged with the tree itself.
func repositoriesWithWork(ctx context.Context, git *gitrun.Runner, tree, head string) ([]string, error) {
	gitDir, ok := gitrefs.FindGitDir(tree)
	if !ok {
		return nil, gitrefs.ErrNotRepository
	}
	var found []string
	if gitDir == filepath.Join(tree, ".git") {
		work, err := onlyHere(ctx, git, gitDir, head)
		if err != nil {
			return nil, err
		}
		if work != "" {
			found = append(found, "its own repository has "+work)
		}
	}
	nested, err := submodulesWithWork(ctx, git, filepath.Join(gitDir, gitrefs.ModulesDir), "")
	return append(found, nested...), err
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
// and what leads to it. One that cannot be read has something, as far as is
// known.
func onlyHere(ctx context.Context, git *gitrun.Runner, repo, besides string) (string, error) {
	if trees, err := gitrefs.LinkedTrees(repo); err != nil {
		return "", err
	} else if len(trees) > 0 {
		return "a worktree of its own at " + trees[0].Path, nil
	}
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
