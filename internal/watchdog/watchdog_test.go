package watchdog

import (
	"bytes"
	"context"
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/limits"
	"github.com/arafathusayn/herdsman/internal/sys"
)

func mapGetenv(kv map[string]string) func(string) string {
	return func(k string) string { return kv[k] }
}

type rigStderr struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (w *rigStderr) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.Write(p)
}

func (w *rigStderr) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.String()
}

func (w *rigStderr) Len() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.Len()
}

func waitRigText(t *testing.T, w *rigStderr, sub string, want int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if count(w.String(), sub) >= want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("stderr did not contain %q %d time(s) in %q", sub, want, w.String())
		}
		time.Sleep(time.Millisecond)
	}
}

type fakeClock struct {
	mu      sync.Mutex
	now     time.Time
	step    chan time.Time
	timeout chan time.Time
}

func newFakeClock() *fakeClock {
	return &fakeClock{now: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), step: make(chan time.Time), timeout: make(chan time.Time, 1)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) After(d time.Duration) <-chan time.Time {
	if d == 10*time.Second {
		return c.timeout
	}
	if d == time.Second {
		return time.After(d)
	}
	return c.step
}

func (c *fakeClock) fireTimeout() {
	c.timeout <- c.Now()
}

func (c *fakeClock) advance(t *testing.T, d time.Duration) {
	t.Helper()
	c.mu.Lock()
	c.now = c.now.Add(d)
	at := c.now
	c.mu.Unlock()
	timer := time.NewTimer(10 * time.Second)
	defer timer.Stop()
	select {
	case c.step <- at:
	case <-timer.C:
		t.Fatal("fake clock advance timed out")
	}
}

type fakeSampler struct {
	calls  int
	values []sample
}

func (f *fakeSampler) Sample() (sample, error) {
	i := f.calls
	f.calls++
	if len(f.values) == 0 {
		return sample{}, nil
	}
	if i >= len(f.values) {
		i = len(f.values) - 1
	}
	return f.values[i], nil
}

type rig struct {
	h      *Handle
	fc     *fakeClock
	fs     *fakeSampler
	stderr *rigStderr
	dir    string
	after  chan int
	steps  int
}

func newRig(t *testing.T, opts Options, vals []sample) *rig {
	t.Helper()
	fs := &fakeSampler{values: vals}
	return newRigSampler(t, opts, fs, fs)
}

func newRigSampler(t *testing.T, opts Options, smp sampler, fs *fakeSampler) *rig {
	t.Helper()
	if opts.StateDir == "" {
		opts.StateDir = t.TempDir()
	}
	_ = os.Chmod(opts.StateDir, 0o700)
	if opts.goos == "" {
		opts.goos = "linux"
	}
	if opts.getenv == nil {
		opts.getenv = mapGetenv(nil)
	}
	buf := &rigStderr{}
	opts.Stderr = buf
	after := make(chan int, 256)
	opts.afterSample = func(n int) { after <- n }
	fc := newFakeClock()
	h := start(context.Background(), opts, smp, fc)
	t.Cleanup(h.Stop)
	return &rig{h: h, fc: fc, fs: fs, stderr: buf, dir: opts.StateDir, after: after}
}

func attachLogQueue(t *testing.T, h *Handle, w *watcher, closesQueue bool) {
	t.Helper()
	if h.logDone == nil {
		h.logDone = make(chan struct{})
	}
	w.logCh = make(chan logLine, stderrQueue)
	go w.writeLogs()
	t.Cleanup(func() {
		if closesQueue {
			close(w.logCh)
		}
		select {
		case <-h.logDone:
		case <-time.After(10 * time.Second):
			t.Fatal("stderr writer did not finish")
		}
	})
}

func waitHandleLogs(t *testing.T, h *Handle) {
	t.Helper()
	h.Stop()
	if h.logDone == nil {
		return
	}
	select {
	case <-h.logDone:
	case <-time.After(10 * time.Second):
		t.Fatal("stderr writer did not finish")
	}
}

func (r *rig) waitFor(t *testing.T, sub string, want int) {
	t.Helper()
	waitRigText(t, r.stderr, sub, want)
}

func (r *rig) stopAndWait(t *testing.T) {
	t.Helper()
	waitHandleLogs(t, r.h)
}

func (r *rig) step(t *testing.T) {
	t.Helper()
	r.stepN(t, 1)
}

func (r *rig) stepN(t *testing.T, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		r.fc.advance(t, sampleInterval)
		timer := time.NewTimer(10 * time.Second)
		select {
		case <-r.after:
			timer.Stop()
		case <-timer.C:
			t.Fatal("watchdog did not finish a sample")
		}
		r.steps++
	}
}

func watchFile(goos, command, scenario string, wb limits.WatchdogBudget) *limits.File {
	return &limits.File{Schema: 1, Entries: []limits.Entry{{
		OS: goos, Arch: runtime.GOARCH, Command: command, Scenario: scenario, Watchdog: wb,
	}}}
}

func count(s, sub string) int { return strings.Count(s, sub) }

func payload(n int, fill func(i int) sample) []sample {
	out := make([]sample, n)
	for i := range out {
		out[i] = fill(i)
	}
	return out
}

