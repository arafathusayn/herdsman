package sys

import (
	"errors"
	"fmt"
	"math"
	"syscall"
	"time"
)

// ErrUnsupported reports that operating system process sampling is not
// available in this build.
var ErrUnsupported = errors.New("sys: process sampling is unsupported on this platform")

// Sample is one measurement of a process tree. Sizes are bytes and CPU is
// nanoseconds so callers never convert units.
type Sample struct {
	At           time.Time
	CPU          time.Duration
	PeakRSSBytes int64
	RSSBytes     int64
	PrivateBytes int64
	FDs          int
	Children     int
}

// Tree measures pid and its live descendants in one /proc scan. CPU and
// memory are summed over the tree; Children is the number of live descendants.
// It does not guarantee a consistent snapshot: a descendant that exits during
// the scan can keep counted CPU while losing memory and descriptors, and a pid
// reused during the scan is not distinguished from the process first seen.
func Tree(pid int) (Sample, error) {
	if pid <= 0 || pid > math.MaxInt32 {
		return Sample{}, fmt.Errorf("pid %d: %w", pid, ErrNoProcess)
	}
	return tree(pid)
}

// Self measures the calling process, with CPU from getrusage(RUSAGE_SELF).
func Self() (Sample, error) {
	return self()
}

func treeFDContribution(fds int, err error, root bool) (int, error) {
	if err != nil {
		if root {
			return 0, err
		}
		return 0, nil
	}
	return fds, nil
}

func pidInfoError(retval int, errno error) error {
	if retval < 0 || (retval == 0 && errno != nil) {
		if errno != nil {
			return mapGone(errno, syscall.ESRCH)
		}
		return errors.New("proc_pidinfo failed")
	}
	return nil
}

func childPIDsError(pid int, errno error) error {
	if errno != nil {
		return fmt.Errorf("proc_listchildpids(%d) failed: %w", pid, mapGone(errno, syscall.ESRCH))
	}
	return fmt.Errorf("proc_listchildpids(%d) failed", pid)
}
