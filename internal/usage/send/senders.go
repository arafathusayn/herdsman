package send

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
)

// Senders has one sender for each address. They do not wait for each other.
type Senders struct {
	ctx    context.Context
	cancel context.CancelFunc
	clock  Clock
	logf   func(format string, args ...any)

	mu      sync.Mutex
	senders map[Name]*sender
	broken  map[Name]string        // why there is no sender for it
	last    map[Name]chan struct{} // closed when the last sender of it has ended
	working sync.WaitGroup
}

// New returns a set without any sender. All of them stop with ctx. logf gets a line
// for each new problem; it names no address and no token.
func New(ctx context.Context, clock Clock, logf func(format string, args ...any)) *Senders {
	ctx, cancel := context.WithCancel(ctx)
	return &Senders{ctx: ctx, cancel: cancel, clock: clock, logf: logf,
		senders: map[Name]*sender{}, broken: map[Name]string{}, last: map[Name]chan struct{}{}}
}

// Keep makes these the addresses that get reports. A sender that is there goes on,
// and one that is not named any more is stopped. open is called for each new one,
// and again at the next Keep when it failed. Keep waits for no sender.
func (g *Senders) Keep(names []Name, open func(Name) (Ports, error)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.ctx.Err() != nil {
		return
	}
	for name, s := range g.senders {
		if !slices.Contains(names, name) {
			s.cancel()
			delete(g.senders, name)
		}
	}
	clear(g.broken)
	for _, name := range names {
		if g.senders[name] != nil {
			continue
		}
		ports, err := open(name)
		if err != nil {
			g.broken[name] = err.Error()
			continue
		}
		ctx, cancel := context.WithCancel(g.ctx)
		s := &sender{name: name, ports: ports, clock: g.clock, logf: g.logf, cancel: cancel,
			done: make(chan struct{}), resume: make(chan struct{}, 1), size: maxBatch, state: State{Name: name}}
		before := g.last[name]
		g.senders[name], g.last[name] = s, s.done
		g.working.Go(func() {
			defer close(s.done)
			if before != nil {
				<-before // Two would send the same events.
			}
			s.run(ctx)
		})
	}
}

// Interrupt ends the requests that are under way for an organisation, because what
// they hold may not go out any more. The queues are then read again.
func (g *Senders) Interrupt(org string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for name, s := range g.senders {
		if name.Org == org {
			s.interrupt()
		}
	}
}

// Resume lets the senders of an organisation that stopped try again at once, as
// after a sign-in.
func (g *Senders) Resume(org string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for name, s := range g.senders {
		if name.Org != org {
			continue
		}
		select {
		case s.resume <- struct{}{}:
		default:
		}
	}
}

// States returns how each address does, by organisation and address.
func (g *Senders) States() ([]State, error) {
	g.mu.Lock()
	senders := make([]*sender, 0, len(g.senders))
	for _, s := range g.senders {
		senders = append(senders, s)
	}
	var out []State
	for name, problem := range g.broken {
		out = append(out, State{Name: name, Problem: problem, Fix: FixAddress, Stopped: true})
	}
	g.mu.Unlock()
	var failed error
	for _, s := range senders {
		state := s.now()
		var err error
		if state.Waiting, err = s.ports.Queue.Waiting(); err != nil {
			failed = errors.Join(failed, fmt.Errorf("the events that wait for %s cannot be counted: %w", s.name.Org, err))
		}
		out = append(out, state)
	}
	slices.SortFunc(out, func(a, b State) int {
		return cmp.Or(cmp.Compare(a.Org, b.Org), cmp.Compare(a.Endpoint, b.Endpoint))
	})
	return out, failed
}

// Close stops every sender and waits for them. Nothing starts after it.
func (g *Senders) Close() {
	g.mu.Lock() // A Keep that is under way has started its senders after this.
	g.cancel()
	g.mu.Unlock()
	g.working.Wait()
}
