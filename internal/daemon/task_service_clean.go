package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/gitrefs"
	"github.com/arafathusayn/herdsman/internal/hooks"
	"github.com/arafathusayn/herdsman/internal/ledger"
	"github.com/arafathusayn/herdsman/internal/ops"
	"github.com/arafathusayn/herdsman/internal/snapshot"
	"github.com/arafathusayn/herdsman/internal/statedir"
	"github.com/arafathusayn/herdsman/internal/wtree"
)

// WorktreeCleanPlanRequest selects the trees a clean would free.
type WorktreeCleanPlanRequest struct {
	Dir           string `json:"dir"`
	Selector      string `json:"selector,omitempty"`
	Route         string `json:"route,omitempty"`
	All           bool   `json:"all,omitempty"`
	Merged        bool   `json:"merged,omitempty"`
	MinAgeSeconds int64  `json:"min_age_seconds,omitempty"`
	KeepBranch    bool   `json:"keep_branch,omitempty"`
	DeleteBranch  bool   `json:"delete_branch,omitempty"`
}

// WorktreeCleanPlan says what cleaning one tree would do and what stands in
// its way.
type WorktreeCleanPlan struct {
	Task   string `json:"task"`
	Branch string `json:"branch"`
	Path   string `json:"path"`
	Head   string `json:"head"`
	// Identity is what git knows the tree by. A blocked tree can have none.
	Identity   *gitrefs.Identity `json:"identity,omitempty"`
	Proof      string            `json:"proof,omitempty"`
	NeedsForce bool              `json:"needs_force,omitempty"`
	Reason     string            `json:"reason,omitempty"`
	Blocked    string            `json:"blocked,omitempty"`
	// PullRequestHead is the merged pull request's head, passed back to Clean
	// so that a whole pass reads GitHub once. A stale value proves nothing,
	// because it must equal the branch's head when it is used.
	PullRequestHead string   `json:"pull_request_head,omitempty"`
	Running         []string `json:"running,omitempty"`
	BranchAction    string   `json:"branch_action,omitempty"`
	// HasSubmodules means that a snapshot of the tree would not hold everything
	// in it. UnsavedSubmodules are those found to have such work; there can be
	// more. Both are looked for when the tree needs force.
	HasSubmodules     bool                     `json:"has_submodules,omitempty"`
	UnsavedSubmodules []wtree.UnsavedSubmodule `json:"unsaved_submodules,omitempty"`
}

// WorktreeCleanPlanResponse is one plan per tree.
type WorktreeCleanPlanResponse struct {
	versioned
	Plans    []WorktreeCleanPlan `json:"plans"`
	Warnings []string            `json:"warnings,omitempty"`
	// FirstRebuildable is the set a clean would treat as rebuildable, given
	// until the first clean of this repository has happened.
	FirstRebuildable []string `json:"first_rebuildable,omitempty"`
}

// WorktreeCleanTree is one tree as its plan saw it, in the plan's own words.
type WorktreeCleanTree struct {
	Task     string            `json:"task"`
	Branch   string            `json:"branch"`
	Path     string            `json:"path"`
	Head     string            `json:"head"`
	Identity *gitrefs.Identity `json:"identity,omitempty"`
}

// WorktreeCleanRequest frees the planned trees. Each is checked again here,
// because the machine may have changed since its plan was printed.
type WorktreeCleanRequest struct {
	Dir string `json:"dir"`
	// Tasks is all that an earlier command line sends. That is refused, because
	// a name does not say which tree was planned.
	Tasks []string `json:"tasks"`
	// Trees are the planned trees. Each is found by its path and refused when
	// it is no longer the one that was planned, or the plan does not identify it.
	Trees      []WorktreeCleanTree `json:"trees,omitempty"`
	Force      bool                `json:"force,omitempty"`
	KeepBranch bool                `json:"keep_branch,omitempty"`
	Named      []string            `json:"named,omitempty"`
	// DeleteBranch accepts a patch-equivalent branch as integrated.
	DeleteBranch bool `json:"delete_branch,omitempty"`
	// ArchiveOnly takes the snapshot and removes nothing.
	ArchiveOnly bool `json:"archive_only,omitempty"`
	// PullRequestHeads maps branch to head as planned. Nil reads GitHub.
	PullRequestHeads map[string]string `json:"pull_request_heads,omitempty"`
}

