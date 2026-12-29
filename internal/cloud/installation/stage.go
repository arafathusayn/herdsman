package installation

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/arafathusayn/herdsman/internal/cloud/privatefile"
	"github.com/arafathusayn/herdsman/internal/cloud/sqlite"
)

// stage is a private folder for the data in plain text. Its mark says that it is ours, and
// the lock on the mark that somebody still uses it.
type stage struct {
	path string
	mark *os.File
}

const (
	stageHead = "herdsman-cloud-copy-"
	stageMark = "herdsman-cloud-stage"
	stageText = "A backup of Herdsman Cloud works here. The next one removes this folder when its maker is gone.\n"
)

func (s stage) db() string { return filepath.Join(s.path, "copy.db") }

// newStage makes a stage, and first removes those of processes that were killed.
func newStage() (s stage, err error) {
	top, err := privatefile.Resolve(os.TempDir())
	if err != nil {
		return s, err
	}
	if err := sweep(top); err != nil {
		return s, err
	}
	if s.path, err = os.MkdirTemp(top, stageHead); err != nil {
		return s, err
	}
	// The mark gets its name only when it is locked, so nobody ever finds one that is not. Until
	// then there is nothing in the folder that somebody has to remove.
	part := filepath.Join(s.path, "part")
	s.mark, err = os.OpenFile(part, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return stage{}, errors.Join(err, os.Remove(s.path))
	}
	_, err = s.mark.WriteString(stageText)
	if err == nil {
		err = syscall.Flock(int(s.mark.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	}
	if err == nil {
		err = s.mark.Sync()
	}
	if err == nil {
		err = os.Rename(part, filepath.Join(s.path, stageMark))
	}
	if err == nil {
		err = syncFolder(s.path)
	}
	if err != nil {
		return stage{}, errors.Join(err, gone(os.Remove(part)), s.remove())
	}
	return s, nil
}

// remove takes away the files of a backup, and the mark last: until then the next backup
// finds what is left. A file of somebody else stays, and so does the folder then.
func (s stage) remove() error {
	var err error
	for _, path := range sqlite.CopyFiles(s.db()) {
		err = errors.Join(err, gone(os.Remove(path)))
	}
	if err == nil {
		err = gone(os.Remove(filepath.Join(s.path, stageMark)))
	}
	if err == nil {
		if err = gone(os.Remove(s.path)); errors.Is(err, syscall.ENOTEMPTY) {
			err = nil
		}
	}
	return errors.Join(err, s.mark.Close())
}

func gone(err error) error {
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// sweep removes the stages of this user whose makers are gone.
func sweep(top string) error {
	entries, err := os.ReadDir(top)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), stageHead) {
			continue
		}
		if s, ours := left(filepath.Join(top, e.Name())); ours {
			if err := s.remove(); err != nil {
				return fmt.Errorf("remove what a stopped backup has left: %w", err)
			}
		}
	}
	return nil
}

// left takes over the stage at path, if it is one and nobody uses it.
func left(path string) (s stage, ours bool) {
	if checkFolder(path) != nil {
		return s, false
	}
	mark, err := os.OpenFile(filepath.Join(path, stageMark), os.O_RDWR|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return s, false
	}
	info, err := mark.Stat()
	if err == nil && info.Mode().IsRegular() && syscall.Flock(int(mark.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil {
		text, err := io.ReadAll(io.LimitReader(mark, int64(len(stageText))+1))
		// Another one may just have removed it. To do that again does no harm.
		if err == nil && string(text) == stageText {
			return stage{path: path, mark: mark}, true
		}
	}
	_ = mark.Close()
	return s, false
}