func TestExitWarningSaysExits(t *testing.T) {
	vals := payload(5, func(int) sample { return sample{Trigger: 2000} })
	opts := Options{
		Command: "web", Scenario: "idle",
		Budgets: watchFile("linux", "web", "idle", limits.WatchdogBudget{PeakRSSBytes: 1000}),
		getenv:  mapGetenv(map[string]string{"HERDSMAN_WATCHDOG": "exit"}),
		Exit:    func(int) {},
	}
	r := newRig(t, opts, vals)
	r.stepN(t, 5)
	want := "herdsman watchdog: web RSS=2000B budget=1000B sustained=15s (exiting with code 76)\n"
	r.waitFor(t, want, 1)
	if got := count(r.stderr.String(), want); got != 1 || count(r.stderr.String(), "herdsman watchdog:") != 1 {
		t.Fatalf("exit warning count = %d, want 1 in %q", got, r.stderr.String())
	}
}

func TestBreachThenRecovery(t *testing.T) {
	opts := Options{Command: "web", Scenario: "idle", Budgets: watchFile("linux", "web", "idle", limits.WatchdogBudget{PeakRSSBytes: 1000})}
	vals := payload(12, func(i int) sample { return sample{Trigger: 500, FDs: 10} })
	for i := 2; i <= 4; i++ {
		vals[i].Trigger = 2000
	}
	for i := 7; i <= 9; i++ {
		vals[i].Trigger = 2000
	}
	r := newRig(t, opts, vals)
	r.stepN(t, 4)
	if r.h.Breached() {
		t.Fatal("breached before warning")
	}
	r.step(t)
	wantWarn := "herdsman watchdog: web RSS=2000B budget=1000B sustained=15s (warning only; HERDSMAN_WATCHDOG=exit to exit)\n"
	r.waitFor(t, wantWarn, 1)
	if got := count(r.stderr.String(), wantWarn); got != 1 {
		t.Fatalf("warning lines = %d, want 1 in %q", got, r.stderr.String())
	}
	flag := flagPath(r.dir, "web", os.Getpid())
	b, err := os.ReadFile(flag)
	if err != nil || string(b) != "watchdog web RSS 2000B>1000B\n" {
		t.Fatalf("flag file = %q, %v", b, err)
	}
	if !r.h.Breached() {
		t.Fatal("not breached after warning")
	}
	r.step(t) // one under sample: no recovery yet
	if !r.h.Breached() {
		t.Fatal("recovered after one sample")
	}
	r.step(t) // second under sample: recovery
	r.waitFor(t, "herdsman watchdog: web RSS=recovered\n", 1)
	if got := count(r.stderr.String(), "herdsman watchdog: web RSS=recovered\n"); got != 1 {
		t.Fatalf("recovery lines = %d in %q", got, r.stderr.String())
	}
	if _, err := os.Stat(flag); !os.IsNotExist(err) {
		t.Fatalf("flag file after recovery: %v", err)
	}
	if r.h.Breached() {
		t.Fatal("still breached after recovery")
	}
	r.stepN(t, 3) // second episode: warn again
	r.waitFor(t, wantWarn, 2)
	if got := count(r.stderr.String(), wantWarn); got != 2 {
		t.Fatalf("warning lines = %d, want 2 in %q", got, r.stderr.String())
	}
	if _, err := os.Stat(flag); err != nil {
		t.Fatalf("flag file not written on second episode: %v", err)
	}
	r.stopAndWait(t)
	if _, err := os.Stat(flag); !os.IsNotExist(err) {
		t.Fatalf("flag file after Stop: %v", err)
	}
	wantOut := wantWarn + "herdsman watchdog: web RSS=recovered\n" + wantWarn
	if got := r.stderr.String(); got != wantOut {
		t.Fatalf("stderr = %q, want %q", got, wantOut)
	}
}

func TestSpikeNeverWarnsOrExits(t *testing.T) {
	for _, mode := range []string{"warn", "exit"} {
		t.Run(mode, func(t *testing.T) {
			opts := Options{
				Command: "web", Scenario: "idle",
				Budgets: watchFile("linux", "web", "idle", limits.WatchdogBudget{PeakRSSBytes: 1000}),
				getenv:  mapGetenv(map[string]string{"HERDSMAN_WATCHDOG": mode}),
			}
			var exits []int
			opts.Exit = func(code int) { exits = append(exits, code) }
			vals := payload(10, func(i int) sample { return sample{Trigger: 500} })
			vals[2].Trigger = 2000
			r := newRig(t, opts, vals)
			r.stepN(t, 10)
			if r.h.Breached() {
				t.Fatal("spike breached")
			}
			if _, err := os.Stat(flagPath(r.dir, "web", os.Getpid())); !os.IsNotExist(err) {
				t.Fatalf("spike flag file: %v", err)
			}
			r.stopAndWait(t)
			if got := r.stderr.String(); got != "" {
				t.Fatalf("spike produced output %q", got)
			}
			if len(exits) != 0 {
				t.Fatalf("spike called Exit %v", exits)
			}
		})
	}
}

