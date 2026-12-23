package daemon

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/limits"
	"github.com/arafathusayn/herdsman/internal/watchdog"
)

func TestG1DaemonAcceptsPrivateHomeAfterWatchdogFlags(t *testing.T) {
	home := shortDir(t)
	ph := filepath.Join(home, ".herdsman-private")
	budgets := &limits.File{Schema: 1, Entries: []limits.Entry{{OS: runtime.GOOS, Arch: runtime.GOARCH, Command: "web", Scenario: "idle",
		Watchdog: limits.WatchdogBudget{PeakRSSBytes: 1}}}}
	h := watchdog.Start(context.Background(), watchdog.Options{Command: "web", Scenario: "idle",
		StateDir: filepath.Join(ph, "watchdog"), Stderr: os.Stderr, Exit: func(int) {}, Budgets: budgets,
		Interval: 5 * time.Millisecond})
	defer h.Stop()
	deadline := time.Now().Add(3 * time.Second)
	for {
		flags, _ := filepath.Glob(filepath.Join(ph, "watchdog", "*.flag"))
		if len(flags) > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("watchdog did not write a flag")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err := checkPrivateHome(ph); err != nil {
		t.Fatalf("daemon refuses the private home the watchdog created: %v", err)
	}
}
