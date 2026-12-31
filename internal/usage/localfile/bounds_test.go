package localfile

import (
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/usage"
	"github.com/arafathusayn/herdsman/internal/usage/tools"
)

// A change that is not stored would be undone by a start, so nothing goes out after it.
func TestAChangeThatIsNotStoredHoldsTheReports(t *testing.T) {
	r := newRig(t, "claude")
	full := errors.New("the disk is full")
	r.must(r.delta(40, r.now, r.now.Add(time.Second)))
	now := r.rules
	now.Others = []string{"claude:another-account"}
	r.fail["save"] = full
	for range 2 { // The daemon asks again with the same settings.
		if err := r.tracker.Use(now); !errors.Is(err, full) || !r.tracker.Held() {
			t.Errorf("%v, held: %v", err, r.tracker.Held())
		}
	}
	r.pass(time.Minute)
	if r.delta(2, r.now.Add(-time.Second), r.now) == nil || r.tracker.Drain() == nil || r.tracker.Flush() == nil {
		t.Error("no error")
	}
	r.want("meanwhile", total{40, true})
	delete(r.fail, "save")
	r.must(r.tracker.Flush())
	r.want("once it is stored", total{42, true})
	if r.tracker.Held() {
		t.Error("still held")
	}
}

// A report that did not fit the settings in between is not let out by those of before.
func TestEachChangeThatIsNotStoredIsOwed(t *testing.T) {
	r := newRig(t, "claude")
	busy := errors.New("the disk is full")
	r.fail["deliver"] = busy
	_ = r.delta(40, r.now, r.now.Add(time.Second))
	r.tracker.End(r.session)
	r.fail["save"] = busy
	before, now := r.rules, r.rules
	now.Others = []string{"claude:my-own-account"}
	if r.tracker.Use(now) == nil || r.tracker.Use(before) == nil {
		t.Fatal("no error")
	}
	clear(r.fail)
	r.must(r.tracker.Flush())
	r.want("then", total{0, true})
	r.waits("then", 0)
}

func (r *rig) starts(from, to int) {
	r.t.Helper()
	by, err := r.box.Binding(r.rules, "codex")
	r.must(err)
	for n := from; n < to; n++ {
		r.must(keep(r.file.Of(org), nil, usage.Handover{Service: "codex", Binding: by, Events: []usage.Event{{ID: fmt.Sprint(n), Name: usage.EventActive, To: r.rules.Endpoints}}}))
	}
}

// The reports that were written longest ago go first, and the file remembers that.
func TestTooManyPendingReports(t *testing.T) {
	r := newRig(t, "codex")
	r.file.rows = 3
	r.starts(0, 3)
	if since, err := r.file.Of(org).Lost(); !since.IsZero() || err != nil {
		t.Errorf("lost since %v, %v", since, err)
	}
	r.starts(0, 1) // It is written again.
	r.starts(3, 5)
	held, _, err := r.file.Of(org).Pending(0, 10)
	r.must(err)
	var ids []string
	for _, h := range held {
		ids = append(ids, h.Events[0].ID)
	}
	if !slices.Equal(ids, []string{"0", "3", "4"}) {
		t.Errorf("%v wait", ids)
	}
	if since, err := r.file.Of(org).Lost(); time.Since(since) > time.Hour || err != nil {
		t.Errorf("lost since %v, %v", since, err)
	}
	if since, err := r.file.Of("other").Lost(); !since.IsZero() || err != nil {
		t.Errorf("another organisation: %v, %v", since, err)
	}
}

// slowOutbox counts what it gets.
type slowOutbox struct {
	usage.Outbox
	n     atomic.Int64
	first func()
}

func (s *slowOutbox) Deliver(rules usage.Rules, h usage.Handover) (bool, error) {
	if s.n.Add(1) == 1 {
		s.first()
	}
	return s.Outbox.Deliver(rules, h)
}

func TestADrainLetsOthersIn(t *testing.T) {
	r := newRig(t, "codex")
	r.starts(0, 35)
	seen := make(chan int64, 1)
	slow := &slowOutbox{Outbox: r.box}
	tracker := usage.New(slow, r.file.Of(org), tools.All(), r.rules, func() time.Time { return r.now })
	slow.first = func() {
		go func() { tracker.Reports("codex"); seen <- slow.n.Load() }()
		time.Sleep(50 * time.Millisecond) // It waits by then.
	}
	r.must(tracker.Drain())
	if n := <-seen; n > 20 {
		t.Errorf("it waited for %d reports", n)
	}
	r.waits("after the drain", 0)
	if slow.n.Load() != 35 {
		t.Errorf("%d reports", slow.n.Load())
	}
}

