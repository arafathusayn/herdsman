//go:build darwin && cgo

package sys

import (
	"errors"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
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

func TestDarwinRusageErrorMapping(t *testing.T) {
	if err := rusageError(unix.ESRCH, 42); !errors.Is(err, ErrNoProcess) {
		t.Errorf("rusageError(ESRCH) = %v; want ErrNoProcess", err)
	}
	if err := rusageError(syscall.EPERM, 42); err == nil || errors.Is(err, ErrNoProcess) {
		t.Errorf("rusageError(EPERM) = %v; want generic error", err)
	}
}

func TestDarwinPIDInfoError(t *testing.T) {
	if err := pidInfoError(0, nil); err != nil {
		t.Errorf("zero without errno = %v; want nil (zero descriptors)", err)
	}
	if err := pidInfoError(0, unix.ESRCH); err == nil {
		t.Errorf("zero with errno = nil; want error")
	}
	if err := pidInfoError(-1, nil); err == nil {
		t.Errorf("negative result = nil; want error")
	}
	if err := pidInfoError(12, syscall.EPERM); err != nil {
		t.Errorf("positive result with stale errno = %v; want nil", err)
	}
}
