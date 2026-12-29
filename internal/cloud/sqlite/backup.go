package sqlite

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/id"
	"github.com/arafathusayn/herdsman/internal/cloud/ontology"
	"github.com/arafathusayn/herdsman/internal/cloud/receipt"
	"github.com/arafathusayn/herdsman/internal/sqlitefile"
)

var (
	// ErrDamaged reports a copy that is not one whole installation.
	ErrDamaged = errors.New("the copy of the data is damaged")
	// ErrClockBehind reports a clock that shows an earlier time than the copy has in it.
	ErrClockBehind = errors.New("the clock of this computer is behind the last date in the backup; set the clock right")
)

// Copy copies the data of the installation in the data folder at path to a new private file,
// and returns the installation's id. It needs no key for the receipts and no lock, so a
// server can use the installation meanwhile: the copy has the state of one moment. No row of
// a table of secrets is in it.
//
// It belongs in a private folder of its own. The caller removes CopyFiles, also after an
// error, because until the end of Copy the secrets are in one of them.
func Copy(ctx context.Context, path, to string, o Options) (installation string, err error) {
	if o, err = o.withoutKey(); err != nil {
		return "", err
	}
	f := folder(path)
	if installation, err = f.readMarker(); err != nil {
		return "", err
	}
	if err := f.hasData(); err != nil {
		return "", err
	}
	size := int64(0)
	for _, end := range []string{"", "-wal"} {
		if st, err := os.Lstat(f.db() + end); err == nil {
			size += st.Size()
		}
	}
	if err := HasRoom(filepath.Dir(to), 2*size, o); err != nil {
		return "", err
	}
	if err := sqlitefile.Copy(ctx, f.db(), *o.schema, unstripped(to)); err != nil {
		return "", err
	}
	if err := withoutSecrets(ctx, unstripped(to), to, o); err != nil {
		return "", err
	}
	c, err := sqlitefile.Open(to, sqlitefile.Writer, *o.schema)
	if err != nil {
		return "", err
	}
	_, err = checkCopy(c, installation, nil)
	if err == nil {
		err = intoOneFile(c)
	}
	return installation, errors.Join(err, c.Close())
}

// ErrNoAdminYet reports a copy that Restore could close for nobody.
var ErrNoAdminYet = errors.New("nobody is an admin of the whole Cloud yet, so nobody could put this backup back; the first admin has to sign in once, and then make the backup again")

// CanComeBack sees that this program could restore the copy at path and serve it: it knows
// each change in it, and there is an admin for whom it can be closed.
func CanComeBack(ctx context.Context, path string, o Options) error {
	o, err := o.withoutKey()
	if err != nil {
		return err
	}
	o.schema.Existing = true
	c, err := sqlitefile.Open(path, sqlitefile.Reader, *o.schema)
	if err != nil {
		return err
	}
	err = checkActions(c, o.actions)
	if err == nil {
		var there bool
		if there, err = (View{c: c}).one(qAnyAdmin, []any{string(ontology.PlatformAdmin)}, func(sqlitefile.Row) {}); err == nil && !there {
			err = ErrNoAdminYet
		}
	}
	return errors.Join(err, c.Close(), context.Cause(ctx))
}

// unstripped is the file beside a copy that still has everything in it.
func unstripped(to string) string { return filepath.Join(filepath.Dir(to), "all.db") }

// CopyFiles are the files that Copy can leave behind when it makes this copy.
func CopyFiles(to string) (paths []string) {
	for _, db := range []string{unstripped(to), to} {
		for _, end := range sides {
			paths = append(paths, db+end)
		}
	}
	return paths
}

// sides are the ends of the names that SQLite gives to the files of one database.
var sides = []string{"", "-wal", "-shm", "-journal"}

// HasRoom reports ENOSPC unless the disk of the folder has room for so many bytes and the
// reserve twice. It can be the disk of the server, which must not lose its last room.
func HasRoom(path string, size int64, o Options) error {
	o, err := o.withoutKey()
	if err != nil {
		return err
	}
	if err := folder(path).hasRoom(size + 2*o.Reserve); err != nil {
		return fmt.Errorf("no room in %s: %w", path, err)
	}
	return nil
}