// WorktreeCleanReport is one task's outcome.
type WorktreeCleanReport struct {
	wtree.CleanReport
	Error string `json:"error,omitempty"`
}

// WorktreeCleanResponse is one report per task.
type WorktreeCleanResponse struct {
	versioned
	Reports  []WorktreeCleanReport `json:"reports"`
	Warnings []string              `json:"warnings,omitempty"`
}

// mergedHeads reads every merged pull request in one call, so that a pass over
// many trees costs the same as a pass over one. It maps branch to head.
func (s *WorktreeService) mergedHeads(ctx context.Context, r *repository) (map[string]string, error) {
	repo, err := s.repoName(ctx, r)
	if err != nil {
		return nil, err
	}
	program := s.GH
	if program == "" {
		program = "gh"
	}
	out, err := exec.CommandContext(ctx, program, "pr", "list", "--repo", repo, "--state", "merged", "--limit", "1000", "--json", "headRefName,headRefOid").Output()
	if err != nil {
		return nil, fmt.Errorf("read merged pull requests: %w", err)
	}
	var list []struct {
		HeadRefName string `json:"headRefName"`
		HeadRefOid  string `json:"headRefOid"`
	}
	if err := json.Unmarshal(out, &list); err != nil {
		return nil, fmt.Errorf("read merged pull requests: %w", err)
	}
	heads := make(map[string]string, len(list))
	for _, pr := range list {
		heads[pr.HeadRefName] = pr.HeadRefOid
	}
	return heads, nil
}

// blockedReason names why a tree is never cleaned, or "" when it may be.
func (r *repository) blockedReason(row wtree.Row, bulk bool) string {
	switch {
	case row.Main || row.Bare || row.IsDefault:
		return "it is the repository's main tree"
	case row.Locked && !r.leftLocked(row):
		return "the worktree is locked"
	case bulk && (r.dir == row.Path || strings.HasPrefix(r.dir, row.Path+string(filepath.Separator))):
		return "it is the current tree"
	}
	switch at, found, err := wtree.TreeAt(r.rows, row.Path); {
	case err != nil:
		return err.Error()
	case found && at.Path != row.Path:
		return "its path " + row.Path + " now leads to the worktree " + at.Path + "; run git worktree repair or prune first"
	}
	// Freeing a link would leave the folder it leads to.
	if info, err := os.Lstat(row.Path); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return "its path " + row.Path + " is a link; run git worktree repair on the folder it leads to first"
	}
	return ""
}

// leftLocked says whether the tree is locked by a clean that was killed, and by
// no person. A clean that still runs has the worktree, and the next one fails on
// that.
func (r *repository) leftLocked(row wtree.Row) bool {
	tree, err := gitrefs.IdentityAt(r.common, row.Path)
	if err != nil {
		return false
	}
	reason, _ := gitrefs.LockReason(tree.GitDir)
	return snapshot.IsLeftLock(r.common, tree, reason)
}

// runningLines lists what still runs in or for a tree. Beyond what teardown may
// stop, it counts any process working inside the tree whatever its evidence:
// such a process may not be this task's to stop, but its folder is about to go.
func (r *repository) runningLines(ctx context.Context, row wtree.Row) ([]string, error) {
	request, err := r.ledgerOf(row)
	if err != nil {
		return nil, err
	}
	plan, err := ledgerService.Plan(ctx, request)
	if err != nil {
		return nil, err
	}
	var running []string
	for _, line := range plan.Lines {
		inside := line.Action != ledger.ActionExclude && slices.Contains(line.Signals, ledger.SignalCwd)
		if inside || line.Action == ledger.ActionStop || line.Action == ledger.ActionAsk {
			running = append(running, line.Kind+" "+line.ID)
		}
	}
	return running, nil
}

