package sys

import (
	"testing"
	"time"
)

func TestElapsedRunsForward(t *testing.T) {
	last, err := Elapsed()
	if err != nil || last <= 0 {
		t.Fatal(last, err)
	}
	first, begin := last, time.Now()
	for time.Since(begin) < 20*time.Millisecond {
		now, err := Elapsed()
		if err != nil || now < last {
			t.Fatalf("from %v to %v, %v", last, now, err)
		}
		last = now
	}
	// The machine can have paused this between the last reading and the end of the loop.
	if last, err = Elapsed(); err != nil {
		t.Fatal(err)
	}
	// It is as fast as Go's clock, or faster if the machine slept just now.
	if last-first < 15*time.Millisecond {
		t.Errorf("only %v in 20 ms", last-first)
	}
}
