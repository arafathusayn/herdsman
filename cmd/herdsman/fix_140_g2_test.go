package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/limits"
)

func TestG2ClientsHaveNoDescriptorCheck(t *testing.T) {
	oldBudgets, oldInterval, oldExit := watchdogTestBudgets, watchdogTestInterval, watchdogExit
	t.Cleanup(func() { watchdogTestBudgets, watchdogTestInterval, watchdogExit = oldBudgets, oldInterval, oldExit })
	watchdogTestInterval = 10 * time.Millisecond
	watchdogExit = func(int) {}
	cases := []struct {
		command string
		breach  bool
	}{
		{"web", false}, {"daemon run", false}, {"mcp", false}, {"wait", true},
	}
	for _, tc := range cases {
		t.Run(tc.command, func(t *testing.T) {
			watchdogTestBudgets = &limits.File{Schema: 1, Entries: []limits.Entry{{OS: runtime.GOOS, Command: tc.command, Scenario: "idle",
				Watchdog: limits.WatchdogBudget{PeakRSSBytes: 1 << 60, FDelta: 1}}}}
			dir := filepath.Join(t.TempDir(), "watchdog")
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			var stderr bytes.Buffer
			t.Setenv("HERDSMAN_WATCHDOG", "warn")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			h, code := startWatchdog(ctx, tc.command, "idle", dir, os.Getenv, &stderr, func() <-chan struct{} { cancel(); return nil }, tc.command == "web" || tc.command == "daemon run" || tc.command == "mcp")
			if code != 0 {
				t.Fatalf("start code %d", code)
			}
			defer h.Stop()
			time.Sleep(25 * time.Millisecond)
			var files []*os.File
			for i := 0; i < 10; i++ {
				f, err := os.CreateTemp(t.TempDir(), "fd")
				if err != nil {
					t.Fatal(err)
				}
				files = append(files, f)
			}
			defer func() {
				for _, f := range files {
					_ = f.Close()
				}
			}()
			time.Sleep(150 * time.Millisecond)
			if h.Breached() != tc.breach {
				t.Fatalf("breached=%v want %v; stderr=%q", h.Breached(), tc.breach, stderr.String())
			}
			if !tc.breach && strings.Contains(stderr.String(), "FDS=") {
				t.Fatalf("client command warned FDS: %q", stderr.String())
			}
			_ = io.Discard
		})
	}
}
