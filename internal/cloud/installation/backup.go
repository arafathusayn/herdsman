package installation

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/privatefile"
	"github.com/arafathusayn/herdsman/internal/cloud/sealed"
	"github.com/arafathusayn/herdsman/internal/cloud/sqlite"
	"github.com/arafathusayn/herdsman/internal/sys"
)

var (
	// ErrBackup reports a file that is no backup of this version.
	ErrBackup = errors.New("this is no backup of Herdsman Cloud, or another version of herdsman made it")
	// ErrBackingUp reports a second backup at the same time.
	ErrBackingUp = errors.New("another backup of this installation still works; two at once could fill the disk. Wait until it has ended")
	// ErrSlow reports a copy that took too long.
	ErrSlow = errors.New("the copy took too long and was given up, because the server cannot remove purged text from its disk meanwhile")
)

// hasRoom looks at a disk. Tests have disks of their own.
var hasRoom = sqlite.HasRoom

// copyTime is how long the copy may hold up what the server does behind a purge.
const copyTime = 10 * time.Minute

// backupVersion is the version of the first line of a backup.
const backupVersion = "0.1.0"

// backupHead is the first line of a backup. The rest is the file with the data.
type backupHead struct {
	Schema struct {
		Version string `json:"version"`
	} `json:"schema"`
	Installation string    `json:"installation"`
	MadeAt       time.Time `json:"made_at"`
	Settings     Settings  `json:"settings"`
}

// Backup writes a copy of the installation into a new file, encrypted with key. A server can
// use the installation meanwhile. No sign-in and no other secret is in the copy.
//
// The data lies in plain text in a private folder for temporary files until the end. A second
// backup of the installation is refused meanwhile, because each looks for room only for itself.
//
// ahead is the last date in the copy when a restore would now need a written time for it, and
// else zero.
func (f Folder) Backup(ctx context.Context, key Key, o sqlite.Options, out string) (ahead time.Time, err error) {
	p, err := f.findMade()
	if err != nil {
		return ahead, err
	}
	if out, err = newOutside(out, string(p)); err != nil {
		return ahead, err
	}
	alone, err := p.backUpAlone()
	if err != nil {
		return ahead, err
	}
	defer func() { err = errors.Join(err, alone.Close()) }()
	secret, err := key.read(ctx, backupKey, string(p))
	if err != nil {
		return ahead, err
	}
	head := backupHead{MadeAt: o.Clock.Now().UTC().Truncate(time.Second)}
	head.Schema.Version = backupVersion
	if head.Settings, err = p.readSettings(); err != nil {
		return ahead, err
	}
	stage, err := newStage()
	if err != nil {
		return ahead, err
	}
	defer func() { err = errors.Join(err, stage.remove()) }()
	db := stage.db()
	short, stop := context.WithTimeoutCause(ctx, copyTime, ErrSlow)
	head.Installation, err = sqlite.Copy(short, p.data(), db, o)
	stop()
	if err != nil {
		return ahead, err
	}
	last, err := sqlite.CanComeBack(ctx, db, o)
	if err != nil {
		return ahead, err
	}
	from, err := os.Open(db)
	if err != nil {
		return ahead, err
	}
	defer from.Close()
	info, err := from.Stat()
	if err != nil {
		return ahead, err
	}
	// The copy is there already, so this is right also when both are on one disk.
	if err := hasRoom(filepath.Dir(out), sealedSize(info.Size()), o); err != nil {
		return ahead, err
	}
	if err := writeNew(out, func(w io.Writer) error { return seal(ctx, w, secret, head, from) }); err != nil {
		return ahead, err
	}
	if sqlite.Ahead(last, o.Clock.Now()) {
		ahead = last
	}
	return ahead, nil
}

// backUpAlone locks the folder of the installation, until the file is closed. It writes
// nothing, and the server has a lock of its own elsewhere.
func (p place) backUpAlone() (*os.File, error) {
	dir, err := os.Open(string(p))
	if err != nil {
		return nil, err
	}
	err = syscall.Flock(int(dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		err = ErrBackingUp
	}
	if err != nil {
		return nil, errors.Join(err, dir.Close())
	}
	return dir, nil
}

// sealedSize is more than a backup of so much data takes: each 64 KiB get 16 bytes, and the
// first line has the settings.
func sealedSize(data int64) int64 { return data + data/1024 + 2*maxSettings }

func seal(ctx context.Context, out io.Writer, key []byte, head backupHead, data io.Reader) error {
	w, err := sealed.NewWriter(out, key)
	if err != nil {
		return err
	}
	// The encoder ends the line.
	if err := json.NewEncoder(w).Encode(head); err != nil {
		return err
	}
	if _, err := io.Copy(w, untilDone{ctx, data}); err != nil {
		return err
	}
	return w.Close()
}

// Restored is an installation that came out of a backup.
type Restored struct {
	sqlite.Restored
	// Made is when the backup was made.
	Made time.Time
}

// restoreHead begins the name of the private folder that a restore works in.
const restoreHead = ".herdsman-cloud-restore-"

// Restores gives the folders beside this one that look like those of a restore. One that was
// killed leaves such a folder, with the data in plain text. But a restore can still work in
// it, or it is of somebody else, so nothing here removes it. This folder itself is never one
// of them. When nobody can look there, there is none.
func (f Folder) Restores() (paths []string) {
	to, parent, err := f.beside()
	if err != nil {
		return nil
	}
	own, _ := os.Lstat(to)
	all, _ := os.ReadDir(parent)
	for _, e := range all {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), restoreHead) { // A link is no folder here.
			continue
		}
		if info, err := e.Info(); err == nil && !os.SameFile(info, own) {
			paths = append(paths, filepath.Join(parent, e.Name()))
		}
	}
	return paths
}

