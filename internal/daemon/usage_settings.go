package daemon

import (
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/arafathusayn/herdsman/internal/ops"
	configv1 "github.com/arafathusayn/herdsman/sdk/config/v1"
)

// settingsWait is how long anybody waits for the settings file. A file on a network
// folder can hang, and nothing can interrupt the read of it.
const settingsWait = 2 * time.Second

var errSettingsHang = errors.New("the settings file does not answer")

// settingsReader reads a part of the settings for everybody who needs it. One read
// runs at a time, beside those who wait for it. So a read that hangs holds up nobody
// for long, is not piled on, and has no effect when it comes back after its time.
type settingsReader[T any] struct {
	mu            sync.Mutex
	ended         chan struct{} // closed by close
	closed        bool
	count         int64
	running, next *settingsRead[T]
}

type settingsRead[T any] struct {
	number   int64 // a later read has a higher one
	began    time.Time
	done     chan struct{}
	settings T
	err      error
}

// usageRead is a read of [usage], for followUsage.
type usageRead = settingsRead[*configv1.Usage]

// readUsage reads [usage] as it is at the call or later. It must not be called with
// usage.mu or auth.mu.
func (d *Daemon) readUsage() usageRead { return d.usageSettings.read(d.cfg.Usage) }

// readRetention is cfg.RetentionPolicy with a time limit, because the end of the
// daemon waits for a sweep. Its error has no text of the settings, because it is logged.
func (d *Daemon) readRetention() (ops.Retention, error) {
	read := d.retentionSettings.read(d.cfg.RetentionPolicy)
	if read.err != nil {
		return ops.Retention{}, settingsProblem(read.err)
	}
	return read.settings, nil
}

// read returns what load gives now or later, or errSettingsHang.
func (r *settingsReader[T]) read(load func() (T, error)) settingsRead[T] {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return settingsRead[T]{err: errSettingsHang}
	}
	mine := r.next
	switch {
	case r.running == nil:
		mine = r.add()
		mine.began = time.Now()
		r.running = mine
		go r.run(mine, load)
	case time.Since(r.running.began) > settingsWait:
		number := r.running.number
		r.mu.Unlock()
		return settingsRead[T]{number: number, err: errSettingsHang}
	case mine == nil: // The one that runs can have seen the file as it was before.
		mine = r.add()
		r.next = mine
	}
	ended := r.ended
	r.mu.Unlock()
	timer := time.NewTimer(settingsWait)
	defer timer.Stop()
	select {
	case <-mine.done:
		return settingsRead[T]{number: mine.number, settings: mine.settings, err: mine.err}
	case <-ended:
	case <-timer.C:
	}
	return settingsRead[T]{number: mine.number, err: errSettingsHang}
}

func (r *settingsReader[T]) add() *settingsRead[T] {
	if r.ended == nil {
		r.ended = make(chan struct{})
	}
	r.count++
	return &settingsRead[T]{number: r.count, done: make(chan struct{})}
}

func (r *settingsReader[T]) run(now *settingsRead[T], load func() (T, error)) {
	for now != nil {
		now.settings, now.err = load()
		close(now.done)
		r.mu.Lock()
		now, r.next = r.next, nil
		if r.closed {
			now = nil
		}
		if now != nil {
			now.began = time.Now()
		}
		r.running = now
		r.mu.Unlock()
	}
}

// close lets go of all who wait. Nobody gets settings after it.
func (r *settingsReader[T]) close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.closed && r.ended != nil {
		close(r.ended)
	}
	r.closed = true
}

// usageOrgs are the organisations of the settings.
func (d *Daemon) usageOrgs() (map[string]*configv1.UsageOrg, error) {
	if d.cfg.Usage == nil {
		return nil, nil
	}
	read := d.readUsage()
	if read.err != nil {
		return nil, fmt.Errorf("the settings cannot be read: %w", read.err)
	}
	return read.settings.GetOrgs(), nil
}
