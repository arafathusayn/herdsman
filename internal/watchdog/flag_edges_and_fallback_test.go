package watchdog

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/limits"
)

func TestFlagModeHelpersRejectBadFoldersAndErrors(t *testing.T) {
	if got := resolveOptionsDir(Options{}, mapGetenv(map[string]string{"HERDSMAN_WATCHDOG_DIR": "rel"})); got != "" {
		t.Fatalf("relative watchdog dir in options = %q, want none", got)
	}
	if got := sanitizeCommand(""); got != "watchdog" {
		t.Fatalf("sanitizeCommand(empty) = %q", got)
	}
	// Flag folder is a file.
	fileDir := filepath.Join(t.TempDir(), "afile")
	if err := os.WriteFile(fileDir, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := flagDirOK(fileDir); err == nil || !strings.Contains(err.Error(), "not a directory") {
		t.Fatalf("flagDirOK(file) = %v, want not a directory", err)
	}
	if err := writeFlagFile(fileDir, filepath.Join(fileDir, "x.flag"), map[string]string{"RSS": "watchdog web RSS 2B>1B"}); err == nil {
		t.Fatal("writeFlagFile accepted a file as flag folder")
	}
	if got := ReadFlags(fileDir); got != nil {
		t.Fatalf("ReadFlags(file) = %v", got)
	}
	// Clearing with an empty path is a no-op; clearing a directory path is an error.
	if err := writeFlagFile("", "", nil); err != nil {
		t.Fatalf("empty clear: %v", err)
	}
	nonempty := filepath.Join(t.TempDir(), "adir")
	if err := os.Mkdir(nonempty, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nonempty, "child"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeFlagFile("", nonempty, nil); err == nil {
		t.Fatal("clearing a directory path succeeded")
	}
	// MkdirAll error: parent is a file.
	base := t.TempDir()
	parentFile := filepath.Join(base, "pfile")
	if err := os.WriteFile(parentFile, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeFlagFile(filepath.Join(parentFile, "child"), filepath.Join(parentFile, "child", "x.flag"), map[string]string{"RSS": "watchdog web RSS 2B>1B"}); err == nil || !strings.Contains(err.Error(), "not a directory") {
		t.Fatalf("MkdirAll error = %v, want not a directory", err)
	}
	// CreateTemp error: read-only owned folder (not group/other writable).
	if os.Getuid() != 0 {
		ro := filepath.Join(t.TempDir(), "ro")
		if err := os.Mkdir(ro, 0o500); err != nil {
			t.Fatal(err)
		}
		_ = os.Chmod(ro, 0o500)
		defer os.Chmod(ro, 0o700)
		if err := writeFlagFile(ro, filepath.Join(ro, "x.flag"), map[string]string{"RSS": "watchdog web RSS 2B>1B"}); err == nil {
			t.Fatal("CreateTemp error not returned")
		}
	}
	// Rename error: target path is a non-empty directory; no temp file left.
	rw := filepath.Join(t.TempDir(), "rw")
	if err := os.Mkdir(rw, 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(rw, "target")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "child"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeFlagFile(rw, target, map[string]string{"RSS": "watchdog web RSS 2B>1B"}); err == nil {
		t.Fatal("Rename error not returned")
	}
	if entries, _ := os.ReadDir(rw); len(entries) != 1 || entries[0].Name() != "target" {
		t.Fatalf("rename failure left files: %v", entries)
	}
	// Bad pid / names.
	if pidAlive(0) || pidAlive(-3) {
		t.Fatal("pidAlive accepted non-positive pid")
	}
	for _, name := range []string{"noflag", "web-123", "web-abc.flag", "web-0.flag", "web-.flag"} {
		if _, ok := parseFlagPID(name); ok {
			t.Errorf("parseFlagPID(%q) accepted", name)
		}
	}
}

func TestRuntimeMetricsArePositive(t *testing.T) {
	m := readRuntimeMetrics()
	if m.Total == 0 || m.Heap == 0 || m.Goroutines == 0 {
		t.Fatalf("readRuntimeMetrics = %+v; want all above zero", m)
	}
}

func TestFinishSignalsCleanupWhenExitRequestedDuringStop(t *testing.T) {
	done := make(chan struct{})
	cleanupDone := make(chan struct{})
	exitDone := make(chan struct{})
	var h *Handle
	h = &Handle{done: done, cleanupDone: cleanupDone, exitDone: exitDone, cancel: func() {
		h.exitRequested.Store(true)
		close(done)
	}}
	finished := make(chan struct{})
	go func() { h.Finish(); close(finished) }()
	select {
	case <-cleanupDone:
	case <-time.After(10 * time.Second):
		t.Fatal("Finish did not signal cleanup after Stop when exit was requested")
	}
	select {
	case <-finished:
		t.Fatal("Finish returned before exitDone")
	default:
	}
	close(exitDone)
	select {
	case <-finished:
	case <-time.After(10 * time.Second):
		t.Fatal("Finish did not return after exitDone")
	}
}

func TestSecondExitRequestIsIgnoredWhileExitInFlight(t *testing.T) {
	var stopCalls atomic.Int32
	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	h := &Handle{
		cleanupDone: make(chan struct{}), exitDone: make(chan struct{}),
		exit: func(int) {},
		stopCommand: func() <-chan struct{} {
			stopCalls.Add(1)
			entered <- struct{}{}
			return release
		},
	}
	h.requestExit()
	<-entered
	h.requestExit()
	select {
	case <-entered:
		t.Fatal("a second requestExit started another exit")
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	<-h.exitDone
	if stopCalls.Load() != 1 {
		t.Fatalf("stop calls = %d, want 1", stopCalls.Load())
	}
}

func TestZeroBudgetStartsNoSampler(t *testing.T) {
	smp := &callCountingSampler{}
	dir := filepath.Join(t.TempDir(), "flags")
	opts := Options{Command: "web", Scenario: "idle", StateDir: dir, goos: "linux",
		Budgets: watchFile("linux", "web", "idle", limits.WatchdogBudget{}),
		getenv:  mapGetenv(map[string]string{"HERDSMAN_WATCHDOG": "warn"}), Stderr: &bytes.Buffer{}}
	h := start(context.Background(), opts, smp, newFakeClock())
	select {
	case <-h.Done():
	default:
		t.Fatal("zero-limit entry returned an open handle")
	}
	h.Finish()
	if smp.calls != 0 {
		t.Fatalf("zero-limit entry sampled %d times", smp.calls)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("zero-limit entry created flag dir: %v", err)
	}
}

func TestFallbackClearsCPUFDSKeepsRSS(t *testing.T) {
	dir := t.TempDir()
	_ = os.Chmod(dir, 0o700)
	entry := limits.Entry{OS: "linux", Arch: "amd64", Command: "web", Scenario: "idle",
		Watchdog: limits.WatchdogBudget{CPUMSPer30S: 1, PeakRSSBytes: 1000, GrowthBytes: 1000, FDelta: 1}}
	opts := Options{Command: "web", Scenario: "idle", Stderr: &bytes.Buffer{}}
	h := &Handle{dir: dir, flagPath: filepath.Join(dir, "web-1.flag")}
	w := newWatcher(h, opts, ModeWarn, mapGetenv(nil), entry, nil, newFakeClock())
	attachLogQueue(t, h, w, true)
	w.metrics["RSS"].active, w.metrics["CPU"].active, w.metrics["FDS"].active = true, true, true
	w.activeFlags["RSS"] = "watchdog web RSS 500B>1000B"
	w.activeFlags["CPU"] = "watchdog web CPU 1ms>1ms/30s"
	w.activeFlags["FDS"] = "watchdog web FDS 1>1"
	w.writeFlags()
	w.samples[1] = sampleRecord{s: sample{Fallback: true, Trigger: 500, FDs: 5}}
	w.process(1)
	b, _ := os.ReadFile(h.flagPath)
	if strings.Contains(string(b), "CPU") || strings.Contains(string(b), "FDS") || !strings.Contains(string(b), "RSS") {
		t.Fatalf("fallback flag file = %q, want only RSS", b)
	}
	if _, ok := w.metrics["CPU"]; ok {
		t.Error("CPU metric kept after fallback")
	}
	if _, ok := w.metrics["FDS"]; ok {
		t.Error("FDS metric kept after fallback")
	}
	if _, ok := w.metrics["RSS"]; !ok {
		t.Error("RSS metric cleared by fallback")
	}
}

func TestZeroWindowUsesThirtySeconds(t *testing.T) {
	entry := limits.Entry{Watchdog: limits.WatchdogBudget{CPUMSPer30S: 5}}
	opts := Options{Command: "web", Scenario: "idle", Stderr: &bytes.Buffer{}}
	h := &Handle{}
	w := newWatcher(h, opts, ModeWarn, mapGetenv(nil), entry, nil, newFakeClock())
	attachLogQueue(t, h, w, true)
	now := time.Now()
	w.samples[2] = sampleRecord{at: now, s: sample{CPU: 0}}
	w.samples[1] = sampleRecord{at: now, s: sample{CPU: 10 * time.Millisecond}}
	got := w.evaluate(8)
	if len(got) != 1 || got[0].name != "CPU" || got[0].reading.actual != "10ms" || !got[0].breach {
		t.Fatalf("zero window evaluate = %+v, want CPU 10ms breach", got)
	}
}

func TestFlagWriteErrorLoggedOnce(t *testing.T) {
	parent := filepath.Join(t.TempDir(), "parent-file")
	if err := os.WriteFile(parent, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(parent, "x")
	rec := &rigStderr{}
	h := &Handle{dir: dir, flagPath: filepath.Join(dir, "web-1.flag")}
	opts := Options{Command: "web", Scenario: "idle", Stderr: rec}
	w := newWatcher(h, opts, ModeWarn, mapGetenv(nil), limits.Entry{}, nil, newFakeClock())
	attachLogQueue(t, h, w, true)
	w.activeFlags["RSS"] = "watchdog web RSS 1B>0B"
	w.writeFlags()
	w.writeFlags()
	waitRigText(t, rec, "cannot write flag file", 1)
	if n := strings.Count(rec.String(), "cannot write flag file"); n != 1 {
		t.Fatalf("write error logged %d times, want 1: %q", n, rec.String())
	}
}
