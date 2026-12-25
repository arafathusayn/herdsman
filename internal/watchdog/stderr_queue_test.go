package watchdog

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/limits"
)

type stderrBlockWriter struct{ ch chan struct{} }

type stderrEnterBlockWriter struct {
	entered chan struct{}
	block   chan struct{}
	once    sync.Once
}

func (w *stderrEnterBlockWriter) Write(p []byte) (int, error) {
	w.once.Do(func() { close(w.entered) })
	<-w.block
	return len(p), nil
}

func (w stderrBlockWriter) Write(p []byte) (int, error) { <-w.ch; return len(p), nil }

type stderrRecorder struct {
	mu   sync.Mutex
	data strings.Builder
}

func (w *stderrRecorder) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.data.Write(p)
}

func (w *stderrRecorder) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.data.String()
}

type constantSampler struct {
	vals []sample
	errs []error
	mu   sync.Mutex
	i    int
}

func (s *constantSampler) Sample() (sample, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := s.i
	s.i++
	if i < len(s.errs) && s.errs[i] != nil {
		return sample{}, s.errs[i]
	}
	if len(s.vals) == 0 {
		return sample{}, nil
	}
	j := i - len(s.errs)
	if j < 0 {
		j = 0
	}
	if j >= len(s.vals) {
		j = len(s.vals) - 1
	}
	return s.vals[j], nil
}

func waitSample(t *testing.T, ch <-chan int, want int, limit time.Duration) {
	t.Helper()
	deadline := time.NewTimer(limit)
	defer deadline.Stop()
	for {
		select {
		case n := <-ch:
			if n == want {
				return
			}
		case <-deadline.C:
			t.Fatalf("sample %d did not arrive within %v", want, limit)
		}
	}
}

func exited76(t *testing.T, exits <-chan int, limit time.Duration, unblock func()) {
	t.Helper()
	select {
	case code := <-exits:
		if code != ExitWatchdog {
			t.Fatalf("exit %d, want %d", code, ExitWatchdog)
		}
	case <-time.After(limit):
		unblock()
		t.Fatalf("exit %d did not arrive within %v", ExitWatchdog, limit)
	}
}

func blockedStderrOptions(dir string, mode string, budget limits.WatchdogBudget, stderr io.Writer, exits func(int), after func(int)) Options {
	return Options{
		Command: "web", Scenario: "idle", StateDir: dir, Stderr: stderr,
		Exit:    exits,
		Budgets: &limits.File{Schema: 1, Entries: []limits.Entry{{OS: "linux", Arch: "amd64", Command: "web", Scenario: "idle", Watchdog: budget}}},
		getenv:  mapGetenv(map[string]string{"HERDSMAN_WATCHDOG": mode}), goos: "linux", goarch: "amd64",
		afterSample: after,
	}
}

func TestWatchdogBlockedStderrBadFlagFolderExits(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "wd")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o770); err != nil {
		t.Fatal(err)
	}
	block := make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(block) }) }
	t.Cleanup(unblock)
	exits := make(chan int, 2)
	entry := limits.WatchdogBudget{PeakRSSBytes: 1}
	opts := Options{Command: "wait", Scenario: "idle", StateDir: dir, Stderr: stderrBlockWriter{block},
		Exit:     func(c int) { exits <- c },
		Budgets:  &limits.File{Schema: 1, Entries: []limits.Entry{{OS: "linux", Arch: "amd64", Command: "wait", Scenario: "idle", Watchdog: entry}}},
		Interval: 10 * time.Millisecond, goos: "linux", goarch: "amd64",
		getenv: mapGetenv(map[string]string{"HERDSMAN_WATCHDOG": "exit"})}
	h := start(context.Background(), opts, &constantSampler{vals: []sample{{Trigger: 100}}}, realClock{})
	t.Cleanup(func() { unblock(); h.Stop() })
	exited76(t, exits, 25*time.Second, unblock)
}

