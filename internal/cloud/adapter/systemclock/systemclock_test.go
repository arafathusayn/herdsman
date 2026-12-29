package systemclock

import (
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/people"
	"github.com/arafathusayn/herdsman/internal/cloud/people/memory"
	"github.com/arafathusayn/herdsman/internal/cloud/people/peopletest"
)

func TestClock(t *testing.T) {
	clock, err := New()
	if err != nil {
		t.Fatal(err)
	}
	o := peopletest.NewWorld(t, peopletest.OnMemory(memory.New())).Options()
	o.Time = people.StartTime(clock)
	s, err := people.New(o)
	if err != nil {
		t.Fatal(err)
	}
	before, rang := clock.Elapsed(), make(chan struct{})
	clock.AfterFunc(50*time.Millisecond, func() { t.Error("it was stopped") })()
	clock.AfterFunc(100*time.Millisecond, func() { close(rang) })
	select {
	case <-rang:
	case <-time.After(10 * time.Second):
		t.Fatal("the timer does not ring")
	}
	if clock.Elapsed()-before < 90*time.Millisecond {
		t.Error("nothing has elapsed")
	}
	if _, err := s.Challenge(); err != nil {
		t.Error("the rules do not take this clock:", err)
	}
}