// dropBackups is replaced by a test that stops the process there.
var dropBackups = sqlitefile.DropBackups

// withoutSecrets writes the database at from anew to a new file, without the secrets, and
// removes it. To delete them is not enough: SQLite leaves pieces of deleted rows in pages
// that it goes on using, also with secure_delete. Only a new file has no trace of them.
func withoutSecrets(ctx context.Context, from, to string, o Options) error {
	c, err := sqlitefile.Open(from, sqlitefile.Writer, *o.schema)
	if err != nil {
		return err
	}
	// Before anything else: a table that nobody has listed could be one of secrets.
	err = checkRegister(c, o.tables)
	if err == nil {
		err = clearSecrets(c, o.tables)
	}
	if err := errors.Join(err, c.Close()); err != nil {
		return err
	}
	// An older database was brought up to date, which leaves a copy from before. It goes first,
	// because the room was counted for two files and not for three.
	if err := dropBackups(from, *o.schema); err != nil {
		return err
	}
	if err := sqlitefile.Copy(ctx, from, *o.schema, to); err != nil {
		return err
	}
	return removeDatabase(from)
}

func removeDatabase(path string) (err error) {
	for _, end := range sides {
		err = errors.Join(err, gone(os.Remove(path+end)))
	}
	return err
}

// removeOlder removes the database at path, and what is left of the copies from before it was
// brought up to date. Nobody else has files there.
func removeOlder(path string, s sqlitefile.Schema) error {
	copies, err := sqlitefile.BackupFiles(path, s)
	for _, name := range copies {
		err = errors.Join(err, gone(os.Remove(name)))
	}
	return errors.Join(err, removeDatabase(path))
}

// intoOneFile brings all that was written into the main file, because whoever takes a copy
// takes that one only.
func intoOneFile(c sqlitefile.Conn) error {
	return c.Query("PRAGMA wal_checkpoint(TRUNCATE)", nil, func(r sqlitefile.Row) error {
		if r.Int64(0) != 0 {
			return errors.New("the copy is in use")
		}
		return nil
	})
}

