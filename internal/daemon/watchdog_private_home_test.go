package daemon

import (
	"io"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/limits"
	"github.com/arafathusayn/herdsman/internal/watchdog"
)

// A watched command may make the private home before the daemon first starts.
func TestDaemonAcceptsPrivateHomeAfterWatchdogFlags(t *testing.T) {
	ph := filepath.Join(shortDir(t), ".herdsman-private")
	dir := watchdog.ResolveDir(func(string) string { return "" }, ph)
	h := watchdog.Start(watchdog.Options{Mode: watchdog.ModeWarn, Command: "web", Dir: dir, Stderr: io.Discard,
		Interval: 5 * time.Millisecond,
		Budgets: &limits.File{Schema: 1, Entries: []limits.Entry{{OS: runtime.GOOS, Arch: runtime.GOARCH, Command: "web", Scenario: "idle",
			Watchdog: limits.WatchdogBudget{PeakRSSBytes: 1}}}}})
	if h == nil {
		t.Skip("this build cannot measure a process")
	}
	defer h.Finish()
	for deadline := time.Now().Add(10 * time.Second); len(watchdog.ReadFlags(dir)) == 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the watchdog wrote no flag")
		}
	}
	if err := checkPrivateHome(ph); err != nil {
		t.Fatalf("the daemon refuses the private home that the watchdog made: %v", err)
	}
	if fi, err := os.Stat(ph); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("private home: %v, %v", fi, err)
	}
}
