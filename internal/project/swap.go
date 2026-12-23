package project

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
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

// errNewer reports a file that someone saved after it was read.
var errNewer = errors.New("the file was saved again")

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

// change takes the file from one content to the other. An editor holds no lock
// on it, so whatever else the path holds, up to the rename itself, stays there
// and the error is errNewer.
func (c configStep) change(from, to content) error {
	aside := c.aside()
	if to.exists {
		if err := replaceFile(aside, to.text, os.FileMode(c.Mode)); err != nil {
			return err
		}
	}
	live, err := readContent(c.Path)
	if err == nil && live != from {
		err = errNewer
	}
	if err != nil {
		if to.exists {
			err = errors.Join(err, os.Remove(aside))
		}
		return err
	}
	switch {
	case !from.exists:
		err = c.create(aside)
	case !to.exists:
		err = c.remove(aside, from)
	default:
		err = c.exchange(aside, from, to)
	}
	if !errors.Is(err, errors.ErrUnsupported) {
		return err
	}
	// This filesystem only has the plain calls; the comparison just made is
	// all there is.
	if !to.exists {
		return os.Remove(c.Path)
	}
	if err := os.Rename(aside, c.Path); err != nil {
		return errors.Join(err, os.Remove(aside))
	}
	return nil
}

// create gives the staged file its name, if that is still free.
func (c configStep) create(aside string) error {
	err := renameNew(aside, c.Path)
	switch {
	case err == nil, errors.Is(err, errors.ErrUnsupported):
		return err
	case errors.Is(err, fs.ErrExist):
		err = errNewer
	}
	return errors.Join(err, os.Remove(aside))
}

// remove takes the file off its path before it compares and deletes it.
func (c configStep) remove(aside string, from content) error {
	err := renameNew(c.Path, aside)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	got, err := readContent(aside)
	if got == from {
		return os.Remove(aside)
	}
	return errors.Join(errNewer, err, c.putBack(aside))
}

// putBack returns a file to its path, unless a later save took the path.
func (c configStep) putBack(aside string) error {
	err := renameNew(aside, c.Path)
	if errors.Is(err, fs.ErrExist) {
		return os.Remove(aside)
	}
	return err
}

// exchange swaps the staged file with the live one and then looks at what came
// off the path. When that is not what was expected it goes back, and so does
// any save made meanwhile: each round expects to take off what the round before
// it put there. The path names a whole file throughout.
func (c configStep) exchange(aside string, from, to content) error {
	var result error
	for {
		if err := exchangeNames(aside, c.Path); err != nil {
			gone := errors.Is(err, fs.ErrNotExist)
			switch {
			case result == nil && errors.Is(err, errors.ErrUnsupported):
				return err
			case result == nil && gone:
				return errors.Join(errNewer, os.Remove(aside))
			case result == nil:
				return errors.Join(err, os.Remove(aside))
			case gone:
				return errors.Join(result, c.putBack(aside))
			}
			return errors.Join(result, err) // a save is aside, for settle to return
		}
		got, err := readContent(aside)
		if got == from {
			return errors.Join(result, os.Remove(aside))
		}
		result = errors.Join(errNewer, err)
		from, to = to, got
	}
}

// settle finishes a swap that a crash cut short. What it finds aside is either
// one of the step's own two contents, which the path or the journal has too, or
// a save that the swap took off the path, which goes back unless the path holds
// a later one.
func (c configStep) settle() error {
	aside := c.aside()
	got, err := readContent(aside)
	if err != nil || !got.exists {
		return err
	}
	if got == c.before() || got == c.after() {
		return os.Remove(aside)
	}
	live, err := readContent(c.Path)
	if err != nil {
		return err
	}
	if !live.exists {
		return c.putBack(aside)
	}
	if live != c.before() && live != c.after() {
		later, err := savedLater(aside, c.Path)
		if err != nil {
			return err
		}
		if !later {
			return os.Remove(aside)
		}
	}
	if err := c.exchange(aside, live, got); !errors.Is(err, errNewer) {
		return err
	}
	return nil
}

func savedLater(a, b string) (bool, error) {
	first, err := os.Stat(a)
	if err != nil {
		return false, err
	}
	second, err := os.Stat(b)
	if err != nil {
		return false, err
	}
	return first.ModTime().After(second.ModTime()), nil
}
