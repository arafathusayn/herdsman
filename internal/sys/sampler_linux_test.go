//go:build linux

package sys

import (
	"bufio"
	"encoding/binary"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestSampleSelfLinux(t *testing.T) {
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
	if s.PeakRSSBytes < s.RSSBytes {
		t.Errorf("peak %d < rss %d", s.PeakRSSBytes, s.RSSBytes)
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

func TestSampleTreeIncludesChild(t *testing.T) {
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
	if tree.PrivateBytes < self.PrivateBytes {
		t.Errorf("tree private = %d < self private = %d", tree.PrivateBytes, self.PrivateBytes)
	}
	if tree.CPU < 0 {
		t.Errorf("tree cpu = %v; want >= 0", tree.CPU)
	}
}

func TestProcFDCountSelfVsOther(t *testing.T) {
	f, err := os.Open("/proc/self/fd")
	if err != nil {
		t.Fatal(err)
	}
	names, err := f.Readdirnames(-1)
	fd := int(f.Fd())
	_ = f.Close()
	if err != nil {
		t.Fatal(err)
	}
	raw := len(names)
	found := false
	for _, name := range names {
		if name == strconv.Itoa(fd) {
			found = true
		}
	}
	if !found {
		t.Fatalf("directory fd %d not among /proc/self/fd entries", fd)
	}

	selfFile, err := os.Open("/proc/self/fd")
	if err != nil {
		t.Fatal(err)
	}
	selfCount, err := countFDEntries(selfFile, int(selfFile.Fd()))
	_ = selfFile.Close()
	if err != nil {
		t.Fatal(err)
	}
	if selfCount != raw-1 {
		t.Errorf("self count = %d; want %d (raw %d minus own dirfd)", selfCount, raw-1, raw)
	}

	otherFile, err := os.Open("/proc/self/fd")
	if err != nil {
		t.Fatal(err)
	}
	otherCount, err := countFDEntries(otherFile, -1)
	_ = otherFile.Close()
	if err != nil {
		t.Fatal(err)
	}
	if otherCount != raw {
		t.Errorf("external count = %d; want %d (no dirfd subtraction)", otherCount, raw)
	}
}

func TestClockTicksAuxv(t *testing.T) {
	auxv := make([]byte, 0, 32)
	auxv = binary.NativeEndian.AppendUint64(auxv, 6) // AT_PAGESZ, ignored
	auxv = binary.NativeEndian.AppendUint64(auxv, 4096)
	auxv = binary.NativeEndian.AppendUint64(auxv, 17) // AT_CLKTCK
	auxv = binary.NativeEndian.AppendUint64(auxv, 250)
	auxv = binary.NativeEndian.AppendUint64(auxv, 0)
	auxv = binary.NativeEndian.AppendUint64(auxv, 0)
	if got, ok := parseAuxvClockTicks(auxv, 8); !ok || got != 250 {
		t.Errorf("parseAuxvClockTicks = %d, %v; want 250, true", got, ok)
	}
	if got, ok := parseAuxvClockTicks(nil, 8); ok || got != 0 {
		t.Errorf("empty auxv = %d, %v; want 0, false", got, ok)
	}
	zero := binary.NativeEndian.AppendUint64(nil, 17)
	zero = binary.NativeEndian.AppendUint64(zero, 0)
	if _, ok := parseAuxvClockTicks(zero, 8); ok {
		t.Error("zero AT_CLKTCK accepted")
	}
	if got := clockTicksFromAuxv(nil, 8); got != 100 {
		t.Errorf("fallback = %d; want 100", got)
	}
	if got := clockTicksFromAuxv(auxv, 8); got != 250 {
		t.Errorf("clockTicksFromAuxv = %d; want 250", got)
	}
}

func TestProcParsingUnits(t *testing.T) {
	stat := []byte("123 (weird (name) with spaces) S 456 789 0 0 0 0 0 0 0 0 100 50 10 20 0 0 0 0 999 0 0\n")
	got, err := parseProcStat(stat)
	if err != nil {
		t.Fatalf("parseProcStat: %v", err)
	}
	if got.PPID != 456 || got.UTicks != 100 || got.STicks != 50 || got.CuTicks != 10 || got.CsTicks != 20 || got.Start != 999 {
		t.Errorf("parseProcStat = %+v", got)
	}
	if d := ticksToDuration(got.UTicks+got.STicks+got.CuTicks+got.CsTicks, 100); d != 1800*time.Millisecond {
		t.Errorf("ticksToDuration = %v; want 1.8s", d)
	}
	status := []byte("Name:\ttest\nVmRSS:\t   1234 kB\nVmHWM:\t   2345 kB\nRssAnon:\t    345 kB\n")
	usage, err := parseProcStatus(status)
	if err != nil {
		t.Fatalf("parseProcStatus: %v", err)
	}
	if usage.RSSBytes != 1234*1024 || usage.PeakRSSBytes != 2345*1024 || usage.PrivateBytes != 345*1024 {
		t.Errorf("parseProcStatus = %+v", usage)
	}
}
