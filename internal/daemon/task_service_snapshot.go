package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/arafathusayn/herdsman/internal/gitrefs"
	"github.com/arafathusayn/herdsman/internal/gitrun"
	"github.com/arafathusayn/herdsman/internal/ops"
	"github.com/arafathusayn/herdsman/internal/snapshot"
	"github.com/arafathusayn/herdsman/internal/wtree"
)

// rebuildableShownKey marks a repository whose first clean has happened.
const rebuildableShownKey = "snapshot-rebuildable-shown"

// snapshotSettings are what a repository's configuration says a snapshot does.
type snapshotSettings struct {
	Rebuildable []string
	FileCap     int64
}

// loadSnapshotSettings reads the snapshot section of the configuration file
// beside the repository. An empty rebuildable list is kept as empty, because
// it says nothing may be left out; an absent one takes the defaults.
func loadSnapshotSettings(folder string) (snapshotSettings, error) {
	settings := snapshotSettings{Rebuildable: snapshot.DefaultRebuildable()}
	path := filepath.Join(folder, "herdsman.config.json")
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return settings, nil
	}
	if err != nil {
		return settings, err
	}
	var file struct {
		Snapshot struct {
			Rebuildable *[]string `json:"rebuildable"`
			FileCap     int64     `json:"file_cap"`
		} `json:"snapshot"`
	}
	if err := json.Unmarshal(data, &file); err != nil {
		return settings, fmt.Errorf("%s: %w", path, err)
	}
	if file.Snapshot.FileCap < 0 {
		return settings, fmt.Errorf("%s: snapshot file_cap %d is negative", path, file.Snapshot.FileCap)
	}
	settings.FileCap = file.Snapshot.FileCap
	if file.Snapshot.Rebuildable != nil {
		settings.Rebuildable = append([]string{}, *file.Snapshot.Rebuildable...)
	}
	return settings, nil
}

// RecordRestoredTree writes a restored tree back into the task records of the
// repository that had the task, which a clean removed. A snapshot with no
// repository has none, and a task whose worktree still stands, there or where git
// moved it, keeps its record. It is recorded with what it is known by if the undo
// restored it.
func RecordRestoredTree(ctx context.Context, recovery *ops.Recovery, id string, restored *ops.UndoResult) error {
	target := restored.Target
	records, err := recovery.Snapshots()
	if err != nil {
		return err
	}
	for _, record := range records {
		if record.ID != id {
			continue
		}
		common := record.TaskRepository()
		if common == "" {
			return nil
		}
		manifest, err := snapshot.ReadManifest(record.Dir)
		if err == nil {
			err = manifest.CheckOp(record.Dir, record.ID)
		}
		if err != nil {
			return err
		}
		state, err := wtree.OpenState(common)
		if err != nil {
			return err
		}
		defer state.Close()
		reader, err := gitrefs.Open(common)
		if err != nil {
			return err
		}
		r := &repository{git: &gitrun.Runner{}, state: state, reader: reader, common: common}
		if manifest.PullRequest != "" {
			if err := r.markTree(target, manifest.PullRequest); err != nil {
				return err
			}
		}
		if err := r.refresh(ctx); err != nil {
			return err
		}
		recorded, err := state.Worktrees(ctx)
		if err != nil {
			return err
		}
		if slices.ContainsFunc(recorded, func(w wtree.Worktree) bool { return w.Task == record.Task && r.standsElsewhere(w, target) }) {
			return nil
		}
		return state.PutWorktree(ctx, wtree.Worktree{Task: record.Task, Branch: strings.TrimPrefix(manifest.Branch, "refs/heads/"), Path: target,
			Tree: madeBy(r, target, ops.UndoMarkerName, restored.Op.ID)})
	}
	return fmt.Errorf("snapshot %s has no record", id)
}

// standsElsewhere says whether a record can still be about a tree that is not at
// path. Of a record that does not say what its tree is known by, that is any
// tree at its path or on its branch.
func (r *repository) standsElsewhere(record wtree.Worktree, path string) bool {
	return slices.ContainsFunc(r.rows, func(row wtree.Row) bool {
		switch {
		case gitrefs.SamePlace(row.Path, path):
			return false
		case row.Record != nil:
			return row.Task == record.Task
		}
		return record.Tree.GitDirID == "" && !row.Main &&
			(gitrefs.SamePlace(row.Path, record.Path) || row.Branch != "" && row.Branch == record.Branch)
	})
}