// Restore puts a backup into a new folder. Only a name that is not there yet will do, so
// nothing is mixed or lost. The receipts are checked with receipts, their key.
//
// The installation is closed: only the admin with this email can sign in, until LetIn.
//
// All is made in a private folder beside the new one, which gets its name in one step at the
// end. When it fails, that folder is gone again. After a kill it stays there.
func (f Folder) Restore(ctx context.Context, receipts, key Key, o sqlite.Options, from, admin string) (r Restored, err error) {
	to, parent, err := f.newName()
	if err != nil {
		return r, err
	}
	made, err := os.MkdirTemp(parent, restoreHead)
	if err != nil {
		return r, err
	}
	named := false
	defer func() {
		if !named {
			err = errors.Join(err, os.RemoveAll(made))
		}
	}()
	if r, err = place(made).restore(ctx, receipts, key, o, from, admin); err != nil {
		return r, err
	}
	if err := sys.RenameNew(made, to); errors.Is(err, os.ErrExist) {
		return r, fmt.Errorf("%w: %s. A restore makes a new folder", ErrExists, to)
	} else if err != nil {
		return r, err
	}
	named = true
	return r, syncFolder(parent)
}

// beside gives the real name of a folder that need not be there, and the folder above it.
func (f Folder) beside() (to, parent string, err error) {
	name := strings.TrimRight(string(f), "/")
	cut := strings.LastIndexByte(name, '/') + 1
	if parent, err = privatefile.Resolve(cmp.Or(name[:cut], ".")); err != nil {
		return "", "", err
	}
	return filepath.Join(parent, name[cut:]), parent, nil
}

// newName is beside for a folder that is not there yet.
func (f Folder) newName() (to, parent string, err error) {
	if to, parent, err = f.beside(); err != nil {
		return "", "", err
	}
	if _, err := os.Lstat(to); !errors.Is(err, os.ErrNotExist) {
		return "", "", errors.Join(fmt.Errorf("%w: %s. A restore makes a new folder", ErrExists, to), err)
	}
	return to, parent, nil
}

func (p place) restore(ctx context.Context, receipts, key Key, o sqlite.Options, from, admin string) (r Restored, err error) {
	if o.ReceiptKey, err = receipts.read(ctx, receiptKey, string(p)); err != nil {
		return r, err
	}
	secret, err := key.read(ctx, backupKey, string(p))
	if err != nil {
		return r, err
	}
	// Without O_NONBLOCK, a named pipe would hold up the program.
	file, err := os.OpenFile(from, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return r, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return r, errors.Join(ErrBackup, err)
	}
	if err := hasRoom(string(p), 2*info.Size(), o); err != nil {
		return r, err
	}
	plain, err := sealed.NewReader(file, secret)
	if err != nil {
		return r, err
	}
	data := bufio.NewReaderSize(plain, 2*maxSettings)
	head, err := readHead(data)
	if err != nil {
		return r, err
	}
	if err := os.Mkdir(p.data(), 0o700); err != nil {
		return r, err
	}
	r.Made = head.MadeAt
	if r.Restored, err = sqlite.Restore(ctx, p.data(), head.Installation, data, o); err != nil {
		return r, err
	}
	store, err := sqlite.Open(ctx, p.data(), o)
	if err != nil {
		return r, err
	}
	head.Settings.ClosedFor, err = store.ActiveAdmin(ctx, admin)
	if err := errors.Join(err, store.Close()); err != nil {
		return r, err
	}
	// Nothing gets its name that no start would read.
	if head.Settings, err = head.Settings.Checked(); err != nil {
		return r, err
	}
	return r, p.writeSettings(head.Installation, head.Settings)
}

// LetIn ends the closed time after a restore, so that everybody can sign in again. It says
// whether the installation was closed. No server may use it meanwhile, because a server
// reads this once, at its start.
func (f Folder) LetIn(ctx context.Context, key Key, o sqlite.Options) (closed bool, err error) {
	p, s, store, err := f.open(ctx, key, o)
	if errors.Is(err, sqlite.ErrInUse) {
		return false, ErrServed
	}
	if err != nil {
		return false, err
	}
	defer func() { err = errors.Join(err, store.Close()) }()
	if s.ClosedFor == "" {
		return false, nil
	}
	installation, err := sqlite.InstallationIn(p.data())
	if err != nil {
		return false, err
	}
	if ctx.Err() != nil {
		return false, context.Cause(ctx)
	}
	s.ClosedFor = ""
	return true, p.replaceSettings(installation, s)
}

func readHead(from *bufio.Reader) (head backupHead, err error) {
	line, err := from.ReadSlice('\n')
	if errors.Is(err, bufio.ErrBufferFull) || errors.Is(err, io.EOF) {
		return head, ErrBackup
	}
	if err != nil {
		return head, err
	}
	d := json.NewDecoder(strings.NewReader(string(line)))
	d.DisallowUnknownFields()
	if err := d.Decode(&head); err != nil || head.Schema.Version != backupVersion {
		return head, ErrBackup
	}
	if head.Settings, err = head.Settings.Checked(); err != nil {
		return head, errors.Join(ErrBackup, err)
	}
	return head, nil
}

// untilDone is a reader that ends when ctx does.
type untilDone struct {
	ctx  context.Context
	from io.Reader
}

func (u untilDone) Read(p []byte) (int, error) {
	if u.ctx.Err() != nil {
		return 0, context.Cause(u.ctx)
	}
	return u.from.Read(p)
}
