//go:build !race

package watchdog

import (
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/limits"
	"github.com/arafathusayn/herdsman/internal/sys"
)

// What the watchdog itself costs: two goroutines, and little CPU and memory
// for each sample.
func TestOwnCost(t *testing.T) {
	self := func() sys.Sample {
		s, err := sys.Self()
		if err != nil {
			t.Skipf("no sampler on %s: %v", runtime.GOOS, err)
		}
		return s
	}
	const n = 60
	never := limits.WatchdogBudget{CPUMSPer30S: 1 << 30, PeakRSSBytes: 1 << 60, GrowthBytes: 1 << 60, FDelta: 1 << 30}
	after := make(chan int, n)
	clk := &fakeClock{step: make(chan time.Time), limit: make(chan time.Time)}
	goroutines := runtime.NumGoroutine()
	h := start(Options{Mode: ModeWarn, Command: "cost", Dir: filepath.Join(t.TempDir(), "flags"), Budgets: table("cost", "idle", never),
		goos: "linux", goarch: "amd64", afterSample: func(n int) { after <- n }}, osSampler{self: sys.Self, goos: runtime.GOOS}, clk)
	defer h.Finish()
	if more := runtime.NumGoroutine() - goroutines; more > 2 {
		t.Errorf("%d more goroutines", more)
	}
	var before, now runtime.MemStats
	runtime.ReadMemStats(&before)
	cpu, at := self().CPU, time.Unix(0, 0)
	for range n {
		at = at.Add(sampleInterval)
		clk.step <- at
		within(t, after, "a sample")
	}
	cpu = self().CPU - cpu
	runtime.ReadMemStats(&now)
	if h.Breached() {
		t.Error("a breach of a budget that nothing reaches")
	}
	if per := cpu / n; per > 2*time.Millisecond {
		t.Errorf("%v CPU for a sample", per)
	}
	if per := (now.TotalAlloc - before.TotalAlloc) / n; per > 64<<10 {
		t.Errorf("%d bytes allocated for a sample", per)
	}
	h.Finish()
	for end := time.Now().Add(testWait); runtime.NumGoroutine() > goroutines; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("%d goroutines after the end, %d before", runtime.NumGoroutine(), goroutines)
		}
	}
}
