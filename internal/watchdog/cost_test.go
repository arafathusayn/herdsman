//go:build !race

package watchdog

import (
	"bytes"
	"context"
	"runtime"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/limits"
	"github.com/arafathusayn/herdsman/internal/sys"
)

func costBudget(goos string) *limits.File {
	return watchFile(goos, "cost", "idle", limits.WatchdogBudget{
		CPUMSPer30S:  1 << 30,
		PeakRSSBytes: 1 << 60,
		GrowthBytes:  1 << 60,
		FDelta:       1 << 30,
	})
}

func processCPU(t *testing.T) time.Duration {
	t.Helper()
	s, err := sys.Self()
	if err != nil {
		t.Skipf("sys.Self unavailable: %v", err)
	}
	return s.CPU
}

func TestWatchdogOwnCost(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skipf("no OS sampler on %s", runtime.GOOS)
	}
	const n = 60
	dir := t.TempDir()
	after := make(chan int, n)
	opts := Options{
		Command: "cost", Scenario: "idle", StateDir: dir,
		Budgets: costBudget(runtime.GOOS), goos: runtime.GOOS,
		getenv:      mapGetenv(nil),
		afterSample: func(int) { after <- 1 },
	}
	smp := &osSampler{self: sys.Self, goos: runtime.GOOS, metrics: readRuntimeMetrics}
	fc := newFakeClock()
	beforeG := runtime.NumGoroutine()
	cpuBefore := processCPU(t)
	var memBefore, memAfter runtime.MemStats
	runtime.ReadMemStats(&memBefore)
	h := start(context.Background(), opts, smp, fc)
	runningG := runtime.NumGoroutine()
	if runningG-beforeG > 2 {
		h.Stop()
		t.Fatalf("running goroutines = %d, before = %d; watchdog added more than watcher and writer", runningG, beforeG)
	}
	for i := 0; i < n; i++ {
		fc.advance(t, sampleInterval)
		timer := time.NewTimer(10 * time.Second)
		select {
		case <-after:
			timer.Stop()
		case <-timer.C:
			h.Stop()
			t.Fatal("watchdog sample timed out")
		}
	}
	cpuAfter := processCPU(t)
	runtime.ReadMemStats(&memAfter)
	h.Stop()
	if h.Breached() {
		t.Fatal("never-breach budget reported breached")
	}
	deadline := time.Now().Add(10 * time.Second)
	for runtime.NumGoroutine() > beforeG {
		if time.Now().After(deadline) {
			t.Fatalf("goroutines after Stop = %d, before = %d", runtime.NumGoroutine(), beforeG)
		}
		time.Sleep(10 * time.Millisecond)
	}
	cpuPer := time.Duration(int64(cpuAfter-cpuBefore) / n)
	if cpuPer > 2*time.Millisecond {
		t.Errorf("CPU per sample = %v, want <= 2ms", cpuPer)
	}
	allocPer := (memAfter.TotalAlloc - memBefore.TotalAlloc) / n
	if allocPer > 64*1024 {
		t.Errorf("allocations per sample = %d bytes, want <= 64 KiB", allocPer)
	}
}

func TestWatchdogWarnVsOffCost(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skipf("no OS sampler on %s", runtime.GOOS)
	}
	const n = 12 // 12 x 5 s = 60 s of fake clock
	run := func(mode string) (samples int, cpu time.Duration, alloc uint64, stderr string) {
		after := make(chan int, n)
		opts := Options{
			Command: "cost", Scenario: "idle", StateDir: t.TempDir(),
			Budgets: costBudget(runtime.GOOS), goos: runtime.GOOS,
			getenv:      mapGetenv(map[string]string{"HERDSMAN_WATCHDOG": mode}),
			afterSample: func(int) { after <- 1 },
		}
		smp := &osSampler{self: sys.Self, goos: runtime.GOOS, metrics: readRuntimeMetrics}
		fc := newFakeClock()
		var buf bytes.Buffer
		opts.Stderr = &buf
		cpuBefore := processCPU(t)
		var memBefore, memAfter runtime.MemStats
		runtime.ReadMemStats(&memBefore)
		h := start(context.Background(), opts, smp, fc)
		if mode != "off" {
			for i := 0; i < n; i++ {
				fc.advance(t, sampleInterval)
				timer := time.NewTimer(10 * time.Second)
				select {
				case <-after:
					samples++
					timer.Stop()
				case <-timer.C:
					h.Stop()
					t.Fatal("watchdog sample timed out")
				}
			}
		}
		cpuAfter := processCPU(t)
		runtime.ReadMemStats(&memAfter)
		h.Stop()
		if h.Breached() {
			t.Fatal("never-breach budget reported breached")
		}
		return samples, cpuAfter - cpuBefore, memAfter.TotalAlloc - memBefore.TotalAlloc, buf.String()
	}
	warnSamples, warnCPU, warnAlloc, warnErr := run("warn")
	offSamples, offCPU, offAlloc, offErr := run("off")
	if warnSamples != n {
		t.Errorf("warn samples = %d, want %d", warnSamples, n)
	}
	if offSamples != 0 {
		t.Errorf("off samples = %d, want 0", offSamples)
	}
	if warnErr != "" || offErr != "" {
		t.Errorf("never-breach output: warn=%q off=%q", warnErr, offErr)
	}
	if warnCPU-offCPU > 50*time.Millisecond {
		t.Errorf("warn CPU delta over 60 s = %v, want <= 50ms", warnCPU-offCPU)
	}
	if int64(warnAlloc)-int64(offAlloc) > 1<<20 {
		t.Errorf("warn heap allocation delta over 60 s = %d bytes, want <= 1 MiB", int64(warnAlloc)-int64(offAlloc))
	}
}
