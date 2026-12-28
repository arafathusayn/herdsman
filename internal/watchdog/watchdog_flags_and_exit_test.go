package watchdog

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/limits"
	"github.com/arafathusayn/herdsman/internal/sys"
)

func TestFlagModesFreshHomeAndRefusal(t *testing.T) {
	home := t.TempDir()
	dir := ResolveDir(mapGetenv(map[string]string{"HOME": home}))
	path := filepath.Join(dir, "web-1.flag")
	if err := writeFlagFile(dir, path, map[string]string{"RSS": "watchdog web RSS 2B>1B"}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		p    string
		want os.FileMode
	}{
		{filepath.Join(home, ".herdsman-private"), 0o700},
		{dir, 0o700},
		{path, 0o600},
	} {
		st, err := os.Stat(c.p)
		if err != nil {
			t.Fatal(err)
		}
		if got := st.Mode().Perm(); got != c.want {
			t.Errorf("%s mode = %04o, want %04o", c.p, got, c.want)
		}
	}
	shared := filepath.Join(home, "shared")
	if err := os.Mkdir(shared, 0o777); err != nil {
		t.Fatal(err)
	}
	_ = os.Chmod(shared, 0o777)
	if err := writeFlagFile(shared, filepath.Join(shared, "web-2.flag"), map[string]string{"RSS": "watchdog web RSS 2B>1B"}); err == nil {
		t.Fatal("writeFlagFile accepted a group/other-writable folder")
	}
	if _, err := os.Stat(filepath.Join(shared, "web-2.flag")); !os.IsNotExist(err) {
		t.Fatalf("flag written in refused folder: %v", err)
	}
}

func TestReadFlagsRejectsUnsafeShapes(t *testing.T) {
	dir := t.TempDir()
	_ = os.Chmod(dir, 0o700)
	write := func(name, content string, mode os.FileMode) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), mode); err != nil {
			t.Fatal(err)
		}
	}
	write(fmt.Sprintf("ok-%d.flag", os.Getpid()), "watchdog web RSS 2B>1B\n", 0o600)
	write("ansi-1.flag", "watchdog web FDS 99>3 \x1b[31mRED\x07\n", 0o600)
	write("arrow-1.flag", "watchdog foo <-- bar\n", 0o600)
	write("oldshape-1.flag", "watchdog web RSS 2B>=1B\n", 0o600)
	target := filepath.Join(t.TempDir(), "secret")
	_ = os.WriteFile(target, []byte("watchdog fake RSS 2B>1B\n"), 0o600)
	if err := os.Symlink(target, filepath.Join(dir, "link-1.flag")); err != nil {
		t.Fatal(err)
	}
	big := append([]byte("watchdog big RSS 2B>1B\n"), bytes.Repeat([]byte("\n"), 65<<10)...)
	write("big-1.flag", string(big), 0o600)
	flags := ReadFlags(dir)
	for _, f := range flags {
		if strings.ContainsAny(f, "\x1b\x07<") || strings.Contains(f, "fake") || strings.Contains(f, "big") || strings.Contains(f, ">=") {
			t.Errorf("unsafe flag accepted: %q", f)
		}
	}
	if len(flags) != 1 || flags[0] != "watchdog web RSS 2B>1B" {
		t.Fatalf("ReadFlags = %q", flags)
	}
	// A group/other-writable folder yields nothing.
	bad := filepath.Join(t.TempDir(), "bad")
	_ = os.Mkdir(bad, 0o777)
	_ = os.Chmod(bad, 0o777)
	_ = os.WriteFile(filepath.Join(bad, "web-1.flag"), []byte("watchdog web RSS 2B>1B\n"), 0o600)
	if got := ReadFlags(bad); got != nil {
		t.Fatalf("ReadFlags on writable folder = %v", got)
	}
}

