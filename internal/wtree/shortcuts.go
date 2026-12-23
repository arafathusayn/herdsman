package wtree

import (
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
)

// SelectorKind says what a worktree selector refers to.
type SelectorKind int

const (
	SelectName         SelectorKind = iota + 1 // A task, a branch or a path.
	SelectDefault                              // ^ the default branch.
	SelectCurrent                              // @ the worktree around the current folder.
	SelectPrevious                             // - the worktree used last.
	SelectPullRequest                          // pr:<n> or a pull request link.
	SelectMergeRequest                         // mr:<n> or a merge request link.
)

// Selector is a parsed command-line worktree reference.
type Selector struct {
	Kind   SelectorKind
	Value  string // The name, for SelectName.
	Number int    // The request number.
	Repo   string // owner/name from a link; empty for pr:<n> and mr:<n>.
}

// ErrNeedsFetch reports a selector that names a remote request: the caller has
// to fetch it before any local worktree can answer.
var ErrNeedsFetch = errors.New("the selector names a remote request; fetch it first")

// ParseSelector reads one selector.
func ParseSelector(text string) (Selector, error) {
	switch text {
	case "":
		return Selector{}, errors.New("empty worktree selector")
	case "^":
		return Selector{Kind: SelectDefault}, nil
	case "@":
		return Selector{Kind: SelectCurrent}, nil
	case "-":
		return Selector{Kind: SelectPrevious}, nil
	}
	if rest, ok := strings.CutPrefix(text, "pr:"); ok {
		return requestSelector(SelectPullRequest, rest, "", text)
	}
	if rest, ok := strings.CutPrefix(text, "mr:"); ok {
		return requestSelector(SelectMergeRequest, rest, "", text)
	}
	if strings.HasPrefix(text, "https://") || strings.HasPrefix(text, "http://") {
		return parseRequestURL(text)
	}
	return Selector{Kind: SelectName, Value: text}, nil
}

func requestSelector(kind SelectorKind, number, repo, original string) (Selector, error) {
	if number == "" || strings.Trim(number, "0123456789") != "" {
		return Selector{}, fmt.Errorf("invalid request number in %q", original)
	}
	n, err := strconv.Atoi(number)
	if err != nil || n <= 0 {
		return Selector{}, fmt.Errorf("invalid request number in %q", original)
	}
	return Selector{Kind: kind, Number: n, Repo: repo}, nil
}

// parseRequestURL accepts any host, so that self-hosted forges work. Pages
// under a request, such as /files, name the same request.
func parseRequestURL(text string) (Selector, error) {
	parsed, err := url.Parse(text)
	if err != nil {
		return Selector{}, fmt.Errorf("invalid link %q: %w", text, err)
	}
	segments := strings.Split(strings.Trim(parsed.Path, "/"), "/")
	for i, segment := range segments {
		if segment == "pull" && i >= 2 && i+1 < len(segments) {
			return requestSelector(SelectPullRequest, segments[i+1], strings.Join(segments[:i], "/"), text)
		}
		if segment == "merge_requests" && i >= 3 && segments[i-1] == "-" && i+1 < len(segments) {
			return requestSelector(SelectMergeRequest, segments[i+1], strings.Join(segments[:i-1], "/"), text)
		}
	}
	return Selector{}, fmt.Errorf("%q is not a pull request or merge request link", text)
}

// SelectContext is what a selector is resolved against.
type SelectContext struct {
	Rows     []Row
	Default  string // Short name of the default branch.
	Current  string // The caller's folder, absolute.
	Previous string // Task, branch or exact path used last.
}

// AmbiguousError reports a name that several worktrees share, so that it says
// nothing about which one is meant.
type AmbiguousError struct {
	Name  string
	Paths []string
}

func (e *AmbiguousError) Error() string {
	return fmt.Sprintf("%q names more than one worktree: %s; name one by its path", e.Name, strings.Join(e.Paths, ", "))
}

// ResolveSelector finds the worktree a selector means. A name is tried as a
// task, then a branch, then a path. A name that several worktrees share returns
// an AmbiguousError. Request selectors return ErrNeedsFetch.
func ResolveSelector(sel Selector, ctx SelectContext) (Row, error) {
	switch sel.Kind {
	case SelectDefault:
		if ctx.Default == "" {
			return Row{}, errors.New("this repository has no default branch to select")
		}
		if row, ok := findBranch(ctx.Rows, ctx.Default); ok {
			return row, nil
		}
		return Row{}, fmt.Errorf("no worktree has the default branch %q checked out", ctx.Default)
	case SelectCurrent:
		row, ok, err := selectPath(ctx.Rows, ctx.Current)
		if err != nil {
			return Row{}, fmt.Errorf("%q is not inside a worktree of this repository: %w", ctx.Current, err)
		}
		if ok {
			return row, nil
		}
		return Row{}, fmt.Errorf("%q is not inside a worktree of this repository", ctx.Current)
	case SelectPrevious:
		if ctx.Previous == "" {
			return Row{}, errors.New("no previous worktree yet")
		}
		if filepath.IsAbs(ctx.Previous) {
			// Exactly that tree: one around it is not the one that was left.
			at := slices.IndexFunc(ctx.Rows, func(row Row) bool { return row.Path == ctx.Previous })
			if at < 0 {
				return Row{}, fmt.Errorf("the previous worktree is no longer at %s", ctx.Previous)
			}
			return ctx.Rows[at], nil
		}
		return findName(ctx.Rows, ctx.Previous)
	case SelectPullRequest, SelectMergeRequest:
		return Row{}, fmt.Errorf("%w: number %d", ErrNeedsFetch, sel.Number)
	default:
		return findName(ctx.Rows, sel.Value)
	}
}

