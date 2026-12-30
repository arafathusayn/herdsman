package ops

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
)

// TaskLock names the lock of a task.
func TaskLock(task string) string { return "task:" + task }

// RefLock names the lock of a ref of a repository.
func RefLock(repo, ref string) string { return "ref:" + repo + ":" + ref }

// RemoteLock names the lock of a remote.
func RemoteLock(remote string) string { return "remote:" + remote }

// AccountLock is the export barrier. While an operation holds it no other
// operation starts, and it is granted only when none is running.
const AccountLock = "account"

// SnapshotLock names the lock of a snapshot, held while it is read or pruned.
func SnapshotLock(id string) string { return "snapshot:" + id }

// LockedError says which operation holds a lock, or keeps the account from
// being locked.
type LockedError struct {
	Lock, Holder string
	// State is the holder's, from the same look at the journal that found it. It
	// is empty for an export that waits, which is no operation yet.
	State OpState
	// Step is the first step of the holder that is not done.
	Step int
}

func (e *LockedError) Error() string {
	return fmt.Sprintf("ops: lock %s is held by %s", e.Lock, e.HeldBy())
}

// HeldBy names the holder, for a message. When only a person can end it, it says
// that and the commands for it, whoever asks and whether they wait or not.
func (e *LockedError) HeldBy() string {
	if !e.State.parked() {
		return "operation " + e.Holder
	}
	return fmt.Sprintf("operation %s, which is %s; %s", e.Holder, e.State.words(), resumeLine(e.Holder, e.Step))
}

// lockHolder looks up who holds a lock, or returns nil.
func lockHolder(c store.Conn, name string) (*LockedError, error) {
	var held *LockedError
	err := c.Query(`SELECT o.id, o.state, (SELECT COALESCE(MIN(ordinal), 0) FROM operation_steps WHERE op_id = o.id AND state <> 'done')
		FROM operation_locks l JOIN operations o ON o.id = l.op_id WHERE l.name = ?`, []any{name}, func(r store.Row) error {
		held = &LockedError{Lock: name, Holder: r.Text(0), State: OpState(r.Text(1)), Step: int(r.Int64(2))}
		return nil
	})
	return held, err
}

// barrierWaiter is the holder a LockedError names for an export still waiting.
const barrierWaiter = "(an export is waiting)"

// checkBarrier refuses work while the account lock is held, or requested.
func checkBarrier(c store.Conn, draining bool, self string) error {
	held, err := lockHolder(c, AccountLock)
	if err != nil {
		return err
	}
	if held != nil && held.Holder != self {
		return held
	}
	if draining {
		return &LockedError{Lock: AccountLock, Holder: barrierWaiter}
	}
	return nil
}

// checkNoneRunning grants the account lock only once nothing is in flight.
// Parked operations do not count: no effect of theirs runs until a person
// resolves them, and Resolve waits for the barrier. The operation named here
// holds no lock of the account: when it is parked, the next look passes it.
func checkNoneRunning(c store.Conn) error {
	var running string
	if err := c.Query("SELECT id FROM operations WHERE state = 'running' LIMIT 1", nil, func(r store.Row) error { running = r.Text(0); return nil }); err != nil {
		return err
	}
	if running != "" {
		return &LockedError{Lock: AccountLock, Holder: running, State: OpRunning}
	}
	return nil
}

func checkLocks(c store.Conn, locks []string, draining bool) error {
	wantsBarrier := slices.Contains(locks, AccountLock)
	if err := checkBarrier(c, draining && !wantsBarrier, ""); err != nil {
		return err
	}
	if wantsBarrier {
		if err := checkNoneRunning(c); err != nil {
			return err
		}
	}
	for _, l := range locks {
		held, err := lockHolder(c, l)
		if err != nil {
			return err
		}
		if held != nil {
			return held
		}
	}
	return nil
}

func takeLocks(c store.Conn, id string, locks []string) error {
	sorted := slices.Clone(locks)
	slices.Sort(sorted)
	for _, l := range slices.Compact(sorted) {
		if _, err := c.Exec("INSERT INTO operation_locks(name, op_id) VALUES (?, ?)", l, id); err != nil {
			return err
		}
	}
	return nil
}

func releaseLocks(c store.Conn, id string) error {
	_, err := c.Exec("DELETE FROM operation_locks WHERE op_id = ?", id)
	return err
}

// HeldLocks lists the locks held now.
func (e *Engine) HeldLocks() ([]string, error) {
	var out []string
	err := e.Read(func(c store.Conn) error {
		var err error
		out, err = queryIDs(c, "SELECT name FROM operation_locks ORDER BY name")
		return err
	})
	return out, err
}

// submitBarrier is SubmitWaiting for the account lock. New work is held back
// while it waits, or a steady stream of operations would starve the export.
func (e *Engine) submitBarrier(ctx context.Context, s Spec) (*Operation, error) {
	e.mu.Lock()
	e.draining++
	e.mu.Unlock()
	defer func() {
		e.mu.Lock()
		e.draining--
		e.mu.Unlock()
	}()
	return e.SubmitWaiting(ctx, s)
}

// lockPoll is how often SubmitWaiting tries again.
const lockPoll = 20 * time.Millisecond

// AwaitExport returns nil once the export that made a submit fail with failed
// has ended, for a caller that then decides again from the start. It returns
// any other failure as it is, and that of a stopped export too, since only a
// person ends it.
func (e *Engine) AwaitExport(ctx context.Context, failed error) error {
	for {
		var le *LockedError
		if !errors.As(failed, &le) || le.Lock != AccountLock || le.State.parked() {
			return failed
		}
		e.fault("export:await")
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(lockPoll):
		}
		failed = e.tx(func(c store.Conn) error { return checkBarrier(c, e.draining > 0, "") })
	}
}

// SubmitWaiting is Submit that waits its turn on a held lock, for as long as the
// holder can end by itself. One that is stopped or in conflict is a LockedError
// at once: only a person ends it, who has to be told.
func (e *Engine) SubmitWaiting(ctx context.Context, s Spec) (*Operation, error) {
	for {
		op, err := e.Submit(ctx, s)
		var le *LockedError
		if !errors.As(err, &le) || le.State.parked() {
			return op, err
		}
		e.fault("submit:await")
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(lockPoll):
		}
	}
}
