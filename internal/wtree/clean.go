package wtree

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/arafathusayn/herdsman/internal/gitrefs"
	"github.com/arafathusayn/herdsman/internal/gitrun"
	"github.com/arafathusayn/herdsman/internal/snapshot"
)

// ErrStillRunning and ErrUnsafe are the refusals before anything is removed.
var (
	ErrStillRunning = errors.New("the task still runs")
	ErrUnsafe       = errors.New("the tree holds work that is not saved elsewhere")
)

// UncapturedError lists the paths no snapshot, pattern or name accounts for.
type UncapturedError struct {
	Paths   []string
	Reasons map[string]string
}

func (e *UncapturedError) Error() string {
	shown := make([]string, 0, len(e.Paths))
	for _, p := range e.Paths {
		if reason := e.Reasons[p]; reason != "" {
			p += " (" + reason + ")"
		}
		shown = append(shown, p)
	}
	return fmt.Sprintf("not captured by the snapshot: %s; add a rebuildable pattern or name them with --force-irreversible", strings.Join(shown, ", "))
}

// SnapshotQuery asks for one verified snapshot of a tree.
type SnapshotQuery struct {
	Task, Path  string
	Rebuildable []string
	FileCap     int64
}

// CleanDeps are the effects Clean does not perform itself. A nil hook, Running
// or Drain does nothing; Snapshot is required.
type CleanDeps struct {
	Git      *gitrun.Runner
	State    *State
	Snapshot func(context.Context, SnapshotQuery) (string, *snapshot.Manifest, error)
	Running  func(context.Context) ([]string, error)
	// StillPlanned refuses when the tree at the path is no longer the one to
	// free, or may no longer be freed. It is asked again before each act.
	StillPlanned func(context.Context) error
	PreClean     func(context.Context) error
	PostClean    func(context.Context) error
	Drain        func(trashed string) error
	// Rehome keeps the snapshots elsewhere that are in what goes with the tree.
	Rehome func(context.Context) error
}

// CleanRequest describes one tree to free.
type CleanRequest struct {
	Common, Main, Task, Branch, Path, Head, Default string
	PullRequestHead                                 string
	Landed, Force, KeepBranch                       bool
	// Tree is what the planned tree is known by.
	Tree gitrefs.Identity
	// DeleteBranch accepts a patch-equivalent branch as integrated.
	DeleteBranch bool
	// ArchiveOnly stops once the snapshot is verified: nothing is removed.
	ArchiveOnly        bool
	Named, Rebuildable []string
	FileCap            int64
}

// CleanReport is what happened to one tree.
type CleanReport struct {
	Task           string   `json:"task"`
	Snapshot       string   `json:"snapshot,omitempty"`
	Forced         bool     `json:"forced,omitempty"`
	ArchiveOnly    bool     `json:"archive_only,omitempty"`
	Rebuildable    []string `json:"rebuildable,omitempty"`
	Submodules     []string `json:"submodules,omitempty"`
	Lost           []string `json:"lost,omitempty"`
	UnmatchedNames []string `json:"unmatched_names,omitempty"`
	BranchDeleted  bool     `json:"branch_deleted,omitempty"`
	BranchReason   string   `json:"branch_reason,omitempty"`
	Kept           []string `json:"kept,omitempty"`
	FreeBefore     uint64   `json:"free_before,omitempty"`
	FreeAfter      uint64   `json:"free_after,omitempty"`
	Warnings       []string `json:"warnings,omitempty"`

	// UnsavedSubmodules have work that the snapshot does not hold. Only a report
	// with ArchiveOnly lists them; any other clean refuses or keeps it.
	UnsavedSubmodules []UnsavedSubmodule `json:"unsaved_submodules,omitempty"`
}

// Safety says what removing a tree would put at risk.
type Safety struct {
	Dirty, Unpushed bool
	Proof           string
}

