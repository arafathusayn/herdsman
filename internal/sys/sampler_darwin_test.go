//go:build darwin && cgo

package sys

import (
	"testing"
	"time"
)

func TestDarwinScaleAndChildren(t *testing.T) {
	if got := cpuTicks(1, 2, 3, 4); got != 10 {
		t.Errorf("cpuTicks = %d; want 10 including exited children", got)
	}
	got, err := scaleTicks(3, 125, 3)
	if err != nil || got != 125*time.Nanosecond {
		t.Errorf("scaleTicks(3,125,3) = %v, %v; want 125ns", got, err)
	}
	got, err = scaleTicks(1<<40, 1, 1)
	if err != nil || got != time.Duration(1<<40) {
		t.Errorf("scaleTicks(2^40,1,1) = %v, %v", got, err)
	}
	if _, err := scaleTicks(^uint64(0), 125, 3); err == nil {
		t.Error("scaleTicks overflow accepted")
	}
	if _, err := scaleTicks(1, 1, 0); err == nil {
		t.Error("scaleTicks zero denom accepted")
	}

	calls := 0
	gotPIDs, err := readChildPIDs(10, func(pid int, buf []int32) (int, error) {
		calls++
		if calls == 1 {
			for i := range buf {
				buf[i] = int32(100 + i)
			}
			return len(buf), nil // fills the buffer: retry larger
		}
		if len(buf) < 128 {
			t.Fatalf("retry buffer has %d pids; want doubled capacity", len(buf))
		}
		buf[0], buf[1] = 5, 6
		return 2, nil
	})
	if err != nil {
		t.Fatalf("readChildPIDs: %v", err)
	}
	if calls != 2 {
		t.Errorf("calls = %d; want 2", calls)
	}
	if len(gotPIDs) != 2 || gotPIDs[0] != 5 || gotPIDs[1] != 6 {
		t.Errorf("pids = %v; want [5 6]", gotPIDs)
	}
}
