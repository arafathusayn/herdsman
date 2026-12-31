// Package sqlite is the store of Herdsman Cloud: one SQLite file in a data folder that one
// process uses. It implements the ports that the domains own.
//
// A domain that needs tables adds a file to schema/cloud, an entry per table to register,
// and its queries on View and Tx in a file of its own.
package sqlite

import (
	"bytes"
	"context"
	"crypto/hkdf"
	"crypto/sha256"
	"embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/change"
	"github.com/arafathusayn/herdsman/internal/cloud/graph"
	"github.com/arafathusayn/herdsman/internal/cloud/id"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
	"github.com/arafathusayn/herdsman/internal/cloud/receipt"
	"github.com/arafathusayn/herdsman/internal/sqlitefile"
)

var (
	// ErrInUse reports a data folder that another process uses.
	ErrInUse = errors.New("another process uses this data folder")
	// ErrNoInstallation reports a folder that Init did not make, or did not finish.
	ErrNoInstallation = errors.New("this folder holds no installation of Herdsman Cloud")
	// ErrNotEmpty reports a folder that holds something, where a new one is needed.
	ErrNotEmpty = errors.New("the data folder must be empty")
	// ErrFull reports that there is no room. The same request can work later.
	ErrFull = errors.New("the storage is full, try again later")
	// ErrBusy reports that others used the store for too long. The same request can work later.
	ErrBusy = errors.New("the store was busy for too long, try again later")
	// ErrPurged reports a thing that must not be taken in again.
	ErrPurged = errors.New("not taken in")
)

//go:embed schema
var files embed.FS

const (
	pageSize = 4096
	// smallestReserve lets a removal write its pages twice, to the log and to the file.
	smallestReserve = 4 << 20
)

// Clock tells the time of day.
type Clock interface{ Now() time.Time }

// Options say how the store works.
type Options struct {
	// Kinds are the registered kinds of nodes and links.
	Kinds graph.Kinds
	// Actions are the kinds of changes that the domains bring. Open refuses a file with a
	// receipt of another one.
	Actions []change.Action
	// ReceiptKey is the key for the MAC of receipts.
	ReceiptKey []byte
	// Clock gives the time. What the store writes has dates of its own: see Tx.At.
	Clock Clock
	// Written is the time that a person gave for a restore, or nil. Nothing else reads it.
	Written *WrittenTime
	// Program is the version of this program.
	Program string
	// Limit is how large the file may get, in bytes. Reserve is the part of it that only
	// restrictions, removals and purges may use. As much is also kept free on the disk.
	Limit, Reserve int64
	// Wait is how long Open waits for another process to end.
	Wait time.Duration

	// Tests add tables.
	tables []table
	schema *sqlitefile.Schema

	actions change.Actions
}

func (o Options) withDefaults() (Options, error) {
	o, err := o.withoutKey()
	return o, errors.Join(err, receipt.CheckKey(o.ReceiptKey))
}

// withoutKey is for what writes no receipt.
func (o Options) withoutKey() (Options, error) {
	if o.Limit == 0 {
		o.Limit = 20 << 30
	}
	if o.Reserve == 0 {
		o.Reserve = 64 << 20
	}
	if o.Reserve < smallestReserve || o.Limit < 2*o.Reserve {
		return o, fmt.Errorf("a reserve of %d bytes in %d: want at least %d, and twice the reserve as the limit", o.Reserve, o.Limit, smallestReserve)
	}
	if o.Kinds == nil || o.Clock == nil || o.Program == "" {
		return o, errors.New("the store needs the kinds, a clock and the version of the program")
	}
	var err error
	if o.actions, err = change.New(o.Actions...); err != nil {
		return o, err
	}
	if o.tables == nil {
		o.tables = register
	}
	if o.schema == nil {
		o.schema = &sqlitefile.Schema{Files: files}
	}
	s := *o.schema
	s.Kind, s.Program, s.Remedy, s.CacheKiB = "cloud", o.Program, "start Herdsman Cloud", 32<<10
	o.schema = &s
	return o, nil
}

// Store is an open installation.
//
// One goroutine may call Write or Change inside Read. Nothing else nests: Read inside Read,
// and Write inside Write, wait for themselves and end with ErrBusy. Read inside Write can
// wait for a Read of somebody else that waits for this Write. A View or Tx reads there.
type Store struct {
	folder        folder
	held          *os.File
	installation  string
	receiptKey    []byte
	personKey     []byte // for the ids of people
	repositoryKey []byte // for the ids of repositories
	requestKey    []byte // for the digests of requests
	kinds         graph.Kinds
	actions       change.Actions
	clock         Clock
	tables        []table
	schema        sqlitefile.Schema
	limit, spare  int64
	step          int64 // how many rows of the usage SQLite adds up at once

	// calls are those that Close waits for. closing refuses new ones.
	admit   sync.Mutex
	closing bool
	calls   sync.WaitGroup

	// patience is how long a call waits for one of the turns.
	patience time.Duration
	writing  turn
	w        sqlitefile.Conn
	// oldLog is true while the write-ahead log may hold text that a purge deleted. It is
	// written under writing.
	oldLog atomic.Bool
	// readers are those that read now, on both connections. quiet is how often the last one
	// ended. See endWrite.
	readers atomic.Int64
	quiet   atomic.Uint64

	reading turn
	r       sqlitefile.Conn
	// Lists of usage have a connection of their own. One can take seconds, and no sign-in may
	// wait for it.
	listing turn
	l       sqlitefile.Conn

	// onLoss are those who want to know who lost a right.
	telling sync.Mutex
	onLoss  []func(people.Loss)
}

