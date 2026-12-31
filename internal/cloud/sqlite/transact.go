package sqlite

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"

	"github.com/arafathusayn/herdsman/internal/cloud/change"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
	"github.com/arafathusayn/herdsman/internal/sqlitefile"
)

// enter admits a call. Close waits for its leave.
func (s *Store) enter(ctx context.Context) error {
	s.admit.Lock()
	defer s.admit.Unlock()
	if s.closing {
		return os.ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	s.calls.Add(1)
	return nil
}

// Calls is told of each Read and Write before it waits, and calls ended at its end. It is nil
// but in tests, which find calls inside calls with it: see storetest.
var Calls func(store any, writes bool) (ended func())

func (s *Store) called(writes bool) (ended func()) {
	if Calls == nil {
		return func() {}
	}
	return Calls(s, writes)
}

// Close refuses new calls, waits for those that run, and gives the folder free. A call
// that runs gets os.ErrClosed for a call that it makes itself. A call that closes the store
// waits for itself.
func (s *Store) Close() error {
	s.admit.Lock()
	first := !s.closing
	s.closing = true
	s.admit.Unlock()
	s.calls.Wait()
	if !first {
		return nil
	}
	var errs []error
	for _, r := range []sqlitefile.Conn{s.r, s.l} {
		if r != nil {
			errs = append(errs, r.Close())
		}
	}
	if s.w != nil {
		if _ = s.emptyLog(); s.oldLog.Load() {
			errs = append(errs, errors.New("the write-ahead log could not be emptied; purged text can stay in it until the next start"))
		}
		errs = append(errs, s.w.Close())
	}
	return errors.Join(append(errs, s.held.Close())...)
}

// Read runs fn in a transaction that sees one state of the data.
func (s *Store) Read(ctx context.Context, fn func(View) error) error {
	return s.readOn(ctx, s.r, s.reading, fn)
}

// readOn does it on one of the connections, for one caller at a time.
func (s *Store) readOn(ctx context.Context, on sqlitefile.Conn, one turn, fn func(View) error) error {
	if err := s.enter(ctx); err != nil {
		return err
	}
	defer s.calls.Done()
	defer s.called(false)()
	if err := one.take(ctx, s.patience, one.release); err != nil {
		return err
	}
	s.readers.Add(1)
	defer s.readerEnded()
	defer one.release()
	return whole(on, func(c sqlitefile.Conn) error { return fn(View{c: c, s: s}) })
}

// Write runs fn in a transaction. It does not use the reserve: when it changes something
// and there is no room, it changes nothing and reports ErrFull.
func (s *Store) Write(ctx context.Context, fn func(Tx) error) error {
	return s.write(ctx, false, func(tx changeTx) error { return fn(tx.Tx) })
}

func (s *Store) write(ctx context.Context, restricts bool, fn func(changeTx) error) error {
	var at int64
	var loss people.Loss
	// Also after an error: it can come from the disk when the change is there already.
	defer func() { s.tell(loss) }()
	return s.transact(ctx, job{
		restricts: restricts,
		reserve:   func() bool { return restricts },
		do: func(c sqlitefile.Conn) (err error) {
			if at, err = s.nextDate(c); err != nil {
				return err
			}
			return fn(changeTx{Tx{View{c: c, s: s}, at, &loss}})
		},
		date: func(c sqlitefile.Conn) error {
			_, err := c.Exec("UPDATE installation SET latest_at = ?", at)
			return err
		},
	})
}

// OnLoss implements people.Rights.
func (s *Store) OnLoss(fn func(people.Loss)) {
	s.telling.Lock()
	defer s.telling.Unlock()
	s.onLoss = append(s.onLoss, fn)
}

func (s *Store) tell(l people.Loss) {
	if !l.Everyone && len(l.People) == 0 && len(l.Families) == 0 {
		return
	}
	s.telling.Lock()
	all := slices.Clone(s.onLoss)
	s.telling.Unlock()
	for _, fn := range all {
		fn(l)
	}
}

// job is what one transaction does.
type job struct {
	do func(sqlitefile.Conn) error
	// date notes the date of what do changed. It is nil for a domain that notes its dates
	// itself: see usage.ProjectTx.
	date func(sqlitefile.Conn) error
	// restricts is true for what takes something away, so its text has to leave the log too.
	restricts bool
	// reserve says, by what do has done so far, whether it may use the reserve.
	reserve func() bool
}

// transact runs a job in a transaction, with a check of the room.
func (s *Store) transact(ctx context.Context, j job) error {
	if err := s.enter(ctx); err != nil {
		return err
	}
	defer s.calls.Done()
	defer s.called(true)()
	if err := s.writing.take(ctx, s.patience, s.endWrite); err != nil {
		return err
	}
	defer s.endWrite()
	var noReserve error
	if !j.restricts {
		// First the reserve, then new content.
		noReserve = s.folder.fillReserve(s.spare)
	}
	run := func() error {
		return whole(s.w, func(c sqlitefile.Conn) error {
			before, err := changes(c)
			if err != nil {
				return err
			}
			if err := j.do(c); err != nil {
				return err
			}
			// What changes nothing needs no date and no room: the answer to a repeated request.
			if after, err := changes(c); err != nil || after == before {
				return err
			}
			if j.date != nil {
				if err := j.date(c); err != nil {
					return err
				}
			}
			if !j.reserve() {
				if noReserve != nil {
					return fmt.Errorf("%w: the reserve: %w", ErrFull, noReserve)
				}
				if err := s.leavesReserve(c); err != nil {
					return err
				}
			}
			if j.restricts {
				// Not behind the end: an error can come when the change is there already.
				s.oldLog.Store(true)
			}
			return nil
		})
	}
	err := run()
	if sqlitefile.IsFull(err) && j.reserve() {
		noReserve = err // Whatever may not use the reserve is refused in the second run too.
		if err := s.folder.dropReserve(); err != nil {
			return err
		}
		err = run()
	}
	return refused(err)
}

// nextDate is the date of a transaction: that of the clock, or one millisecond after the
// latest stored date when the clock is not after it. So dates also tell the order of
// things, and no change has to wait for a clock.
func (s *Store) nextDate(c sqlitefile.Conn) (at int64, err error) {
	err = c.Query("SELECT latest_at FROM installation", nil, func(r sqlitefile.Row) error { at = r.Int64(0) + 1; return nil })
	return max(at, s.clock.Now().UnixMilli()), err
}

// whole runs fn in a transaction that is over with the first error of a statement: every
// further one gets that error, and the end is a rollback, whatever fn returns.
func whole(on sqlitefile.Conn, fn func(sqlitefile.Conn) error) error {
	return on.Tx(func(c sqlitefile.Conn) error {
		f := &failing{Conn: c}
		err := fn(f)
		if f.err != nil && !errors.Is(err, f.err) {
			err = errors.Join(f.err, err)
		}
		return err
	})
}

// failing is a connection until its first error.
type failing struct {
	sqlitefile.Conn
	err error
}

func (f *failing) Exec(query string, args ...any) (n int64, err error) {
	if f.err == nil {
		n, f.err = f.Conn.Exec(query, args...)
	}
	return n, f.err
}

func (f *failing) Query(query string, args []any, fn func(sqlitefile.Row) error) error {
	if f.err != nil {
		return f.err
	}
	// A statement in fn can fail, and fn can pass over it.
	if err := f.Conn.Query(query, args, fn); f.err == nil {
		f.err = err
	}
	return f.err
}

// changes counts the rows that the connection has changed since it was opened.
func changes(c sqlitefile.Conn) (n int64, err error) {
	err = c.Query("SELECT total_changes()", nil, func(r sqlitefile.Row) error { n = r.Int64(0); return nil })
	return n, err
}

// leavesReserve refuses a transaction that would use pages of the reserve. Pages that a
// purge has left free count as room.
func (s *Store) leavesReserve(c sqlitefile.Conn) error {
	var pages int64
	for pragma, sign := range map[string]int64{"page_count": 1, "freelist_count": -1} {
		if err := c.Query("PRAGMA "+pragma, nil, func(r sqlitefile.Row) error { pages += sign * r.Int64(0); return nil }); err != nil {
			return err
		}
	}
	if pages > (s.limit-s.spare)/pageSize {
		return ErrFull
	}
	return nil
}

// emptyLog brings the write-ahead log into the file and cuts it to nothing, when it may
// hold purged text. While somebody reads or the disk is full it cannot; then the end of
// that reader, the next write, Close and the next start try again. An error is about
// something else than a reader.
func (s *Store) emptyLog() error {
	if !s.oldLog.Load() {
		return nil
	}
	return s.w.Query("PRAGMA wal_checkpoint(TRUNCATE)", nil, func(r sqlitefile.Row) error {
		s.oldLog.Store(r.Int64(0) != 0)
		return nil
	})
}

// Changes is the way to change links and to remove and purge people, with the actions that
// the store was opened with. Each change has its receipt.
func (s *Store) Changes() change.Changes { return s.actions.In(changeStore{s}) }

type changeStore struct{ s *Store }

func (c changeStore) Change(ctx context.Context, restricts bool, fn func(change.Tx) error) error {
	return c.s.write(ctx, restricts, func(tx changeTx) error { return fn(tx) })
}
