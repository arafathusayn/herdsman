package message

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/arafathusayn/herdsman/internal/inbox"
)

// owner is one process's lock ownership: every queue, input, alert and
// adopted lock that the command or a nested command (a sub-Env) holds, in
// one list under one mutex, so the signal path frees them all (review 3).
// A lock is taken under the mutex, one attempt at a time, so no lock is
// ever held without being listed; once drained, nothing is taken again.
type owner struct {
	mu      sync.Mutex
	held    []heldLock
	staged  []stagedFile
	drained bool
	// stage is the folder of a claim that is not published yet ("" for none).
	stage string
}

type heldLock struct {
	by       *Env
	l        *inbox.Lock
	mutation bool
}

type stagedFile struct {
	by   *Env
	path string
}

// owner is the run's ownership state, shared with its sub-runs.
func (e *Env) owner() *owner {
	e.ownOnce.Do(func() {
		if e.own == nil {
			e.own = &owner{}
		}
	})
	return e.own
}

// take takes the lock folder dir (tries attempts, a second apart). As the
// input lock (mutation), fold runs as its new owner before the lock is
// listed; its error frees the lock and refuses. nil without an error: the
// lock stayed busy, or the run is draining.
func (e *Env) take(dir string, tries int, mutation bool, fold func() error) (*inbox.Lock, error) {
	o := e.owner()
	for attempt := 1; ; attempt++ {
		o.mu.Lock()
		if o.drained {
			o.mu.Unlock()
			return nil, nil
		}
		if l := inbox.TryOnce(dir); l != nil {
			// Ownership-aware (design 12.2): after taking a lock, a
			// file-mode writer re-reads owner.json and refuses an inbox the
			// daemon adopted meanwhile.
			if e.ch != nil && inbox.DaemonOwned(e.ch.Dir) {
				_ = l.Release()
				o.mu.Unlock()
				return nil, die("%s", inbox.DaemonOwnedLine)
			}
			if fold != nil {
				if err := fold(); err != nil {
					_ = l.Release()
					o.mu.Unlock()
					return nil, err
				}
			}
			o.held = append(o.held, heldLock{by: e, l: l, mutation: mutation})
			o.mu.Unlock()
			return l, nil
		}
		o.mu.Unlock()
		if attempt >= max(tries, 1) || e.stopping() {
			return nil, nil
		}
		e.sleep(time.Second)
	}
}

// leftLockPage says what to do about the lock of a service that is in the way.
const leftLockPage = "https://github.com/arafathusayn/herdsman/blob/main/docs/left-locks.md"

var pidRe = regexp.MustCompile(`^[1-9][0-9]{0,9}$`)

// takeService takes the lock that a service holds for its whole life. The
// refusal claims no more than the folder shows: its owner can be alive.
func (e *Env) takeService(name, service, refusal string) error {
	dir := e.path(name)
	l, err := e.take(dir, 1, false, nil)
	if l != nil || err != nil {
		return err
	}
	if !inbox.Exists(dir) {
		return die("the lock %q could not be made. Run the command again; if it stays so, look whether the inbox can be written", dir)
	}
	owner := ""
	if b, ok := inbox.ReadStrict(e.ch.Dir, filepath.Join(dir, "pid")); ok {
		if pid := strings.TrimSuffix(string(b), "\n"); pidRe.MatchString(pid) {
			owner = ", made by process " + pid
		}
	}
	return die("%s: %q%s. Either another %s runs for this inbox, or one has ended and left its lock. Which one it is, and what to do: %s", refusal, dir, owner, service, leftLockPage)
}

// hold lists a lock taken outside take (an adopted lock folder).
func (e *Env) hold(l *inbox.Lock) *inbox.Lock {
	if l == nil {
		return nil
	}
	o := e.owner()
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.drained {
		_ = l.Release()
		return l
	}
	o.held = append(o.held, heldLock{by: e, l: l})
	return l
}

// release frees one held lock.
func (e *Env) release(l *inbox.Lock) error {
	o := e.owner()
	o.mu.Lock()
	defer o.mu.Unlock()
	for i, h := range o.held {
		if h.l == l {
			o.held = append(o.held[:i], o.held[i+1:]...)
			return l.Release()
		}
	}
	if o.drained {
		return nil // a signal already freed it; another process may own it now
	}
	return l.Release()
}