func TestWatchdogBlockedStderrKeepsSampling(t *testing.T) {
	t.Run("after three sampling errors", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "wd")
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		_ = os.Chmod(dir, 0o770)
		block := make(chan struct{})
		var once sync.Once
		unblock := func() { once.Do(func() { close(block) }) }
		t.Cleanup(unblock)
		exits := make(chan int, 2)
		after := make(chan int, 16)
		opts := blockedStderrOptions(dir, "exit", limits.WatchdogBudget{PeakRSSBytes: 1}, stderrBlockWriter{block}, func(c int) { exits <- c }, func(n int) { after <- n })
		smp := &constantSampler{errs: []error{errors.New("boom"), errors.New("boom"), errors.New("boom")}, vals: payload(8, func(int) sample { return sample{Trigger: 2000} })}
		fc := newFakeClock()
		h := start(context.Background(), opts, smp, fc)
		t.Cleanup(func() { unblock(); h.Stop() })
		for i := 0; i < 3; i++ {
			fc.advance(t, sampleInterval)
		}
		for n := 1; n <= 5; n++ {
			fc.advance(t, sampleInterval)
			waitSample(t, after, n, 10*time.Second)
		}
		fc.fireTimeout()
		exited76(t, exits, 10*time.Second, unblock)
	})
	t.Run("after fallback line", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "wd")
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		_ = os.Chmod(dir, 0o770)
		block := make(chan struct{})
		var once sync.Once
		unblock := func() { once.Do(func() { close(block) }) }
		t.Cleanup(unblock)
		exits := make(chan int, 2)
		after := make(chan int, 16)
		opts := blockedStderrOptions(dir, "exit", limits.WatchdogBudget{PeakRSSBytes: 1000}, stderrBlockWriter{block}, func(c int) { exits <- c }, func(n int) { after <- n })
		vals := payload(8, func(int) sample { return sample{Trigger: 2000, Fallback: true} })
		fc := newFakeClock()
		h := start(context.Background(), opts, &constantSampler{vals: vals}, fc)
		t.Cleanup(func() { unblock(); h.Stop() })
		for n := 1; n <= 5; n++ {
			fc.advance(t, sampleInterval)
			waitSample(t, after, n, 10*time.Second)
		}
		fc.fireTimeout()
		exited76(t, exits, 10*time.Second, unblock)
	})
	t.Run("after recovery of another metric", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "wd")
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		_ = os.Chmod(dir, 0o700)
		block := make(chan struct{})
		var once sync.Once
		unblock := func() { once.Do(func() { close(block) }) }
		t.Cleanup(unblock)
		after := make(chan int, 16)
		opts := blockedStderrOptions(dir, "warn", limits.WatchdogBudget{FDelta: 4, PeakRSSBytes: 1000}, stderrBlockWriter{block}, nil, func(n int) { after <- n })
		vals := make([]sample, 10)
		for i := range vals {
			vals[i] = sample{FDs: 10, Trigger: 500}
		}
		vals[2], vals[3], vals[4] = sample{FDs: 20, Trigger: 500}, sample{FDs: 20, Trigger: 500}, sample{FDs: 20, Trigger: 500}
		vals[5], vals[6] = sample{FDs: 10, Trigger: 500}, sample{FDs: 10, Trigger: 500}
		vals[7], vals[8], vals[9] = sample{FDs: 10, Trigger: 2000}, sample{FDs: 10, Trigger: 2000}, sample{FDs: 10, Trigger: 2000}
		fc := newFakeClock()
		h := start(context.Background(), opts, &constantSampler{vals: vals}, fc)
		t.Cleanup(func() { unblock(); h.Stop() })
		for n := 1; n <= 10; n++ {
			fc.advance(t, sampleInterval)
			waitSample(t, after, n, 10*time.Second)
		}
		flags := ReadFlags(dir)
		if len(flags) != 1 || flags[0] != "watchdog web RSS 2000B>1000B" {
			t.Fatalf("flags = %q, want only the second metric's RSS flag", flags)
		}
	})
}

