package daemon

import (
	"errors"
	"fmt"
	"sync"
	"time"

	configv1 "github.com/arafathusayn/herdsman/sdk/config/v1"
)

// settingsWait is how long anybody waits for the settings file. A file on a network
// folder can hang, and nothing can interrupt the read of it.
const settingsWait = 2 * time.Second

var errSettingsHang = errors.New("the settings file does not answer")

// settingsReader reads [usage] for everybody who needs it. One read runs at a time,
// beside those who wait for it. So a read that hangs holds up nobody for long, is not
// piled on, and has no effect when it comes back after its time.
type settingsReader struct {
	mu            sync.Mutex
	ended         chan struct{} // closed when the daemon ends
	closed        bool
	count         int64
	running, next *settingsRead
}

type settingsRead struct {
	number   int64 // a later read has a higher one
	began    time.Time
	done     chan struct{}
	settings *configv1.Usage
	err      error
}

// usageRead is what a read gave, for followUsage.
type usageRead struct {
	number   int64
	settings *configv1.Usage
	err      error
}

// readUsage reads the settings as they are at the call or later. It must not be
// called with usage.mu or auth.mu.
func (d *Daemon) readUsage() usageRead {
	r := &d.usageSettings
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return usageRead{err: errSettingsHang}
	}
	mine := r.next
	switch {
	case r.running == nil:
		mine = r.add()
		mine.began = time.Now()
		r.running = mine
		go r.run(d.cfg.Usage)
	case time.Since(r.running.began) > settingsWait:
		number := r.running.number
		r.mu.Unlock()
		return usageRead{number: number, err: errSettingsHang}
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
		return usageRead{mine.number, mine.settings, mine.err}
	case <-ended:
	case <-timer.C:
	}
	return usageRead{number: mine.number, err: errSettingsHang}
}

func (r *settingsReader) add() *settingsRead {
	if r.ended == nil {
		r.ended = make(chan struct{})
	}
	r.count++
	return &settingsRead{number: r.count, done: make(chan struct{})}
}

func (r *settingsReader) run(load func() (*configv1.Usage, error)) {
	r.mu.Lock()
	now := r.running
	r.mu.Unlock()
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
func (r *settingsReader) close() {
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