// stage creates a temporary file with pattern in dir and lists it with the
// owner under o.mu, so a signal that runs Release cannot miss it; once the
// run is drained nothing is created.
func (e *Env) stage(dir, pattern string) (*os.File, error) {
	o := e.owner()
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.drained {
		return nil, os.ErrClosed
	}
	f, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return nil, err
	}
	o.staged = append(o.staged, stagedFile{by: e, path: f.Name()})
	return f, nil
}

// unstage clears the entry for a staged file that has moved or was removed.
func (e *Env) unstage(path string) {
	o := e.owner()
	o.mu.Lock()
	defer o.mu.Unlock()
	kept := o.staged[:0]
	for _, s := range o.staged {
		if s.by == e && s.path == path {
			continue
		}
		kept = append(kept, s)
	}
	o.staged = kept
}

// releaseAll frees the locks this Env took (a sub-Env leaves its parent's).
func (e *Env) releaseAll() {
	o := e.owner()
	o.mu.Lock()
	defer o.mu.Unlock()
	keptFiles := o.staged[:0]
	for _, s := range o.staged {
		if s.by == e {
			_ = os.Remove(s.path)
		} else {
			keptFiles = append(keptFiles, s)
		}
	}
	o.staged = keptFiles
	kept := o.held[:0]
	for i := len(o.held) - 1; i >= 0; i-- {
		if o.held[i].by == e {
			_ = o.held[i].l.Release()
		}
	}
	for _, h := range o.held {
		if h.by != e {
			kept = append(kept, h)
		}
	}
	o.held = kept
}

// Release is the signal path: it waits for any owner-only publication in
// progress (AsOwner), marks the run drained so nothing is taken or
// published as owner again, removes every staged file and a claim that was not
// published yet, and then frees every lock of the process. A signal handler
// calls it from its own goroutine while the command runs.
func (e *Env) Release() {
	o := e.owner()
	o.mu.Lock()
	defer o.mu.Unlock()
	o.drained = true
	for _, s := range o.staged {
		_ = os.Remove(s.path)
	}
	o.staged = nil
	if o.stage != "" {
		dropClaimFolder(o.stage)
		o.stage = ""
	}
	for i := len(o.held) - 1; i >= 0; i-- {
		_ = o.held[i].l.Release()
	}
	o.held = nil
}

// step runs one step of a claim's start or end. The signal path waits for it,
// and after that path no step runs: the queue lock may be another process's.
func (e *Env) step(fn func(o *owner) error) error {
	o := e.owner()
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.drained {
		return die("interrupted; run it again")
	}
	return fn(o)
}

// ownedBy is the channel's Owner: whether the run holds the input lock of
// lockDir, fixed while fn runs.
func (o *owner) ownedBy(lockDir string, fn func(held bool) error) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	// Release empties the list, so a drained run holds nothing here.
	held := false
	for _, h := range o.held {
		if h.mutation && h.l.Dir() == lockDir {
			held = true
		}
	}
	return fn(held)
}

// recordExposure is record_exposure with the run's own lock list: as the
// input lock's owner it publishes; otherwise it takes the lock (which
// publishes what waited) or, when busy, leaves the record pending.
func (e *Env) recordExposure(fault string, unknown []inbox.Unknown) error {
	switch fault {
	case inbox.FaultInventory, inbox.FaultPending:
	default:
		return nil
	}
	if fault == inbox.FaultInventory && inbox.Exists(e.path("state", "boundary-tainted")) {
		return nil
	}
	publish := func() (bool, error) {
		done := false
		err := e.ch.AsOwner(func(h bool) error {
			if !h {
				return nil
			}
			done = true
			return e.ch.RecordExposure(fault, unknown, true)
		})
		return done, err
	}
	if done, err := publish(); done || err != nil {
		return err
	}
	l, err := e.takeMutation(e.ch.LockWait)
	if err != nil {
		return err
	}
	if l == nil {
		if fault == inbox.FaultInventory {
			return e.ch.KeepPending(unknown)
		}
		return nil
	}
	defer e.release(l)
	_, err = publish()
	return err
}
