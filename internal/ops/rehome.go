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
	"strings"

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
		in, linked, err := within(rec.Dir, folders)
		if nothingThere(err) {
			// The tree is there to look at, so what is missing in it is gone. What a
			// link in it leads to can be on a volume that is not connected.
			if !in || !linked {
				continue
			}
			return fmt.Errorf("the snapshot %s of the task %s is recorded in %s, where a link in the tree leads to a place without it; connect the volume that it is on, or remove the link if the snapshot is gone for good, and clean again",
				rec.ID, rec.Task, rec.Dir)
		}
		if err == nil && !in {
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

// within says whether the path leads through one of the folders, whatever they
// are called. One that a link takes out again does too: without the folder
// nothing leads to what is there. linked says whether a link comes after the
// folder. When nothing is at the path, nothingThere is true of the error and both
// are of the way as far as it goes.
func within(path string, folders []string) (in, linked bool, err error) {
	way, wayErr := foldersOnTheWay(path)
	var roots []fs.FileInfo
	for _, folder := range folders {
		info, err := os.Stat(folder)
		if err != nil {
			return false, false, fmt.Errorf("%s cannot be read: %v", folder, err)
		}
		roots = append(roots, info)
	}
	first := slices.IndexFunc(way, func(at fs.FileInfo) bool {
		return slices.ContainsFunc(roots, func(root fs.FileInfo) bool { return os.SameFile(at, root) })
	})
	if first < 0 {
		return false, false, wayErr
	}
	return true, slices.ContainsFunc(way[first:], func(at fs.FileInfo) bool { return at.Mode()&fs.ModeSymlink != 0 }), wayErr
}

// foldersOnTheWay follows an absolute path one name and one link at a time and
// returns all that it passes, links too, up to where it fails.
func foldersOnTheWay(path string) ([]fs.FileInfo, error) {
	const separator = string(filepath.Separator)
	var way []fs.FileInfo
	at, rest := separator, strings.Split(path, separator)
	for links := 0; len(rest) > 0; {
		next := filepath.Join(at, rest[0]) // No link is left in at, so ".." is its folder.
		rest = rest[1:]
		info, err := os.Lstat(next)
		if err != nil {
			return way, err
		}
		way = append(way, info)
		if info.Mode()&fs.ModeSymlink == 0 {
			at = next
			continue
		}
		if links++; links > 255 {
			return nil, fmt.Errorf("%s has too many links", path)
		}
		to, err := os.Readlink(next)
		if err != nil {
			return nil, err
		}
		if filepath.IsAbs(to) {
			at = separator
		}
		rest = append(strings.Split(to, separator), rest...)
	}
	return way, nil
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
	from, err := filepath.EvalSymlinks(rec.Dir) // The copy is not to be a link.
	if err != nil {
		return err
	}
	if m, err := snapshot.ReadManifest(from); err == nil { // Else the copy is refused below.
		if err := m.CheckOp(rec.Dir, rec.ID); err != nil {
			return err
		}
	}
	beside, partial := filepath.Dir(home), rec.ID+".partial-"
	entries, _ := os.ReadDir(beside) // Only for the log.
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), partial) {
			fx.r.log("snapshot %s: %s looks like a copy that was cut off; nothing removes it", rec.ID, filepath.Join(beside, entry.Name()))
		}
	}
	if !exists(home) {
		if err := os.MkdirAll(beside, 0o700); err != nil {
			return err
		}
		// Nothing shows whose a folder with a known name is, so each attempt has
		// one of its own and removes no other.
		own, err := os.MkdirTemp(beside, partial)
		if err != nil {
			return err
		}
		whole := filepath.Join(own, "copy")
		if err = copyTree(from, whole, nil); err == nil {
			fx.r.eng.fault("rehome:copied")
			err = os.Rename(whole, home)
		}
		if err = errors.Join(err, os.RemoveAll(own)); err != nil {
			return err
		}
	}
	if same, err := sameTree(from, home); err != nil {
		return err
	} else if !same {
		return fmt.Errorf("%s is not a copy of it", home)
	}
	if m, err := snapshot.Verify(ctx, home); err != nil {
		return err
	} else if err := m.CheckOp(home, rec.ID); err != nil {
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
