package localfile

import (
	"fmt"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/usage"
)

// onestep gives a heartbeat time for one step that comes to the outbox. It returns how many
// reports that took since the last look.
func (r *rig) onestep() (handed func() int) {
	clock := r.now
	r.tracker.Clock = func() time.Time { return clock }
	r.see = func(usage.Event) { clock = clock.Add(2 * time.Second) }
	return func() int { defer func() { r.handed = nil }(); return len(r.handed) }
}

// The file gives its numbers again when it is empty.
func TestANewReportAfterTheFileWasEmpty(t *testing.T) {
	r := newRig(t, "codex")
	r.starts(0, 5)
	handed := r.onestep()
	for range 5 {
		r.must(r.tracker.Flush())
	}
	r.waits("after five", 0)
	r.starts(5, 7)
	handed()
	r.must(r.tracker.Flush())
	if n := handed(); n != 1 {
		t.Errorf("the next heartbeat handed over %d reports", n)
	}
	r.must(r.tracker.Flush())
	r.waits("after two more", 0)
}

// The memory has the report of a session that still has it too. It goes out twice, and
// counts once.
func TestAStoredReportBeforeItsSession(t *testing.T) {
	everyMemory(t, "codex", func(t *testing.T, r *rig) {
		r.must(r.total(5))
		r.fail["deliver"] = errFull
		if r.total(8) == nil {
			t.Fatal("no error")
		}
		handed := r.onestep()
		_ = r.tracker.Flush()
		clear(r.fail)
		r.waits("after the session failed", 1)
		handed()
		r.must(r.tracker.Flush())
		if n := handed(); n != 1 {
			t.Errorf("%d reports", n)
		}
		r.waits("after the stored one", 0)
		r.want("from the memory", total{8, true})
		r.must(r.tracker.Flush())
		if n := handed(); n != 1 {
			t.Errorf("%d reports of the session", n)
		}
		r.want("from the session too", total{8, true})
		r.must(r.tracker.Flush())
		if n := handed(); n != 0 {
			t.Errorf("%d reports after all", n)
		}
	})
}

// A doubt comes between two heartbeats, and the memory cannot follow it at once.
func TestADoubtBetweenTwoTurns(t *testing.T) {
	everyMemory(t, "claude", func(t *testing.T, r *rig) {
		r.fail["deliver"] = errFull
		r.named("y")
		_ = r.reads("x", 71)
		r.pass(time.Second)
		at := r.now
		_ = r.names("x", "the-company", at)
		r.waits("both", 2)
		delete(r.fail, "deliver")
		r.fail["save"] = errFull
		if r.names("x", "another", at) == nil {
			t.Error("no error")
		}
		r.handed = nil
		for range 3 {
			if r.tracker.Flush() == nil {
				t.Error("no error of the heartbeat")
			}
		}
		if len(r.handed) != 0 || !r.tracker.Held() {
			t.Errorf("%d reports before the memory has the doubt, held: %v", len(r.handed), r.tracker.Held())
		}
		r.free()
		for _, e := range r.handed {
			if e.Name == usage.EventLimit && fmt.Sprint(e.Attributes["limit.used_percent"]) != "64" {
				t.Errorf("%v goes out", e.Attributes)
			}
		}
		if got := r.percents(); len(got) != 1 || got[0] != 64 {
			t.Errorf("%v in the queue", got)
		}
	})
}
