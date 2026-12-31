package localfile

import (
	"errors"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/usage"
	"github.com/arafathusayn/herdsman/internal/usage/tools"
	"github.com/arafathusayn/herdsman/internal/usage/usagetest"
)

var errFull = errors.New("the disk is full")

// waiting has 100 that could not be written, and then a change of the settings that can.
func waiting(t *testing.T) *rig {
	r := newRig(t, "codex")
	r.fail["save"] = errFull
	if r.total(100) == nil {
		t.Fatal("no error")
	}
	delete(r.fail, "save")
	r.pass(2 * time.Hour)
	other := r.rules
	other.Others = []string{"claude:another-account"}
	r.must(r.use(other))
	r.waits("after the change", 1)
	return r
}

// A state without its report would say that the numbers in it are reported.
func TestAChangeOfTheSettingsLosesNoReport(t *testing.T) {
	r := waiting(t)
	r.must(r.restart())
	r.want("after the start", total{100, true})
	r.must(r.total(130))
	r.want("in the morning", total{130, false})

	r = waiting(t)
	r.fail["binding"] = errFull
	r.tracker.End(r.session)
	delete(r.fail, "binding")
	r.must(r.tracker.Flush())
	r.want("after the end", total{100, true})
}

// Nobody knew whether the numbers count, and no later report of the session can say so.
func TestNumbersThatNobodyCanCountLeaveANote(t *testing.T) {
	r := newRig(t, "codex")
	r.fail["binding"] = errFull
	if r.total(100) == nil || r.foundLoss() {
		t.Fatal("no error, or a note that could not be written")
	}
	delete(r.fail, "binding")
	r.fail["save"] = errFull
	r.tracker.End(r.session)
	delete(r.fail, "save")
	r.must(r.tracker.Flush())
	if !r.foundLoss() {
		t.Error("no note")
	}
	r.must(r.tracker.Flush())
	if r.foundLoss() {
		t.Error("another note")
	}
}

func TestARestoredSessionTakesEveryMessage(t *testing.T) {
	r := newRig(t, "claude")
	r.must(r.restart())
	r.must(r.tracker.Line(r.session, usagetest.ClaudeLine("the-conversation", 10, r.now.Add(time.Hour))))
	r.pass(time.Second)
	r.must(r.tracker.Metrics(r.session, usagetest.Claude(usagetest.Point{Session: "the-conversation", Account: "the-company", Kind: "input", Count: 1, Start: r.now.Add(-time.Second), End: r.now})))
	if events, err := store.LatestUsageEvents(r.account, org, 10); err != nil || len(events) != 2 {
		t.Errorf("%d events, %v; want the start and the limit", len(events), err)
	}
}

// Only the key of such a session is known, and that must not replace the real one.
func TestADeletionIsNoState(t *testing.T) {
	r := newRig(t, "claude")
	r.open()
	r.fail["end"] = errFull
	r.tracker.End(r.session)
	other := r.rules
	other.Others = []string{"claude:another-account"}
	r.must(r.use(other))
	if state, found, err := r.file.Of(org).Load(r.session); !found || err != nil || state.Service != "claude" {
		t.Errorf("found: %v, %v, service %q", found, err, state.Service)
	}
	delete(r.fail, "end")
	r.must(r.tracker.Flush())
	if _, found, err := r.file.Of(org).Load(r.session); found || err != nil {
		t.Errorf("found: %v, %v", found, err)
	}
}

// What was queued long ago has to fit the settings in between, also when they could not be
// stored and are those of before again.
func TestAnExclusionInBetweenReachesTheQueue(t *testing.T) {
	for _, failing := range []string{"save", "queue"} {
		t.Run(failing, func(t *testing.T) {
			r := newRig(t, "claude")
			r.must(r.delta(40, r.now, r.now.Add(time.Second)))
			r.want("before", total{40, true})
			before, now := r.rules, r.rules
			now.Others = []string{"claude:my-own-account"}
			r.fail[failing] = errFull
			if r.use(now) == nil || r.use(before) == nil {
				t.Fatal("no error")
			}
			delete(r.fail, failing)
			r.must(r.apply())
			r.want("then", total{0, true})
		})
	}
}

// The queue still follows the settings of before then, and a new report is not for them.
func TestAReportAfterAChangeThatFailedIsNotLost(t *testing.T) {
	r := newRig(t, "claude")
	r.must(r.delta(40, r.now, r.now.Add(time.Second)))
	before, now := r.rules, r.rules
	now.Endpoints = []string{"https://b.example"}
	r.fail["queue"] = errFull
	if r.use(now) == nil || r.use(before) == nil {
		t.Fatal("no error")
	}
	r.pass(time.Minute)
	_ = r.delta(7, r.now.Add(-time.Second), r.now)
	delete(r.fail, "queue")
	r.must(r.apply())
	r.must(r.tracker.Flush())
	r.want("then", total{47, true})
}

// Whoever changes the settings waits for a step of the flush, and not for all of it.
func TestAFlushLetsTheSettingsIn(t *testing.T) {
	r := newRig(t, "codex")
	r.starts(0, 135)
	slow := &slowOutbox{Outbox: r.box}
	var group usage.Group
	group.Clock = func() time.Time { return r.now } // It stands still, so only the count ends it.
	group.Put(org, usage.New(slow, r.file.Of(org), tools.All(), r.rules, func() time.Time { return r.now }))
	changed := make(chan int64, 1)
	slow.first = func() {
		go func() {
			if err := group.Use(map[string]usage.Rules{org: r.rules}); err != nil {
				t.Error(err)
			}
			changed <- slow.n.Load()
		}()
		time.Sleep(50 * time.Millisecond) // It waits by then.
	}
	r.must(group.Flush())
	if n := <-changed; n > 20 {
		t.Errorf("the change waited for %d reports", n)
	}
	if n := slow.n.Load(); n != 100 {
		t.Errorf("one flush handed over %d reports", n)
	}
	r.must(group.Flush())
	r.waits("after the next one", 0)
}
