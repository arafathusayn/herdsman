package wtree

import (
	"fmt"
	"slices"

	"github.com/arafathusayn/herdsman/internal/gitrefs"
)

// Doubt says why what is recorded for a task is not taken for a worktree that
// has its name or its branch.
type Doubt struct {
	Task   string
	Reason string
}

func (d *Doubt) Error() string { return d.Reason }

// claim ties each record to the worktree it was made for, which has its task's
// name wherever it stands. A worktree that a record only looks to be about is
// told so instead.
func claim(rows []Row, recorded []Worktree) {
	trees := make([]gitrefs.Identity, len(rows))
	for i, row := range rows {
		if row.GitDir != "" {
			trees[i], _ = gitrefs.IdentityOf(row.GitDir) // One that cannot be told is no record's.
		}
	}
	owners := make([]int, len(recorded))
	for i := range recorded {
		if owners[i] = ownerOf(rows, trees, recorded[i]); owners[i] >= 0 {
			rows[owners[i]].Task, rows[owners[i]].Record = recorded[i].Task, &recorded[i]
		}
	}
	for i, record := range recorded {
		for j := range rows {
			row := &rows[j]
			if row.Record != nil {
				continue
			}
			if owners[i] < 0 && gitrefs.SamePlace(row.Path, record.Path) {
				row.Task = record.Task
			}
			named, reason := row.Task == record.Task, ""
			switch {
			case owners[i] >= 0:
				reason = fmt.Sprintf("the worktree %s, not for %s", record.Path, row.Path)
				if now := rows[owners[i]].Path; now != record.Path {
					reason += "; git moved that one to " + now
				}
			case record.Tree.GitDirID != "":
				reason = fmt.Sprintf("the worktree %s, which git does not list any more, and not for %s; if that one was moved by hand, move it back, and otherwise remove this one with git worktree remove and make the task again", record.Path, row.Path)
			default:
				// It can be this one even under another name, if the branch is right.
				named = named || row.Doubt == nil && !row.Main && row.Branch != "" && row.Branch == record.Branch
				reason = fmt.Sprintf("the worktree %s on branch %q, by an earlier version, and nothing shows that %s is that one; if it is, have it there, on that branch, and no other worktree on it, and otherwise remove it with git worktree remove and make the task again", record.Path, record.Branch, row.Path)
			}
			if named {
				row.Doubt = &Doubt{Task: record.Task, Reason: fmt.Sprintf("ledger: task %q is recorded for %s", record.Task, reason)}
			}
		}
	}
}

// ownerOf finds the worktree a record was made for, or returns -1. Its git
// directory tells it, whatever its path, name and branch are by now. A record
// of an earlier version has only the path and the branch, which another
// worktree can have too, so that one must have both and nothing against it.
func ownerOf(rows []Row, trees []gitrefs.Identity, record Worktree) int {
	if record.Tree.GitDirID != "" {
		return slices.IndexFunc(trees, record.Tree.SameTree)
	}
	at := slices.IndexFunc(rows, func(row Row) bool { return row.Path == record.Path })
	if at < 0 {
		at = slices.IndexFunc(rows, func(row Row) bool { return gitrefs.SamePlace(row.Path, record.Path) })
	}
	if at < 0 || rows[at].Branch != record.Branch || trees[at].MadeAfter(record.CreatedAt) {
		return -1
	}
	for i, row := range rows {
		if i != at && row.Branch != "" && row.Branch == record.Branch {
			return -1
		}
	}
	return at
}