func findName(rows []Row, name string) (Row, error) {
	for _, named := range []func(Row) bool{
		func(row Row) bool { return row.Task == name },
		func(row Row) bool { return row.Branch == name },
	} {
		if row, found, err := onlyRow(rows, name, named); found || err != nil {
			return row, err
		}
	}
	if filepath.IsAbs(name) {
		row, ok, err := selectPath(rows, name)
		if err != nil {
			return Row{}, fmt.Errorf("no worktree matches %q: %w", name, err)
		}
		if ok {
			return row, nil
		}
	}
	return Row{}, fmt.Errorf("no worktree matches %q", name)
}

// onlyRow returns the one row that carries the name, or refuses when several do.
func onlyRow(rows []Row, name string, named func(Row) bool) (Row, bool, error) {
	var found []Row
	var paths []string
	for _, row := range rows {
		if named(row) {
			found, paths = append(found, row), append(paths, row.Path)
		}
	}
	switch len(found) {
	case 0:
		return Row{}, false, nil
	case 1:
		return found[0], true, nil
	}
	return Row{}, false, &AmbiguousError{Name: name, Paths: paths}
}

// TreeAt returns the worktree that stands at path itself, not one around it.
// Like any path it goes by the folder really reached, so that a worktree whose
// old path leads into another one is not taken for that one.
func TreeAt(rows []Row, path string) (Row, bool, error) {
	if !filepath.IsAbs(path) {
		return Row{}, false, nil
	}
	row, ok, err := selectPath(rows, path)
	if err != nil || !ok {
		return Row{}, false, err
	}
	target, err := follow(path)
	if err != nil {
		return Row{}, false, err
	}
	if at, err := follow(row.Path); err != nil || at != target {
		return Row{}, false, err
	}
	return row, true, nil
}

// selectPath is findPath for a path from outside: the worktree that opening the
// path would lead into. A path that cannot be followed selects nothing.
func selectPath(rows []Row, path string) (Row, bool, error) {
	target, err := follow(path)
	if err != nil {
		return Row{}, false, err
	}
	resolved := slices.Clone(rows)
	for i := range resolved {
		if at, err := follow(resolved[i].Path); err == nil {
			resolved[i].Path = at
		}
	}
	found, ok := findPath(resolved, target)
	if !ok {
		return Row{}, false, nil
	}
	// A worktree that was moved by hand stays listed at its old path. When that
	// path now leads into another worktree, the one listed there itself is meant.
	var here, listed []int
	for i := range resolved {
		if resolved[i].Path == found.Path {
			here = append(here, i)
			if filepath.Clean(rows[i].Path) == found.Path {
				listed = append(listed, i)
			}
		}
	}
	if len(here) > 1 && len(listed) == 1 {
		here = listed
	}
	if len(here) > 1 {
		return Row{}, false, fmt.Errorf("%s and %s both lead to %s; run git worktree repair or prune first", rows[here[0]].Path, rows[here[1]].Path, found.Path)
	}
	return rows[here[0]], true, nil
}

// follow resolves an absolute path one part at a time, as the kernel does: a
// link is followed where it stands, so ".." is the parent of the folder really
// reached. The end of the path may be missing, for a file yet to be made or a
// worktree that is gone, but nothing says where a ".." leads from there.
func follow(path string) (string, error) {
	at, missing := "/", false
	for _, part := range strings.Split(path, "/") {
		switch part {
		case "", ".":
		case "..":
			info, err := os.Lstat(at)
			if err != nil {
				return "", err
			}
			if !info.IsDir() {
				return "", &fs.PathError{Op: "open", Path: at, Err: syscall.ENOTDIR}
			}
			at = filepath.Dir(at)
		default:
			at = filepath.Join(at, part)
			if missing {
				continue
			}
			info, err := os.Lstat(at)
			switch {
			case errors.Is(err, fs.ErrNotExist):
				missing = true
			case err != nil:
				return "", err
			case info.Mode()&fs.ModeSymlink != 0:
				if at, err = filepath.EvalSymlinks(at); err != nil {
					return "", err
				}
			}
		}
	}
	return at, nil
}

func findBranch(rows []Row, branch string) (Row, bool) {
	for _, row := range rows {
		if row.Branch == branch {
			return row, true
		}
	}
	return Row{}, false
}

// findPath returns the deepest worktree containing path, comparing whole path
// components so that /src/abc is not inside /src/ab.
func findPath(rows []Row, path string) (Row, bool) {
	var found Row
	matched := false
	for _, row := range rows {
		if path != row.Path && !strings.HasPrefix(path, strings.TrimSuffix(row.Path, "/")+"/") {
			continue
		}
		if !matched || len(row.Path) > len(found.Path) {
			found, matched = row, true
		}
	}
	return found, matched
}
