package transport

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"time"
)

const (
	// openAtOnce and openPerPayer are the most requests that wait for an answer.
	openAtOnce   = 32
	openPerPayer = 4
	// shortPause is how long a payer waits after "too many" without a time.
	shortPause = time.Minute
	// longestPause keeps a tool from stopping a payer for good with a wrong number.
	longestPause = 24 * time.Hour
	// manyBudgets is when budgets that say nothing any more are looked for.
	manyBudgets = 256
)

// meter counts for one Limit what we sent ourselves. Nothing that a tool says changes it.
type meter struct {
	Limit
	// open is reserved or on its way.
	open  int64
	spent []spent
}

// spent is the cost of a request that was sent. It counts until one whole Per after its
// end, because nobody knows when between its start and its end the tool counted it.
type spent struct {
	cost  int64
	until time.Time
}

// wait says when there is room for a cost, and the zero time for now.
func (m *meter) wait(now time.Time, cost int64) time.Time {
	m.spent = slices.DeleteFunc(m.spent, func(s spent) bool { return !now.Before(s.until) })
	over := m.open + cost - int64(m.Most)
	for _, s := range m.spent {
		over += s.cost
	}
	if over <= 0 {
		return time.Time{}
	}
	for _, s := range m.spent {
		if over -= s.cost; over <= 0 {
			return s.until
		}
	}
	return now.Add(m.Per) // Some that are open have to end first.
}

// budget is what one payer may still ask of a tool.
type budget struct {
	slots chan struct{}
	// users counts those that hold a slot or wait for one.
	users  int
	meters []meter
	// pause is when the tool wants to be asked again.
	pause time.Time
}

// account names a budget.
type account struct{ tool, payer string }

type budgets struct {
	mu   sync.Mutex
	all  chan struct{}
	each map[account]*budget
}

func newBudgets() *budgets {
	return &budgets{all: make(chan struct{}, openAtOnce), each: map[account]*budget{}}
}

// enter waits until the payer may have one more open request.
func (b *budgets) enter(ctx context.Context, now time.Time, a account, limits []Limit) (*budget, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	b.mu.Lock()
	c := b.each[a]
	if c == nil {
		b.sweep(now)
		c = &budget{slots: make(chan struct{}, openPerPayer)}
		for _, l := range limits {
			c.meters = append(c.meters, meter{Limit: l})
		}
		b.each[a] = c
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
		busy := c.users > 0 || now.Before(c.pause)
		for _, m := range c.meters {
			busy = busy || slices.ContainsFunc(m.spent, func(s spent) bool { return now.Before(s.until) })
		}
		if !busy {
			delete(b.each, name)
		}
	}
}

// take reserves the cost of an operation in each meter, or in none and says when to ask
// again.
func (b *budgets) take(c *budget, now time.Time, o Operation) (time.Time, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	until := c.pause
	for i := range c.meters {
		until = later(until, c.meters[i].wait(now, c.meters[i].cost(o)))
	}
	if now.Before(until) {
		return until, false
	}
	for i := range c.meters {
		c.meters[i].open += c.meters[i].cost(o)
	}
	return time.Time{}, true
}

// finish ends what take began. What was not sent is given back, and nothing else ever is.
func (b *budgets) finish(c *budget, now time.Time, o Operation, sent bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for i := range c.meters {
		m := &c.meters[i]
		m.open -= m.cost(o)
		if sent {
			m.spent = append(m.spent, spent{m.cost(o), now.Add(m.Per)})
		}
	}
}

// paused says until when nothing may leave, also with a turn from before.
func (b *budgets) paused(c *budget, now time.Time) (time.Time, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return c.pause, now.Before(c.pause)
}

// heed makes the pause that an answer asks for, and gives the end of the pause. A pause
// only gets longer, so it does not matter in which order answers come.
func (b *budgets) heed(c *budget, now time.Time, status int, h http.Header) time.Time {
	b.mu.Lock()
	defer b.mu.Unlock()
	if wait, ok := retryAfter(now, h); ok {
		c.pause = later(c.pause, now.Add(wait))
	} else if status == http.StatusTooManyRequests {
		c.pause = later(c.pause, now.Add(shortPause))
	}
	for _, m := range c.meters {
		if left, ok := number(h, m.Left); !ok || left > 0 {
			continue
		}
		if reset, ok := m.reset(h); ok {
			c.pause = later(c.pause, now.Add(min(reset.Sub(toolTime(now, h)), m.Per)))
		}
	}
	return c.pause
}

// reset gives the time, by the tool's clock, at which it says that it begins again.
func (l Limit) reset(h http.Header) (time.Time, bool) {
	n, ok := number(h, l.Reset)
	if l.Milliseconds {
		return time.UnixMilli(n), ok
	}
	return time.Unix(n, 0), ok
}

func number(h http.Header, name string) (int64, bool) {
	if name == "" {
		return 0, false
	}
	n, err := strconv.ParseInt(h.Get(name), 10, 64)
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
