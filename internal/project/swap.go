package project

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/arafathusayn/herdsman/internal/sys"
)

// Tests replace these to save the file, or to end the process, at the moment
// of the rename.
var (
	exchangeNames = sys.ExchangeNames
	renameNew     = sys.RenameNew
)

// errNewer reports a file that someone saved after it was read, and errTwoSaves
// one whose path and aside hold a save each. Nothing tells which is the later.
var (
	errNewer    = errors.New("the file was saved again")
	errTwoSaves = errors.New("the two files hold different saves")
)

// asideNote is what an error says of a save that is not at its path.
const asideNote = "another save of it is in"

// content is what a config holds, or that there is none. A file that cannot be
// read is a content of its own.
type content struct {
	text       string
	exists     bool
	unreadable bool
}

func readContent(path string) (content, error) {
	text, exists, err := readConfig(path)
	return content{text: text, exists: exists || err != nil, unreadable: err != nil}, err
}

func (c configStep) before() content {
	if !c.Existed {
		return content{}
	}
	return content{text: c.Before, exists: true}
}

func (c configStep) after() content {
	if c.Remove {
		return content{}
	}
	return content{text: c.After, exists: true}
}

func (c configStep) own(got content) bool { return got == c.before() || got == c.after() }

// aside is the name beside the config that a swap goes through. It is the same
// whenever the step runs, so that settle finds what a crash left there, and
// another step's is never taken for this one's.
func (c configStep) aside() string {
	h := sha256.New()
	for _, part := range []string{c.Path, c.Before, c.After} {
		sum := sha256.Sum256([]byte(part))
		h.Write(sum[:])
	}
	return filepath.Join(filepath.Dir(c.Path), ".herdsman-config-"+hex.EncodeToString(h.Sum(nil)[:8]))
}

// keep leaves the save that is aside where it is and says how to recover it.
func (c configStep) keep(aside string, cause error) error {
	return fmt.Errorf("%s: %s %s; if that file is still there, copy what %s lacks from it and delete it: %w", c.Path, asideNote, aside, c.Path, cause)
}

// drop is the only place that deletes what is aside. It does so when the
// content is one of the step's own two, which the journal has, or the same as
// the path holds. Anything else is a save, and stays.
func (c configStep) drop(aside string) error {
	got, err := readContent(aside)
	if err != nil {
		return c.keep(aside, err)
	}
	if !got.exists {
		return nil
	}
	if !c.own(got) {
		live, err := readContent(c.Path)
		if err != nil {
			return c.keep(aside, err)
		}
		if live != got {
			return c.keep(aside, errTwoSaves)
		}
	}
	return os.Remove(aside)
}

// change takes the file from one content to the other. An editor holds no lock
// on it, so whatever else the path holds, up to the rename itself, stays there
// and the error is errNewer.
func (c configStep) change(from, to content) error {
	aside := c.aside()
	if err := c.drop(aside); err != nil {
		return err
	}
	if to.exists {
		if err := replaceFile(aside, to.text, os.FileMode(c.Mode)); err != nil {
			return errors.Join(err, c.drop(aside)) // there when only the folder did not sync
		}
	}
	return errors.Join(c.swap(aside, from, to), syncFolder(filepath.Dir(c.Path)))
}

// swap is change once the new content is staged.
func (c configStep) swap(aside string, from, to content) error {
	live, err := readContent(c.Path)
	if err == nil && live != from {
		err = errNewer
	}
	if err != nil {
		return errors.Join(err, c.drop(aside))
	}
	var plain bool
	switch {
	case !from.exists:
		plain, err = c.create(aside)
	case !to.exists:
		plain, err = c.remove(aside, from)
	default:
		plain, err = c.exchange(aside, from)
	}
	if !plain {
		return err
	}
	// This filesystem only has the plain calls; the comparison just made is
	// all there is.
	if !to.exists {
		return os.Remove(c.Path)
	}
	if err := os.Rename(aside, c.Path); err != nil {
		return errors.Join(err, c.drop(aside))
	}
	return nil
}

// create, remove and exchange report plain when their first rename does not
// exist here, and so moved nothing. An error after a rename that worked is
// never that, whatever it is: a save can be off its path by then.

// create gives the staged file its name, if that is still free.
func (c configStep) create(aside string) (plain bool, err error) {
	err = renameNew(aside, c.Path)
	switch {
	case err == nil:
		return false, nil
	case errors.Is(err, errors.ErrUnsupported):
		return true, nil
	case errors.Is(err, fs.ErrExist):
		err = errNewer
	}
	return false, errors.Join(err, c.drop(aside))
}

// remove takes the file off its path before it compares and deletes it.
func (c configStep) remove(aside string, from content) (plain bool, err error) {
	err = renameNew(c.Path, aside)
	switch {
	case errors.Is(err, errors.ErrUnsupported):
		return true, nil
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	case err != nil:
		return false, err
	}
	got, err := readContent(aside)
	if got == from {
		return false, c.drop(aside)
	}
	return false, errors.Join(errNewer, err, c.putBack(aside))
}

// exchange swaps the staged file with the live one and then looks at what came
// off the path. When that is not what was expected it goes back. The path names
// a whole file throughout.
func (c configStep) exchange(aside string, from content) (plain bool, err error) {
	err = exchangeNames(aside, c.Path)
	if errors.Is(err, errors.ErrUnsupported) {
		return true, nil
	}
	if errors.Is(err, fs.ErrNotExist) {
		err = errNewer // the file was deleted
	}
	if err != nil {
		return false, errors.Join(err, c.drop(aside))
	}
	got, err := readContent(aside)
	if got == from {
		return false, c.drop(aside)
	}
	return false, errors.Join(errNewer, err, c.restore(aside))
}

// restore returns a save from aside to its path, where one of the step's own
// contents was seen. A save made meanwhile comes off the path by that; it goes
// back in its turn, being the later one, and the first stays aside.
func (c configStep) restore(aside string) error {
	err := exchangeNames(aside, c.Path)
	if errors.Is(err, fs.ErrNotExist) {
		return c.putBack(aside)
	}
	if err != nil {
		return c.keep(aside, err)
	}
	if got, err := readContent(aside); err == nil && c.own(got) {
		return c.drop(aside)
	}
	if err := exchangeNames(aside, c.Path); err != nil {
		return c.keep(aside, err)
	}
	return c.drop(aside)
}

// putBack returns a save from aside to its path while that is free.
func (c configStep) putBack(aside string) error {
	err := renameNew(aside, c.Path)
	if errors.Is(err, fs.ErrExist) {
		return c.drop(aside)
	}
	if err != nil {
		return c.keep(aside, err)
	}
	return nil
}

// settle finishes a swap that a crash cut short. It succeeds only when nothing
// is aside any more: one of the step's own contents is deleted, and a save goes
// back to the path, unless the path holds another save.
func (c configStep) settle() error {
	aside := c.aside()
	got, err := readContent(aside)
	if err != nil {
		return c.keep(aside, err)
	}
	if !got.exists {
		return nil
	}
	return errors.Join(c.finish(aside, got), syncFolder(filepath.Dir(c.Path)))
}

func (c configStep) finish(aside string, got content) error {
	if c.own(got) {
		return c.drop(aside)
	}
	live, err := readContent(c.Path)
	switch {
	case err != nil:
		return c.keep(aside, err)
	case !live.exists:
		return c.putBack(aside)
	case c.own(live):
		return c.restore(aside)
	}
	return c.drop(aside)
}
