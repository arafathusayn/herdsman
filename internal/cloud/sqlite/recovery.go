package sqlite

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/receipt"
	"github.com/arafathusayn/herdsman/internal/sqlitefile"
)

// Recovery says what can be done when the disk with the data is lost.
type Recovery string

const (
	// FromArchive is an installation whose receipts go to an archive outside.
	FromArchive Recovery = "archive"
	// DefinitionsOnly is one without an archive, on a computer with one volume. Nothing is
	// ever safe outside. A person can write out the definitions of projects from time to
	// time, and has to set up a new installation by hand.
	DefinitionsOnly Recovery = "definitions"
)

var (
	// ErrNoArchive reports an installation that has definitions only.
	ErrNoArchive = errors.New("this installation has no receipt archive, only its definitions can be written out")
	// ErrHasArchive reports an installation whose archive cannot be exchanged.
	ErrHasArchive = errors.New("this installation has its receipt archive already, and cannot move to another one")
)

// Status describes the installation.
type Status struct {
	Installation string
	// Epoch names the installation as it is since Since. What is issued to people names it.
	Epoch    string
	Since    time.Time
	Recovery Recovery
	// Last is the number of the last receipt. The archive has those up to Safe.
	Last, Safe int64
}

// Status describes the installation.
func (s *Store) Status(ctx context.Context) (st Status, err error) {
	err = s.Read(ctx, func(v View) error {
		if _, err := v.one("SELECT id, epoch, epoch_at, recovery FROM installation", nil, func(r sqlitefile.Row) {
			st = Status{Installation: r.Text(0), Epoch: r.Text(1), Since: time.UnixMilli(r.Int64(2)).UTC(), Recovery: Recovery(r.Text(3))}
		}); err != nil {
			return err
		}
		_, err := v.one("SELECT MAX(number), COALESCE(MAX(number) FILTER (WHERE safe = 1), 0) FROM receipt", nil, func(r sqlitefile.Row) {
			st.Last, st.Safe = r.Int64(0), r.Int64(1)
		})
		return err
	})
	return st, err
}

// recoversBy refuses an installation that is recovered in another way.
func (v View) recoversBy(want Recovery) error {
	var is Recovery
	if _, err := v.one("SELECT recovery FROM installation", nil, func(r sqlitefile.Row) { is = Recovery(r.Text(0)) }); err != nil || is == want {
		return err
	}
	if is == DefinitionsOnly {
		return ErrNoArchive
	}
	return ErrHasArchive
}

// Ledger is what receipt.Deliver needs. It reports ErrNoArchive without an archive.
func (s *Store) Ledger() receipt.Ledger { return ledger{s} }

type ledger struct{ s *Store }

// batch is how many receipts go to the archive at once. One of a large purge has megabytes.
const batch = 200

func (l ledger) Waiting(ctx context.Context) (rs []receipt.Receipt, err error) {
	err = l.s.Read(ctx, func(v View) error {
		if err := v.recoversBy(FromArchive); err != nil {
			return err
		}
		rs, err = v.receipts("WHERE safe = 0 ORDER BY number LIMIT ?", batch)
		return err
	})
	return rs, err
}

func (l ledger) Safe(ctx context.Context, number int64) error {
	return l.s.write(ctx, true, func(tx changeTx) error {
		if err := tx.recoversBy(FromArchive); err != nil {
			return err
		}
		if _, err := tx.IsSafe(number); err != nil {
			return err
		}
		return tx.safeUpTo(number)
	})
}

func (t changeTx) safeUpTo(number int64) error {
	_, err := t.c.Exec("UPDATE receipt SET safe = 1 WHERE number <= ? AND safe = 0", number)
	return err
}

// UseArchive gives an installation with definitions only a new archive. Every receipt from
// the first one on goes there before the installation counts on it. When it fails, nothing
// has changed here, and it can be called again with the same archive.
func (s *Store) UseArchive(ctx context.Context, to receipt.Archive) error {
	var sent receipt.Head
	for done := false; !done; {
		var rs []receipt.Receipt
		if err := s.Read(ctx, func(v View) (err error) {
			if err = v.recoversBy(DefinitionsOnly); err == nil {
				rs, err = v.receipts("WHERE number > ? ORDER BY number LIMIT ?", sent.Number, batch)
			}
			return err
		}); err != nil {
			return err
		}
		if len(rs) > 0 {
			if err := to.Append(ctx, rs); err != nil {
				return err
			}
			sent = rs[len(rs)-1].Head()
			continue
		}
		// Append is content with an archive that has more. Then this is an old copy.
		if head, err := to.Head(ctx); err != nil || !head.Equal(sent) {
			return fmt.Errorf("the archive does not end at receipt %d: %w", sent.Number, errors.Join(err, receipt.ErrBroken))
		}
		if err := s.write(ctx, true, func(tx changeTx) error {
			if err := tx.recoversBy(DefinitionsOnly); err != nil {
				return err
			}
			// Somebody may have made a change meanwhile. It goes there first.
			last, err := tx.last()
			if done = last.Equal(sent); err != nil || !done {
				return err
			}
			if _, err := tx.c.Exec("UPDATE installation SET recovery = ?", string(FromArchive)); err != nil {
				return err
			}
			return tx.safeUpTo(sent.Number)
		}); err != nil {
			return err
		}
	}
	return nil
}
