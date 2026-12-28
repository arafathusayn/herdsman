// Package installation is the folder of one Herdsman Cloud:
//
//	settings.json  what it was set up with; written last, so without it nothing here is used
//	data/          the data folder of the store
//
// The folder holds no secret. The key for receipts comes from elsewhere at each start.
package installation

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/arafathusayn/herdsman/internal/cloud/privatefile"
	"github.com/arafathusayn/herdsman/internal/cloud/sqlite"
)

var (
	// ErrMade reports a folder that has an installation already.
	ErrMade = errors.New("this folder has an installation of Herdsman Cloud already")
	// ErrNotOurs reports a folder with something else in it.
	ErrNotOurs = errors.New("the folder holds something that is not of Herdsman Cloud, and has to be empty")
	// ErrNotMade reports a folder without a finished installation.
	ErrNotMade = errors.New("this folder has no finished installation of Herdsman Cloud; make one with herdsman cloud init")
)

const maxSettings = 16 << 10

// Folder is the place of an installation.
type Folder string

func (f Folder) data() string     { return filepath.Join(string(f), "data") }
func (f Folder) settings() string { return filepath.Join(string(f), "settings.json") }
func (f Folder) part() string     { return f.settings() + ".part" }

// Make makes an installation in a folder that is empty or not there. When it was stopped,
// it can be called again, also with other settings. It takes the receipt key out of key.
func (f Folder) Make(ctx context.Context, s Settings, key Key, o sqlite.Options) (st sqlite.Status, err error) {
	if s, err = s.Checked(); err != nil {
		return st, err
	}
	if err := f.prepare(); err != nil {
		return st, err
	}
	if o.ReceiptKey, err = key.read(string(f)); err != nil {
		return st, err
	}
	store, err := f.makeData(ctx, o)
	if err != nil {
		return st, err
	}
	// The store holds its lock until the settings are there, so only one process writes them.
	defer func() { err = errors.Join(err, store.Close()) }()
	if st, err = store.Status(ctx); err != nil {
		return st, err
	}
	return st, f.writeSettings(s)
}

// prepare makes the folder, or sees that it holds nothing but what a stopped Make has left.
func (f Folder) prepare() error {
	if err := os.Mkdir(string(f), 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	entries, err := os.ReadDir(string(f))
	if err != nil {
		return err
	}
	// A new volume on Linux comes with lost+found.
	fine := []string{filepath.Base(f.data()), filepath.Base(f.part()), "lost+found"}
	for _, e := range entries {
		if e.Name() == filepath.Base(f.settings()) {
			return fmt.Errorf("%w: %s", ErrMade, f)
		}
		if !slices.Contains(fine, e.Name()) {
			return fmt.Errorf("%w: %s holds %s", ErrNotOurs, f, e.Name())
		}
	}
	if err := os.Mkdir(f.data(), 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	return nil
}

// makeData makes the data and opens it. Data without settings is from a Make that was
// stopped between the two, and is used when it opens with this key.
func (f Folder) makeData(ctx context.Context, o sqlite.Options) (*sqlite.Store, error) {
	_, made := sqlite.Init(ctx, f.data(), o)
	if made != nil && !errors.Is(made, sqlite.ErrNotEmpty) {
		return nil, made
	}
	store, err := sqlite.Open(ctx, f.data(), o)
	if errors.Is(err, sqlite.ErrNoInstallation) && made != nil {
		return nil, made
	}
	return store, err
}

func (f Folder) writeSettings(s Settings) error {
	if _, err := os.Lstat(f.settings()); !errors.Is(err, os.ErrNotExist) {
		return errors.Join(fmt.Errorf("%w: %s", ErrMade, f), err)
	}
	text, err := s.encode()
	if err != nil {
		return err
	}
	if err := os.Remove(f.part()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	file, err := os.OpenFile(f.part(), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = file.Write(text)
	if err := errors.Join(err, file.Sync(), file.Close()); err != nil {
		return err
	}
	if err := os.Rename(f.part(), f.settings()); err != nil {
		return err
	}
	dir, err := os.Open(string(f))
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}

// Open checks the settings and the key and opens the store of a finished installation.
func (f Folder) Open(ctx context.Context, key Key, o sqlite.Options) (Settings, *sqlite.Store, error) {
	if _, err := os.Lstat(f.settings()); errors.Is(err, os.ErrNotExist) {
		return Settings{}, nil, fmt.Errorf("%w: %s", ErrNotMade, f)
	}
	text, err := privatefile.Read(f.settings(), maxSettings)
	if err != nil {
		return Settings{}, nil, fmt.Errorf("the settings of the installation: %w", err)
	}
	s, err := decodeSettings(text)
	if err != nil {
		return Settings{}, nil, err
	}
	if o.ReceiptKey, err = key.read(string(f)); err != nil {
		return Settings{}, nil, err
	}
	store, err := sqlite.Open(ctx, f.data(), o)
	return s, store, err
}
