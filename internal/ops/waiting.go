package ops

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/snapshot"
)

// waits says why an expired snapshot cannot be removed yet, or nil. Only its
// record says what is to be removed where, so it stays until then.
func (r *Recovery) waits(rec *SnapshotRecord) error {
	err := r.outOfReach(rec)
	if err == nil {
		return nil
	}
	if gone, _ := rec.missing(); !gone {
		return err
	}
	said, saidErr := r.saidGone(rec.ID)
	if said {
		return nil
	}
	return errors.Join(err, saidErr)
}

// outOfReach returns an error unless the snapshot is there, with what is kept
// with it, or its place shows that it is gone. What is there and is not known to
// be the snapshot is somebody else's.
func (r *Recovery) outOfReach(rec *SnapshotRecord) error {
	if gone, err := rec.missing(); err != nil {
		return nil // The step fails with it.
	} else if gone && !r.isGone(rec.Dir) {
		return fmt.Errorf("nothing is at %s, which can be on a volume that is not connected; connect the volume, or, if the snapshot is gone for good, say so with herdsman export <destination> --leave-out %s", rec.Dir, rec.ID)
	} else if !gone {
		if err := snapshot.CheckIs(rec.Dir, rec.ID); err != nil {
			return fmt.Errorf("%w; it is left alone: remove the folder yourself if nothing in it is needed", err)
		}
		if snapshot.PartlyRemoved(rec.Dir) {
			return nil // What was kept with it went first.
		}
	}
	if kept, err := rec.unchecked(); err != nil {
		return fmt.Errorf("%s: %w; connect the volume, or, if nothing was set aside there, remove %s yourself and say that it is gone for good with herdsman export <destination> --leave-out %s", kept, err, rec.Dir, rec.ID)
	}
	return nil
}

// unchecked returns the place where repositories are set aside with the snapshot,
// and an error, when none are found there and the way to it leads elsewhere: a
// volume that is not connected can have them.
func (s *SnapshotRecord) unchecked() (string, error) {
	common, _ := s.place()
	kept, owner, _ := s.kept()
	if kept == "" || owner != nil || !apart(common, kept) {
		return "", nil
	}
	return kept, errors.New("whether repositories were set aside here cannot be checked, because the way there leads through a link or to another volume, and nothing of the snapshot is there")
}

// isGone says whether the place of a missing snapshot shows that it is gone. It
// does when the repository or the state directory that kept it is there and has it
// on its own volume, and, on a path without links, when something else is in the
// way or the project was removed from a folder that is in use.
func (r *Recovery) isGone(dir string) bool {
	if rel, err := filepath.Rel(r.opt.StateDir, dir); err == nil && filepath.IsLocal(rel) {
		return goneFrom(r.opt.StateDir, dir)
	}
	common := keeperOf(dir)
	if common != "" && isRepository(common) {
		return goneFrom(common, dir)
	}
	way, err := foldersOnTheWay(dir)
	if slices.ContainsFunc(way, func(at fs.FileInfo) bool { return at.Mode()&fs.ModeSymlink != 0 }) {
		return false
	}
	return errors.Is(err, syscall.ENOTDIR) || common != "" && projectRemoved(common)
}

// goneFrom says whether something that is missing in the folder is gone from it.
// It can be elsewhere when the way there leads elsewhere, or ends in a folder
// that is not in use: that can be an empty mount point.
func goneFrom(folder, missing string) bool {
	if apart(folder, missing) {
		return false
	}
	for at := filepath.Dir(missing); at != filepath.Clean(folder) && at != filepath.Dir(at); at = filepath.Dir(at) {
		if exists(at) {
			return inUse(at)
		}
	}
	return true
}

// apart says whether the way from a folder to a path in it leads through a link
// or to another volume, as far as anything is there.
func apart(folder, path string) bool {
	own, err := os.Stat(folder)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(folder, path)
	if err != nil {
		return true
	}
	at := folder
	for part := range strings.SplitSeq(rel, string(filepath.Separator)) {
		at = filepath.Join(at, part)
		info, err := os.Lstat(at)
		if nothingThere(err) {
			return false
		}
		if err != nil || info.Mode()&fs.ModeSymlink != 0 || !sameVolume(own, info) {
			return true
		}
	}
	return false
}

func sameVolume(a, b fs.FileInfo) bool {
	return a.Sys().(*syscall.Stat_t).Dev == b.Sys().(*syscall.Stat_t).Dev
}

// keeperOf returns the common folder of the repository that a snapshot in the
// folder is kept by, going by the path alone, or "".
func keeperOf(dir string) string {
	for ; dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		if above := filepath.Dir(dir); filepath.Base(dir) == "snapshots" && filepath.Base(above) == "herdsman" {
			return filepath.Dir(above)
		}
	}
	return ""
}

// projectRemoved says whether the project of a repository that is not there was
// removed, and is not on a volume. A volume leaves an empty mount point, or takes
// its mount point along; so what is left of the project, or the folder that it was
// in, must hold something of its own. The root folder always does, and shows
// nothing.
func projectRemoved(common string) bool {
	project := common
	if filepath.Base(common) == ".git" {
		project = filepath.Dir(common)
	}
	for _, folder := range slices.Compact([]string{common, project, filepath.Dir(project)}) {
		if exists(folder) {
			return folder != filepath.Dir(folder) && inUse(folder)
		}
	}
	return false
}

// inUse says whether the folder has a file, or a folder with something in it,
// that is on the same volume. Hidden ones do not count: a system puts its own
// there, also in a mount point.
func inUse(folder string) bool {
	own, err := os.Stat(folder)
	entries, listErr := os.ReadDir(folder)
	if err != nil || listErr != nil {
		return false
	}
	return slices.ContainsFunc(entries, func(entry fs.DirEntry) bool {
		info, err := entry.Info()
		if err != nil || strings.HasPrefix(entry.Name(), ".") || !sameVolume(own, info) {
			return false
		}
		if !info.IsDir() {
			return info.Mode().IsRegular()
		}
		below, err := os.ReadDir(filepath.Join(folder, entry.Name()))
		return err == nil && len(below) > 0
	})
}

// saidGone says whether a finished export left the snapshot out. Whoever asks for
// that says that it is gone for good.
func (r *Recovery) saidGone(id string) (said bool, err error) {
	err = r.eng.Read(func(c store.Conn) error {
		return c.Query("SELECT s.spec FROM operation_steps s JOIN operations o ON o.id = s.op_id WHERE s.effect = ? AND o.state = ?", []any{effectExport, string(OpDone)}, func(row store.Row) error {
			spec, err := readExportSpec(row.Text(0))
			said = said || err == nil && slices.Contains(spec.LeaveOut, id)
			return nil
		})
	})
	return said, err
}