// clearSecrets empties the tables of secrets, the last one first: a table comes behind the
// ones that it refers to.
func clearSecrets(c sqlitefile.Conn, tables []table) error {
	return whole(c, func(tx sqlitefile.Conn) error {
		for _, t := range slices.Backward(tables) {
			if t.secret {
				if _, err := tx.Exec("DELETE FROM " + t.name); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// checkCopy sees that the file is whole, of this installation, and has every receipt, each
// one behind the one before. It returns the end of the receipts. Without a key, it cannot
// tell whether somebody has changed them.
func checkCopy(c sqlitefile.Conn, installation string, key []byte) (end receipt.Head, err error) {
	problem, loose, own, chain := "", 0, "", false
	for _, q := range []struct {
		text string
		row  func(sqlitefile.Row)
	}{
		{"PRAGMA integrity_check(1)", func(r sqlitefile.Row) { problem = r.Text(0) }},
		{"PRAGMA foreign_key_check", func(sqlitefile.Row) { loose++ }},
		{"SELECT id FROM installation", func(r sqlitefile.Row) { own = r.Text(0) }},
		{"SELECT COUNT(*) > 0 AND MIN(number) = 1 AND MAX(number) = COUNT(*) FROM receipt", func(r sqlitefile.Row) { chain = r.Int64(0) == 1 }},
	} {
		if err := c.Query(q.text, nil, func(r sqlitefile.Row) error { q.row(r); return nil }); err != nil {
			return end, err
		}
	}
	switch {
	case problem != "ok":
		return end, fmt.Errorf("%w: %s", ErrDamaged, problem)
	case loose > 0:
		return end, fmt.Errorf("%w: %d rows name something that is not there", ErrDamaged, loose)
	case own != installation:
		return end, fmt.Errorf("%w: its data belongs to another installation", ErrDamaged)
	case !chain:
		return end, fmt.Errorf("%w: receipts are missing", ErrDamaged)
	}
	for {
		rs, err := View{c: c}.receipts("WHERE number > ? ORDER BY number LIMIT ?", end.Number, receiptsAtOnce)
		if err != nil {
			return end, fmt.Errorf("%w: one of the receipts behind number %d cannot be read: %w", ErrDamaged, end.Number, err)
		}
		if len(rs) == 0 {
			return end, nil
		}
		if key == nil {
			end, err = receipt.Follow(installation, end, rs)
		} else {
			end, err = receipt.Check(key, installation, end, rs)
		}
		if err != nil {
			return end, err
		}
	}
}

// receiptsAtOnce keeps the check of a long chain small in memory.
const receiptsAtOnce = 500

// Restored says how far a restored installation goes.
type Restored struct {
	Installation string
	// LastChange is the latest date in it, and LastReceipt the number of its last receipt.
	// What came later is unknown here, and nothing in the copy can say whether there was any.
	LastChange  time.Time
	LastReceipt int64
}

// Restore puts the data that Copy made into an empty data folder, as the installation with
// this id. It begins a new epoch, so nothing that was given to people before counts any
// more. It refuses a copy whose receipts are not one whole chain under the key of o.
func Restore(ctx context.Context, path, installation string, from io.Reader, o Options) (r Restored, err error) {
	if o, err = o.withDefaults(); err != nil {
		return r, err
	}
	o.schema.Existing = true // a copy without a version is none
	_, err = newInstallation(ctx, path, func(f folder) (_ string, err error) {
		// Whoever made the copy may not have known a table for one of secrets.
		all := unstripped(f.db())
		// The clean-up of an installation does not know these files, which only a restore makes.
		defer func() {
			if err != nil {
				err = errors.Join(err, removeOlder(all, *o.schema))
			}
		}()
		if err := writeFile(all, func(w io.Writer) error { _, err := io.Copy(w, untilDone{ctx, from}); return err }); err != nil {
			return "", err
		}
		if err := withoutSecrets(ctx, all, f.db(), o); err != nil {
			return "", err
		}
		c, err := sqlitefile.Open(f.db(), sqlitefile.Writer, *o.schema)
		if err != nil {
			return "", err
		}
		r, err = beginEpoch(c, o, installation)
		if err := errors.Join(err, c.Close()); err != nil {
			return "", err
		}
		return installation, f.fillReserve(o.Reserve)
	})
	return r, err
}

func beginEpoch(c sqlitefile.Conn, o Options, installation string) (r Restored, err error) {
	end, err := checkCopy(c, installation, o.ReceiptKey)
	if errors.Is(err, receipt.ErrBroken) {
		return r, fmt.Errorf("the receipt key is not the one of this installation, or the receipts in the backup were changed: %w", err)
	}
	if err != nil {
		return r, err
	}
	var latest int64
	if err := c.Query("SELECT latest_at FROM installation", nil, func(r sqlitefile.Row) error { latest = r.Int64(0); return nil }); err != nil {
		return r, err
	}
	// Whatever was issued up to the epoch is refused. With a clock that is behind, that would
	// not be all that was issued before the restore.
	now := o.Clock.Now()
	if latest > now.Add(time.Minute).UnixMilli() {
		return r, ErrClockBehind
	}
	r = Restored{Installation: installation, LastChange: time.UnixMilli(latest).UTC(), LastReceipt: end.Number}
	return r, whole(c, func(tx sqlitefile.Conn) error {
		// What the Cloud decided between the copy and now is not known here. So a sample of
		// the clock from before dates no work behind the end of the copy.
		for _, q := range []string{qDropRun, qEndRun} {
			if _, err := tx.Exec(q); err != nil {
				return err
			}
		}
		at := max(latest+1, now.UnixMilli())
		_, err := tx.Exec("UPDATE installation SET epoch = ?, epoch_at = ?, latest_at = ?", id.New("epoch"), at, at)
		return err
	})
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
