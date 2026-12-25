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
	"sort"
	"strings"

	"github.com/arafathusayn/herdsman/internal/gitrun"
	"github.com/arafathusayn/herdsman/internal/snapshot"
)

// Inventory says, for every path in a worktree, why deleting it is allowed.
type Inventory struct {
	Captured       int
	Rebuildable    []string
	Submodules     []string // Initialized at their recorded commit, and all on a remote.
	Named          []string
	Uncaptured     []string
	UnmatchedNames []string
	// Reasons says why a path in Uncaptured or Named is unsaved, when known.
	Reasons map[string]string
}

// ValidateNamed refuses a name that could not be a path inside a worktree.
func ValidateNamed(names []string) error {
	for _, name := range names {
		_, badGlob := path.Match(name, "")
		if name == "" || path.IsAbs(name) || badGlob != nil || strings.Contains("/"+name+"/", "/../") {
			return fmt.Errorf("--force-irreversible: %q does not name a path inside the worktree", name)
		}
	}
	return nil
}

// matchName finds the first name covering rel: the path itself, a folder above
// it, or a glob matching either.
func matchName(names []string, rel string) (string, bool) {
	parts := strings.Split(rel, "/")
	for i := range parts {
		prefix := strings.Join(parts[:i+1], "/")
		for _, name := range names {
			// ValidateNamed has already rejected a pattern Match cannot read.
			if ok, _ := path.Match(name, prefix); ok {
				return name, true
			}
		}
	}
	return "", false
}

type inventoryWalk struct {
	root     string
	files    map[string]snapshot.FileRecord
	excluded map[string]snapshot.Exclusion
	names    []string
	used     map[string]bool
	out      *Inventory
	problems map[string]string
}

func (w *inventoryWalk) refuseOrName(rel string) {
	if name, ok := matchName(w.names, rel); ok {
		w.used[name] = true
		w.out.Named = append(w.out.Named, rel)
		return
	}
	w.out.Uncaptured = append(w.out.Uncaptured, rel)
}

const (
	modeTypeMask = 0o170000
	modeLink     = 0o120000
)

// unchanged compares the entry with its record. A symlink's size and time are
// the link's own, so replacing or retargeting one changes them as well.
func unchanged(record snapshot.FileRecord, info fs.FileInfo) bool {
	isLink := info.Mode()&fs.ModeSymlink != 0
	if isLink != (record.Mode&modeTypeMask == modeLink) || !isLink && !info.Mode().IsRegular() {
		return false
	}
	return record.Size == info.Size() && record.MTimeNS == info.ModTime().UnixNano()
}

func (w *inventoryWalk) visit(full string, d fs.DirEntry, err error) error {
	if err != nil {
		return err
	}
	if full == w.root {
		return nil
	}
	rel, err := filepath.Rel(w.root, full)
	if err != nil {
		return err
	}
	rel = filepath.ToSlash(rel)
	if rel == ".git" {
		if d.IsDir() {
			return filepath.SkipDir
		}
		return nil
	}
	if exclusion, ok := w.excluded[rel]; ok {
		problem, checked := w.problems[rel]
		switch {
		case exclusion.Reason == snapshot.ReasonRebuildable:
			w.out.Rebuildable = append(w.out.Rebuildable, rel)
		case exclusion.Reason == snapshot.ReasonSubmodule && checked && problem == "":
			w.out.Submodules = append(w.out.Submodules, rel)
		default:
			if problem != "" {
				w.out.Reasons[rel] = problem
			}
			w.refuseOrName(rel)
		}
		if d.IsDir() {
			return filepath.SkipDir
		}
		return nil
	}
	if d.IsDir() {
		return nil
	}
	info, err := d.Info()
	if err != nil {
		return err
	}
	if record, ok := w.files[rel]; ok && unchanged(record, info) {
		w.out.Captured++
		return nil
	}
	w.refuseOrName(rel)
	return nil
}