// slowly makes each report take a while.
type slowly struct{ usage.Outbox }

func (s slowly) Deliver(rules usage.Rules, h usage.Handover) (bool, error) {
	time.Sleep(100 * time.Millisecond)
	return s.Outbox.Deliver(rules, h)
}

// ticking is a clock that each step of the outbox moves on.
type ticking struct {
	usage.Outbox
	now  time.Time
	step time.Duration
	n    int
}

func (c *ticking) Deliver(rules usage.Rules, h usage.Handover) (bool, error) {
	c.n++
	c.now = c.now.Add(c.step)
	return c.Outbox.Deliver(rules, h)
}

// Sessions and stored reports take turns, and nothing begins at the end of the time.
func TestAFlushSharesItsTime(t *testing.T) {
	r := newRig(t, "codex")
	r.starts(0, 60)
	ticks := &ticking{Outbox: r.box}
	r.tracker = usage.New(ticks, r.file.Of(org), tools.All(), r.rules, func() time.Time { return r.now })
	var group usage.Group
	group.Clock = func() time.Time { return ticks.now }
	group.Put(org, r.tracker)
	for range 30 {
		secret, err := r.tracker.Reserve("codex")
		r.must(err)
		r.session = usage.KeyOf(secret)
		r.must(r.tracker.Confirm(r.session, r.now))
		r.refuse("INSERT", true)
		if r.total(5) == nil {
			t.Fatal("no error")
		}
		r.refuse("INSERT", false)
	}
	before := pendingStarts(r)
	ticks.n, ticks.step = 0, 100*time.Millisecond
	r.must(group.Flush())
	if sessions := ticks.n - (before - pendingStarts(r)); ticks.n != 20 || sessions != 10 {
		t.Errorf("%d steps, %d of them for sessions", ticks.n, sessions)
	}
}

// pendingStarts counts the reports of starts that wait.
func pendingStarts(r *rig) (n int) {
	rows, _, err := r.file.Of(org).Pending(0, 1000)
	r.must(err)
	for _, h := range rows {
		if h.Events[0].Name == usage.EventActive {
			n++
		}
	}
	return n
}

// The daemon has other work at each heartbeat.
func TestAFlushEndsAlsoWhenTheOutboxIsSlow(t *testing.T) {
	r := newRig(t, "codex")
	r.starts(0, 60)
	tracker := usage.New(slowly{r.box}, r.file.Of(org), tools.All(), r.rules, func() time.Time { return r.now })
	begun := time.Now()
	r.must(tracker.Flush())
	if took := time.Since(begun); took > 4*time.Second {
		t.Errorf("it took %v", took)
	}
	if rows, _, err := r.file.Of(org).Pending(0, 100); err != nil || len(rows) == 0 || len(rows) == 60 {
		t.Errorf("%d reports are left, %v", len(rows), err)
	}
}

// The visits of sessions count too, and what is stored does not wait for all of them.
func TestAFlushVisitsSomeOfTheSessions(t *testing.T) {
	for _, over := range []bool{false, true} {
		t.Run(fmt.Sprintf("over: %v", over), func(t *testing.T) {
			r := newRig(t, "codex")
			ids := []usage.SessionKey{r.session}
			for range 119 {
				secret, err := r.tracker.Reserve("codex")
				r.must(err)
				ids = append(ids, usage.KeyOf(secret))
				r.must(r.tracker.Confirm(ids[len(ids)-1], r.now))
			}
			r.fail["save"] = errFull
			for _, id := range ids {
				if r.session = id; r.total(5) == nil {
					t.Fatal("no error")
				}
				if over {
					r.tracker.End(id)
				}
			}
			delete(r.fail, "save")
			r.starts(0, 60)
			clear(r.did)
			r.tracker.Clock = func() time.Time { return r.now } // It stands still, so only the count ends it.
			r.must(r.tracker.Flush())
			if n := r.did["save"]; n != 50 {
				t.Errorf("one flush visited %d sessions", n)
			}
			r.waits("after one", 10)
			for range 2 {
				r.must(r.tracker.Flush())
			}
			r.waits("after three", 0)
			if r.tracker.Held() {
				t.Error("still held")
			}
		})
	}
}