func TestEarliestTimesBoundaryAndFormat(t *testing.T) {
	t.Run("threshold boundary", func(t *testing.T) {
		opts := Options{Command: "web", Scenario: "idle", Budgets: watchFile("linux", "web", "idle", limits.WatchdogBudget{PeakRSSBytes: 1000})}
		vals := payload(10, func(i int) sample { return sample{Trigger: 1000} })
		r := newRig(t, opts, vals)
		r.stepN(t, 10)
		r.stopAndWait(t)
		if r.stderr.Len() != 0 || r.h.Breached() {
			t.Fatalf("equal threshold breached: %q", r.stderr.String())
		}
	})
	t.Run("rss and fds earliest t25", func(t *testing.T) {
		opts := Options{Command: "web", Scenario: "idle", Budgets: watchFile("linux", "web", "idle", limits.WatchdogBudget{PeakRSSBytes: 1000, FDelta: 4})}
		vals := payload(8, func(i int) sample { return sample{Trigger: 500, FDs: 10} })
		for i := 2; i <= 4; i++ {
			vals[i].Trigger = 1001
			vals[i].FDs = 15
		}
		r := newRig(t, opts, vals)
		r.stepN(t, 4)
		if r.h.Breached() {
			t.Fatal("breached before t25")
		}
		r.step(t)
		r.waitFor(t, "herdsman watchdog: web RSS=1001B budget=1000B sustained=15s", 1)
		r.waitFor(t, "herdsman watchdog: web FDS=15 budget=14 sustained=15s", 1)
		s := r.stderr.String()
		if count(s, "herdsman watchdog: web RSS=1001B budget=1000B sustained=15s") != 1 ||
			count(s, "herdsman watchdog: web FDS=15 budget=14 sustained=15s") != 1 ||
			count(s, "herdsman watchdog:") != 2 || count(s, "sustained=10s") != 0 {
			t.Fatalf("t25 warnings = %q", s)
		}
		flags := ReadFlags(r.dir)
		want := []string{"watchdog web FDS 15>14", "watchdog web RSS 1001B>1000B"}
		if strings.Join(flags, "\n") != strings.Join(want, "\n") {
			t.Fatalf("flags = %v, want %v", flags, want)
		}
	})
	t.Run("cpu and growth earliest t50", func(t *testing.T) {
		opts := Options{Command: "web", Scenario: "idle", Budgets: watchFile("linux", "web", "idle", limits.WatchdogBudget{CPUMSPer30S: 5, GrowthBytes: 100})}
		vals := payload(10, func(i int) sample { return sample{} })
		for i := 0; i < 5; i++ {
			if i >= 2 {
				vals[i].Growth = 100
			}
		}
		for i := 5; i < 10; i++ {
			vals[i].Growth = 300
		}
		for i := 7; i < 10; i++ {
			vals[i].CPU = 10 * time.Millisecond
		}
		r := newRig(t, opts, vals)
		r.stepN(t, 9)
		if r.h.Breached() {
			t.Fatal("breached before t50")
		}
		r.step(t)
		r.waitFor(t, "herdsman watchdog: web CPU=10ms budget=5ms/30s sustained=15s", 1)
		r.waitFor(t, "herdsman watchdog: web GROWTH=200B budget=100B sustained=15s", 1)
		s := r.stderr.String()
		if count(s, "herdsman watchdog: web CPU=10ms budget=5ms/30s sustained=15s") != 1 ||
			count(s, "herdsman watchdog: web GROWTH=200B budget=100B sustained=15s") != 1 ||
			count(s, "herdsman watchdog:") != 2 || count(s, "sustained=10s") != 0 {
			t.Fatalf("t50 warnings = %q", s)
		}
		flags := ReadFlags(r.dir)
		want := []string{"watchdog web CPU 10ms>5ms/30s", "watchdog web GROWTH 200B>100B"}
		if strings.Join(flags, "\n") != strings.Join(want, "\n") {
			t.Fatalf("flags = %v, want %v", flags, want)
		}
	})
	t.Run("cpu and growth boundary", func(t *testing.T) {
		opts := Options{Command: "web", Scenario: "idle", Budgets: watchFile("linux", "web", "idle", limits.WatchdogBudget{CPUMSPer30S: 5, GrowthBytes: 100})}
		vals := payload(10, func(i int) sample { return sample{} })
		for i := 2; i < 5; i++ {
			vals[i].Growth = 100
		}
		for i := 5; i < 10; i++ {
			vals[i].Growth = 200
		}
		for i := 7; i < 10; i++ {
			vals[i].CPU = 5 * time.Millisecond
		}
		r := newRig(t, opts, vals)
		r.stepN(t, 10)
		r.stopAndWait(t)
		if r.stderr.Len() != 0 || r.h.Breached() {
			t.Fatalf("boundary breached: %q", r.stderr.String())
		}
	})
}