// TakeInventory walks the worktree and classifies every path against the
// manifest. A path changed since the snapshot counts as not captured, because
// the bytes on disk are not the bytes the snapshot holds. problems maps a
// submodule to what makes it unsaved, "" for one that can be fetched again; a
// submodule it does not list counts as unsaved.
func TakeInventory(root string, m *snapshot.Manifest, named []string, problems map[string]string) (*Inventory, error) {
	if err := ValidateNamed(named); err != nil {
		return nil, err
	}
	walk := &inventoryWalk{
		root: root, names: named, out: &Inventory{Reasons: map[string]string{}}, used: map[string]bool{}, problems: problems,
		files: make(map[string]snapshot.FileRecord, len(m.Files)), excluded: make(map[string]snapshot.Exclusion, len(m.Excluded)),
	}
	for _, record := range m.Files {
		walk.files[string(record.Path)] = record
	}
	for _, exclusion := range m.Excluded {
		walk.excluded[string(exclusion.Path)] = exclusion
	}
	if err := filepath.WalkDir(root, walk.visit); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	for _, name := range named {
		if !walk.used[name] {
			walk.out.UnmatchedNames = append(walk.out.UnmatchedNames, name)
		}
	}
	sort.Strings(walk.out.Uncaptured)
	sort.Strings(walk.out.Named)
	sort.Strings(walk.out.Rebuildable)
	sort.Strings(walk.out.Submodules)
	return walk.out, nil
}

// fullStatus lists everything whatever the repository's display settings say.
var fullStatus = []string{"status", "--porcelain", "--untracked-files=all", "--ignore-submodules=none"}

// hidesChanges finds tracked files marked so that git stops looking at them:
// status cannot vouch for those, so they count as unsaved.
func hidesChanges(ctx context.Context, git *gitrun.Runner, full string) (string, error) {
	listed, err := git.Run(ctx, full, "ls-files", "-z", "-v")
	if err != nil {
		return "", err
	}
	for _, entry := range strings.Split(string(listed.Stdout), "\x00") {
		if entry != "" && entry[0] != 'H' {
			return "it hides changes to tracked files: " + entry[2:], nil
		}
	}
	return "", nil
}

func ignoredIsRebuildable(rel string, patterns []string) bool {
	for _, part := range strings.Split(strings.TrimSuffix(rel, "/"), "/") {
		for _, pattern := range patterns {
			if ok, _ := path.Match(pattern, part); ok {
				return true
			}
		}
	}
	return false
}

// UnsavedSubmodule is a submodule with work that a snapshot does not hold.
type UnsavedSubmodule struct {
	Submodule string   `json:"submodule"` // Its path in the tree.
	Work      []string `json:"work"`      // Each kind of work, as "it has untracked files".
}

func (u UnsavedSubmodule) String() string {
	return "the submodule " + u.Submodule + " (" + strings.Join(u.Work, "; ") + ")"
}

// headOnlyHere is the work of a submodule whose HEAD is not published.
const headOnlyHere = "it has commits on no remote"

// unsavedIn says what in a submodule, and in those below it, exists nowhere else:
// nothing when fetching want again would give back everything but rebuildable
// files.
func unsavedIn(ctx context.Context, git *gitrun.Runner, name, full, want string, rebuildable []string) ([]UnsavedSubmodule, error) {
	if _, err := os.Lstat(filepath.Join(full, ".git")); err != nil {
		entries, readErr := os.ReadDir(full)
		if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
			return nil, readErr
		}
		if len(entries) > 0 {
			return []UnsavedSubmodule{{name, []string{"it is not initialized but holds files"}}}, nil
		}
		return nil, nil
	}
	var work []string
	head, err := git.Run(ctx, full, "rev-parse", "HEAD")
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(string(head.Stdout)) != want {
		work = append(work, "it moved from the recorded commit")
	}
	if hidden, err := hidesChanges(ctx, git, full); err != nil {
		return nil, err
	} else if hidden != "" {
		work = append(work, hidden)
	}
	status, err := git.Run(ctx, full, append(fullStatus, "-z", "--ignored")...)
	if err != nil {
		return nil, err
	}
	for _, entry := range strings.Split(string(status.Stdout), "\x00") {
		kind := "it has uncommitted changes"
		switch {
		case entry == "" || strings.HasPrefix(entry, "!! ") && ignoredIsRebuildable(entry[3:], rebuildable):
			continue
		case strings.HasPrefix(entry, "!! "):
			kind = "it holds ignored files: " + entry[3:]
		case strings.HasPrefix(entry, "?? "):
			kind = "it has untracked files"
		}
		if !slices.Contains(work, kind) {
			work = append(work, kind)
		}
	}
	unpushed, err := git.Run(ctx, full, "rev-list", "-n", "1", "HEAD", "--not", "--remotes")
	if err != nil {
		return nil, err
	}
	if len(strings.TrimSpace(string(unpushed.Stdout))) > 0 {
		work = append(work, headOnlyHere)
	}
	below, err := unsavedBelow(ctx, git, name, full, rebuildable)
	if len(work) > 0 {
		below = append([]UnsavedSubmodule{{name, work}}, below...)
	}
	return below, err
}