// NeedsForce is true when work exists only in this tree.
func (s Safety) NeedsForce() bool { return s.Dirty || s.Unpushed && s.Proof == "" }

// Reason describes why force is needed.
func (s Safety) Reason() string {
	if s.Dirty {
		return "the tree has uncommitted changes"
	}
	if s.NeedsForce() {
		return "the branch has commits on no remote and is not integrated"
	}
	return ""
}

// CheckSafety reads a tree's state; it changes nothing.
func CheckSafety(ctx context.Context, git *gitrun.Runner, path, head string, proof BranchProof) (Safety, error) {
	var s Safety
	status, err := git.Run(ctx, path, fullStatus...)
	if err != nil {
		return s, err
	}
	s.Dirty = len(strings.TrimSpace(string(status.Stdout))) > 0
	if head != "" {
		out, err := git.Run(ctx, path, "rev-list", "-n", "1", head, "--not", "--remotes")
		if err != nil {
			return s, err
		}
		s.Unpushed = len(strings.TrimSpace(string(out.Stdout))) > 0
	}
	s.Proof, err = IntegrationProof(ctx, git, path, head, proof)
	return s, err
}

func freeBytes(path string) uint64 {
	var st syscall.Statfs_t
	if syscall.Statfs(path, &st) != nil {
		return 0
	}
	return uint64(st.Bavail) * uint64(st.Bsize)
}

func callHook(ctx context.Context, hook func(context.Context) error) error {
	if hook == nil {
		return nil
	}
	return hook(ctx)
}

// keptKinds are resources Clean leaves in place: no snapshot holds them yet,
// and something no snapshot holds is not deleted.
var keptKinds = []string{"volume", "network", "scratch", "database"}

func keptResources(ctx context.Context, state *State, task string) ([]string, error) {
	resources, err := state.Resources(ctx, task)
	if err != nil {
		return nil, err
	}
	var kept []string
	for _, r := range resources {
		for _, kind := range keptKinds {
			if r.Kind == kind {
				kept = append(kept, r.Kind+" "+r.ID)
			}
		}
	}
	return kept, nil
}

// recordOf returns what is recorded for a task, or a zero record.
func recordOf(ctx context.Context, state *State, task string) (Worktree, error) {
	records, err := state.Worktrees(ctx)
	for _, record := range records {
		if record.Task == task {
			return record, err
		}
	}
	return Worktree{}, err
}

func refuseWhileRunning(ctx context.Context, deps CleanDeps) error {
	if deps.Running == nil {
		return nil
	}
	running, err := deps.Running(ctx)
	if err != nil {
		return err
	}
	if len(running) > 0 {
		return fmt.Errorf("%w: %s; run teardown or down first", ErrStillRunning, strings.Join(running, ", "))
	}
	return nil
}

// accountFor classifies every path and refuses on any left unexplained.
func accountFor(ctx context.Context, deps CleanDeps, req CleanRequest, manifest *snapshot.Manifest) (*Inventory, error) {
	problems, err := CheckSubmodules(ctx, deps.Git, req.Path, manifest)
	if err != nil {
		return nil, err
	}
	inventory, err := TakeInventory(req.Path, manifest, req.Named, problems)
	if err != nil {
		return nil, err
	}
	if len(inventory.Uncaptured) > 0 {
		return nil, &UncapturedError{Paths: inventory.Uncaptured, Reasons: inventory.Reasons}
	}
	return inventory, nil
}

// gitDirs lists the git directories that go with the tree, its own among them.
func (req CleanRequest) gitDirs(manifest *snapshot.Manifest) ([]snapshot.GitDir, error) {
	dirs, err := snapshot.GitDirsIn(req.Path, manifest)
	if !slices.ContainsFunc(dirs, func(dir snapshot.GitDir) bool { return dir.Place == snapshot.KeptOwn }) {
		dirs = append(dirs, snapshot.GitDir{Path: req.Tree.GitDir, Place: snapshot.KeptOwn})
	}
	return dirs, err
}

