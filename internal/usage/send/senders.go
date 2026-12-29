package send

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"

	"github.com/arafathusayn/herdsman/internal/usage"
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
	past    map[Name]*history
	working sync.WaitGroup
}

// New returns a set without any sender. All of them stop with ctx. logf gets a line
// for each new problem; it names no address and no token.
func New(ctx context.Context, clock Clock, logf func(format string, args ...any)) *Senders {
	ctx, cancel := context.WithCancel(ctx)
	return &Senders{ctx: ctx, cancel: cancel, clock: clock, logf: logf,
		senders: map[Name]*sender{}, broken: map[Name]string{}, last: map[Name]chan struct{}{}, past: map[Name]*history{}}
}

// Keep makes these the addresses that get reports, each from a person. A sender that is
// there goes on, and one that is not named any more is stopped. So is one of another
// person: its problem and its wait are not theirs, and a new one takes its place. open is
// called for each new one, and again at the next Keep when it failed. Keep waits for no
// sender.
func (g *Senders) Keep(names map[Name]usage.Person, open func(Name) (Ports, error)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.ctx.Err() != nil {
		return
	}
	for name, s := range g.senders {
		if _, there := names[name]; !there {
			s.cancel()
			delete(g.senders, name)
		}
	}
	clear(g.broken)
	for name, who := range names {
		past := g.past[name]
		if past == nil || past.person != who {
			past = &history{person: who}
			g.past[name] = past
		}
		if s := g.senders[name]; s != nil {
			if s.past == past {
				continue
			}
			s.cancel()
			delete(g.senders, name)
		}
		ports, err := open(name)
		if err != nil {
			g.broken[name] = err.Error()
			continue
		}
		ctx, cancel := context.WithCancel(g.ctx)
		s := &sender{name: name, ports: ports, clock: g.clock, logf: g.logf, cancel: cancel,
			done: make(chan struct{}), resume: make(chan struct{}, 1), size: maxBatch, state: State{Name: name, Person: who}, past: past}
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
	g.each(org, (*sender).interrupt)
}

// each calls do for every sender of an organisation. The caller has the lock.
func (g *Senders) each(org string, do func(*sender)) {
	for name, s := range g.senders {
		if name.Org == org {
			do(s)
		}
	}
}

// History is what an address did with the reports of a person, also while nothing is
// sent to it.
func (g *Senders) History(name Name, who usage.Person) History {
	g.mu.Lock()
	defer g.mu.Unlock()
	if past := g.past[name]; past != nil && past.person == who {
		return past.now()
	}
	return History{}
}

// of is the person whose reports an address gets. The caller has the lock.
func (g *Senders) of(name Name) usage.Person {
	if past := g.past[name]; past != nil {
		return past.person
	}
	return usage.Person{}
}

// Forget is Interrupt after a sign-out: what is remembered of the organisation's
// reports goes too.
func (g *Senders) Forget(org string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.each(org, (*sender).interrupt)
	maps.DeleteFunc(g.past, func(name Name, _ *history) bool { return name.Org == org })
}

// Resume is Interrupt after a sign-in: the senders of the organisation that stopped
// try again at once. It comes before the Keep that follows the sign-in: a sender
// that begins then needs no other start.
func (g *Senders) Resume(org string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.each(org, (*sender).wake)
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
		out = append(out, State{Name: name, Person: g.of(name), Problem: problem, Fix: FixAddress, Stopped: true})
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
