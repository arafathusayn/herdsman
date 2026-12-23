package wtree

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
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

// checkSafe refuses work that is saved nowhere else unless it is forced. It
// returns whether a repository that goes with the tree has such work, because
// no snapshot holds that.
func checkSafe(ctx context.Context, deps CleanDeps, req CleanRequest, proof BranchProof) (bool, error) {
	safety, err := CheckSafety(ctx, deps.Git, req.Path, req.Head, proof)
	if err != nil {
		return false, err
	}
	if safety.NeedsForce() && !req.Force {
		return false, fmt.Errorf("%w: %s; --force goes on, the snapshot holds it", ErrUnsafe, safety.Reason())
	}
	work, err := repositoriesWithWork(ctx, deps.Git, req.Path, req.Head)
	if err != nil {
		return false, err
	}
	if len(work) > 0 && !req.Force {
		return false, fmt.Errorf("%w: %s; the snapshot does not hold it, --force goes on and keeps the repository in the trash", ErrUnsafe, strings.Join(work, "; "))
	}
	return len(work) > 0, nil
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
		return report, nil
	}

	if _, err := accountFor(ctx, deps, req, manifest); err != nil {
		return nil, err
	}

	proof := BranchProof{Target: req.Default, Landed: req.Landed, PullRequestHead: req.PullRequestHead}
	if _, err := checkSafe(ctx, deps, req, proof); err != nil {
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
	inventory, err := accountFor(ctx, deps, req, manifest)
	if err != nil {
		return nil, fmt.Errorf("after pre-clean: %w", err)
	}
	keep, err := checkSafe(ctx, deps, req, proof)
	if err != nil {
		return nil, fmt.Errorf("after pre-clean: %w", err)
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

	// The last question before the rename: reading the tree took time, and a hook
	// can also have moved, locked or replaced it.
	if err := callHook(ctx, deps.StillPlanned); err != nil {
		return nil, fmt.Errorf("after pre-clean: %w", err)
	}
	link, err := os.Lstat(filepath.Join(req.Path, ".git"))
	if err != nil {
		return nil, err
	}
	trashed, err := req.trash(req.Task + "-" + filepath.Base(id))
	if err != nil {
		return nil, err
	}
	// The tree is gone, so an interrupt no longer saves anything: it would only
	// leave the branch and the records behind.
	ctx = context.WithoutCancel(ctx)
	// Git's record of the worktree goes before its branch, which git counts as
	// free only then. Only that record: a prune would also drop trees that were
	// moved by hand, and git's own removal takes whatever stands at the path by
	// now. A repository of its own has no such record.
	kept := ""
	if keep {
		kept = trashed + "-repositories" // Beside the tree, because only that is drained.
	}
	drain := deps.Drain
	if !link.IsDir() {
		err = req.Tree.Retire(req.Path, kept)
	} else if keep {
		if err = os.Rename(filepath.Join(trashed, ".git"), kept); err != nil {
			drain = nil
		}
	}
	if err != nil {
		report.Warnings = append(report.Warnings, err.Error())
	} else if keep {
		report.Warnings = append(report.Warnings, "work that no remote and no snapshot has is kept in "+kept)
	}
	if drain != nil {
		if err := drain(trashed); err != nil {
			report.Warnings = append(report.Warnings, "the trash was not drained: "+err.Error())
		}
	}
	if !req.KeepBranch {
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
