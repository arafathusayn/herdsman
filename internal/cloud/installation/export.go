package installation

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/arafathusayn/herdsman/internal/cloud/privatefile"
	"github.com/arafathusayn/herdsman/internal/cloud/sqlite"
)

var (
	// ErrExists reports an export to something that is there already.
	ErrExists = errors.New("something with this name is there already, and an export writes over nothing")
	// ErrOutInside reports an export into the installation that it is a copy of.
	ErrOutInside = errors.New("the definitions have to lie outside the folder of the installation")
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
	if out, err = outside(out, string(place)); err != nil {
		return err
	}
	if _, err := os.Lstat(out); !errors.Is(err, os.ErrNotExist) {
		return errors.Join(fmt.Errorf("%w: %s", ErrExists, out), err)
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
	return writeNew(out, text.Bytes())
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

// writeNew makes a private file and never touches one that is there. When it fails later,
// it takes away the part that it wrote.
func writeNew(path string, text []byte) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		return fmt.Errorf("%w: %s", ErrExists, path)
	}
	if err != nil {
		return err
	}
	_, err = file.Write(text)
	if err := errors.Join(err, file.Sync(), file.Close()); err != nil {
		return errors.Join(err, os.Remove(path))
	}
	return nil
}