func TestExit76OnceAndWarnNoExit(t *testing.T) {
	vals := payload(12, func(i int) sample { return sample{Trigger: 500} })
	for i := 2; i <= 4; i++ {
		vals[i].Trigger = 2000
	}
	for i := 7; i <= 9; i++ {
		vals[i].Trigger = 2000
	}
	t.Run("exit", func(t *testing.T) {
		dir := t.TempDir()
		_ = os.Chmod(dir, 0o700)
		exits := make(chan int, 4)
		cleanup := make(chan struct{})
		stopEntered := make(chan bool, 1)
		stopDone := make(chan struct{})
		var handle *Handle
		opts := Options{
			Command: "web", Scenario: "idle", StateDir: dir,
			Budgets: watchFile("linux", "web", "idle", limits.WatchdogBudget{PeakRSSBytes: 1000}),
			getenv:  mapGetenv(map[string]string{"HERDSMAN_WATCHDOG": "exit"}),
			Exit:    func(code int) { exits <- code },
			StopCommand: func() <-chan struct{} {
				stopEntered <- handle != nil && handle.ExitRequested()
				handle.Stop()
				close(stopDone)
				return cleanup
			},
		}
		r := newRig(t, opts, vals)
		handle = r.h
		r.stepN(t, 5)
		select {
		case requested := <-stopEntered:
			if !requested {
				t.Fatal("StopCommand ran without ExitRequested set")
			}
		case <-time.After(10 * time.Second):
			t.Fatal("StopCommand was not called")
		}
		select {
		case <-stopDone:
		case <-time.After(10 * time.Second):
			t.Fatal("StopCommand deadlocked calling Stop on the watcher goroutine")
		}
		select {
		case code := <-exits:
			t.Fatalf("Exit(%d) ran before cleanup finished", code)
		default:
		}
		r.waitFor(t, "herdsman watchdog: web RSS=2000B budget=1000B sustained=15s", 1)
		if !strings.Contains(r.stderr.String(), "herdsman watchdog: web RSS=2000B budget=1000B sustained=15s") {
			t.Fatalf("warning = %q", r.stderr.String())
		}
		flag := flagPath(dir, "web", os.Getpid())
		if b, err := os.ReadFile(flag); err != nil || string(b) != "watchdog web RSS 2000B>1000B\n" {
			t.Fatalf("flag file = %q, %v", b, err)
		}
		close(cleanup)
		select {
		case code := <-exits:
			if code != ExitWatchdog {
				t.Fatalf("Exit(%d), want 76", code)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("Exit(76) was not called after cleanup")
		}
		handle.Finish()
		select {
		case code := <-exits:
			t.Fatalf("Exit called more than once: %d", code)
		default:
		}
		if _, err := os.Stat(flag); err != nil {
			t.Fatalf("flag file removed after exit 76: %v", err)
		}
		if got := count(r.stderr.String(), "sustained=15s"); got != 1 {
			t.Fatalf("warning count = %d in %q", got, r.stderr.String())
		}
	})
	t.Run("warn", func(t *testing.T) {
		var exits []int
		opts := Options{
			Command: "web", Scenario: "idle",
			Budgets: watchFile("linux", "web", "idle", limits.WatchdogBudget{PeakRSSBytes: 1000}),
			Exit:    func(code int) { exits = append(exits, code) },
			StopCommand: func() <-chan struct{} {
				t.Error("warn mode called StopCommand")
				return nil
			},
		}
		r := newRig(t, opts, vals)
		r.stepN(t, 10)
		r.waitFor(t, "sustained=15s", 2)
		r.stopAndWait(t)
		if len(exits) != 0 {
			t.Fatalf("warn mode called Exit %v", exits)
		}
		if got := count(r.stderr.String(), "sustained=15s"); got != 2 || count(r.stderr.String(), "herdsman watchdog:") != 3 {
			t.Fatalf("warning count = %d in %q", got, r.stderr.String())
		}
	})
}

func TestExitCleanupHangsFallsBackAfterTimeout(t *testing.T) {
	dir := t.TempDir()
	_ = os.Chmod(dir, 0o700)
	exits := make(chan int, 4)
	cleanup := make(chan struct{})
	stopCalled := make(chan struct{}, 1)
	vals := payload(6, func(i int) sample { return sample{Trigger: 2000} })
	opts := Options{
		Command: "web", Scenario: "idle", StateDir: dir,
		Budgets: watchFile("linux", "web", "idle", limits.WatchdogBudget{PeakRSSBytes: 1000}),
		getenv:  mapGetenv(map[string]string{"HERDSMAN_WATCHDOG": "exit"}),
		Exit:    func(code int) { exits <- code },
		StopCommand: func() <-chan struct{} {
			stopCalled <- struct{}{}
			return cleanup
		},
	}
	r := newRig(t, opts, vals)
	r.stepN(t, 5)
	r.waitFor(t, "herdsman watchdog: web RSS=2000B budget=1000B sustained=15s (exiting with code 76)", 1)
	select {
	case <-stopCalled:
	case <-time.After(10 * time.Second):
		t.Fatal("StopCommand was not called")
	}
	select {
	case code := <-exits:
		t.Fatalf("Exit(%d) before timeout", code)
	default:
	}
	r.fc.fireTimeout()
	select {
	case code := <-exits:
		if code != ExitWatchdog {
			t.Fatalf("Exit(%d), want 76", code)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Exit(76) not called after fallback timeout")
	}
	r.h.Finish()
	select {
	case code := <-exits:
		t.Fatalf("Exit called twice: %d", code)
	default:
	}
	if got := count(r.stderr.String(), "herdsman watchdog:"); got != 1 {
		t.Fatalf("warning count = %d in %q", got, r.stderr.String())
	}
	flag := flagPath(dir, "web", os.Getpid())
	if _, err := os.Stat(flag); err != nil {
		t.Fatalf("flag file removed on fallback exit 76: %v", err)
	}
}

func TestInvalidWatchdogEnv(t *testing.T) {
	if err := ValidateEnv(mapGetenv(map[string]string{"HERDSMAN_WATCHDOG": "bogus"})); err == nil || !strings.Contains(err.Error(), "HERDSMAN_WATCHDOG") {
		t.Fatalf("ValidateEnv(bogus) = %v", err)
	}
	for _, v := range []string{"", "warn", "exit", "off"} {
		if err := ValidateEnv(mapGetenv(map[string]string{"HERDSMAN_WATCHDOG": v})); err != nil {
			t.Fatalf("ValidateEnv(%q) = %v", v, err)
		}
	}
	var buf bytes.Buffer
	var exits []int
	dir := t.TempDir()
	_ = os.Chmod(dir, 0o700)
	opts := Options{
		Command: "web", Scenario: "idle", StateDir: dir, Stderr: &buf,
		getenv: mapGetenv(map[string]string{"HERDSMAN_WATCHDOG": "bogus"}),
		Exit:   func(code int) { exits = append(exits, code) },
	}
	h := Start(context.Background(), opts)
	select {
	case <-h.Done():
	default:
		t.Fatal("invalid env Start did not return a closed handle")
	}
	if len(exits) != 1 || exits[0] != 2 {
		t.Fatalf("Exit calls = %v, want [2]", exits)
	}
	if !strings.Contains(buf.String(), "HERDSMAN_WATCHDOG") {
		t.Fatalf("stderr = %q", buf.String())
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("invalid env wrote files: %v", entries)
	}
}

func TestUnknownBudgetNoOpDebug(t *testing.T) {
	t.Run("empty embedded budgets", func(t *testing.T) {
		var buf bytes.Buffer
		var exits []int
		opts := Options{Command: "web", Scenario: "idle", StateDir: t.TempDir(), goos: "linux", Stderr: &buf,
			getenv: mapGetenv(map[string]string{"HERDSMAN_WATCHDOG_DEBUG": "1"}), Exit: func(c int) { exits = append(exits, c) }}
		h := Start(context.Background(), opts)
		<-h.Done()
		if h.Breached() || len(exits) != 0 {
			t.Fatalf("no-op handle breached/exited: %v", exits)
		}
		if got := buf.String(); count(got, "no budget entry for linux/"+runtime.GOARCH+"/web/idle") != 1 {
			t.Fatalf("debug = %q", got)
		}
		if entries, _ := os.ReadDir(opts.StateDir); len(entries) != 0 {
			t.Fatalf("no-op wrote files: %v", entries)
		}
	})
	t.Run("unknown command and os", func(t *testing.T) {
		var buf bytes.Buffer
		opts := Options{Command: "bogus", Scenario: "", StateDir: t.TempDir(), goos: "linux",
			Budgets: watchFile("linux", "web", "idle", limits.WatchdogBudget{PeakRSSBytes: 1}),
			getenv:  mapGetenv(map[string]string{"HERDSMAN_WATCHDOG_DEBUG": "1"}), Stderr: &buf}
		<-Start(context.Background(), opts).Done()
		if !strings.Contains(buf.String(), "no budget entry for linux/"+runtime.GOARCH+"/bogus/idle") {
			t.Fatalf("debug = %q", buf.String())
		}
		buf.Reset()
		opts.goos = "plan9"
		opts.Command = "web"
		<-Start(context.Background(), opts).Done()
		if !strings.Contains(buf.String(), "no budget entry for plan9/"+runtime.GOARCH+"/web/idle") {
			t.Fatalf("debug = %q", buf.String())
		}
		buf.Reset()
		opts.goos = "plan9"
		opts.getenv = mapGetenv(nil)
		<-Start(context.Background(), opts).Done()
		if buf.Len() != 0 {
			t.Fatalf("silent no-op wrote %q", buf.String())
		}
	})
}

func TestBudgetsLookupLightIdle(t *testing.T) {
	arch := runtime.GOARCH
	f := &limits.File{Schema: 1, Entries: []limits.Entry{
		{OS: "linux", Arch: arch, Command: "web", Scenario: "light", Watchdog: limits.WatchdogBudget{PeakRSSBytes: 5000}},
		{OS: "linux", Arch: arch, Command: "web", Scenario: "idle", Watchdog: limits.WatchdogBudget{PeakRSSBytes: 1000}},
		{OS: "linux", Arch: arch, Command: "wait", Scenario: "idle", Watchdog: limits.WatchdogBudget{PeakRSSBytes: 1000}},
		{OS: "linux", Arch: "not-" + arch, Command: "other", Scenario: "idle", Watchdog: limits.WatchdogBudget{PeakRSSBytes: 7}},
	}}
	if e, ok := chooseEntry(f, "linux", arch, "web", "idle"); !ok || e.Watchdog.PeakRSSBytes != 5000 {
		t.Fatalf("web scenario = %+v ok=%v, want light", e.Watchdog, ok)
	}
	if e, ok := chooseEntry(f, "linux", arch, "wait", ""); !ok || e.Watchdog.PeakRSSBytes != 1000 {
		t.Fatalf("wait scenario = %+v ok=%v, want idle", e.Watchdog, ok)
	}
	if _, ok := chooseEntry(f, "linux", "wrong-arch", "wait", "idle"); ok {
		t.Fatal("chooseEntry ignored the architecture")
	}
	vals := payload(6, func(i int) sample { return sample{Trigger: 2000} })
	r := newRig(t, Options{Command: "web", Scenario: "idle", Budgets: f}, vals)
	r.stepN(t, 5)
	r.stopAndWait(t)
	if r.stderr.Len() != 0 || r.h.Breached() {
		t.Fatalf("web used idle budget: %q", r.stderr.String())
	}
	r2 := newRig(t, Options{Command: "wait", Scenario: "idle", Budgets: f}, vals)
	r2.stepN(t, 5)
	r2.waitFor(t, "herdsman watchdog: wait RSS=2000B budget=1000B", 1)
	if count(r2.stderr.String(), "herdsman watchdog: wait RSS=2000B budget=1000B") != 1 || count(r2.stderr.String(), "herdsman watchdog:") != 1 {
		t.Fatalf("wait warning = %q", r2.stderr.String())
	}
}

func TestSamplesNonBreachingBudget(t *testing.T) {
	opts := Options{Command: "web", Scenario: "idle", Budgets: watchFile("linux", "web", "idle", limits.WatchdogBudget{
		CPUMSPer30S: 1e9, PeakRSSBytes: 1 << 50, GrowthBytes: 1 << 50, FDelta: 1 << 30,
	})}
	vals := payload(10, func(i int) sample { return sample{Trigger: 2000, Growth: 100, FDs: 10} })
	r := newRig(t, opts, vals)
	r.stepN(t, 10)
	if r.fs.calls != 10 {
		t.Fatalf("samples = %d, want 10", r.fs.calls)
	}
	if r.h.Breached() {
		t.Fatal("non-breaching budget breached")
	}
	if entries, _ := os.ReadDir(r.dir); len(entries) != 0 {
		t.Fatalf("non-breaching budget wrote flags: %v", entries)
	}
	r.stopAndWait(t)
	if r.stderr.Len() != 0 {
		t.Fatalf("non-breaching budget warned: %q", r.stderr.String())
	}
}

func TestGoMetricsFallback(t *testing.T) {
	t.Run("os self error falls back to total bytes", func(t *testing.T) {
		opts := Options{Command: "web", Scenario: "idle", Budgets: watchFile("linux", "web", "idle", limits.WatchdogBudget{PeakRSSBytes: 1000})}
		smp := &osSampler{
			self: func() (sys.Sample, error) { return sys.Sample{}, sys.ErrUnsupported },
			goos: "linux",
			metrics: func() runtimeMetrics {
				return runtimeMetrics{Total: 2000, Heap: 100, Goroutines: 7}
			},
		}
		r := newRigSampler(t, opts, smp, nil)
		r.stepN(t, 5)
		r.waitFor(t, "runtime/metrics fallback", 1)
		r.waitFor(t, "herdsman watchdog: web RSS=2000B budget=1000B sustained=15s", 1)
		if got := count(r.stderr.String(), "runtime/metrics fallback"); got != 1 || count(r.stderr.String(), "herdsman watchdog:") != 2 {
			t.Fatalf("fallback log = %d in %q", got, r.stderr.String())
		}
		if !strings.Contains(r.stderr.String(), "herdsman watchdog: web RSS=2000B budget=1000B sustained=15s") {
			t.Fatalf("fallback warning = %q", r.stderr.String())
		}
		if flags := ReadFlags(r.dir); len(flags) != 1 || flags[0] != "watchdog web RSS 2000B>1000B" {
			t.Fatalf("fallback flags = %v", flags)
		}
	})
	t.Run("fallback heap growth", func(t *testing.T) {
		opts := Options{Command: "web", Scenario: "idle", Budgets: watchFile("linux", "web", "idle", limits.WatchdogBudget{GrowthBytes: 100})}
		vals := payload(10, func(i int) sample { return sample{Fallback: true} })
		for i := 2; i < 5; i++ {
			vals[i].Growth = 100
		}
		for i := 5; i < 10; i++ {
			vals[i].Growth = 300
		}
		r := newRig(t, opts, vals)
		r.stepN(t, 10)
		r.waitFor(t, "runtime/metrics fallback", 1)
		r.waitFor(t, "herdsman watchdog: web GROWTH=200B budget=100B sustained=15s", 1)
		if got := count(r.stderr.String(), "runtime/metrics fallback"); got != 1 || count(r.stderr.String(), "herdsman watchdog:") != 2 {
			t.Fatalf("fallback log = %d in %q", got, r.stderr.String())
		}
		if !strings.Contains(r.stderr.String(), "herdsman watchdog: web GROWTH=200B budget=100B sustained=15s") {
			t.Fatalf("fallback growth = %q", r.stderr.String())
		}
	})
}

func TestTriggerFieldPerOS(t *testing.T) {
	s := sys.Sample{RSSBytes: 100, PrivateBytes: 300, PeakRSSBytes: 500}
	if got := triggerBytes("linux", s); got != 100 {
		t.Fatalf("linux trigger = %d, want RSSBytes 100", got)
	}
	if got := triggerBytes("darwin", s); got != 300 {
		t.Fatalf("darwin trigger = %d, want PrivateBytes 300", got)
	}
	if got := osSample("linux", s); got.Trigger != 100 || got.Growth != 300 || got.PeakRSS != 500 {
		t.Fatalf("linux sample = %+v", got)
	}
	if got := osSample("darwin", s); got.Trigger != 300 || got.Growth != 300 || got.PeakRSS != 500 {
		t.Fatalf("darwin sample = %+v", got)
	}
}

func TestDirResolution(t *testing.T) {
	cases := []struct {
		name string
		env  map[string]string
		want string
	}{
		{"watchdog dir wins", map[string]string{"HERDSMAN_WATCHDOG_DIR": "/w", "HERDSMAN_STATE_DIR": "/s", "HERDSMAN_PRIVATE_HOME": "/p", "HOME": "/h"}, "/w"},
		{"state dir", map[string]string{"HERDSMAN_STATE_DIR": "/s", "HERDSMAN_PRIVATE_HOME": "/p", "HOME": "/h"}, "/s/watchdog"},
		{"private home", map[string]string{"HERDSMAN_PRIVATE_HOME": "/p", "HOME": "/h"}, "/p/watchdog"},
		{"state scratch ignored", map[string]string{"HERDSMAN_STATE": "/scratch", "HERDSMAN_PRIVATE_HOME": "/p", "HOME": "/h"}, "/p/watchdog"},
		{"home", map[string]string{"HOME": "/h"}, "/h/.herdsman-private/watchdog"},
	}
	for _, c := range cases {
		if got := ResolveDir(mapGetenv(c.env)); got != c.want {
			t.Errorf("%s: ResolveDir = %q, want %q", c.name, got, c.want)
		}
	}
	if got := resolveOptionsDir(Options{StateDir: "/ph/watchdog"}, mapGetenv(map[string]string{"HERDSMAN_WATCHDOG_DIR": "/env"})); got != "/env" {
		t.Errorf("watchdog env did not beat StateDir: %q", got)
	}
	if got := resolveOptionsDir(Options{StateDir: "/ph/watchdog"}, mapGetenv(nil)); got != "/ph/watchdog" {
		t.Errorf("StateDir = %q", got)
	}
	if got := resolveOptionsDir(Options{}, mapGetenv(map[string]string{"HERDSMAN_PRIVATE_HOME": "/priv"})); got != "/priv/watchdog" {
		t.Errorf("private home fallback = %q", got)
	}
}

func TestFlagFileLifecycleStaleTrim(t *testing.T) {
	dir := t.TempDir()
	_ = os.Chmod(dir, 0o700)
	deadPID := 1 << 30
	if pidAlive(deadPID) {
		t.Fatalf("test dead pid %d is alive", deadPID)
	}
	write := func(name, content string, mod time.Time) {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, mod, mod); err != nil {
			t.Fatal(err)
		}
	}
	now := newFakeClock().Now()
	write(fmt.Sprintf("old-%d.flag", deadPID), "watchdog old RSS 1B>0B\n", now.Add(-2*time.Hour))
	write(fmt.Sprintf("recent-%d.flag", deadPID), "watchdog recent RSS 1B>0B\n", now.Add(-30*time.Minute))
	write(fmt.Sprintf("live-%d.flag", os.Getpid()), "watchdog live RSS 1B>0B\n", now.Add(-2*time.Hour))
	write("malformed.flag", "watchdog bad RSS 1B>0B\n", now.Add(-2*time.Hour))

	opts := Options{Command: "web", Scenario: "idle", StateDir: dir, Budgets: watchFile("linux", "web", "idle", limits.WatchdogBudget{PeakRSSBytes: 100})}
	vals := payload(6, func(i int) sample { return sample{Trigger: 500} })
	r := newRig(t, opts, vals)
	if _, err := os.Stat(filepath.Join(dir, fmt.Sprintf("old-%d.flag", deadPID))); !os.IsNotExist(err) {
		t.Fatalf("old dead flag not trimmed: %v", err)
	}
	for _, keep := range []string{fmt.Sprintf("recent-%d.flag", deadPID), fmt.Sprintf("live-%d.flag", os.Getpid()), "malformed.flag"} {
		if _, err := os.Stat(filepath.Join(dir, keep)); err != nil {
			t.Fatalf("trim removed %s: %v", keep, err)
		}
	}
	r.stepN(t, 5)
	r.waitFor(t, "herdsman watchdog: web RSS=500B budget=100B sustained=15s", 1)
	if got := count(r.stderr.String(), "herdsman watchdog:"); got != 1 {
		t.Fatalf("warning count = %d in %q", got, r.stderr.String())
	}
	own := flagPath(dir, "web", os.Getpid())
	b, err := os.ReadFile(own)
	if err != nil || string(b) != "watchdog web RSS 500B>100B\n" {
		t.Fatalf("own flag = %q, %v", b, err)
	}
	if st, err := os.Stat(own); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("own flag mode = %v, %v", st, err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) > 0 {
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), ".watchdog-") {
				t.Fatalf("temp flag file left: %s", e.Name())
			}
		}
	}
	write("extra.flag", "watchdog extra FDS 9>4\nwatchdog web RSS 500B>100B\n", now)
	flags := ReadFlags(dir)
	if !sort.StringsAreSorted(flags) {
		t.Fatalf("ReadFlags not sorted: %v", flags)
	}
	want := []string{"watchdog bad RSS 1B>0B", "watchdog extra FDS 9>4", "watchdog live RSS 1B>0B", "watchdog web RSS 500B>100B"}
	if strings.Join(flags, "\n") != strings.Join(want, "\n") {
		t.Fatalf("ReadFlags = %v, want %v", flags, want)
	}
	if got := ReadFlags(filepath.Join(dir, "missing")); got != nil {
		t.Fatalf("ReadFlags missing = %v", got)
	}
	r.h.Stop()
	if _, err := os.Stat(own); !os.IsNotExist(err) {
		t.Fatalf("own flag after Stop: %v", err)
	}
}

