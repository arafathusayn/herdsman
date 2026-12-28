package transport

import (
	"context"
	"net/http"
	"strconv"
	"sync"
	"time"
)

const (
	// openAtOnce and openPerConnection are the most requests that wait for an answer.
	openAtOnce        = 32
	openPerConnection = 4
	// pause is how long a connection rests after "too many" without a time.
	pause = time.Minute
	// longestPause keeps a tool from stopping a connection for good with a wrong number.
	longestPause = 24 * time.Hour
	// manyBudgets is when budgets that say nothing any more are looked for.
	manyBudgets = 256
)

// meter is the state of one Limit.
type meter struct {
	most, left int
	// open is what was taken for requests without an answer yet.
	open int
	// until is when the present stretch ends.
	until time.Time
}

// budget is what one connection may still ask of its tool.
type budget struct {
	slots chan struct{}
	// users counts those that hold a slot or wait for one.
	users  int
	meters []meter
	// rest is when the tool wants to be asked again.
	rest time.Time
}

type budgets struct {
	mu   sync.Mutex
	all  chan struct{}
	each map[string]*budget
}

func newBudgets() *budgets {
	return &budgets{all: make(chan struct{}, openAtOnce), each: map[string]*budget{}}
}

// enter waits until the connection may have one more open request.
func (b *budgets) enter(ctx context.Context, now time.Time, connection string, limits []Limit) (*budget, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	b.mu.Lock()
	c := b.each[connection]
	if c == nil {
		b.sweep(now)
		c = &budget{slots: make(chan struct{}, openPerConnection)}
		for _, l := range limits {
			c.meters = append(c.meters, meter{most: l.Most})
		}
		b.each[connection] = c
	}
	c.users++
	b.mu.Unlock()
	for _, slots := range []chan struct{}{c.slots, b.all} {
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			if slots == b.all {
				<-c.slots
			}
			b.mu.Lock()
			c.users--
			b.mu.Unlock()
			return nil, ctx.Err()
		}
	}
	return c, nil
}

func (b *budgets) leave(c *budget) {
	<-b.all
	<-c.slots
	b.mu.Lock()
	c.users--
	b.mu.Unlock()
}

// sweep drops budgets that are full again and that nobody uses.
func (b *budgets) sweep(now time.Time) {
	if len(b.each) < manyBudgets {
		return
	}
	for name, c := range b.each {
		busy := c.users > 0 || now.Before(c.rest)
		for _, m := range c.meters {
			busy = busy || now.Before(m.until)
		}
		if !busy {
			delete(b.each, name)
		}
	}
}

// take takes the cost of an operation from each meter, or from none and says when there
// will be enough.
func (b *budgets) take(c *budget, now time.Time, limits []Limit, o Operation) (time.Time, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if now.Before(c.rest) {
		return c.rest, false
	}
	for i := range c.meters {
		m := &c.meters[i]
		if !now.Before(m.until) {
			m.left, m.until = m.most-m.open, now.Add(limits[i].Per)
		}
		// The tool can have named a total that is less than one operation costs.
		if m.left < min(limits[i].cost(o), m.most) {
			return m.until, false
		}
	}
	for i := range c.meters {
		c.meters[i].left -= limits[i].cost(o)
		c.meters[i].open += limits[i].cost(o)
	}
	return time.Time{}, true
}

// finish ends what take began, and gives the time from which the tool wants to be asked
// again. The cost comes back when nothing was sent.
func (b *budgets) finish(c *budget, now time.Time, limits []Limit, o Operation, answer *http.Response, sent bool) time.Time {
	b.mu.Lock()
	defer b.mu.Unlock()
	for i := range c.meters {
		m, l := &c.meters[i], limits[i]
		m.open -= l.cost(o)
		if !sent {
			m.left = min(m.left+l.cost(o), m.most)
		}
		if answer != nil {
			m.learn(now, l, answer.Header)
		}
	}
	if answer == nil {
		return c.rest
	}
	if wait, ok := retryAfter(now, answer.Header); ok {
		c.rest = later(c.rest, now.Add(wait))
	} else if answer.StatusCode == http.StatusTooManyRequests {
		c.rest = later(c.rest, c.next(now))
	}
	return c.rest
}

// next is when a connection may go on that was refused without a time.
func (c *budget) next(now time.Time) time.Time {
	next := now.Add(pause)
	for _, m := range c.meters {
		if m.left <= 0 && now.Before(m.until) {
			next = later(next, m.until)
		}
	}
	return next
}

// learn takes over what the tool says itself, which also counts requests of others.
func (m *meter) learn(now time.Time, l Limit, h http.Header) {
	if total, ok := number(h, l.Total); ok && total > 0 {
		m.most = total
	}
	if left, ok := number(h, l.Left); ok {
		m.left = min(left, m.most) - m.open
	}
	if reset, ok := number(h, l.Reset); ok {
		at := time.Unix(int64(reset), 0)
		if l.Milliseconds {
			at = time.UnixMilli(int64(reset))
		}
		// The time is one of the tool's clock.
		m.until = now.Add(min(max(at.Sub(toolTime(now, h)), 0), l.Per))
	}
}

func number(h http.Header, name string) (int, bool) {
	if name == "" {
		return 0, false
	}
	n, err := strconv.Atoi(h.Get(name))
	return n, err == nil && n >= 0
}

// toolTime is the time of an answer by the tool's clock, or ours when it says none.
func toolTime(now time.Time, h http.Header) time.Time {
	if at, err := http.ParseTime(h.Get("Date")); err == nil {
		return at
	}
	return now
}

func retryAfter(now time.Time, h http.Header) (time.Duration, bool) {
	text := h.Get("Retry-After")
	if seconds, err := strconv.ParseInt(text, 10, 64); err == nil && seconds >= 0 {
		return time.Duration(min(seconds, int64(longestPause/time.Second))) * time.Second, true
	}
	at, err := http.ParseTime(text)
	if err != nil {
		return 0, false
	}
	return min(max(at.Sub(toolTime(now, h)), 0), longestPause), true
}

func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}
