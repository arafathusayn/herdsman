package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/limits"
	"github.com/arafathusayn/herdsman/internal/secrets"
)

func TestG13RedactingTailClosedBeforeExit76(t *testing.T) {
	const value = "sk-tail-Secret-value"
	withVerbKeychain(t, "T=s/a", mapKeychain{"s/a": value})
	oldBudgets, oldInterval, oldExit := watchdogTestBudgets, watchdogTestInterval, watchdogExit
	t.Cleanup(func() { watchdogTestBudgets, watchdogTestInterval, watchdogExit = oldBudgets, oldInterval, oldExit })
	watchdogTestBudgets = &limits.File{Schema: 1, Entries: []limits.Entry{{OS: runtime.GOOS, Command: "web", Scenario: "idle",
		Watchdog: limits.WatchdogBudget{PeakRSSBytes: 1}}}}
	watchdogTestInterval = 10 * time.Millisecond
	var out, errOut bytes.Buffer
	exitCh := make(chan int, 1)
	seen := make(chan string, 1)
	watchdogExit = func(code int) {
		seen <- out.String()
		exitCh <- code
	}
	t.Setenv("HERDSMAN_WATCHDOG", "exit")
	commands["g13-probe"] = command{name: "g13-probe", run: func(_ []string, _ io.Reader, stdout, stderr io.Writer) int {
		_, _ = io.WriteString(stdout, "visible "+value[:7])
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		h, code := startWatchdog(ctx, "web", "idle", "", os.Getenv, stderr, func() <-chan struct{} { cancel(); return nil }, false)
		if code != 0 {
			return code
		}
		defer h.Finish()
		select {
		case <-ctx.Done():
			return 0
		case <-time.After(5 * time.Second):
			return 1
		}
	}}
	t.Cleanup(func() { delete(commands, "g13-probe") })
	_ = runCommand(commands["g13-probe"], []string{"g13-probe"}, &out, &errOut)
	select {
	case code := <-exitCh:
		if code != 76 {
			t.Fatalf("exit code %d, want 76", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("watchdog did not exit 76")
	}
	got := <-seen
	if strings.Contains(got, value[:7]) {
		t.Fatalf("partial secret printed before exit 76: %q", got)
	}
	if !strings.Contains(got, "visible "+secrets.Marker) {
		t.Fatalf("held tail was not flushed before exit 76: %q (err %q)", got, errOut.String())
	}
}