func (r *repository) planOne(ctx context.Context, row wtree.Row, bulk bool, req WorktreeCleanPlanRequest, heads map[string]string, rebuildable []string) (WorktreeCleanPlan, wtree.Safety, error) {
	plan := WorktreeCleanPlan{Task: row.Task, Branch: row.Branch, Path: row.Path, Head: row.Head, BranchAction: "keep", PullRequestHead: heads[row.Branch]}
	if plan.Blocked = r.blockedReason(row, bulk); plan.Blocked != "" {
		return plan, wtree.Safety{}, nil
	}
	identity, err := gitrefs.IdentityAt(r.common, row.Path)
	if err != nil {
		plan.Blocked = err.Error()
		return plan, wtree.Safety{}, nil
	}
	plan.Identity = &identity
	safety, err := wtree.CheckSafety(ctx, r.git, row.Path, row.Head, wtree.BranchProof{Target: r.dflt, PullRequestHead: heads[row.Branch]})
	if err != nil {
		return plan, safety, err
	}
	plan.Proof, plan.NeedsForce, plan.Reason = safety.Proof, safety.NeedsForce(), safety.Reason()
	if req.Merged && safety.Proof == "" {
		return plan, safety, nil // It is not chosen, whatever runs.
	}
	if plan.Blocked, err = r.liveAgent(row.Task, row.Path); err != nil || plan.Blocked != "" {
		return plan, safety, err
	}
	if plan.NeedsForce {
		if plan.HasSubmodules, err = wtree.HasSubmodules(ctx, r.git, row.Path); err != nil {
			return plan, safety, err
		}
		if plan.UnsavedSubmodules, err = wtree.UnsavedSubmodules(ctx, r.git, row.Path, rebuildable); err != nil {
			return plan, safety, err
		}
	}
	// A clone's branch goes with the clone, and one of its name here stays.
	if safety.Proof != "" && !req.KeepBranch && row.Branch != "" && !row.Clone {
		plan.BranchAction = "delete"
	}
	if safety.Proof == "" && req.DeleteBranch && row.Branch != "" && row.Head != "" && !row.Clone {
		equivalent, err := wtree.PatchEquivalent(ctx, r.git, r.main, row.Head, r.dflt)
		if err != nil {
			return plan, safety, err
		}
		if equivalent {
			plan.BranchAction = "delete"
		}
	}
	if plan.Running, err = r.runningLines(ctx, row); err != nil || len(plan.Running) == 0 {
		return plan, safety, err
	}
	plan.Blocked, err = r.shellOf(ctx, row.Task, row.Path, func(_ store.Execution, pid int) bool { return r.holds(pid, plan.Running) })
	return plan, safety, err
}

// CleanPlan builds one plan per selected tree and changes nothing.
func (s *WorktreeService) CleanPlan(ctx context.Context, req WorktreeCleanPlanRequest) (WorktreeCleanPlanResponse, error) {
	resp := WorktreeCleanPlanResponse{Plans: []WorktreeCleanPlan{}}
	r, err := s.open(ctx, req.Dir)
	if err != nil {
		return resp, err
	}
	defer r.close()
	chosen, err := r.targets(ctx, WorktreeTeardownPlanRequest{Dir: req.Dir, Selector: req.Selector, Route: req.Route, All: req.All || req.Merged})
	if err != nil {
		return resp, err
	}
	resp.Warnings = chosen.warnings()
	settings, err := loadSnapshotSettings(filepath.Dir(r.main))
	if err != nil {
		return resp, err
	}
	shown, err := r.state.Marked(ctx, rebuildableShownKey)
	if err != nil {
		return resp, err
	}
	if !shown {
		resp.FirstRebuildable = settings.Rebuildable
	}
	heads, err := s.mergedHeads(ctx, r)
	if err != nil {
		resp.Warnings = append(resp.Warnings, "merged pull requests are not considered: "+err.Error())
	}
	bulk := req.All || req.Merged || req.Route != ""
	for _, row := range chosen.rows {
		if req.MinAgeSeconds > 0 && row.Record != nil && time.Since(row.Record.CreatedAt) < time.Duration(req.MinAgeSeconds)*time.Second {
			continue
		}
		plan, _, err := r.planOne(ctx, row, bulk, req, heads, settings.Rebuildable)
		if err != nil {
			return resp, err
		}
		if req.Merged && plan.Blocked == "" && plan.Proof == "" {
			continue
		}
		resp.Plans = append(resp.Plans, plan)
	}
	return resp, nil
}

