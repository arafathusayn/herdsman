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

// errOnlyTasks refuses what an earlier command line sends: the name of a task
// says nothing about which worktree was looked at when it was approved.
var errOnlyTasks = errors.New("the request names only a task and not its worktree; upgrade the herdsman command line and plan again")

// refresh reads the worktrees and their records again.
func (r *repository) refresh(ctx context.Context) error {
	rows, err := r.skeleton(ctx)
	if err != nil {
		return err
	}
	r.rows = rows
	return nil
}

func (r *repository) skeleton(ctx context.Context) ([]wtree.Row, error) {
	collector := wtree.Collector{Refs: r.reader, State: r.state, Git: r.git, Common: r.common}
	return collector.Skeleton(ctx)
}

// stillPlanned answers whether the tree that a plan was made for still stands
// where it was planned, and returns it with what the ledger is asked about it.
// Everything is read again, so it is called right before each act on a tree.
// With errUnidentified the tree is returned too: all else agrees.
func (r *repository) stillPlanned(ctx context.Context, task, path string, planned *gitrefs.Identity) (wtree.Row, LedgerRequest, error) {
	refuse := func(err error) (wtree.Row, LedgerRequest, error) { return wtree.Row{}, LedgerRequest{}, err }
	if err := r.refresh(ctx); err != nil {
		return refuse(err)
	}
	row, found, err := wtree.TreeAt(r.rows, path)
	switch {
	case path == "":
		return refuse(errOnlyTasks)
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
	request, err := r.ledgerOf(row)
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

// identify notes what a task's worktree is known by, when an earlier version
// recorded it without that and it is beyond doubt. A record tied to the wrong
// worktree stays tied to it, so what is noted was read together with the claim,
// and the claim must hold still: a hook can have changed the trees since. Only
// what writes the state anyway calls it.
func (r *repository) identify(ctx context.Context, task string) error {
	at := slices.IndexFunc(r.rows, func(row wtree.Row) bool {
		return row.Record != nil && row.Task == task && row.Record.Tree.GitDirID == ""
	})
	if at < 0 {
		return nil
	}
	row := r.rows[at]
	fresh, err := r.skeleton(ctx)
	if err != nil {
		return err
	}
	held := slices.ContainsFunc(fresh, func(now wtree.Row) bool {
		return now.Record != nil && *now.Record == *row.Record && now.Path == row.Path && now.Tree.SameTree(row.Tree)
	})
	if now, err := gitrefs.IdentityAt(r.common, row.Path); err != nil || !now.SameTree(row.Tree) || !held || !wtree.MadeTogether(fresh, row) {
		return nil // It is told by its path and branch for as long as there is a doubt.
	}
	record := *row.Record
	record.Tree = row.Tree
	return r.state.IdentifyWorktree(ctx, record)
}

// ledgerOf asks the ledger about one worktree, and refuses when nothing shows
// that what is recorded under its name is its own.
func (r *repository) ledgerOf(row wtree.Row) (LedgerRequest, error) {
	if row.Doubt != nil {
		return LedgerRequest{}, row.Doubt
	}
	request := LedgerRequest{CommonDir: r.common, Task: row.Task, Worktree: row.Path}
	if row.Record != nil {
		request.Recorded = row.Record.Path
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
	if plan.Worktree == "" {
		return LedgerRequest{}, errOnlyTasks
	}
	if plan.Recorded == "" {
		// An earlier version planned only at the recorded path.
		_, found, err := r.stillPlanned(ctx, plan.Task, plan.Worktree, plan.Identity)
		if err == nil || errors.Is(err, errUnidentified) {
			request = found
		} else {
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
