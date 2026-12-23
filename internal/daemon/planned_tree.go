package daemon

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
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
		now, err := gitrefs.IdentityAt(r.common, row.Path)
		if err != nil {
			return refuse(err)
		}
		if now != *planned {
			return refuse(fmt.Errorf("%s is no longer the worktree that was planned, but another one", path))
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
		return row, request, errUnidentified
	}
	return row, request, nil
}

// holder finds the worktree that a task's record is about: the one listed at
// its path or, when git moved that one, the only one with its name and branch.
// When both exist, the one at the path can be a later tree, and neither is
// taken.
func (r *repository) holder(record wtree.Worktree) (wtree.Row, bool) {
	at := slices.IndexFunc(r.rows, func(row wtree.Row) bool { return row.Path == record.Path })
	if at < 0 {
		at = slices.IndexFunc(r.rows, func(row wtree.Row) bool { return gitrefs.SamePlace(row.Path, record.Path) })
	}
	if at >= 0 && r.rows[at].Branch == record.Branch {
		return r.rows[at], true
	}
	var moved []wtree.Row
	for i, row := range r.rows {
		if i != at && row.Task == record.Task && !row.Main && row.Branch != "" && row.Branch == record.Branch {
			moved = append(moved, row)
		}
	}
	switch {
	case at >= 0 && len(moved) == 0:
		return r.rows[at], true
	case at < 0 && len(moved) == 1:
		return moved[0], true
	}
	return wtree.Row{}, false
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
	// Without an identity the tree is still shown, but no hook runs for it and
	// nothing of it is removed.
	if identity, err := gitrefs.IdentityAt(r.common, row.Path); err == nil {
		request.Identity, request.Worktree = &identity, identity.Root
	}
	return request, nil
}

// stopRequest asks the ledger about the worktree an approved stop is for. What
// a task runs can outlive its tree, so one that is gone is still asked about,
// at its planned path and not at what that path leads to now. Whatever stands
// there instead is safe: only what was approved is stopped, each by its own
// identity.
func (r *repository) stopRequest(ctx context.Context, plan ledger.Plan) (LedgerRequest, error) {
	_, request, refused := r.stillPlanned(ctx, plan.Task, plan.Worktree, plan.Identity)
	if refused == nil || errors.Is(refused, errUnidentified) {
		return request, nil
	}
	worktrees, err := r.state.Worktrees(ctx)
	if err != nil {
		return LedgerRequest{}, err
	}
	for _, record := range worktrees {
		if record.Task != plan.Task {
			continue
		}
		_, err := os.Lstat(filepath.Join(record.Path, ".git"))
		if gitrefs.SamePlace(record.Path, plan.Worktree) || errors.Is(err, fs.ErrNotExist) {
			return LedgerRequest{CommonDir: r.common, Task: plan.Task, Worktree: plan.Worktree, Recorded: record.Path}, nil
		}
		return LedgerRequest{}, errRecordedElsewhere(record, plan.Worktree)
	}
	return LedgerRequest{}, refused
}
