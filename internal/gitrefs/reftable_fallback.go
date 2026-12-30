package gitrefs

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/arafathusayn/herdsman/internal/gitrun"
)

// SetRunner makes the reader's git calls go through runner, so that they share
// its trace. Set it before the first read.
func (r *Reader) SetRunner(runner *gitrun.Runner) { r.git = runner }

func (r *Reader) runGit(ctx context.Context, args ...string) (string, error) {
	// --git-dir, not -C: discovery could answer from a repository around gitDir.
	// An explicit git directory makes git assume a working tree, though, so a
	// bare layout whose config leaves core.bare to discovery has to say so. That
	// holds only for a git directory opened as itself: from a checkout, git
	// answers correctly with no flag.
	global := []string{"--git-dir=" + r.gitDir}
	if r.openedOnGitDir && r.currentState().bareUnset && filepath.Base(r.commonDir) != ".git" {
		global = append(global, "-c", "core.bare=true")
	}
	runner := r.git
	if runner == nil {
		runner = &gitrun.Runner{}
	}
	result, err := runner.Run(ctx, r.gitDir, append(global, args...)...)
	if err != nil {
		return "", fmt.Errorf("gitrefs: git %s: %w", args[0], err)
	}
	return string(result.Stdout), nil
}

func (r *Reader) forkRefs(ctx context.Context) ([]Ref, error) {
	out, err := r.runGit(ctx, "for-each-ref", "--format=%(refname)%00%(objectname)%00%(symref)")
	if err != nil {
		return nil, err
	}
	return parseForEachRef(out)
}

func (r *Reader) forkHeads(ctx context.Context) ([]Head, error) {
	out, err := r.runGit(ctx, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return nil, err
	}
	heads, err := parseWorktreeList(out)
	if err != nil {
		return nil, err
	}
	return r.resolveListed(heads)
}

// resolveListed makes the paths of a list absolute. A newer git does it itself;
// an older one prints a relative gitdir as it is written.
func (r *Reader) resolveListed(heads []Head) ([]Head, error) {
	resolved := false
	for i := range heads {
		if filepath.IsAbs(heads[i].Path) {
			continue
		}
		path, err := r.entryPath(heads[i].Path)
		if err != nil {
			return nil, err
		}
		heads[i].Path, resolved = path, true
	}
	if resolved {
		// git sorted the text it printed. The first is the main one.
		slices.SortStableFunc(heads[1:], func(a, b Head) int { return strings.Compare(a.Path, b.Path) })
	}
	return heads, nil
}

// entryPath finds where a relative path of the list leads. It counts from the
// folder of its entry under worktrees, which the list does not name, so the
// entries that hold the same text have to agree on one place.
func (r *Reader) entryPath(listed string) (string, error) {
	root := filepath.Join(r.commonDir, "worktrees")
	entries, err := os.ReadDir(root)
	if err != nil {
		return "", fmt.Errorf("gitrefs: git lists a worktree at the relative path %q: %w", listed, err)
	}
	found := ""
	for _, entry := range entries {
		gitDir := filepath.Join(root, entry.Name())
		data, err := os.ReadFile(filepath.Join(gitDir, "gitdir"))
		if err != nil || gitdirTree(data) != listed {
			continue
		}
		path := filepath.Join(gitDir, listed)
		if found != "" && found != path {
			return "", fmt.Errorf("gitrefs: git lists a worktree at the relative path %q, which can be %s or %s", listed, found, path)
		}
		found = path
	}
	if found == "" {
		return "", fmt.Errorf("gitrefs: git lists a worktree at the relative path %q, and no entry in %s has it", listed, root)
	}
	return found, nil
}

// gitdirTree is the worktree that the text of a gitdir file names, as git reads
// it: trim the right end only, and take /.git off the text as written.
func gitdirTree(data []byte) string {
	return strings.TrimSuffix(strings.TrimRight(string(data), gitSpace), "/.git")
}

func parseForEachRef(out string) ([]Ref, error) {
	var refs []Ref
	for line := range strings.Lines(out) {
		fields := strings.Split(strings.TrimSuffix(line, "\n"), "\x00")
		if len(fields) != 3 {
			return nil, fmt.Errorf("gitrefs: unexpected for-each-ref line: %q", line)
		}
		refs = append(refs, Ref{Name: fields[0], Object: fields[1], Symref: fields[2]})
	}
	return refs, nil
}

// parseWorktreeList reads git worktree list --porcelain -z: NUL-terminated
// attributes, with an empty attribute after each worktree.
func parseWorktreeList(out string) ([]Head, error) {
	var heads []Head
	var current Head
	for attribute := range strings.SplitSeq(out, "\x00") {
		if attribute != "" {
			key, value, _ := strings.Cut(attribute, " ")
			switch key {
			case "worktree":
				current.Path = value
			case "HEAD":
				current.Object = value
			case "branch":
				current.Branch = value
			case "bare":
				current.State = HeadBare
			}
			continue
		}
		if current == (Head{}) {
			continue
		}
		if current.Path == "" {
			return nil, errors.New("gitrefs: worktree list record has no path")
		}
		heads = append(heads, classifyHead(current))
		current = Head{}
	}
	return heads, nil
}

// classifyHead sets the state. A broken HEAD arrives as a null object with no
// branch and is reported as detached at nothing.
func classifyHead(head Head) Head {
	null := strings.Trim(head.Object, "0") == ""
	if null {
		head.Object = ""
	}
	switch {
	case head.State == HeadBare:
	case head.Branch == "":
		head.State = HeadDetached
	case null:
		head.State = HeadUnborn
	default:
		head.State = HeadAttached
	}
	return head
}
