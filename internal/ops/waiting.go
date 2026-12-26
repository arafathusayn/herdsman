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
)

// errWaiting means that a snapshot, or what is kept with it, can be on a volume
// that is not connected. Only its record says what is to be removed there.
var errWaiting = errors.New("it can be on a volume that is not connected")

// waits returns errWaiting for a snapshot that is out of reach, unless somebody
// said that it is gone for good.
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

// outOfReach returns errWaiting when nothing is where the snapshot was and the
// place does not show that it is gone. That shows when the repository or the
// state directory that kept it is there, when something else is in the way, and
// when the project was removed from a folder that is in use. It also returns
// errWaiting when a link on the way to the snapshot, or to what is kept with it,
// leads to nothing.
func (r *Recovery) outOfReach(rec *SnapshotRecord) error {
	places := []string{rec.Dir}
	if kept, _, _ := rec.kept(); kept != "" {
		places = append(places, kept, rec.trashedTree())
	}
	for _, place := range places {
		if link := brokenLink(place); link != "" {
			return fmt.Errorf("%w: the link %s leads to nothing; connect the volume, or remove the link if what it led to is gone for good", errWaiting, link)
		}
	}
	if _, err := os.Stat(rec.Dir); !errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if inside, err := insideFolder(r.opt.StateDir, rec.Dir); err == nil && inside {
		return nil
	}
	if common := keeperOf(rec.Dir); common != "" && (isRepository(common) || projectRemoved(common)) {
		return nil
	}
	return fmt.Errorf("%w: nothing is at %s; connect the volume, or, if it is gone for good, say so with herdsman export <destination> --leave-out %s", errWaiting, rec.Dir, rec.ID)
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
		if err != nil || strings.HasPrefix(entry.Name(), ".") || info.Sys().(*syscall.Stat_t).Dev != own.Sys().(*syscall.Stat_t).Dev {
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
