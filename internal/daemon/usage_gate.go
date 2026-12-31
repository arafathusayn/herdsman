package daemon

import (
	"errors"
	"sync"
	"time"

	"github.com/arafathusayn/herdsman/internal/usage"
	"github.com/arafathusayn/herdsman/internal/usage/receiver"
)

// usageStop is how long after the first sign of a stop the usage may still work.
const usageStop = 5 * time.Second

var errStopping = errors.New("the daemon is stopping; try again when it runs again")

// gate lets in what can change a queue or a session until the daemon stops, and then waits for
// what is inside. Whoever enters does not wait for the keychain, the settings or a person in
// there. The end of a session needs no gate: usage.mu orders it, and its record says it too.
type gate struct {
	limit time.Duration // a test has less than usageStop

	mu     sync.Mutex
	until  time.Time // when the stop goes on without the usage; zero before a stop
	inside int
	empty  chan struct{} // is closed when nobody is inside after the stop began
}

// enter says no once the daemon stops. After a yes the caller calls leave.
func (g *gate) enter() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.empty != nil {
		return false
	}
	g.inside++
	return true
}

func (g *gate) leave() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.inside--; g.inside == 0 && g.empty != nil {
		close(g.empty)
	}
}

// close lets nobody in any more. Only the first call counts.
func (g *gate) close() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.empty != nil {
		return
	}
	if g.limit == 0 {
		g.limit = usageStop
	}
	g.until, g.empty = time.Now().Add(g.limit), make(chan struct{})
	if g.inside == 0 {
		close(g.empty)
	}
}

// left is how long the usage may still work.
func (g *gate) left() time.Duration {
	g.mu.Lock()
	defer g.mu.Unlock()
	return time.Until(g.until)
}

// closing is the part of the time that is kept for what closes, also when nothing else is left.
func (g *gate) closing() time.Duration {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.limit / 5
}

// gatedSink is what the receiver hands the messages to.
type gatedSink struct {
	*usage.Group
	gate *gate
}

func (s gatedSink) Line(id usage.SessionKey, raw []byte) error {
	return s.take(func() error { return s.Group.Line(id, raw) })
}

func (s gatedSink) Metrics(id usage.SessionKey, raw []byte) error {
	return s.take(func() error { return s.Group.Metrics(id, raw) })
}

func (s gatedSink) take(do func() error) error {
	if !s.gate.enter() {
		return usage.ErrWaiting
	}
	defer s.gate.leave()
	return do()
}

// opening has the port. Its lock is held for nothing that can hang, so that a stop closes the
// port also when usage.mu is not free.
type opening struct {
	mu     sync.Mutex
	shut   bool
	server *receiver.Server
}

// open does nothing any more once the stop has shut it.
func (o *opening) open(listen func() (*receiver.Server, error)) (server *receiver.Server, err error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.shut {
		return nil, errStopping
	}
	server, err = listen()
	o.server = server
	return server, err
}

func (o *opening) close() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.shut = true
	if o.server != nil {
		_ = o.server.Close()
	}
}

// stopUsage ends all that can change a queue or a session: first what is inside the gate, and
// then the port, the agents in the app, the senders and the sessions. What hangs is left
// behind, and none of the others waits for it. It finds its tracker or the database closed when
// it comes back, and changes nothing. clean says that nothing was left behind. Only then the
// next daemon gets the sessions.
func (d *Daemon) stopUsage() (clean bool) {
	u := &d.usage
	u.gate.close()
	inside := endsWithin(u.gate.left()-u.gate.closing(), func() { <-u.gate.empty })
	ended := endsWithin(max(u.gate.left(), u.gate.closing()), func() {
		var all sync.WaitGroup
		all.Go(u.opening.close)
		all.Go(d.usageApp.close)
		all.Go(d.stopReports)
		all.Wait()
		d.leaveUsage(inside)
	})
	if !inside {
		d.logf("usage: something does not end, so the daemon ends without it, and its sessions do not go on after the next start")
	} else if !ended {
		// Its snapshot can be on the way to its place. Nobody waits for it, and it is only for the
		// daemon after this one.
		d.logf("usage: something does not end, so the daemon ends without it; the next start says whether its sessions go on")
	}
	return inside && ended
}

// endsWithin leaves do behind when it takes longer.
func endsWithin(limit time.Duration, do func()) bool {
	ended := make(chan struct{})
	go func() { defer close(ended); do() }()
	select {
	case <-ended:
		return true
	case <-time.After(max(limit, 10*time.Millisecond)): // The least is for what has ended already.
		return false
	}
}