// onlyTheCommits is what a snapshot has of submodules.
const onlyTheCommits = "the snapshot saves only which commit each submodule is at"

// checkSafe refuses work that is saved nowhere else unless it is forced, and
// git directories that cannot be kept in any case. It returns those, and their
// size.
func checkSafe(ctx context.Context, deps CleanDeps, req CleanRequest, manifest *snapshot.Manifest, proof BranchProof) ([]snapshot.GitDir, int64, error) {
	safety, err := CheckSafety(ctx, deps.Git, req.Path, req.Head, proof)
	if err != nil {
		return nil, 0, err
	}
	if safety.NeedsForce() && !req.Force {
		// What was named as lost is not refused above, and still not in it.
		unsaved, err := UnsavedSubmodules(ctx, deps.Git, req.Path, manifest.Rebuildable)
		if err != nil {
			return nil, 0, err
		}
		if len(unsaved) > 0 {
			return nil, 0, fmt.Errorf("%w: %s; the snapshot does not hold what %s has", ErrUnsafe, safety.Reason(), unsaved[0])
		}
		if len(manifest.Submodules) > 0 {
			return nil, 0, fmt.Errorf("%w: %s; --force goes on, but %s", ErrUnsafe, safety.Reason(), onlyTheCommits)
		}
		return nil, 0, fmt.Errorf("%w: %s; --force goes on, the snapshot holds it", ErrUnsafe, safety.Reason())
	}
	dirs, err := req.gitDirs(manifest)
	if err != nil {
		return nil, 0, err
	}
	var total int64
	for _, dir := range dirs {
		size, err := checkMovable(dir.Path, req.Path, req.Common)
		if err != nil {
			return nil, 0, err
		}
		total += size
	}
	if req.Force {
		return dirs, total, nil
	}
	names := map[string]string{}
	if err := checkouts(ctx, deps.Git, "", req.Path, names); err != nil {
		return nil, 0, err
	}
	work, err := repositoriesWithWork(ctx, deps.Git, req.Path, req.Head, dirs, names)
	if err != nil {
		return nil, 0, err
	}
	if len(work) > 0 {
		var named []string
		for _, repository := range work {
			named = append(named, repository.String())
		}
		return nil, 0, fmt.Errorf("%w: %s; the snapshot does not hold it, --force goes on and keeps the repository for as long as the snapshot", ErrUnsafe, strings.Join(named, "; "))
	}
	return dirs, total, nil
}

// keptRepositories says where the repositories are that went with a tree, or ""
// when it had none.
func keptRepositories(kept string, clone bool, size int64) string {
	modules, _ := os.ReadDir(filepath.Join(kept, snapshot.KeptOwn, gitrefs.ModulesDir))
	inTree, _ := os.ReadDir(filepath.Join(kept, snapshot.KeptInTree))
	if !clone && len(modules)+len(inTree) == 0 {
		return ""
	}
	return fmt.Sprintf("its repositories (%.1f MiB) in %s for as long as the snapshot", float64(size)/(1<<20), kept)
}

// trash moves the planned tree into the trash. Something else can have come to
// its path since the last question, and that goes back.
func (req CleanRequest) trash(name string) (string, error) {
	trashed, err := MoveToTrash(req.Common, req.Path, name)
	if err == nil && !req.Tree.IsRoot(trashed) {
		err = errors.Join(fmt.Errorf("%s is no longer the same worktree, but another one", req.Path), os.Rename(trashed, req.Path))
	}
	return trashed, err
}