func (s *WorktreeService) stateRoot() (string, error) {
	if s.StateDir != "" {
		return s.StateDir, nil
	}
	dir, err := statedir.Resolve("", os.Getenv)
	return dir.Root, err
}

// recovery opens the account's snapshot store.
func (s *WorktreeService) recovery() (*ops.Recovery, func(), error) {
	root, err := s.stateRoot()
	if err != nil {
		return nil, nil, err
	}
	folder := filepath.Join(root, "daemon")
	if err := os.MkdirAll(folder, 0o700); err != nil {
		return nil, nil, err
	}
	db, err := store.Open(filepath.Join(folder, "account.db"), store.Writer, store.KindAccount)
	if err != nil {
		return nil, nil, fmt.Errorf("account database: %w", err)
	}
	rec := ops.NewRecovery(ops.RecoveryOptions{StateDir: root, Policy: configuredRetention(s.ConfigDir, s.caller)})
	rec.Attach(ops.NewEngine(db, ops.Options{Effects: rec.Effects()}))
	return rec, func() { db.Close() }, nil
}

// takeSnapshot keeps the snapshot in the common git folder. It fails when that
// is in the tree, because the tree is about to be deleted.
func takeSnapshot(rec *ops.Recovery, common string) func(context.Context, wtree.SnapshotQuery) (string, *snapshot.Manifest, error) {
	return func(ctx context.Context, q wtree.SnapshotQuery) (string, *snapshot.Manifest, error) {
		op, err := rec.Snapshot(ctx, ops.SnapshotRequest{Task: q.Task, Worktree: q.Path, Rebuildable: q.Rebuildable, FileCap: q.FileCap, Store: common})
		if err != nil {
			return "", nil, err
		}
		records, err := rec.Snapshots()
		if err != nil {
			return "", nil, err
		}
		at := slices.IndexFunc(records, func(record ops.SnapshotRecord) bool { return record.ID == op.ID })
		if at < 0 {
			return "", nil, fmt.Errorf("snapshot %s has no record", op.ID)
		}
		if within, err := inside(q.Path, records[at].Dir); err != nil {
			return "", nil, err
		} else if within {
			return "", nil, fmt.Errorf("it is kept in %s, inside the tree that it is of", records[at].Dir)
		}
		manifest, err := snapshot.ReadManifest(records[at].Dir)
		if err == nil {
			err = manifest.CheckOp(records[at].Dir, op.ID)
		}
		return op.ID, manifest, err
	}
}

// inside says whether a folder goes when the tree does, whatever the two are
// called.
func inside(tree, folder string) (bool, error) {
	root, err := os.Stat(tree)
	if err != nil {
		return false, err
	}
	if folder, err = filepath.EvalSymlinks(folder); err != nil {
		return false, err
	}
	for {
		at, err := os.Stat(folder)
		if err != nil || os.SameFile(at, root) {
			return err == nil, err
		}
		if folder == filepath.Dir(folder) {
			return false, nil
		}
		folder = filepath.Dir(folder)
	}
}

// mayFree returns a planned tree that is still the one planned, on the same
// branch and commit, and that nothing keeps from being freed.
func (r *repository) mayFree(ctx context.Context, tree WorktreeCleanTree) (wtree.Row, error) {
	row, _, err := r.stillPlanned(ctx, tree.Task, tree.Path, tree.Identity)
	if err != nil {
		return wtree.Row{}, err
	}
	if row.Path != tree.Path || row.Branch != tree.Branch || row.Head != tree.Head {
		return wtree.Row{}, fmt.Errorf("%s is no longer as it was planned: branch %q at %q is now %s on branch %q at %q", tree.Path, tree.Branch, tree.Head, row.Path, row.Branch, row.Head)
	}
	if reason := r.blockedReason(row, false); reason != "" {
		return wtree.Row{}, errors.New(reason)
	}
	if reason, err := r.liveAgent(row.Task, row.Path); err != nil {
		return wtree.Row{}, err
	} else if reason != "" {
		return wtree.Row{}, errors.New(reason)
	}
	return row, nil
}

