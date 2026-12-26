package ops

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/arafathusayn/herdsman/internal/snapshot"
)

// NotExported is a repository that a clean set aside with a snapshot: that of a
// submodule, or a clone's own. An export leaves it where it is, and work that was
// never pushed can be only there.
type NotExported struct {
	Snapshot string `json:"snapshot"`
	Task     string `json:"task"`
	Folder   string `json:"folder"`
	// Problem says why nobody can tell which repositories are in the folder.
	Problem string `json:"problem,omitempty"`
}

// ExportNotExported lists the repositories that the export at dest does not have.
func ExportNotExported(dest string) ([]NotExported, error) {
	m, err := manifestOf(dest)
	if err != nil {
		return nil, err
	}
	return m.NotExported, nil
}

// notExported lists the repositories that are set aside with the snapshots, each
// where it is now.
func notExported(ctx context.Context, snapshots []SnapshotRecord) []NotExported {
	var out []NotExported
	for _, s := range snapshots {
		folders, unknown, err := s.setAside(ctx)
		if err != nil {
			out = append(out, NotExported{Snapshot: s.ID, Task: s.Task, Folder: unknown, Problem: err.Error()})
		}
		for _, folder := range folders {
			out = append(out, NotExported{Snapshot: s.ID, Task: s.Task, Folder: folder})
		}
	}
	return out
}

// setAside returns the folders of the repositories that are kept with the
// snapshot. A clean that was killed can have left some with the tree in the
// trash, or with git's record of it. With an error, unknown is the folder that
// can have more.
func (s *SnapshotRecord) setAside(ctx context.Context) (folders []string, unknown string, err error) {
	kept, owner, err := s.kept()
	if kept != "" {
		if link := brokenLink(kept); link != "" {
			err = fmt.Errorf("the link %s leads to a place that is not there", link)
		}
	}
	if err != nil || owner == nil {
		return nil, kept, err
	}
	trashed, gitDir := s.trashedTree(), ""
	if !tookTree(owner, trashed) {
		trashed = ""
	} else if exists(filepath.Join(trashed, ".git")) { // Else git would find the repository around it.
		if gitDir, err = runGit(ctx, trashed, "rev-parse", "--absolute-git-dir"); err != nil {
			return nil, trashed, err
		}
	}
	for _, place := range owner.Repositories {
		at := []string{filepath.Join(kept, place)}
		switch in, rest, _ := strings.Cut(place, "/"); {
		case in == snapshot.KeptOwn && gitDir != "":
			at = append(at, filepath.Join(gitDir, rest))
		case in == snapshot.KeptInTree && trashed != "":
			at = append(at, filepath.Join(trashed, rest))
		}
		for _, folder := range at {
			// What git keeps about a linked worktree has no objects of its own.
			if exists(filepath.Join(folder, "objects")) {
				folders = append(folders, folder)
				break
			}
		}
	}
	return folders, "", nil
}

// brokenLink returns the link on the way to the path that leads to nothing, or
// "". What it leads to can be on a volume that is not connected.
func brokenLink(path string) string {
	for ; path != filepath.Dir(path); path = filepath.Dir(path) {
		if _, err := os.Lstat(path); err == nil {
			if _, err := os.Stat(path); nothingThere(err) {
				return path
			}
			return ""
		}
	}
	return ""
}