func TestFlagSecurityHardeningAndPIDAliveEPERM(t *testing.T) {
	// Symlinked flag folder must be rejected for read, write, clear, and Handle.Stop.
	realDir := filepath.Join(t.TempDir(), "real")
	if err := os.Mkdir(realDir, 0o700); err != nil {
		t.Fatal(err)
	}
	victim := filepath.Join(realDir, "victim-1.flag")
	if err := os.WriteFile(victim, []byte("watchdog web RSS 2B>1B\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	linkDir := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Fatal(err)
	}
	for _, candidate := range []string{linkDir, linkDir + "/", linkDir + "/."} {
		if err := flagDirOK(candidate); err == nil {
			t.Errorf("flagDirOK(%q) accepted symlinked folder", candidate)
		}
		if got := ReadFlags(candidate); got != nil {
			t.Errorf("ReadFlags(%q) followed symlinked folder: %v", candidate, got)
		}
		if err := writeFlagFile(candidate, filepath.Join(candidate, "web-2.flag"), map[string]string{"RSS": "watchdog web RSS 2B>1B"}); err == nil {
			t.Errorf("writeFlagFile(%q) wrote through symlinked folder", candidate)
		}
		if err := writeFlagFile(candidate, filepath.Join(candidate, "victim-1.flag"), nil); err == nil {
			t.Errorf("writeFlagFile(%q) clear succeeded on symlinked folder", candidate)
		}
	}
	if _, err := os.Stat(victim); err != nil {
		t.Errorf("victim deleted through symlinked folder clear: %v", err)
	}
	h := &Handle{flagPath: filepath.Join(linkDir, "victim-1.flag")}
	h.Stop()
	if _, err := os.Stat(victim); err != nil {
		t.Errorf("victim deleted through symlinked folder Handle.Stop: %v", err)
	}
	// Lexical Clean in ReadFlags must match the cleaned path checked by flagDirOK,
	// so safeDir/link/.. reads safeDir (empty) rather than following link/.. into realDir's parent.
	outsideParent := t.TempDir()
	outsideSub := filepath.Join(outsideParent, "sub")
	if err := os.Mkdir(outsideSub, 0o700); err != nil {
		t.Fatal(err)
	}
	outsideFlag := filepath.Join(outsideParent, fmt.Sprintf("web-%d.flag", os.Getpid()))
	if err := os.WriteFile(outsideFlag, []byte("watchdog web RSS 9B>1B\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	safeDir := t.TempDir()
	if err := os.Symlink(outsideSub, filepath.Join(safeDir, "jump")); err != nil {
		t.Fatal(err)
	}
	if got := ReadFlags(safeDir + "/jump/.."); len(got) != 0 {
		t.Errorf("ReadFlags followed symlink/.. outside cleaned dir: %v", got)
	}

	// Group/world-writable flag file in a valid 0755 folder must be ignored by ReadFlags.
	dir := filepath.Join(t.TempDir(), "wd")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.Chmod(dir, 0o755)
	writable := filepath.Join(dir, fmt.Sprintf("web-%d.flag", os.Getpid()))
	if err := os.WriteFile(writable, []byte("watchdog web RSS 2B>1B\n"), 0o666); err != nil {
		t.Fatal(err)
	}
	_ = os.Chmod(writable, 0o666)
	if got := ReadFlags(dir); len(got) != 0 {
		t.Errorf("ReadFlags accepted world-writable flag file: %v", got)
	}

	// PID owned by another user (EPERM from kill(pid, 0)) is never our process.
	if os.Getuid() != 0 && pidAlive(1) {
		t.Error("pidAlive(1) = true for non-root user (EPERM treated as alive)")
	}
}

func TestMultiMetricExitWritesAllFlagsBeforeExit(t *testing.T) {
	exited := make(chan []string, 1)
	stopFlagsCh := make(chan []string, 1)
	var dir string
	opts := Options{
		Command: "wait", Scenario: "idle",
		Budgets: watchFile("linux", "wait", "idle", limits.WatchdogBudget{PeakRSSBytes: 200, FDelta: 2}),
		getenv:  mapGetenv(map[string]string{"HERDSMAN_WATCHDOG": "exit"}),
		StopCommand: func() <-chan struct{} {
			stopFlagsCh <- ReadFlags(dir)
			ch := make(chan struct{})
			close(ch)
			return ch
		},
		Exit: func(code int) {
			exited <- ReadFlags(dir)
		},
	}
	vals := []sample{
		{Trigger: 100, Growth: 100, FDs: 5},
		{Trigger: 100, Growth: 100, FDs: 5},
		{Trigger: 100, Growth: 100, FDs: 5},
		{Trigger: 500, Growth: 500, FDs: 20},
		{Trigger: 500, Growth: 500, FDs: 20},
		{Trigger: 500, Growth: 500, FDs: 20},
	}
	r := newRig(t, opts, vals)
	dir = r.dir
	r.stepN(t, 6)
	select {
	case flags := <-stopFlagsCh:
		joined := strings.Join(flags, "\n")
		if !strings.Contains(joined, "RSS") || !strings.Contains(joined, "FDS") {
			t.Fatalf("flags at StopCommand time = %q; want both RSS and FDS written before requestExit", flags)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("StopCommand was not called")
	}
	select {
	case flags := <-exited:
		joined := strings.Join(flags, "\n")
		if !strings.Contains(joined, "RSS") || !strings.Contains(joined, "FDS") {
			t.Fatalf("flags at Exit time = %q; want both RSS and FDS written before Exit", flags)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Exit was not called")
	}
}

func TestCPUBreachNeverFormatsEqualToLimit(t *testing.T) {
	cases := []struct {
		name     string
		limit    float64
		deltaCPU time.Duration
		want     string
	}{
		{"integer_limit", 3000.0, 3000*time.Millisecond + 400*time.Microsecond, "CPU 3001ms>3000ms/30s"},
		{"fractional_limit", 5.6, 5*time.Millisecond + 700*time.Microsecond, "CPU 7ms>6ms/30s"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var vals []sample
			for i := 0; i < 8; i++ {
				vals = append(vals, sample{CPU: 0, Trigger: 10, Growth: 10, FDs: 5})
			}
			for i := 0; i < 4; i++ {
				vals = append(vals, sample{CPU: tc.deltaCPU, Trigger: 10, Growth: 10, FDs: 5})
			}
			opts := Options{
				Command: "wait", Scenario: "idle",
				Budgets: watchFile("linux", "wait", "idle", limits.WatchdogBudget{CPUMSPer30S: tc.limit}),
				getenv:  mapGetenv(map[string]string{"HERDSMAN_WATCHDOG": "warn"}),
			}
			r := newRig(t, opts, vals)
			r.stepN(t, 11)
			r.waitFor(t, "herdsman watchdog: wait CPU=", 1)
			flags := ReadFlags(r.dir)
			joined := strings.Join(flags, "\n")
			if !strings.Contains(joined, tc.want) {
				t.Fatalf("flags = %q; want %q", flags, tc.want)
			}
		})
	}
}

func TestReadFlagsFIFODoesNotBlock(t *testing.T) {
	dir := t.TempDir()
	_ = os.Chmod(dir, 0o700)
	if err := syscall.Mkfifo(filepath.Join(dir, "hang-1.flag"), 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan []string, 1)
	go func() { done <- ReadFlags(dir) }()
	select {
	case got := <-done:
		if len(got) != 0 {
			t.Fatalf("FIFO read %v", got)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("ReadFlags blocked on FIFO")
	}
}

func TestReadFlagsDeadSuffixAndHour(t *testing.T) {
	dir := t.TempDir()
	_ = os.Chmod(dir, 0o700)
	dead := 1 << 30
	write := func(name, line string, age time.Duration) {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(line+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		mod := time.Now().Add(-age)
		if err := os.Chtimes(p, mod, mod); err != nil {
			t.Fatal(err)
		}
	}
	write("wait-"+itoa(dead)+".flag", "watchdog wait RSS 2B>1B", 30*time.Minute)
	write("old-"+itoa(dead)+".flag", "watchdog old RSS 2B>1B", 2*time.Hour)
	write("live-"+itoa(os.Getpid())+".flag", "watchdog live RSS 2B>1B", 2*time.Hour)
	got := ReadFlags(dir)
	want := []string{"watchdog live RSS 2B>1B", "watchdog wait RSS 2B>1B (exited)"}
	sort.Strings(want)
	sort.Strings(got)
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("ReadFlags = %q, want %q", got, want)
	}
}

func TestFDSLimitAndGtFlag(t *testing.T) {
	opts := Options{
		Command: "web", Scenario: "idle",
		Budgets: watchFile("linux", "web", "idle", limits.WatchdogBudget{FDelta: 3}),
		getenv:  mapGetenv(nil),
	}
	vals := []sample{{FDs: 10}, {FDs: 10}, {FDs: 13}, {FDs: 14}, {FDs: 14}, {FDs: 14}}
	r := newRig(t, opts, vals)
	r.stepN(t, 6)
	r.waitFor(t, "herdsman watchdog: web FDS=14 budget=13 sustained=15s", 1)
	if !strings.Contains(r.stderr.String(), "herdsman watchdog: web FDS=14 budget=13 sustained=15s") || count(r.stderr.String(), "herdsman watchdog:") != 1 {
		t.Fatalf("FDS warning = %q", r.stderr.String())
	}
	flags := ReadFlags(r.dir)
	if len(flags) != 1 || flags[0] != "watchdog web FDS 14>13" {
		t.Fatalf("FDS flag = %q, want watchdog web FDS 14>13", flags)
	}
	if got := canonicalFlag("web", "FDS", reading{"14", "13"}); got != "watchdog web FDS 14>13" {
		t.Fatalf("canonical = %q", got)
	}
}

func TestResolveEmptyHomeIsNoFolder(t *testing.T) {
	if got := ResolveDir(mapGetenv(map[string]string{})); got != "" {
		t.Errorf("ResolveDir(empty HOME) = %q, want no folder", got)
	}
	if got := ResolveDir(mapGetenv(map[string]string{"HERDSMAN_WATCHDOG_DIR": "rel"})); got != "" {
		t.Errorf("ResolveDir(relative var) = %q, want no folder", got)
	}
	if got := resolveOptionsDir(Options{StateDir: "rel"}, mapGetenv(nil)); got != "" {
		t.Errorf("resolveOptionsDir(relative StateDir) = %q, want no folder", got)
	}
	if err := writeFlagFile("", "", map[string]string{"RSS": "watchdog web RSS 2B>1B"}); err == nil {
		t.Errorf("writeFlagFile with no folder succeeded")
	}
}

type sequenceSampler struct {
	calls int
	errAt map[int]bool
	vals  []sample
	done  chan int
}

func (s *sequenceSampler) Sample() (sample, error) {
	i := s.calls
	s.calls++
	s.done <- i
	if s.errAt[i] {
		return sample{}, errors.New("boom")
	}
	if len(s.vals) == 0 {
		return sample{}, nil
	}
	if i >= len(s.vals) {
		i = len(s.vals) - 1
	}
	return s.vals[i], nil
}

func TestSamplerErrorsSkipAndLogThree(t *testing.T) {
	after := make(chan int, 16)
	opts := Options{
		Command: "web", Scenario: "idle", StateDir: t.TempDir(), goos: "linux",
		Budgets: watchFile("linux", "web", "idle", limits.WatchdogBudget{PeakRSSBytes: 1000, FDelta: 3}),
		getenv:  mapGetenv(nil), afterSample: func(n int) { after <- n },
	}
	buf := &rigStderr{}
	opts.Stderr = buf
	smp := &sequenceSampler{errAt: map[int]bool{1: true}, vals: payload(8, func(int) sample { return sample{Trigger: 500, FDs: 10} }), done: make(chan int, 16)}
	fc := newFakeClock()
	h := start(context.Background(), opts, smp, fc)
	defer h.Stop()
	for i := 0; i < 6; i++ {
		fc.advance(t, sampleInterval)
		<-smp.done
		if i != 1 {
			select {
			case <-after:
			case <-time.After(10 * time.Second):
				t.Fatal("sample did not complete")
			}
		}
	}
	waitHandleLogs(t, h)
	if h.Breached() || strings.Contains(buf.String(), "FDS=") {
		t.Fatalf("transient error at second sample caused FDS breach: %q", buf.String())
	}
	if smp.calls != 6 {
		t.Fatalf("sample calls = %d, want 6", smp.calls)
	}

	// Three errors in a row skip samples and log one line.
	buf2 := &rigStderr{}
	after2 := make(chan int, 16)
	opts2 := Options{
		Command: "web", Scenario: "idle", StateDir: t.TempDir(), goos: "linux",
		Budgets: watchFile("linux", "web", "idle", limits.WatchdogBudget{PeakRSSBytes: 1000}),
		getenv:  mapGetenv(nil), afterSample: func(n int) { after2 <- n },
	}
	opts2.Stderr = buf2
	smp2 := &sequenceSampler{errAt: map[int]bool{0: true, 1: true, 2: true}, vals: payload(4, func(int) sample { return sample{Trigger: 500} }), done: make(chan int, 16)}
	fc2 := newFakeClock()
	h2 := start(context.Background(), opts2, smp2, fc2)
	defer h2.Stop()
	for i := 0; i < 4; i++ {
		fc2.advance(t, sampleInterval)
		<-smp2.done
		if i == 3 {
			select {
			case <-after2:
			case <-time.After(10 * time.Second):
				t.Fatal("sample did not complete")
			}
		}
	}
	waitRigText(t, buf2, "sampling failed 3 times", 1)
	if got := count(buf2.String(), "sampling failed 3 times"); got != 1 || count(buf2.String(), "herdsman watchdog:") != 1 {
		t.Fatalf("three-error log count = %d in %q", got, buf2.String())
	}
}

func TestOnlyErrUnsupportedFallsBack(t *testing.T) {
	calls := 0
	boom := &osSampler{self: func() (sys.Sample, error) {
		calls++
		return sys.Sample{}, errors.New("boom")
	}, goos: "linux", metrics: func() runtimeMetrics { return runtimeMetrics{Total: 1, Heap: 1} }}
	if _, err := boom.Sample(); err == nil {
		t.Fatal("non-ErrUnsupported error did not return an error")
	}
	if calls != 1 {
		t.Fatalf("boom calls = %d", calls)
	}
	unsupported := &osSampler{self: func() (sys.Sample, error) {
		calls++
		return sys.Sample{}, sys.ErrUnsupported
	}, goos: "linux", metrics: func() runtimeMetrics { return runtimeMetrics{Total: 1, Heap: 1} }}
	calls = 0
	s1, err := unsupported.Sample()
	if err != nil || !s1.Fallback {
		t.Fatalf("unsupported sample = %+v, %v", s1, err)
	}
	s2, err := unsupported.Sample()
	if err != nil || !s2.Fallback || calls != 1 {
		t.Fatalf("fallback not for good: %+v, %v, calls=%d", s2, err, calls)
	}
	// Once fallback starts, CPU and descriptor checks are off.
	entry := limits.Entry{Watchdog: limits.WatchdogBudget{CPUMSPer30S: 1, PeakRSSBytes: 1000, GrowthBytes: 1000, FDelta: 1}}
	opts := Options{Command: "web", Scenario: "idle", Stderr: ioDiscard{}}
	h := &Handle{}
	w := newWatcher(h, opts, ModeWarn, mapGetenv(nil), entry, nil, newFakeClock())
	attachLogQueue(t, h, w, true)
	w.samples[1] = sampleRecord{s: sample{Fallback: true, Trigger: 500, FDs: 10}}
	w.process(1)
	if _, ok := w.metrics["CPU"]; ok {
		t.Error("CPU check stayed on after fallback")
	}
	if _, ok := w.metrics["FDS"]; ok {
		t.Error("descriptor check stayed on after fallback")
	}
	if _, ok := w.metrics["RSS"]; !ok {
		t.Error("RSS check was turned off by fallback")
	}
}

type ioDiscard struct{}

func (ioDiscard) Write(p []byte) (int, error) { return len(p), nil }

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

type callCountingSampler struct{ calls int }

func (s *callCountingSampler) Sample() (sample, error) { s.calls++; return sample{}, nil }

func TestModeOffStartsNothing(t *testing.T) {
	smp := &callCountingSampler{}
	dir := filepath.Join(t.TempDir(), "flags")
	opts := Options{Command: "web", Scenario: "idle", StateDir: dir, goos: "linux",
		Budgets: watchFile("linux", "web", "idle", limits.WatchdogBudget{PeakRSSBytes: 1}),
		getenv:  mapGetenv(map[string]string{"HERDSMAN_WATCHDOG": "off"}), Stderr: &bytes.Buffer{}}
	h := start(context.Background(), opts, smp, newFakeClock())
	select {
	case <-h.Done():
	default:
		t.Fatal("off did not return a closed handle")
	}
	h.Finish()
	if smp.calls != 0 {
		t.Fatalf("off sampled %d times", smp.calls)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("off created the flag folder: %v", err)
	}
}

// Run with -overlay replacing internal/limits/budgets.json and
// HERDSMAN_TEST_SHIPPED_BUDGETS=1 to cover the shipped limits.Load path.
func TestShippedBudgetsReachStart(t *testing.T) {
	f, err := limits.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Entries) == 0 {
		if os.Getenv("HERDSMAN_TEST_SHIPPED_BUDGETS") == "1" {
			t.Fatal("limits.Load returned an empty table under the shipped-budgets overlay")
		}
		t.Skip("no budgets committed")
	}
	dir := filepath.Join(t.TempDir(), "flags")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	opts := Options{Command: "web", Scenario: "idle", StateDir: dir, Interval: 5 * time.Millisecond,
		Stderr: &stderr, Exit: func(int) {}, getenv: mapGetenv(map[string]string{"HERDSMAN_WATCHDOG": "exit"})}
	h := Start(context.Background(), opts)
	defer h.Stop()
	deadline := time.Now().Add(10 * time.Second)
	for {
		flags, _ := filepath.Glob(filepath.Join(dir, "*.flag"))
		if len(flags) > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("shipped budget path did not start a watcher: %q", stderr.String())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestChooseEntryUsesArchitecture(t *testing.T) {
	f := &limits.File{Schema: 1, Entries: []limits.Entry{
		{OS: "linux", Arch: "amd64", Command: "web", Scenario: "idle", Watchdog: limits.WatchdogBudget{PeakRSSBytes: 1}},
		{OS: "linux", Arch: "arm64", Command: "web", Scenario: "idle", Watchdog: limits.WatchdogBudget{PeakRSSBytes: 2}},
	}}
	if e, ok := chooseEntry(f, "linux", "amd64", "web", "idle"); !ok || e.Watchdog.PeakRSSBytes != 1 {
		t.Fatalf("amd64 entry = %+v ok=%v", e.Watchdog, ok)
	}
	if e, ok := chooseEntry(f, "linux", "arm64", "web", "idle"); !ok || e.Watchdog.PeakRSSBytes != 2 {
		t.Fatalf("arm64 entry = %+v ok=%v", e.Watchdog, ok)
	}
	if _, ok := chooseEntry(f, "linux", "riscv64", "web", "idle"); ok {
		t.Fatal("chooseEntry matched the wrong architecture")
	}
}

type slowStderrWriter struct {
	entered chan struct{}
	release chan struct{}
	wrote   atomic.Bool
}

func (w *slowStderrWriter) Write(p []byte) (int, error) {
	select {
	case w.entered <- struct{}{}:
	default:
	}
	<-w.release
	w.wrote.Store(true)
	return len(p), nil
}

type blockingStderrWriter struct{ block chan struct{} }

func (w blockingStderrWriter) Write(p []byte) (int, error) {
	<-w.block
	return len(p), nil
}

func startExitingWatchdog(t *testing.T, stderr io.Writer, exit func(int)) *Handle {
	t.Helper()
	dir := t.TempDir()
	_ = os.Chmod(dir, 0o700)
	after := make(chan int, 16)
	opts := Options{Command: "web", Scenario: "idle", StateDir: dir, Stderr: stderr, goos: "linux",
		Budgets: watchFile("linux", "web", "idle", limits.WatchdogBudget{PeakRSSBytes: 1}),
		getenv:  mapGetenv(map[string]string{"HERDSMAN_WATCHDOG": "exit"}), Exit: exit,
		StopCommand: func() <-chan struct{} { ch := make(chan struct{}); close(ch); return ch },
		afterSample: func(n int) { after <- n }}
	smp := &fakeSampler{values: payload(8, func(int) sample { return sample{Trigger: 2000} })}
	fc := newFakeClock()
	h := start(context.Background(), opts, smp, fc)
	for i := 0; i < 4; i++ {
		fc.advance(t, sampleInterval)
		select {
		case <-after:
		case <-time.After(10 * time.Second):
			t.Fatal("sample timed out")
		}
	}
	fc.advance(t, sampleInterval) // fifth sample activates; afterSample may wait behind stderr
	return h
}

func TestExitWaitsForWarning(t *testing.T) {
	t.Run("slow stderr is written before Exit", func(t *testing.T) {
		slow := &slowStderrWriter{entered: make(chan struct{}, 1), release: make(chan struct{})}
		var once sync.Once
		unblock := func() { once.Do(func() { close(slow.release) }) }
		t.Cleanup(unblock)
		exits := make(chan int, 2)
		h := startExitingWatchdog(t, slow, func(code int) {
			if !slow.wrote.Load() {
				t.Errorf("Exit(%d) called before the warning line was written", code)
			}
			exits <- code
		})
		select {
		case <-slow.entered:
		case <-time.After(10 * time.Second):
			t.Fatal("the warning write did not start")
		}
		select {
		case code := <-exits:
			t.Fatalf("Exit(%d) ran while the warning write was blocked", code)
		case <-time.After(200 * time.Millisecond):
		}
		unblock()
		select {
		case code := <-exits:
			if code != 76 {
				t.Fatalf("exit %d", code)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("Exit was not called")
		}
		h.Stop()
	})
	t.Run("blocked stderr still exits 76", func(t *testing.T) {
		block := make(chan struct{})
		exits := make(chan int, 2)
		h := startExitingWatchdog(t, blockingStderrWriter{block: block}, func(code int) { exits <- code })
		select {
		case code := <-exits:
			if code != 76 {
				t.Fatalf("exit %d, want 76", code)
			}
		case <-time.After(10 * time.Second):
			close(block)
			t.Fatal("Exit was blocked by stderr")
		}
		close(block)
		h.Stop()
	})
}
