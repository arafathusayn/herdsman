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

// maxSettings is for what an owner gives. The mark of a closed installation comes on top.
const (
	maxSettings = 16 << 10
	maxPerson   = 128
)

// Folder is the place of an installation, as its owner calls it.
type Folder string

// Make makes an installation in a folder that is empty or not there. When it was stopped,
// it can be called again, also with other settings. It takes the receipt key out of key.
func (f Folder) Make(ctx context.Context, s Settings, key Key, o sqlite.Options) (st sqlite.Status, err error) {
	if s, err = s.Checked(); err != nil {
		return st, err
	}
	p, err := f.prepare()
	if err != nil {
		return st, err
	}
	if o.ReceiptKey, err = key.read(ctx, receiptKey, string(p)); err != nil {
		return st, err
	}
	store, err := p.makeData(ctx, o)
	if err != nil {
		return st, err
	}
	// The store holds its lock until the settings are there, so only one process writes them.
	defer func() { err = errors.Join(err, store.Close()) }()
	if err := store.MakeOrganisation(ctx); err != nil {
		return st, err
	}
	if st, err = store.Status(ctx); err != nil {
		return st, err
	}
	return st, p.writeSettings(st.Installation, s)
}

// prepare makes the folder, or sees that it is private and holds nothing but what a stopped
// Make has left. Only then it makes the data folder.
func (f Folder) prepare() (place, error) {
	if err := os.Mkdir(string(f), 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return "", err
	}
	p, err := f.find()
	if err != nil {
		return "", err
	}
	entries, err := os.ReadDir(string(p))
	if err != nil {
		return "", err
	}
	if err := p.accept(entries); err != nil {
		return "", err
	}
	if err := os.Mkdir(p.data(), 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return "", err
	}
	return p, checkFolder(p.data())
}

// accept takes what Make itself leaves, and the lost+found of a new volume on Linux, which
// belongs to root. It looks at the names first, and into the data folder only when that is
// a private one.
func (p place) accept(entries []os.DirEntry) error {
	strange := func(e os.DirEntry) error { return fmt.Errorf("%w: %s holds %s", ErrNotOurs, p, e.Name()) }
	var parts []os.DirEntry
	for _, e := range entries {
		switch path := filepath.Join(string(p), e.Name()); {
		case path == p.settings():
			return fmt.Errorf("%w: %s", ErrMade, p)
		case path == p.data(), e.Name() == "lost+found" && e.IsDir():
		case isPart(e.Name()) && e.Type().IsRegular():
			parts = append(parts, e)
		default:
			return strange(e)
		}
	}
	if len(parts) == 0 {
		return nil // prepare looks at the data folder, also when it is new.
	}
	if err := checkFolder(p.data()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	id, err := sqlite.InstallationIn(p.data())
	for _, e := range parts {
		if err != nil || filepath.Join(string(p), e.Name()) != p.part(id) {
			return strange(e)
		}
	}
	return nil
}

// makeData makes the data and opens it. Data without settings is from a Make that was
// stopped between the two, and is used when it opens with this key.
func (p place) makeData(ctx context.Context, o sqlite.Options) (*sqlite.Store, error) {
	_, made := sqlite.Init(ctx, p.data(), o)
	if made != nil && !errors.Is(made, sqlite.ErrNotEmpty) {
		return nil, made
	}
	store, err := sqlite.Open(ctx, p.data(), o)
	if errors.Is(err, sqlite.ErrNoInstallation) && made != nil {
		return nil, made
	}
	return store, err
}

func (p place) writeSettings(installation string, s Settings) error {
	if _, err := os.Lstat(p.settings()); !errors.Is(err, os.ErrNotExist) {
		return errors.Join(fmt.Errorf("%w: %s", ErrMade, p), err)
	}
	return p.replaceSettings(installation, s)
}

// replaceSettings is for whoever holds the lock of the store. The file has the old settings or the new
// ones at any time.
func (p place) replaceSettings(installation string, s Settings) error {
	text, err := s.encode()
	if err != nil {
		return err
	}
	part := p.part(installation)
	if err := os.Remove(part); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	file, err := os.OpenFile(part, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = file.Write(text)
	if err := errors.Join(err, file.Sync(), file.Close()); err != nil {
		return err
	}
	if err := os.Rename(part, p.settings()); err != nil {
		return err
	}
	return syncFolder(string(p))
}

func syncFolder(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}

// Open checks the folder, the settings and the key and opens the store of a finished
// installation.
func (f Folder) Open(ctx context.Context, key Key, o sqlite.Options) (Settings, *sqlite.Store, error) {
	_, s, store, err := f.open(ctx, key, o)
	return s, store, err
}

func (f Folder) open(ctx context.Context, key Key, o sqlite.Options) (p place, s Settings, store *sqlite.Store, err error) {
	if p, err = f.findMade(); err != nil {
		return p, s, nil, err
	}
	if _, err := p.readSettings(); err != nil {
		return p, s, nil, err
	}
	if o.ReceiptKey, err = key.read(ctx, receiptKey, string(p)); err != nil {
		return p, s, nil, err
	}
	if store, err = sqlite.Open(ctx, p.data(), o); err != nil {
		return p, s, nil, err
	}
	// The key can have taken long. Only behind the lock of the store nobody changes them.
	if s, err = p.readSettings(); err != nil {
		return p, s, nil, errors.Join(err, store.Close())
	}
	return p, s, store, nil
}

// findMade finds the folder of a finished installation.
func (f Folder) findMade() (place, error) {
	p, err := f.find()
	if err == nil {
		_, err = os.Lstat(p.settings())
	}
	if errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("%w: %s", ErrNotMade, f)
	}
	if err != nil {
		return "", err
	}
	return p, checkFolder(p.data())
}

func (p place) readSettings() (Settings, error) {
	text, err := privatefile.Read(p.settings(), maxSettings+2*maxPerson)
	if err != nil {
		return Settings{}, fmt.Errorf("the settings of the installation: %w", err)
	}
	return decodeSettings(text)
}
