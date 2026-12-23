package ops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/snapshot"
)

type rehomeSpec struct {
	Snapshot string `json:"snapshot"`
	// Common is the common folder of the repository that is to keep it.
	Common string `json:"common"`
}

// Rehome lets the repository with the common folder keep every snapshot of the
// account that is in one of the folders, because those are about to go. A clone
// used to keep its own snapshots. It changes nothing for a snapshot that is
// already lost, and fails when it cannot tell or cannot copy one.
func (r *Recovery) Rehome(ctx context.Context, common string, folders ...string) error {
	list, err := r.Snapshots()
	if err != nil {
		return err
	}
	for _, rec := range list {
		in, err := within(rec.Dir, folders)
		if errors.Is(err, fs.ErrNotExist) || err == nil && !in {
			continue
		}
		if err == nil {
			var spec []byte
			if spec, err = json.Marshal(rehomeSpec{Snapshot: rec.ID, Common: common}); err != nil {
				return err
			}
			_, err = r.run(ctx, Spec{Kind: "snapshot.rehome", Plan: "keep the snapshot " + rec.ID + " in " + common, Locks: []string{SnapshotLock(rec.ID)},
				Steps: []StepSpec{{Name: "rehome " + rec.ID, Effect: effectRehome, Key: "rehome:" + rec.ID, Spec: string(spec), Retry: RetryIdempotent}}})
		}
		if err != nil {
			return fmt.Errorf("the snapshot %s of the task %s is in %s, would go with the tree and cannot be kept elsewhere: %w; clean again when it has expired, or restore it with herdsman undo %s --to <path>, move its folder out of the tree and clean again",
				rec.ID, rec.Task, rec.Dir, err, rec.ID)
		}
	}
	return nil
}

// within says whether the path is in one of the folders, whatever they are
// called. The error is fs.ErrNotExist when nothing is at the path.
func within(path string, folders []string) (bool, error) {
	at, err := filepath.EvalSymlinks(path)
	if err != nil {
		return false, err
	}
	var roots []fs.FileInfo
	for _, folder := range folders {
		info, err := os.Stat(folder)
		if err != nil {
			return false, fmt.Errorf("%s cannot be read: %v", folder, err)
		}
		roots = append(roots, info)
	}
	for ; ; at = filepath.Dir(at) {
		info, err := os.Stat(at)
		if err != nil {
			return false, err
		}
		if slices.ContainsFunc(roots, func(root fs.FileInfo) bool { return os.SameFile(info, root) }) {
			return true, nil
		}
		if at == filepath.Dir(at) {
			return false, nil
		}
	}
}

type rehomeEffect struct{ r *Recovery }

func (fx rehomeEffect) load(st Step) (*SnapshotRecord, string, error) {
	var spec rehomeSpec
	if err := json.Unmarshal([]byte(st.Spec), &spec); err != nil {
		return nil, "", err
	}
	rec, err := fx.r.snapshotByID(spec.Snapshot)
	return rec, snapshot.Folder(spec.Common, spec.Snapshot), err
}

// Apply copies the snapshot, compares the copy, and only then changes the row.
// The first folder stays as it is.
func (fx rehomeEffect) Apply(ctx context.Context, st Step) error {
	rec, home, err := fx.load(st)
	if errors.Is(err, ErrNotFound) || err == nil && rec.Dir == home {
		return nil
	}
	if err != nil {
		return err
	}
	kept, owner, err := rec.kept()
	if err != nil && !errors.Is(err, errNotItsOwn) {
		return err
	}
	if trashed := rec.trashedTree(); owner != nil || trashed != "" && exists(trashed) {
		return fmt.Errorf("what a clean kept for it is in %s, and would go too", filepath.Dir(kept))
	}
	if !exists(home) {
		partial := home + ".partial"
		if err := errors.Join(os.RemoveAll(partial), os.MkdirAll(filepath.Dir(home), 0o700)); err != nil {
			return err
		}
		if err := copyTree(rec.Dir, partial, nil); err != nil {
			return errors.Join(err, os.RemoveAll(partial))
		}
		fx.r.eng.fault("rehome:copied")
		if err := os.Rename(partial, home); err != nil {
			return err
		}
	}
	if same, err := sameTree(rec.Dir, home); err != nil {
		return err
	} else if !same {
		return fmt.Errorf("%s is not a copy of it", home)
	}
	if _, err := snapshot.Verify(ctx, home); err != nil {
		return err
	}
	fx.r.eng.fault("rehome:kept")
	return fx.r.eng.tx(func(c store.Conn) error {
		// The tree of a clone is restored as a repository of its own.
		_, err := c.Exec("UPDATE snapshots SET dir = ?, repo = '' WHERE id = ?", home, rec.ID)
		return err
	})
}

// Probe goes by the row alone. Until it names the new folder, Apply can start
// anew.
func (fx rehomeEffect) Probe(_ context.Context, st Step) (Verdict, string, error) {
	rec, home, err := fx.load(st)
	switch {
	case errors.Is(err, ErrNotFound):
		return Matches, "the snapshot is gone", nil
	case err != nil:
		return Unknown, "", err
	case rec.Dir == home:
		return Matches, "the snapshot is kept there", nil
	}
	return Absent, "the snapshot is where it was", nil
}