func TestWarningLineModeEndings(t *testing.T) {
	r := reading{"10ms", "5ms/30s"}
	if got, want := warningLine("web", "CPU", r, 15*time.Second, ModeWarn),
		"herdsman watchdog: web CPU=10ms budget=5ms/30s sustained=15s (warning only; HERDSMAN_WATCHDOG=exit to exit)"; got != want {
		t.Fatalf("warn line = %q, want %q", got, want)
	}
	if got, want := warningLine("web", "CPU", r, 15*time.Second, ModeExit),
		"herdsman watchdog: web CPU=10ms budget=5ms/30s sustained=15s (exiting with code 76)"; got != want {
		t.Fatalf("exit line = %q, want %q", got, want)
	}
}

func TestCanonicalFlagsAllMetrics(t *testing.T) {
	cases := []struct {
		metric string
		r      reading
		canon  string
		warn   string
	}{
		{"CPU", reading{"10ms", "5ms/30s"}, "watchdog web CPU 10ms>5ms/30s", "herdsman watchdog: web CPU=10ms budget=5ms/30s sustained=15s (warning only; HERDSMAN_WATCHDOG=exit to exit)"},
		{"RSS", reading{"41943040B", "33554432B"}, "watchdog web RSS 41943040B>33554432B", "herdsman watchdog: web RSS=41943040B budget=33554432B sustained=15s (warning only; HERDSMAN_WATCHDOG=exit to exit)"},
		{"GROWTH", reading{"4194304B", "2097152B"}, "watchdog web GROWTH 4194304B>2097152B", "herdsman watchdog: web GROWTH=4194304B budget=2097152B sustained=15s (warning only; HERDSMAN_WATCHDOG=exit to exit)"},
		{"FDS", reading{"12", "4"}, "watchdog web FDS 12>4", "herdsman watchdog: web FDS=12 budget=4 sustained=15s (warning only; HERDSMAN_WATCHDOG=exit to exit)"},
	}
	for _, c := range cases {
		if got := canonicalFlag("web", c.metric, c.r); got != c.canon {
			t.Errorf("%s canonical = %q, want %q", c.metric, got, c.canon)
		}
		if got := warningLine("web", c.metric, c.r, 15*time.Second, ModeWarn); got != c.warn {
			t.Errorf("%s warning = %q, want %q", c.metric, got, c.warn)
		}
		if got := recoveryLine("web", c.metric); got != fmt.Sprintf("herdsman watchdog: web %s=recovered", c.metric) {
			t.Errorf("%s recovery = %q", c.metric, got)
		}
	}
}