func (s *WorktreeService) cleanOne(ctx context.Context, r *repository, rec *ops.Recovery, req WorktreeCleanRequest, tree WorktreeCleanTree, heads map[string]string, settings snapshotSettings) (*wtree.CleanReport, error) {
	row, err := r.mayFree(ctx, tree)
	if err != nil {
		return nil, err
	}
	vars := r.vars(row.Task, row.Branch, row.Path, "feat", "", row.Head)
	var before hooks.Plan
	skipped := r.leftOut(ctx, row.Branch, row.Path, "pre-clean")
	if skipped == "" {
		if before, err = s.plan(r, "pre-clean", vars); err != nil {
			return nil, err
		}
	}
	after, err := s.plan(r, "post-clean", vars)
	if err != nil {
		return nil, err
	}
	deps := wtree.CleanDeps{
		Git: r.git, State: r.state, Snapshot: takeSnapshot(rec, r.common),
		Running: func(ctx context.Context) ([]string, error) { return r.runningLines(ctx, row) },
		StillPlanned: func(ctx context.Context) error {
			_, err := r.mayFree(ctx, tree)
			return err
		},
		PreClean: func(ctx context.Context) error {
			_, err := r.plannedRunner(vars, row.Path, tree.Identity).Run(ctx, "pre-clean", before)
			return err
		},
		// The tree is gone by now, so these hooks run from the main one.
		PostClean: func(context.Context) error {
			_, err := r.runner(vars, r.main).Start("post-clean", after)
			return err
		},
		Drain:  func(trashed string) error { return startDrain(r.common, trashed) },
		Rehome: func(ctx context.Context) error { return rec.Rehome(ctx, r.common, row.Path, tree.Identity.GitDir) },
	}
	report, err := wtree.Clean(ctx, deps, wtree.CleanRequest{
		Common: r.common, Main: r.main, Task: row.Task, Branch: row.Branch, Path: row.Path, Head: row.Head, Default: r.dflt,
		PullRequestHead: heads[row.Branch], Force: req.Force, KeepBranch: req.KeepBranch, Named: req.Named,
		DeleteBranch: req.DeleteBranch, ArchiveOnly: req.ArchiveOnly,
		Rebuildable: settings.Rebuildable, FileCap: cmp.Or(s.FileCap, settings.FileCap),
		Tree: *tree.Identity, // mayFree refuses a plan without one.
	})
	if report != nil && skipped != "" {
		report.Warnings = append(report.Warnings, skipped)
	}
	return report, err
}

// Clean frees each planned tree in turn. One refusal does not stop the next,
// because each tree's safety stands alone.
func (s *WorktreeService) Clean(ctx context.Context, req WorktreeCleanRequest) (WorktreeCleanResponse, error) {
	var resp WorktreeCleanResponse
	if len(req.Trees) == 0 && len(req.Tasks) > 0 {
		return resp, errOnlyTasks
	}
	r, err := s.open(ctx, req.Dir)
	if err != nil {
		return resp, err
	}
	defer r.close()
	settings, err := loadSnapshotSettings(filepath.Dir(r.main))
	if err != nil {
		return resp, err
	}
	rec, closeStore, err := s.recovery()
	if err != nil {
		return resp, err
	}
	defer closeStore()
	heads := req.PullRequestHeads
	if heads == nil {
		if heads, err = s.mergedHeads(ctx, r); err != nil {
			resp.Warnings = append(resp.Warnings, "merged pull requests are not considered: "+err.Error())
		}
	}
	for _, tree := range req.Trees {
		report := WorktreeCleanReport{CleanReport: wtree.CleanReport{Task: tree.Task}}
		done, err := s.cleanOne(ctx, r, rec, req, tree, heads, settings)
		if done != nil {
			report.CleanReport = *done
		}
		if err != nil {
			report.Error = err.Error()
		}
		resp.Reports = append(resp.Reports, report)
		if report.Error == "" && report.Snapshot != "" {
			if err := r.state.Mark(ctx, rebuildableShownKey); err != nil {
				resp.Warnings = append(resp.Warnings, "the first-clean notice will show again: "+err.Error())
			}
		}
	}
	return resp, nil
}