// Clean frees one tree. Each refusal comes before the rename, so a tree either
// stays whole or was captured and accounted for path by path.
func Clean(ctx context.Context, deps CleanDeps, req CleanRequest) (*CleanReport, error) {
	if err := ValidateNamed(req.Named); err != nil {
		return nil, err
	}
	if err := refuseWhileRunning(ctx, deps); err != nil {
		return nil, err
	}
	report := &CleanReport{Task: req.Task, Forced: req.Force, FreeBefore: freeBytes(req.Common)}

	id, manifest, err := deps.Snapshot(ctx, SnapshotQuery{Task: req.Task, Path: req.Path, Rebuildable: req.Rebuildable, FileCap: req.FileCap})
	if err != nil {
		return nil, fmt.Errorf("snapshot: %w; nothing was removed", err)
	}
	report.Snapshot = id
	if req.ArchiveOnly {
		if err := callHook(ctx, deps.StillPlanned); err != nil {
			return nil, fmt.Errorf("after the snapshot: %w", err)
		}
		report.ArchiveOnly = true
		if len(manifest.Submodules) > 0 {
			report.Warnings = append(report.Warnings, onlyTheCommits+", and the list of work found in them can be incomplete")
		}
		if report.UnsavedSubmodules, err = notInTheSnapshot(ctx, deps.Git, req, manifest); err != nil {
			report.Warnings = append(report.Warnings, fmt.Sprintf("the submodules cannot be checked, and the snapshot holds nothing of them: %v", err))
		}
		return report, nil
	}

	if _, err := accountFor(ctx, deps, req, manifest); err != nil {
		return nil, err
	}

	proof := BranchProof{Target: req.Default, Landed: req.Landed, PullRequestHead: req.PullRequestHead}
	if _, _, err := checkSafe(ctx, deps, req, manifest, proof); err != nil {
		return nil, err
	}

	if err := callHook(ctx, deps.StillPlanned); err != nil {
		return nil, fmt.Errorf("before pre-clean: %w", err)
	}
	if err := callHook(ctx, deps.PreClean); err != nil {
		return nil, fmt.Errorf("pre-clean: %w; nothing was removed", err)
	}
	// A hook can write files or start processes, so the checks above are
	// repeated on the tree as the hooks left it.
	if err := refuseWhileRunning(ctx, deps); err != nil {
		return nil, fmt.Errorf("after pre-clean: %w", err)
	}
	owner := snapshot.Owner{Snapshot: filepath.Base(id), RootID: req.Tree.RootID}
	owner.Folder = snapshot.Folder(req.Common, owner.Snapshot)
	// Retention can remove the snapshot while the hook runs. It must not from
	// here on: what is kept goes only when the snapshot goes.
	release, err := snapshot.Hold(owner.Folder)
	if err != nil {
		return nil, fmt.Errorf("after pre-clean: %w; nothing was removed", err)
	}
	defer release()
	// The hook ran before the hold, and the place can have another one since.
	held, err := snapshot.ReadManifest(owner.Folder)
	if err == nil {
		err = held.CheckOp(owner.Folder, owner.Snapshot)
	}
	if err != nil {
		return nil, fmt.Errorf("after pre-clean: %w; nothing was removed", err)
	}
	inventory, err := accountFor(ctx, deps, req, manifest)
	if err != nil {
		return nil, fmt.Errorf("after pre-clean: %w", err)
	}
	dirs, size, err := checkSafe(ctx, deps, req, manifest, proof)
	if err != nil {
		return nil, fmt.Errorf("after pre-clean: %w", err)
	}
	if owner.Repositories, err = snapshot.Repositories(dirs); err != nil {
		return nil, err
	}
	report.Rebuildable, report.Lost, report.UnmatchedNames = inventory.Rebuildable, inventory.Named, inventory.UnmatchedNames
	report.Submodules = inventory.Submodules
	if report.Kept, err = keptResources(ctx, deps.State, req.Task); err != nil {
		return nil, err
	}

	record, err := recordOf(ctx, deps.State, req.Task)
	if err != nil {
		return nil, err
	}

	if err := callHook(ctx, deps.Rehome); err != nil {
		return nil, fmt.Errorf("%w; nothing was removed", err)
	}
	// The last question before the rename: reading the tree took time, and a hook
	// can also have moved, locked or replaced it.
	if err := callHook(ctx, deps.StillPlanned); err != nil {
		return nil, fmt.Errorf("after pre-clean: %w", err)
	}
	link, err := os.Lstat(filepath.Join(req.Path, ".git"))
	if err != nil {
		return nil, err
	}
	clone := link.IsDir()
	// Whose the tree in the trash is has to be written down before it is there:
	// undo and retention go by that, also when this process is killed.
	kept := snapshot.KeptGitDirs(req.Common, req.Task, owner.Snapshot)
	if err := owner.Claim(kept); err != nil {
		return nil, fmt.Errorf("the place to keep the git directories of the tree: %w; nothing was removed", err)
	}
	refuse := func(err error) (*CleanReport, error) {
		_, dropErr := owner.Drop(kept)
		return nil, errors.Join(err, dropErr)
	}
	lock := gitrefs.CleanLock(owner.Snapshot)
	if !clone {
		done, err := req.Tree.Lock(lock, func(reason string) bool { return snapshot.IsLeftLock(req.Common, req.Tree, reason) })
		if err != nil {
			return refuse(fmt.Errorf("%w; nothing was removed", err))
		}
		defer done()
	}
	trashed, err := req.trash(req.Task + "-" + owner.Snapshot)
	if err != nil {
		if lockErr := gitrefs.Unlock(req.Tree.GitDir, lock); lockErr != nil {
			// Without an owner the lock would be a person's.
			return nil, errors.Join(err, lockErr)
		}
		return refuse(err)
	}
	// The tree is gone, so an interrupt no longer saves anything: it would only
	// leave the branch and the records behind.
	ctx = context.WithoutCancel(ctx)
	drain := deps.Drain
	// Undo goes on here when this process is killed.
	if err := snapshot.KeepGitDirs(trashed, kept, manifest); err != nil {
		drain = nil
		report.Warnings = append(report.Warnings, fmt.Sprintf("a repository was not moved to %s, so the tree stays in %s: %v", kept, trashed, err))
	}
	// Git's record of the worktree goes before its branch, which git counts as
	// free only then. Only that record: a prune would also drop trees that were
	// moved by hand, and git's own removal takes whatever stands at the path by
	// now. A repository of its own has no such record.
	if !clone {
		if err := req.Tree.Retire(req.Path, filepath.Join(kept, snapshot.KeptOwn), lock); err != nil {
			report.Warnings = append(report.Warnings, err.Error())
		}
	}
	if where := keptRepositories(kept, clone, size); where != "" {
		report.Kept = append(report.Kept, where)
	}
	if drain != nil {
		if err := drain(trashed); err != nil {
			report.Warnings = append(report.Warnings, "the trash was not drained: "+err.Error())
		}
	}
	// The main repository can have a branch of the same name as a clone's. That
	// is another branch.
	if !req.KeepBranch && !clone {
		deletion := proof
		deletion.AcceptEquivalent = req.DeleteBranch
		deleted, reason, err := DeleteBranch(ctx, deps.Git, req.Main, req.Branch, req.Head, deletion)
		if err != nil {
			return report, err
		}
		if deleted {
			report.BranchDeleted, report.BranchReason = true, reason
		} else if reason != "" {
			report.Warnings = append(report.Warnings, "the branch "+req.Branch+" stays: a worktree has it checked out")
		}
	}
	forgotten, err := deps.State.forget(ctx, req.Task, record, req.Tree)
	if err != nil {
		return report, err
	}
	if !forgotten {
		report.Warnings = append(report.Warnings, "the task "+req.Task+" is recorded for another worktree by now, and that record stays")
	}
	if err := callHook(ctx, deps.PostClean); err != nil {
		report.Warnings = append(report.Warnings, "post-clean: "+err.Error())
	}
	report.FreeAfter = freeBytes(req.Common)
	return report, nil
}