func TestWatchdogWarnFinishBlockedStderrBounded(t *testing.T) {
	dir := t.TempDir()
	_ = os.Chmod(dir, 0o700)
	writer := &stderrEnterBlockWriter{entered: make(chan struct{}), block: make(chan struct{})}
	var once sync.Once
	unblock := func() { once.Do(func() { close(writer.block) }) }
	t.Cleanup(unblock)
	after := make(chan int, 16)
	opts := blockedStderrOptions(dir, "warn", limits.WatchdogBudget{PeakRSSBytes: 1}, writer, nil, func(n int) { after <- n })
	fc := newFakeClock()
	h := start(context.Background(), opts, &constantSampler{vals: payload(8, func(int) sample { return sample{Trigger: 2000} })}, fc)
	t.Cleanup(func() { unblock(); h.Stop() })
	for n := 1; n <= 5; n++ {
		fc.advance(t, sampleInterval)
		waitSample(t, after, n, 10*time.Second)
	}
	select {
	case <-writer.entered:
	case <-time.After(10 * time.Second):
		unblock()
		t.Fatal("the blocked warning write did not start before Finish")
	}
	finished := make(chan struct{})
	start := time.Now()
	go func() { h.Finish(); close(finished) }()
	select {
	case <-finished:
		if elapsed := time.Since(start); elapsed > 5*time.Second {
			t.Fatalf("Finish took %v with blocked stderr, want at most its 1s limit", elapsed)
		}
	case <-time.After(10 * time.Second):
		unblock()
		<-finished
		t.Fatal("Finish blocked on stderr")
	}
}

func TestWatchdogLogQueueOrderAndTexts(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "wd")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	_ = os.Chmod(dir, 0o770)
	rec := &stderrRecorder{}
	after := make(chan int, 16)
	opts := blockedStderrOptions(dir, "warn", limits.WatchdogBudget{PeakRSSBytes: 1000}, rec, nil, func(n int) { after <- n })
	errs := []error{errors.New("boom"), errors.New("boom"), errors.New("boom")}
	vals := []sample{
		{Trigger: 2000, Fallback: true, Goroutines: 7},
		{Trigger: 2000, Fallback: true, Goroutines: 7},
		{Trigger: 2000, Fallback: true, Goroutines: 7},
		{Trigger: 2000, Fallback: true, Goroutines: 7},
		{Trigger: 2000, Fallback: true, Goroutines: 7},
		{Trigger: 0, Fallback: true, Goroutines: 7},
		{Trigger: 0, Fallback: true, Goroutines: 7},
	}
	fc := newFakeClock()
	h := start(context.Background(), opts, &constantSampler{errs: errs, vals: vals}, fc)
	defer h.Stop()
	for i := 0; i < 3; i++ {
		fc.advance(t, sampleInterval)
	}
	for n := 1; n <= 7; n++ {
		fc.advance(t, sampleInterval)
		waitSample(t, after, n, 10*time.Second)
	}
	h.Stop()
	got := rec.String()
	want := []string{
		"herdsman watchdog: sampling failed 3 times: boom\n",
		"herdsman watchdog: OS RSS unavailable; using runtime/metrics fallback (goroutines=7)\n",
		"herdsman watchdog: cannot write flag file: flag folder " + dir + " is writable by group or others\n",
		"herdsman watchdog: web RSS=2000B budget=1000B sustained=15s (warning only; HERDSMAN_WATCHDOG=exit to exit)\n",
		"herdsman watchdog: web RSS=recovered\n",
	}
	if got != strings.Join(want, "") {
		t.Fatalf("stderr lines = %q, want %q", got, strings.Join(want, ""))
	}
}