// gitlink is a submodule as the index of a repository has it.
type gitlink struct{ path, commit string }

func gitlinks(ctx context.Context, git *gitrun.Runner, full string) ([]gitlink, error) {
	listed, err := git.Run(ctx, full, "ls-files", "-z", "-s")
	if err != nil {
		return nil, err
	}
	var links []gitlink
	for _, line := range strings.Split(string(listed.Stdout), "\x00") {
		meta, rel, _ := strings.Cut(line, "\t")
		if fields := strings.Fields(meta); len(fields) > 1 && fields[0] == "160000" {
			links = append(links, gitlink{rel, fields[1]})
		}
	}
	return links, nil
}

// HasSubmodules says whether a snapshot of the tree would leave out what its
// submodules have.
func HasSubmodules(ctx context.Context, git *gitrun.Runner, tree string) (bool, error) {
	links, err := gitlinks(ctx, git, tree)
	return len(links) > 0, err
}

// unsavedBelow applies the same test to the submodules of a repository.
func unsavedBelow(ctx context.Context, git *gitrun.Runner, name, full string, rebuildable []string) ([]UnsavedSubmodule, error) {
	links, err := gitlinks(ctx, git, full)
	if err != nil {
		return nil, err
	}
	var found []UnsavedSubmodule
	for _, link := range links {
		below := path.Join(name, link.path)
		unsaved, err := unsavedIn(ctx, git, below, filepath.Join(full, link.path), link.commit, rebuildable)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err != nil {
			unsaved = []UnsavedSubmodule{{below, []string{"it cannot be read: " + err.Error()}}}
		}
		found = append(found, unsaved...)
	}
	return found, nil
}

// UnsavedSubmodules lists the submodules of a tree, and theirs, whose folders
// have work that no snapshot of the tree holds.
func UnsavedSubmodules(ctx context.Context, git *gitrun.Runner, tree string, rebuildable []string) ([]UnsavedSubmodule, error) {
	return unsavedBelow(ctx, git, "", tree, rebuildable)
}

// submoduleProblem names one thing that a submodule has and that exists nowhere
// else, or "".
func submoduleProblem(ctx context.Context, git *gitrun.Runner, full, want string, rebuildable []string) (string, error) {
	unsaved, err := unsavedIn(ctx, git, "", full, want, rebuildable)
	if err != nil || len(unsaved) == 0 {
		return "", err
	}
	first := unsaved[0]
	if first.Submodule != "" {
		return first.Submodule + ": " + first.Work[0], nil
	}
	return first.Work[0], nil
}

// CheckSubmodules tests every submodule the manifest recorded.
func CheckSubmodules(ctx context.Context, git *gitrun.Runner, root string, m *snapshot.Manifest) (map[string]string, error) {
	problems := make(map[string]string, len(m.Submodules))
	for _, submodule := range m.Submodules {
		rel := string(submodule.Path)
		problem, err := submoduleProblem(ctx, git, filepath.Join(root, rel), submodule.IndexCommit, m.Rebuildable)
		if err != nil {
			return nil, err
		}
		problems[rel] = problem
	}
	return problems, nil
}
