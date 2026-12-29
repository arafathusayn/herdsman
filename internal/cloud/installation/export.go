package installation

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/arafathusayn/herdsman/internal/cloud/privatefile"
	"github.com/arafathusayn/herdsman/internal/cloud/sqlite"
)

var (
	// ErrExists reports a new file or folder in the place of something that is there already.
	ErrExists = errors.New("something with this name is there already, and nothing is written over it")
	// ErrOutInside reports an export into the installation that it is a copy of.
	ErrOutInside = errors.New("the new file has to lie outside the folder of the installation")
	// ErrServed reports an installation that a server or another command uses now.
	ErrServed = errors.New("a server or another command uses this installation; stop it first")
)

// Export writes the definitions of a finished installation into a new private file. Only
// one process can have the installation open, so it does not work beside a server.
func (f Folder) Export(ctx context.Context, key Key, o sqlite.Options, out string) (err error) {
	place, err := f.find()
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%w: %s", ErrNotMade, f)
	}
	if err != nil {
		return err
	}
	if out, err = newOutside(out, string(place)); err != nil {
		return err
	}
	_, store, err := f.Open(ctx, key, o)
	if errors.Is(err, sqlite.ErrInUse) {
		return ErrServed
	}
	if err != nil {
		return err
	}
	var text bytes.Buffer
	if err := errors.Join(store.Definitions(ctx, &text), store.Close()); err != nil {
		return err
	}
	return writeNew(out, func(w io.Writer) error { _, err := text.WriteTo(w); return err })
}

// newOutside refuses a name that is taken, before there is any work for it.
func newOutside(path, folder string) (string, error) {
	path, err := outside(path, folder)
	if err != nil {
		return "", err
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		return "", errors.Join(fmt.Errorf("%w: %s", ErrExists, path), err)
	}
	return path, nil
}

// outside gives the one name of a new file, whose folder is there and not in this one.
func outside(path, folder string) (string, error) {
	// filepath.Dir would shorten "link/../x", which the system reads in another way.
	cut := strings.LastIndexByte(path, '/') + 1
	parent, err := privatefile.Resolve(cmp.Or(path[:cut], "."))
	if err != nil {
		return "", err
	}
	inside, err := privatefile.Within(parent+"/", folder) // With the slash it begins at the parent itself.
	if err == nil && inside {
		err = ErrOutInside
	}
	return filepath.Join(parent, path[cut:]), err
}

// writeNew makes a private file and never touches one that is there. It writes beside it, and
// the file gets its name in one step when it is whole. So whatever has the name is never
// removed here: after an error it can be the file of somebody else.
func writeNew(path string, fill func(io.Writer) error) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".herdsman-cloud-*.part") // It has mode 600.
	if err != nil {
		return err
	}
	err = errors.Join(fill(file), file.Sync(), file.Close())
	if err == nil {
		if err = os.Link(file.Name(), path); errors.Is(err, os.ErrExist) {
			err = fmt.Errorf("%w: %s", ErrExists, path)
		}
	}
	if err := errors.Join(err, os.Remove(file.Name())); err != nil {
		return err
	}
	return syncFolder(filepath.Dir(path))
}