func TestWatchdogFullQueueStillSamplesAndExits(t *testing.T) {
	dir := t.TempDir()
	_ = os.Chmod(dir, 0o700)
	writer := &stderrEnterBlockWriter{entered: make(chan struct{}), block: make(chan struct{})}
	exits := make(chan int, 2)
	after := make(chan int, 16)
	opts := blockedStderrOptions(dir, "exit", limits.WatchdogBudget{PeakRSSBytes: 1000}, writer, func(c int) { exits <- c }, func(n int) { after <- n })
	opts.StopCommand = func() <-chan struct{} { ch := make(chan struct{}); close(ch); return ch }
	vals := payload(8, func(i int) sample {
		if i < 2 {
			return sample{Trigger: 500}
		}
		return sample{Trigger: 2000}
	})
	fc := newFakeClock()
	h := &Handle{done: make(chan struct{}), dir: dir, flagPath: flagPath(dir, "web", os.Getpid()),
		cleanupDone: make(chan struct{}), exitDone: make(chan struct{}), clk: fc,
		exit: opts.Exit, stopCommand: opts.StopCommand}
	w := newWatcher(h, opts, ModeExit, opts.getenv, opts.Budgets.Entries[0], &constantSampler{vals: vals}, fc)
	attachLogQueue(t, h, w, false)
	ctx, cancel := context.WithCancel(context.Background())
	go w.run(ctx)
	t.Cleanup(func() {
		cancel()
		select {
		case <-h.done:
		case <-time.After(10 * time.Second):
			t.Error("watcher did not stop")
		}
	})
	t.Cleanup(func() { close(writer.block) })
	w.enqueue("herdsman watchdog: queued line 0\n", nil)
	select {
	case <-writer.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("stderr writer did not start")
	}
	for i := 1; i <= stderrQueue; i++ {
		w.enqueue("herdsman watchdog: queued line "+itoa(i)+"\n", nil)
	}
	if len(w.logCh) != stderrQueue {
		t.Fatalf("queued lines = %d, want full queue %d", len(w.logCh), stderrQueue)
	}
	for n := 1; n <= 4; n++ {
		fc.advance(t, sampleInterval)
		waitSample(t, after, n, 10*time.Second)
	}
	fc.advance(t, sampleInterval)
	waitSample(t, after, 5, 10*time.Second)
	exited76(t, exits, 10*time.Second, func() {})
}

func TestWatchdogExitStopsSamplingAfterBreach(t *testing.T) {
	dir := t.TempDir()
	_ = os.Chmod(dir, 0o700)
	rec := &rigStderr{}
	after := make(chan int, 16)
	exits := make(chan int, 2)
	cleanup := make(chan struct{})
	opts := blockedStderrOptions(dir, "exit", limits.WatchdogBudget{PeakRSSBytes: 1000}, rec, func(c int) { exits <- c }, func(n int) { after <- n })
	opts.StopCommand = func() <-chan struct{} { return cleanup }
	vals := payload(8, func(i int) sample {
		if i < 2 || i >= 5 {
			return sample{Trigger: 500}
		}
		return sample{Trigger: 2000}
	})
	smp := &fakeSampler{values: vals}
	fc := newFakeClock()
	h := start(context.Background(), opts, smp, fc)
	t.Cleanup(h.Stop)
	for n := 1; n <= 5; n++ {
		fc.advance(t, sampleInterval)
		waitSample(t, after, n, 10*time.Second)
	}
	select {
	case <-h.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("watcher did not end after the exit was requested")
	}
	if smp.calls != 5 {
		t.Fatalf("samples = %d, want 5: sampling continued after the breach", smp.calls)
	}
	flags := ReadFlags(dir)
	if len(flags) != 1 || flags[0] != "watchdog web RSS 2000B>1000B" {
		t.Fatalf("flags = %q, want the RSS flag to survive exit 76", flags)
	}
	if strings.Contains(rec.String(), "RSS=recovered") {
		t.Fatalf("recovery line written during exit: %q", rec.String())
	}
	fc.fireTimeout()
	exited76(t, exits, 10*time.Second, func() {})
	if got := strings.Count(rec.String(), "herdsman watchdog: web RSS=2000B budget=1000B sustained=15s"); got != 1 {
		t.Fatalf("warning lines = %d in %q", got, rec.String())
	}
	if strings.Contains(rec.String(), "RSS=recovered") {
		t.Fatalf("recovery line written after exit: %q", rec.String())
	}
	flags = ReadFlags(dir)
	if len(flags) != 1 || flags[0] != "watchdog web RSS 2000B>1000B" {
		t.Fatalf("flags after exit = %q, want RSS flag kept", flags)
	}
}
