package people

import (
	"testing"
	"time"
)

func TestTheSystemClock(t *testing.T) {
	var clock Clock = SystemClock{}
	if _, err := newSteady(clock).now(); err != nil {
		t.Error(err)
	}
	before, rang := clock.Elapsed(), make(chan struct{})
	clock.AfterFunc(time.Hour, func() { t.Error("it was stopped") })()
	clock.AfterFunc(time.Millisecond, func() { close(rang) })
	select {
	case <-rang:
	case <-time.After(10 * time.Second):
		t.Fatal("the timer does not ring")
	}
	if clock.Elapsed()-before < time.Millisecond {
		t.Error("nothing has elapsed")
	}
}