// Init makes a new installation in an empty folder and returns its id.
func Init(ctx context.Context, path string, o Options) (installation string, err error) {
	o, err = o.withDefaults()
	if err != nil {
		return "", err
	}
	return newInstallation(ctx, path, func(f folder) (string, error) {
		installation, epoch := id.New("cloud"), id.New("epoch")
		at := o.Clock.Now().UnixMilli()
		// It binds the key from the first receipt on.
		first, err := receipt.Seal(o.ReceiptKey, installation, receipt.Head{}, receipt.Change{
			Action: change.Begin, Actor: installation, Rule: change.Begin, IDs: map[string]string{"epoch": epoch}, At: at,
		})
		if err != nil {
			return "", err
		}
		c, err := sqlitefile.Open(f.db(), sqlitefile.Writer, *o.schema)
		if err != nil {
			return "", err
		}
		err = whole(c, func(tx sqlitefile.Conn) error {
			if _, err := tx.Exec("INSERT INTO installation(one, id, epoch, epoch_at, latest_at, ceiling) VALUES (1, ?, ?, ?, ?, ?)",
				installation, epoch, at, at, o.Limit); err != nil {
				return err
			}
			return storeReceipt(tx, first)
		})
		return installation, errors.Join(err, c.Close(), f.fillReserve(o.Reserve))
	})
}

// newInstallation fills an empty folder with what fill puts into its db folder. When that
// fails, the folder is empty again. When the process is stopped in it, the next call
// cleans up first.
func newInstallation(ctx context.Context, path string, fill func(folder) (installation string, err error)) (installation string, err error) {
	f := folder(path)
	held, err := f.holdNew(ctx)
	if err != nil {
		return "", err
	}
	defer func() { err = errors.Join(err, held.Close()) }()
	defer func() {
		if err != nil {
			// The note goes last, so that what cannot be removed now is removed next time.
			undo := gone(os.Remove(f.marker()))
			if undo == nil {
				undo = f.dropUnfinished()
			}
			if undo == nil {
				undo = f.finished()
			}
			err = errors.Join(err, undo)
		}
	}()
	db := filepath.Dir(f.db())
	if err := os.Mkdir(db, 0o700); err != nil {
		return "", err
	}
	if installation, err = fill(f); err != nil {
		return "", err
	}
	if err := errors.Join(syncFolder(db), syncFolder(path)); err != nil {
		return "", err
	}
	if err := f.writeMarker(installation); err != nil {
		return "", err
	}
	// It is whole from here on. Open removes the note if this does not.
	_ = f.finished()
	return installation, nil
}

// Open opens the installation in a folder that Init made. The folder is
// this process's until Close.
func Open(ctx context.Context, path string, o Options) (_ *Store, err error) {
	o, err = o.withDefaults()
	if err != nil {
		return nil, err
	}
	f := folder(path)
	if _, err := f.readMarker(); err != nil {
		return nil, err // before the lock's file is made in a folder that is not ours
	}
	held, err := f.hold(ctx, o.Wait)
	if err != nil {
		return nil, err
	}
	s := &Store{
		folder: f, held: held, receiptKey: bytes.Clone(o.ReceiptKey), kinds: o.Kinds, actions: o.actions, clock: o.Clock, tables: o.tables, schema: *o.schema,
		limit: o.Limit, spare: o.Reserve, step: 10_000,
		patience: longestWait, writing: newTurn(), reading: newTurn(), listing: newTurn(),
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, s.Close())
		}
	}()
	if s.installation, err = f.readMarker(); err != nil {
		return nil, err
	}
	// Whoever restores this installation has the key for its receipts. So no other key has to
	// be kept, and none can be lost.
	for purpose, key := range map[string]*[]byte{"ids of people": &s.personKey, "ids of repositories": &s.repositoryKey, "digests of requests": &s.requestKey} {
		if *key, err = hkdf.Key(sha256.New, s.receiptKey, []byte(s.installation), "herdsman cloud: "+purpose, sha256.Size); err != nil {
			return nil, err
		}
	}
	if err := f.hasData(); err != nil {
		return nil, err
	}
	// The lock is held here, so only one process migrates, and the id and the actions are compared before.
	// Only Init builds the schema from nothing.
	s.schema.Existing, s.schema.Check = true, s.checkInstallation
	if s.w, err = sqlitefile.Open(f.db(), sqlitefile.Writer, s.schema); errors.Is(err, sqlitefile.ErrSchemaNone) {
		return nil, fmt.Errorf("%w: %w", ErrNoInstallation, err)
	} else if err != nil {
		return nil, err
	}
	if err := s.prepare(); err != nil {
		return nil, err
	}
	for _, r := range []*sqlitefile.Conn{&s.r, &s.l} {
		if *r, err = sqlitefile.Open(f.db(), sqlitefile.Reader, s.schema); err != nil {
			return nil, err
		}
	}
	// Only now is it known that the files beside the data are ours and not needed.
	return s, errors.Join(sqlitefile.DropBackups(f.db(), s.schema), f.finished())
}

