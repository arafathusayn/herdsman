//go:build darwin && cgo

package sys

import (
	"bufio"
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestSampleSelfDarwin(t *testing.T) {
	s, err := Self()
	if err != nil {
		t.Fatalf("Self: %v", err)
	}
	if s.At.IsZero() {
		t.Error("At is zero")
	}
	if s.PeakRSSBytes <= 0 || s.RSSBytes <= 0 {
		t.Errorf("RSS bytes = %d, peak = %d; want both > 0", s.RSSBytes, s.PeakRSSBytes)
	}
	if s.PrivateBytes <= 0 {
		t.Errorf("private bytes = %d; want > 0", s.PrivateBytes)
	}
	if s.FDs <= 0 {
		t.Errorf("fds = %d; want > 0", s.FDs)
	}
	if s.CPU < 0 {
		t.Errorf("cpu = %v; want >= 0", s.CPU)
	}
	if s.Children != 0 {
		t.Errorf("children = %d; want 0 for Self", s.Children)
	}
}

func TestSampleTreeIncludesChildDarwin(t *testing.T) {
	cmd := exec.Command("/bin/sh", "-c", "exec 9</dev/null; echo ready; sleep 30")
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil || strings.TrimSpace(line) != "ready" {
		t.Fatalf("child readiness: %q, %v", line, err)
	}
	self, err := Self()
	if err != nil {
		t.Fatal(err)
	}
	tree, err := Tree(os.Getpid())
	if err != nil {
		t.Fatalf("Tree: %v", err)
	}
	if tree.Children < 1 {
		t.Fatalf("children = %d; want >= 1", tree.Children)
	}
	if tree.FDs < self.FDs+1 {
		t.Errorf("tree fds = %d, self fds = %d; want child extra fd counted", tree.FDs, self.FDs)
	}
	if tree.RSSBytes < self.RSSBytes {
		t.Errorf("tree rss = %d < self rss = %d", tree.RSSBytes, self.RSSBytes)
	}
	if tree.CPU < 0 {
		t.Errorf("tree cpu = %v; want >= 0", tree.CPU)
	}
}

func TestTreeRejectsInvalidPIDDarwin(t *testing.T) {
	pids := []int{0, -1}
	if strconv.IntSize == 64 {
		pids = append(pids, 1<<32+os.Getpid())
	}
	for _, pid := range pids {
		if _, err := Tree(pid); !errors.Is(err, ErrNoProcess) {
			t.Errorf("Tree(%d) error = %v; want ErrNoProcess", pid, err)
		}
	}
}

func TestSelfCPUAdvancesDarwin(t *testing.T) {
	before, err := Self()
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		after, err := Self()
		if err != nil {
			t.Fatal(err)
		}
		if after.CPU-before.CPU >= 10*time.Millisecond {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("Self CPU delta after 5s = %v; want >= 10ms", after.CPU-before.CPU)
		}
	}
}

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