func TestSamplesStayBoundedAndResultsMatch(t *testing.T) {
	const steps = 5015
	budget := limits.WatchdogBudget{CPUMSPer30S: 5, PeakRSSBytes: 1000, GrowthBytes: 100, FDelta: 4}
	f := watchFile("linux", "long", "idle", budget)
	entry, ok := chooseEntry(f, "linux", runtime.GOARCH, "long", "idle")
	if !ok {
		t.Fatal("budget entry not found")
	}
	vals := make([]sample, steps)
	for n := 1; n <= steps; n++ {
		s := sample{Trigger: 500, Growth: 100, FDs: 10}
		if n >= 5001 {
			s.Trigger = 2000
		}
		if n >= 5004 {
			s.FDs = 15
		}
		if n >= 5007 {
			s.Growth = 300
		}
		if n >= 5011 {
			s.CPU = 10 * time.Millisecond
		}
		vals[n-1] = s
	}
	dir := t.TempDir()
	_ = os.Chmod(dir, 0o700)
	after := make(chan int, 1)
	rec := &rigStderr{}
	opts := Options{Command: "long", Scenario: "idle", StateDir: dir, Budgets: f, goos: "linux", getenv: mapGetenv(nil),
		Stderr: rec, afterSample: func(n int) { after <- n }}
	h := &Handle{done: make(chan struct{}), dir: dir, flagPath: flagPath(dir, "long", os.Getpid())}
	fs := &fakeSampler{values: vals}
	fc := newFakeClock()
	w := newWatcher(h, opts, ModeWarn, opts.getenv, entry, fs, fc)
	attachLogQueue(t, h, w, false)
	ctx, cancel := context.WithCancel(context.Background())
	go w.run(ctx)
	t.Cleanup(func() { cancel(); <-h.done })
	for n := 1; n <= steps; n++ {
		fc.advance(t, sampleInterval)
		timer := time.NewTimer(10 * time.Second)
		select {
		case got := <-after:
			timer.Stop()
			if got != n {
				t.Fatalf("sample %d, want %d", got, n)
			}
		case <-timer.C:
			t.Fatal("watchdog did not finish a sample")
		}
	}
	if got := len(w.samples); got != 7 {
		t.Fatalf("retained samples = %d, want 7 after %d steps", got, steps)
	}
	cancel()
	<-h.done
	<-h.logDone
	for _, want := range []string{
		"herdsman watchdog: long RSS=2000B budget=1000B sustained=15s",
		"herdsman watchdog: long FDS=15 budget=14 sustained=15s",
		"herdsman watchdog: long GROWTH=200B budget=100B sustained=15s",
		"herdsman watchdog: long CPU=10ms budget=5ms/30s sustained=15s",
	} {
		if got := count(rec.String(), want); got != 1 {
			t.Fatalf("warning %q count = %d in %q", want, got, rec.String())
		}
	}
	wantFlags := []string{
		"watchdog long CPU 10ms>5ms/30s",
		"watchdog long FDS 15>14",
		"watchdog long GROWTH 200B>100B",
		"watchdog long RSS 2000B>1000B",
	}
	if got := ReadFlags(dir); strings.Join(got, "\n") != strings.Join(wantFlags, "\n") {
		t.Fatalf("flags = %v, want %v", got, wantFlags)
	}
}

func TestNoHerdrImportOrRequests(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, e.Name(), nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, imp := range f.Imports {
			p := strings.Trim(imp.Path.Value, `"`)
			bad := strings.Contains(p, "internal/herdr") || strings.Contains(p, "os/exec") || p == "net" || strings.HasPrefix(p, "net/") || strings.Contains(p, "golang.org/x/sys")
			if bad {
				t.Errorf("%s imports forbidden %q", e.Name(), p)
			}
			if i := strings.Index(p, "/internal/"); i >= 0 {
				rest := p[i+len("/internal/"):]
				if rest != "sys" && rest != "limits" {
					t.Errorf("%s imports internal package %q; allowed only internal/sys and internal/limits", e.Name(), p)
				}
			}
		}
	}
}