func (s *Store) checkInstallation(c sqlitefile.Conn) error {
	installation := ""
	if err := c.Query("SELECT id FROM installation", nil, func(r sqlitefile.Row) error { installation = r.Text(0); return nil }); err != nil {
		return err
	}
	if installation != s.installation {
		return fmt.Errorf("%w: its file belongs to another one", ErrNoInstallation)
	}
	return checkActions(c, s.actions)
}

// qActions goes through the index from each action to the next.
const qActions = `WITH RECURSIVE known(action) AS (
	SELECT MIN(json_extract(CAST(body AS TEXT), '$.action')) FROM receipt
	UNION ALL
	SELECT (SELECT MIN(json_extract(CAST(body AS TEXT), '$.action')) FROM receipt WHERE json_extract(CAST(body AS TEXT), '$.action') > known.action)
	FROM known WHERE known.action IS NOT NULL
) SELECT action FROM known WHERE action IS NOT NULL`

// checkActions refuses a file with a receipt that this program does not know how to do
// again: a domain is missing, or the program is too old.
func checkActions(c sqlitefile.Conn, actions change.Actions) error {
	var names []string
	if err := c.Query(qActions, nil, func(r sqlitefile.Row) error {
		if name := r.Text(0); name != change.Begin {
			names = append(names, name)
		}
		return nil
	}); err != nil {
		return err
	}
	return actions.Has(names...)
}

// prepare sets up the writer.
func (s *Store) prepare() error {
	if err := checkRegister(s.w, s.tables); err != nil {
		return err
	}
	if err := s.checkKey(); err != nil {
		return err
	}
	for _, t := range s.tables {
		if err := t.refuseMarked(s.w); err != nil {
			return err
		}
	}
	if size, err := s.pragma("page_size"); err != nil || size != pageSize {
		return fmt.Errorf("the file has pages of %d bytes, want %d (%w)", size, pageSize, errors.Join(err, ErrNoInstallation))
	}
	ceiling, err := s.lowerCeiling()
	if err != nil {
		return err
	}
	// What a purge deletes must not stay readable in the pages that it leaves free.
	for name, want := range map[string]int64{"secure_delete": 1, "max_page_count": ceiling / pageSize} {
		if _, err := s.w.Exec(fmt.Sprintf("PRAGMA %s = %d", name, want)); err != nil {
			return err
		}
		if got, err := s.pragma(name); err != nil || got != want {
			return fmt.Errorf("pragma %s reads %d, want %d (%v)", name, got, want, err)
		}
	}
	s.oldLog.Store(true) // the process may have been stopped behind a purge
	_ = s.emptyLog()     // The mark stays, and each later call tries again.
	return nil
}

// lowerCeiling returns how large the file may get, and stores it when the limit was changed.
// A limit below the size of the file still leaves room for removals. That room is given
// once: with each start it would else be given again, on top of what removals have used.
func (s *Store) lowerCeiling() (ceiling int64, err error) {
	pages, err := s.pragma("page_count")
	if err != nil {
		return 0, err
	}
	if err := s.w.Query("SELECT ceiling FROM installation", nil, func(r sqlitefile.Row) error { ceiling = r.Int64(0); return nil }); err != nil {
		return 0, err
	}
	want := s.limit
	if want < ceiling {
		want = min(ceiling, max(want, pages*pageSize+s.spare))
	}
	if want == ceiling {
		return ceiling, nil
	}
	_, err = s.w.Exec("UPDATE installation SET ceiling = ?", want)
	return want, err
}

func (s *Store) pragma(name string) (value int64, err error) {
	err = s.w.Query("PRAGMA "+name, nil, func(r sqlitefile.Row) error { value = r.Int64(0); return nil })
	return value, err
}

// checkKey refuses another key than that of the receipts that are here. With it, no later
// receipt would continue their chain.
func (s *Store) checkKey() error {
	rs, err := View{c: s.w, s: s}.receipts("ORDER BY number DESC LIMIT 1")
	if err != nil {
		return err
	}
	if len(rs) != 1 {
		return fmt.Errorf("the installation has lost its receipts: %w", receipt.ErrBroken)
	}
	before := receipt.Head{Number: rs[0].Number - 1, MAC: rs[0].Before}
	if _, err := receipt.Check(s.receiptKey, s.installation, before, rs); errors.Is(err, receipt.ErrNewer) {
		return err
	} else if err != nil {
		return fmt.Errorf("the key for receipts is not the one of this installation: %w", err)
	}
	return nil
}
