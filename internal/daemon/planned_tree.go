package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/arafathusayn/herdsman/internal/gitrefs"
	"github.com/arafathusayn/herdsman/internal/ledger"
	"github.com/arafathusayn/herdsman/internal/wtree"
)

// errUnidentified refuses a plan from an earlier version. It names its tree
// only by what another tree can have too.
var errUnidentified = errors.New("the plan does not say which worktree it was made for; plan it again")

// refresh reads the worktrees and their records again.
func (r *repository) refresh(ctx context.Context) error {
	collector := wtree.Collector{Refs: r.reader, State: r.state, Git: r.git}
	rows, err := collector.Skeleton(ctx)
	if err != nil {
		return err
	}
	r.rows = rows
	return nil
}

// stillPlanned answers whether the tree that a plan was made for still stands
// where it was planned, and returns it with what the ledger is asked about it.
// Everything is read again, so it is called right before each act on a tree.
// With errUnidentified the tree is returned too: all else agrees. Such a plan
// may even name no path, and then the task's name has to do.
func (r *repository) stillPlanned(ctx context.Context, task, path string, planned *gitrefs.Identity) (wtree.Row, LedgerRequest, error) {
	refuse := func(err error) (wtree.Row, LedgerRequest, error) { return wtree.Row{}, LedgerRequest{}, err }
	if err := r.refresh(ctx); err != nil {
		return refuse(err)
	}
	row, found, err := wtree.TreeAt(r.rows, path)
	switch {
	case path == "" && planned == nil:
		if row, err = wtree.ResolveSelector(wtree.Selector{Kind: wtree.SelectName, Value: task}, r.selectContext("")); err != nil {
			return refuse(err)
		}
	case err != nil:
		return refuse(fmt.Errorf("the planned worktree is no longer at %s: %w", path, err))
	case !found:
		return refuse(fmt.Errorf("the planned worktree of task %q is no longer at %s", task, path))
	}
	if planned != nil {
		if err := planned.Check(r.common, row.Path); err != nil {
			return refuse(err)
		}
	}
	if row.Task != task {
		return refuse(fmt.Errorf("%s is no longer the worktree of task %q, but of %q", row.Path, task, row.Task))
	}
	request, err := r.ledgerOf(ctx, row)
	if err != nil {
		return refuse(err)
	}
	if planned == nil {
		// A tree that cannot be identified now could not be when it was planned.
		if _, err := gitrefs.IdentityAt(r.common, row.Path); err != nil {
			return row, request, fmt.Errorf("%w; %w", err, errUnidentified)
		}
		return row, request, errUnidentified
	}
	return row, request, nil
}

// holder finds the worktree that a task's record is about: the one listed at
// its path or, when git moved that one, the only one on its branch, if it kept
// its name. The record is nobody's when anything speaks against that tree: its
// branch is out in another one too, whatever its name, or a tree that does not
// fit the record is younger than it.
func (r *repository) holder(record wtree.Worktree) (wtree.Row, bool) {
	at := slices.IndexFunc(r.rows, func(row wtree.Row) bool { return row.Path == record.Path })
	if at < 0 {
		at = slices.IndexFunc(r.rows, func(row wtree.Row) bool { return gitrefs.SamePlace(row.Path, record.Path) })
	}
	younger := func(row wtree.Row) bool {
		identity, err := gitrefs.IdentityAt(r.common, row.Path)
		return err == nil && identity.MadeAfter(record.CreatedAt)
	}
	moved := r.onBranchElsewhere(record.Branch, record.Path)
	if at < 0 {
		if len(moved) == 1 && moved[0].Task == record.Task && !younger(moved[0]) {
			return moved[0], true
		}
		return wtree.Row{}, false
	}
	row := r.rows[at]
	switch {
	case row.Branch == record.Branch && len(moved) == 0:
		return row, true
	// The branch of a clone and the same one of this repository are two.
	case (len(moved) == 0 || row.Clone) && !younger(row):
		return row, true
	}
	return wtree.Row{}, false
}

// onBranchElsewhere lists the linked worktrees on a branch that stand at another
// path. Git never moves the main tree, and a clone has branches of its own.
func (r *repository) onBranchElsewhere(branch, path string) []wtree.Row {
	var found []wtree.Row
	for _, row := range r.rows {
		if branch != "" && row.Branch == branch && !row.Main && !row.Clone && !gitrefs.SamePlace(row.Path, path) {
			found = append(found, row)
		}
	}
	return found
}

// namesakes lists the paths of the trees whose name is a task recorded for
// another tree, so that nothing recorded under the name is theirs.
func (r *repository) namesakes(ctx context.Context) (map[string]bool, error) {
	worktrees, err := r.state.Worktrees(ctx)
	if err != nil {
		return nil, err
	}
	paths := map[string]bool{}
	for _, record := range worktrees {
		holder, found := r.holder(record)
		for _, row := range r.rows {
			if row.Task == record.Task && (!found || row.Path != holder.Path) {
				paths[row.Path] = true
			}
		}
	}
	return paths, nil
}

// ledgerOf asks the ledger about one worktree, and refuses when what is
// recorded under its name is another tree's.
func (r *repository) ledgerOf(ctx context.Context, row wtree.Row) (LedgerRequest, error) {
	worktrees, err := r.state.Worktrees(ctx)
	if err != nil {
		return LedgerRequest{}, err
	}
	request := LedgerRequest{CommonDir: r.common, Task: row.Task, Worktree: row.Path}
	for _, record := range worktrees {
		if record.Task != row.Task {
			continue
		}
		holder, found := r.holder(record)
		if !found {
			return LedgerRequest{}, fmt.Errorf("ledger: task %q is recorded for the worktree %s on branch %q, and nothing shows that %s is that one", record.Task, record.Path, record.Branch, row.Path)
		}
		if holder.Path != row.Path {
			return LedgerRequest{}, errRecordedElsewhere(record, row.Path)
		}
		request.Recorded = record.Path
	}
	// Without an identity, as when its folder is gone, what the tree runs can be
	// stopped, but no hook runs for it and nothing of it is removed.
	if identity, err := gitrefs.IdentityAt(r.common, row.Path); err == nil {
		request.Identity, request.Worktree = &identity, identity.Root
	}
	return request, nil
}

// stopRequest asks the ledger about the worktree an approved stop is for. What
// a task runs can outlive its tree, so nothing is asked of the tree: the record
// must be the one the plan was made from, and the planned path is not followed
// to what stands there now. That is safe, because only what was approved is
// stopped, each by its own identity.
func (r *repository) stopRequest(ctx context.Context, plan ledger.Plan) (LedgerRequest, error) {
	request := LedgerRequest{CommonDir: r.common, Task: plan.Task, Worktree: plan.Worktree, Recorded: plan.Recorded}
	if plan.Recorded == "" {
		// An earlier version planned only at the recorded path, or named no path.
		_, found, err := r.stillPlanned(ctx, plan.Task, plan.Worktree, plan.Identity)
		switch {
		case err == nil, errors.Is(err, errUnidentified):
			request = found
		case plan.Worktree == "":
			return LedgerRequest{}, err
		default:
			request.Recorded = plan.Worktree
		}
	}
	worktrees, err := r.state.Worktrees(ctx)
	if err != nil {
		return LedgerRequest{}, err
	}
	for _, record := range worktrees {
		if record.Task == plan.Task {
			return request, request.check(record)
		}
	}
	return LedgerRequest{}, fmt.Errorf("ledger: task %q, planned at %s, has no worktree on record any more", plan.Task, plan.Worktree)
}
