package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/limits"
	"github.com/arafathusayn/herdsman/internal/secrets"
)

func init() {
	if os.Getenv("HERDSMAN_TEST_BLOCK_CMD") == "1" {
		register(command{name: "blocked-output", run: blockedOutputRun})
	}
}

type watchdogReasonWriter struct {
	w      io.Writer
	reason chan struct{}
	once   sync.Once
}

func (r *watchdogReasonWriter) Write(p []byte) (int, error) {
	if strings.Contains(string(p), "exiting with code 76") {
		r.once.Do(func() { close(r.reason) })
	}
	return r.w.Write(p)
}

func blockedOutputRun(_ []string, _ io.Reader, stdout, stderr io.Writer) int {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reason := make(chan struct{})
	watched := &watchdogReasonWriter{w: stderr, reason: reason}
	h, code := startWatchdog(ctx, "web", "idle", "", os.Getenv, watched, func() <-chan struct{} { cancel(); return nil }, false)
	if code != 0 {
		return code
	}
	defer h.Finish()
	deadline := time.Now().Add(10 * time.Second)
	for {
		flags, _ := filepath.Glob(filepath.Join(os.Getenv("HERDSMAN_WATCHDOG_DIR"), "*.flag"))
		if len(flags) > 0 {
			break
		}
		if time.Now().After(deadline) {
			return 1
		}
		time.Sleep(5 * time.Millisecond)
	}
	select {
	case <-reason:
	case <-time.After(10 * time.Second):
		return 1
	}
	_, _ = io.WriteString(stderr, "end se")
	big := bytes.Repeat([]byte("x"), 1<<16)
	for i := 0; i < 64; i++ {
		if _, err := stdout.Write(big); err != nil {
			return 1
		}
	}
	<-ctx.Done()
	return 0
}

func TestBlockedStdoutStillExits76(t *testing.T) {
	wdDir := t.TempDir()
	_ = os.Chmod(wdDir, 0o700)
	gate := filepath.Join(wdDir, "gate")
	cmd := exec.Command(os.Args[0], "blocked-output")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	_ = stdout
	var stderr lockedBuffer
	cmd.Stderr = &stderr
	cmd.Env = subprocessEnv("HERDSMAN_TEST_MAIN=1", "HERDSMAN_TEST_WATCHDOG_FAST=1",
		testWatchdogGateEnv+"="+gate, "HERDSMAN_TEST_WATCHDOG_INTERVAL_MS=100", "HERDSMAN_WATCHDOG=exit",
		"HERDSMAN_WATCHDOG_DIR="+wdDir, "HERDSMAN_SECRETS=T=s/a", "HERDSMAN_TEST_SECRET_VALUE=secretvalue",
		"HERDSMAN_TEST_BLOCK_CMD=1",
		"HOME="+t.TempDir())
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
		}
	})
	openWatchdogGate(t, gate)
	start := time.Now()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-done:
		if code := cmd.ProcessState.ExitCode(); code != 76 {
			t.Fatalf("exit %d, want 76; stderr %q", code, stderr.String())
		}
		if elapsed := time.Since(start); elapsed > 30*time.Second {
			t.Fatalf("exit took %v", elapsed)
		}
	case <-time.After(40 * time.Second):
		_ = cmd.Process.Kill()
		<-done
		t.Fatal("exit 76 blocked behind a full stdout pipe")
	}
	if !strings.Contains(stderr.String(), "end se") {
		t.Fatalf("stderr tail was lost behind blocked stdout: %q", stderr.String())
	}
}

func TestRedactingTailClosedBeforeExit76(t *testing.T) {
	const value = "sk-tail-Secret-value"
	withVerbKeychain(t, "T=s/a", mapKeychain{"s/a": value})
	oldBudgets, oldInterval, oldExit := watchdogTestBudgets, watchdogTestInterval, watchdogExit
	t.Cleanup(func() { watchdogTestBudgets, watchdogTestInterval, watchdogExit = oldBudgets, oldInterval, oldExit })
	watchdogTestBudgets = &limits.File{Schema: 1, Entries: []limits.Entry{{OS: runtime.GOOS, Arch: runtime.GOARCH, Command: "web", Scenario: "idle",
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
	commands["redact-tail-probe"] = command{name: "redact-tail-probe", run: func(_ []string, _ io.Reader, stdout, stderr io.Writer) int {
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
		case <-time.After(10 * time.Second):
			return 1
		}
	}}
	t.Cleanup(func() { delete(commands, "redact-tail-probe") })
	_ = runCommand(commands["redact-tail-probe"], []string{"redact-tail-probe"}, &out, &errOut)
	select {
	case code := <-exitCh:
		if code != 76 {
			t.Fatalf("exit code %d, want 76", code)
		}
	case <-time.After(15 * time.Second):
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
