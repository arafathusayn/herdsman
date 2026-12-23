package wtree

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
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
// name wherever it stands. One that stands elsewhere than it is recorded is in
// doubt all the same: git's hooks can have put another in its place while it was
// made, so what a record knows its tree by can keep a command from a worktree but
// never lead it to one. A worktree that a record only looks to be about is in
// doubt too. The records that name their tree come first, one of an earlier
// version gets only what they leave, and two never share a worktree.
func claim(rows []Row, recorded []Worktree) {
	for i, row := range rows {
		if row.GitDir != "" {
			rows[i].Tree, _ = gitrefs.IdentityOf(row.GitDir) // One that cannot be told is no record's.
		}
	}
	owners := make([]int, len(recorded))
	taken := make([]bool, len(rows))
	for _, named := range []bool{true, false} {
		claims := make([][]int, len(rows))
		for i, record := range recorded {
			if named != (record.Tree.GitDirID != "") {
				continue
			}
			if owners[i] = ownerOf(rows, record); owners[i] >= 0 && taken[owners[i]] {
				owners[i] = -1
			} else if owners[i] >= 0 {
				claims[owners[i]] = append(claims[owners[i]], i)
			}
		}
		for at, by := range claims {
			taken[at] = taken[at] || len(by) > 0
			if len(by) == 1 {
				record := &recorded[by[0]]
				rows[at].Task, rows[at].Record = record.Task, record
				if !gitrefs.SamePlace(rows[at].Path, record.Path) {
					rows[at].Doubt = &Doubt{Task: record.Task, Reason: fmt.Sprintf("ledger: task %q is recorded for the worktree %s, and git moved that one to %s; %s", record.Task, record.Path, rows[at].Path, putBack(rows[at].Path, record.Path))}
				}
				continue
			}
			for _, i := range by {
				owners[i] = -1
				rows[at].Task = recorded[i].Task
				rows[at].Doubt = &Doubt{Task: recorded[i].Task, Reason: fmt.Sprintf("ledger: the tasks %q and %q are both recorded for the worktree %s; remove it with git worktree remove and make the one it was for again", recorded[by[0]].Task, recorded[by[len(by)-1]].Task, rows[at].Path)}
			}
		}
	}
	for i, record := range recorded {
		for j := range rows {
			row := &rows[j]
			if taken[j] {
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

// putBack says how a worktree gets back to where it is recorded. Git moves one
// into a folder that is there already, so that must be gone first.
func putBack(from, to string) string {
	if _, err := os.Lstat(to); errors.Is(err, fs.ErrNotExist) {
		return fmt.Sprintf("put it back with git worktree move %s %s", from, to)
	}
	return fmt.Sprintf("something else is at %s now, so only git worktree remove can free either of them", to)
}

// ownerOf finds the worktree a record was made for, or returns -1. Its git
// directory tells it, whatever its path, name and branch are by now. A record
// of an earlier version has only the path and the branch, which another
// worktree can have too, so that one must have both and nothing against it.
func ownerOf(rows []Row, record Worktree) int {
	if record.Tree.GitDirID != "" {
		return slices.IndexFunc(rows, func(row Row) bool { return record.Tree.SameTree(row.Tree) })
	}
	at := slices.IndexFunc(rows, func(row Row) bool { return row.Path == record.Path })
	if at < 0 {
		at = slices.IndexFunc(rows, func(row Row) bool { return gitrefs.SamePlace(row.Path, record.Path) })
	}
	if at < 0 || rows[at].Branch != record.Branch || rows[at].Tree.MadeAfter(record.CreatedAt) {
		return -1
	}
	for i, row := range rows {
		if i != at && row.Branch != "" && row.Branch == record.Branch {
			return -1
		}
	}
	return at
}
