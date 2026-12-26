package ops

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
)

// ErrSnapshotMissing means the folder of a recorded snapshot is not there. It
// can be lost, or on a volume that is not connected: an empty folder is left in
// the place of one, so nothing there tells the two apart.
var ErrSnapshotMissing = errors.New("the folder of the snapshot is missing")

// LostSnapshot is a recorded snapshot whose folder was missing and that somebody
// told an export to leave out.
type LostSnapshot struct {
	ID     string `json:"id"`
	Task   string `json:"task"`
	Folder string `json:"folder"`
}

// ExportLost lists the snapshots that the export at dest leaves out.
func ExportLost(dest string) ([]LostSnapshot, error) {
	m, err := manifestOf(dest)
	if err != nil {
		return nil, err
	}
	return m.Lost, nil
}

func manifestOf(dest string) (*exportManifest, error) {
	raw, err := os.ReadFile(filepath.Join(dest, ExportManifestName))
	if err != nil {
		return nil, err
	}
	var m exportManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("%s: %w", ExportManifestName, err)
	}
	return &m, nil
}

// missing says whether nothing is at the folder of the snapshot. It is an error
// when the folder cannot be looked for.
func (s *SnapshotRecord) missing() (bool, error) {
	_, err := os.Stat(s.Dir)
	if nothingThere(err) {
		return true, nil
	}
	return false, err
}

// leaveOut splits the recorded snapshots into those to export and those that
// were named to be left out. Everything that is wrong is said at once: each
// snapshot that is missing and not named, and each name that is not of one.
func leaveOut(snapshots []SnapshotRecord, ids []string) (there []SnapshotRecord, lost []LostSnapshot, err error) {
	var absent, options []string
	for _, s := range snapshots {
		named := slices.Contains(ids, s.ID)
		gone, statErr := s.missing()
		switch {
		case statErr != nil:
			err = errors.Join(err, fmt.Errorf("the snapshot %s of task %s cannot be read: %w", s.ID, s.Task, statErr))
		case gone && named:
			lost = append(lost, LostSnapshot{ID: s.ID, Task: s.Task, Folder: s.Dir})
		case gone:
			absent = append(absent, fmt.Sprintf("%s of task %s at %s", s.ID, s.Task, s.Dir))
			options = append(options, "--leave-out "+s.ID)
		case named:
			err = errors.Join(err, fmt.Errorf("the snapshot %s of task %s is there, at %s, and is not left out", s.ID, s.Task, s.Dir))
		default:
			there = append(there, s)
		}
	}
	for _, id := range ids {
		if !slices.ContainsFunc(snapshots, func(s SnapshotRecord) bool { return s.ID == id }) {
			err = errors.Join(err, fmt.Errorf("no snapshot %q is recorded, so it cannot be left out", id))
		}
	}
	if len(absent) > 0 {
		err = errors.Join(err, fmt.Errorf("the folders of these snapshots are missing: %s. Connect the volume that they are on; or, if they are gone for good, export again with %s",
			strings.Join(absent, "; "), strings.Join(options, " ")))
	}
	return there, lost, err
}

// forgetLost removes the rows of snapshots that are left out from an exported
// account, so that an import, an older one too, expects none of them.
func forgetLost(database string, lost []LostSnapshot) error {
	if len(lost) == 0 {
		return nil
	}
	c, err := store.Open(database, store.Writer, store.KindAccount)
	if err != nil {
		return err
	}
	defer c.Close()
	return c.Tx(func(tx store.Conn) error {
		for _, s := range lost {
			if _, err := tx.Exec("DELETE FROM snapshots WHERE id = ?", s.ID); err != nil {
				return err
			}
		}
		return nil
	})
}
