//go:build linux

package sys

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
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
	if got.PPID != 456 || got.UTicks != 100 || got.STicks != 50 || got.CuTicks != 10 || got.CsTicks != 20 {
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

func fakeStat(pid, ppid int, overrides map[int]string) []byte {
	fields := make([]string, 20)
	for i := range fields {
		fields[i] = "0"
	}
	fields[0] = "S"
	fields[1] = strconv.Itoa(ppid)
	fields[11] = "10"
	fields[19] = "1000"
	for i, v := range overrides {
		fields[i] = v
	}
	return []byte(fmt.Sprintf("%d (p%d) %s\n", pid, pid, strings.Join(fields, " ")))
}

func writeFake(t *testing.T, root string, pid int, name string, data []byte) {
	t.Helper()
	dir := filepath.Join(root, strconv.Itoa(pid))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func fakeStatus(rss, peak, anon int64) []byte {
	return []byte(fmt.Sprintf("Name:\tp\nVmRSS:\t%d kB\nVmHWM:\t%d kB\nRssAnon:\t%d kB\n", rss, peak, anon))
}

func fakeFDs(t *testing.T, root string, pid, n int) {
	t.Helper()
	dir := filepath.Join(root, strconv.Itoa(pid), "fd")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < n; i++ {
		if err := os.WriteFile(filepath.Join(dir, strconv.Itoa(i)), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestTreeFromProcFake(t *testing.T) {
	root := t.TempDir()
	writeFake(t, root, 100, "stat", fakeStat(100, 1, map[int]string{11: "10", 12: "2", 13: "3", 14: "4"}))
	writeFake(t, root, 100, "status", fakeStatus(100, 200, 50))
	fakeFDs(t, root, 100, 2)

	writeFake(t, root, 200, "stat", fakeStat(200, 100, map[int]string{11: "20", 12: "1"}))
	writeFake(t, root, 200, "status", fakeStatus(300, 400, 150))
	fakeFDs(t, root, 200, 1)

	writeFake(t, root, 201, "stat", fakeStat(201, 100, map[int]string{11: "5", 12: "0"}))

	writeFake(t, root, 202, "stat", fakeStat(202, 200, map[int]string{11: "7", 12: "0"}))
	writeFake(t, root, 202, "status", fakeStatus(500, 600, 250))
	fakeFDs(t, root, 202, 2)

	writeFake(t, root, 203, "stat", fakeStat(203, 100, map[int]string{11: "11", 12: "0"}))
	writeFake(t, root, 203, "status", fakeStatus(700, 800, 350))
	if err := os.WriteFile(filepath.Join(root, "203", "fd"), []byte("not a dir"), 0o644); err != nil {
		t.Fatal(err)
	}

	got, err := treeFromProc(root, 100, 100)
	if err != nil {
		t.Fatal(err)
	}
	if got.CPU != 630*time.Millisecond {
		t.Errorf("cpu = %v; want 630ms (own + reaped + child + grandchild + exited)", got.CPU)
	}
	if got.Children != 4 {
		t.Errorf("children = %d; want 4", got.Children)
	}
	if got.RSSBytes != 1600*1024 || got.PeakRSSBytes != 2000*1024 || got.PrivateBytes != 800*1024 {
		t.Errorf("memory = %d/%d/%d; want 1600/2000/800 kB (203 keeps memory despite fd error)",
			got.RSSBytes, got.PeakRSSBytes, got.PrivateBytes)
	}
	if got.FDs != 5 {
		t.Errorf("fds = %d; want 5", got.FDs)
	}
}

func TestTreeFromProcErrors(t *testing.T) {
	if _, err := treeFromProc(t.TempDir(), 999, 100); err == nil {
		t.Error("missing root stat accepted")
	}
	root := t.TempDir()
	writeFake(t, root, 100, "stat", fakeStat(100, 1, nil))
	if _, err := treeFromProc(root, 100, 100); err == nil {
		t.Error("missing root status accepted")
	}
	writeFake(t, root, 100, "status", fakeStatus(100, 200, 50))
	if _, err := treeFromProc(root, 100, 100); err == nil {
		t.Error("missing root fd dir accepted")
	}
	fakeFDs(t, root, 100, 1)
	// A child directory with no stat, a child with no status, and a child
	// with no fd dir: each is skipped without failing the tree.
	if err := os.Mkdir(filepath.Join(root, "201"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFake(t, root, 202, "stat", fakeStat(202, 100, map[int]string{11: "5", 12: "0"}))
	writeFake(t, root, 203, "stat", fakeStat(203, 100, map[int]string{11: "7", 12: "0"}))
	writeFake(t, root, 203, "status", fakeStatus(300, 400, 150))
	got, err := treeFromProc(root, 100, 100)
	if err != nil {
		t.Fatal(err)
	}
	if got.Children != 2 || got.RSSBytes != 400*1024 || got.FDs != 1 {
		t.Errorf("tree = children %d rss %d fds %d; want 2/400kB/1", got.Children, got.RSSBytes, got.FDs)
	}
	if runtime.GOOS == "linux" && os.Geteuid() != 0 {
		unreadable := t.TempDir()
		writeFake(t, unreadable, 100, "stat", fakeStat(100, 1, nil))
		if err := os.Chmod(unreadable, 0o111); err != nil {
			t.Fatal(err)
		}
		defer os.Chmod(unreadable, 0o755)
		if _, err := treeFromProc(unreadable, 100, 100); err == nil {
			t.Error("unreadable /proc accepted")
		}
	}
}

func TestParseProcStatErrors(t *testing.T) {
	if _, err := parseProcStat([]byte("no command name\n")); err == nil {
		t.Error("missing ')' accepted")
	}
	if _, err := parseProcStat([]byte("1 (p) S 1 2\n")); err == nil {
		t.Error("short stat accepted")
	}
	for _, idx := range []int{1, 11, 12, 13, 14} {
		bad := fakeStat(1, 2, map[int]string{idx: "x"})
		if _, err := parseProcStat(bad); err == nil {
			t.Errorf("bad field %d accepted: %s", idx, bad)
		}
	}
}

// The parent's number is an int, which is shorter on a 32-bit system. One that does not fit
// is an error, and never the number of another process.
func TestParseProcStatParent(t *testing.T) {
	for text, want := range map[string]int{"0": 0, "1": 1, strconv.Itoa(math.MaxInt): math.MaxInt} {
		if st, err := parseProcStat(fakeStat(1, 2, map[int]string{1: text})); err != nil || st.PPID != want {
			t.Errorf("the parent %s is %d, %v", text, st.PPID, err)
		}
	}
	beyond := strconv.FormatUint(uint64(math.MaxInt)+1, 10)
	if st, err := parseProcStat(fakeStat(1, 2, map[int]string{1: beyond})); err == nil {
		t.Errorf("the parent %s is taken as %d", beyond, st.PPID)
	}
}

func TestParseProcStatusEdges(t *testing.T) {
	if _, err := parseProcStatus([]byte("Name:\tp\n")); err == nil {
		t.Error("status without memory fields accepted")
	}
	got, err := parseProcStatus([]byte("Name:\tp\nsingle\nVmRSS:\tnotanumber\nVmHWM:\t5 kB\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got.RSSBytes != 0 || got.PeakRSSBytes != 5*1024 {
		t.Errorf("status = %+v; want peak 5kB and rss 0", got)
	}
}

func TestCountFDReadError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if n, err := countFDEntries(f, -1); err == nil {
		t.Errorf("countFDEntries on a regular file = %d, nil; want error", n)
	}
	if _, err := countFDs(filepath.Dir(filepath.Dir(path)), 999); err == nil {
		t.Error("countFDs on missing fd dir succeeded")
	}
}

func TestClockTicksAuxvEdges(t *testing.T) {
	if _, ok := parseAuxvClockTicks(nil, 2); ok {
		t.Error("invalid word size accepted")
	}
	aux4 := make([]byte, 0, 16)
	aux4 = binary.NativeEndian.AppendUint32(aux4, 17)
	aux4 = binary.NativeEndian.AppendUint32(aux4, 100)
	if got, ok := parseAuxvClockTicks(aux4, 4); !ok || got != 100 {
		t.Errorf("4-byte auxv = %d, %v; want 100, true", got, ok)
	}
	null := make([]byte, 16)
	if _, ok := parseAuxvClockTicks(null, 8); ok {
		t.Error("AT_NULL auxv accepted")
	}
	if got := ticksToDuration(100, 0); got != time.Second {
		t.Errorf("ticksToDuration hz=0 = %v; want 1s", got)
	}
}

func TestTreeZombieRootAndChild(t *testing.T) {
	root := t.TempDir()
	// Zombie root must return ErrNoProcess rather than a status parse error.
	writeFake(t, root, 10, "stat", fakeStat(10, 1, map[int]string{0: "Z"}))
	writeFake(t, root, 10, "status", []byte("Name:\tzombie\nState:\tZ (zombie)\n"))
	if _, err := treeFromProc(root, 10, 100); !errors.Is(err, ErrNoProcess) {
		t.Fatalf("zombie root err = %v; want ErrNoProcess", err)
	}

	// Live root with one live child and one zombie child:
	// zombie child keeps its CPU ticks but is not counted in live Children.
	root2 := t.TempDir()
	writeFake(t, root2, 10, "stat", fakeStat(10, 1, map[int]string{11: "10"}))
	writeFake(t, root2, 10, "status", fakeStatus(100, 100, 40))
	fakeFDs(t, root2, 10, 2)
	writeFake(t, root2, 20, "stat", fakeStat(20, 10, map[int]string{11: "20"}))
	writeFake(t, root2, 20, "status", fakeStatus(50, 50, 20))
	fakeFDs(t, root2, 20, 1)
	writeFake(t, root2, 30, "stat", fakeStat(30, 10, map[int]string{0: "Z", 11: "30"}))
	writeFake(t, root2, 30, "status", []byte("Name:\tdead\nState:\tZ (zombie)\n"))
	got, err := treeFromProc(root2, 10, 100)
	if err != nil {
		t.Fatalf("treeFromProc with zombie child: %v", err)
	}
	if got.Children != 1 {
		t.Errorf("Children = %d; want 1 (exclude zombie child)", got.Children)
	}
	if got.CPU != 600*time.Millisecond {
		t.Errorf("CPU = %v; want 600ms (root + live child + zombie child)", got.CPU)
	}
	if got.RSSBytes != 150*1024 || got.FDs != 3 {
		t.Errorf("RSS=%d FDs=%d; want 153600, 3", got.RSSBytes, got.FDs)
	}
}

func TestTreeRejectsNonPositivePID(t *testing.T) {
	pids := []int{0, -1}
	if strconv.IntSize == 64 {
		pids = append(pids, 1<<32+os.Getpid())
	}
	for _, pid := range pids {
		err := func() error { _, err := Tree(pid); return err }()
		if !errors.Is(err, ErrNoProcess) {
			t.Errorf("Tree(%d) error = %v; want ErrNoProcess", pid, err)
		}
		if !strings.Contains(err.Error(), "pid") {
			t.Errorf("Tree(%d) error = %v; want pid in message", pid, err)
		}
	}
}

func TestRusageCPUUnits(t *testing.T) {
	got := rusageCPU(&unix.Rusage{
		Utime: unix.Timeval{Sec: 2, Usec: 500000},
		Stime: unix.Timeval{Sec: 3, Usec: 250000},
	})
	if got != 5*time.Second+750*time.Millisecond {
		t.Errorf("rusageCPU = %v; want 5.75s", got)
	}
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
		if delta := after.CPU - before.CPU; delta >= 10*time.Millisecond {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("Self CPU delta after 5s = %v; want >= 10ms", after.CPU-before.CPU)
		}
	}
}
