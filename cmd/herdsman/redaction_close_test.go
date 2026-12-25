package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/limits"
	"github.com/arafathusayn/herdsman/internal/secrets"
)

type blockingCloseWriter struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once
	mu      sync.Mutex
	buf     bytes.Buffer
}

func (w *blockingCloseWriter) Write(p []byte) (int, error) {
	w.once.Do(func() { close(w.entered) })
	<-w.release
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}

func (w *blockingCloseWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

type slowStderrWriter struct {
	pause time.Duration
	mu    sync.Mutex
	buf   bytes.Buffer
}

func (w *slowStderrWriter) Write(p []byte) (int, error) {
	time.Sleep(w.pause)
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}

func (w *slowStderrWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

func TestRedactingCloseBoundedAfterWatchdogLogWaitTimeout(t *testing.T) {
	const value = "sk-close-Secret-value"
	withVerbKeychain(t, "T=s/a", mapKeychain{"s/a": value})
	oldBudgets, oldInterval := watchdogTestBudgets, watchdogTestInterval
	t.Cleanup(func() { watchdogTestBudgets, watchdogTestInterval = oldBudgets, oldInterval })
	watchdogTestBudgets = &limits.File{Schema: 1, Entries: []limits.Entry{{OS: runtime.GOOS, Arch: runtime.GOARCH, Command: "web", Scenario: "idle",
		Watchdog: limits.WatchdogBudget{PeakRSSBytes: 1}}}}
	watchdogTestInterval = 10 * time.Millisecond
	t.Setenv("HERDSMAN_WATCHDOG", "warn")
	blocked := &blockingCloseWriter{entered: make(chan struct{}), release: make(chan struct{})}
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(blocked.release) }) }
	t.Cleanup(release)
	ended := make(chan struct{})
	commands["redact-close-stuck"] = command{name: "redact-close-stuck", run: func(_ []string, _ io.Reader, stdout, stderr io.Writer) int {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		h, code := startWatchdog(ctx, "web", "idle", "", os.Getenv, stderr, func() <-chan struct{} { cancel(); return nil }, false)
		if code != 0 {
			return code
		}
		select {
		case <-blocked.entered:
		case <-time.After(10 * time.Second):
			h.Finish()
			return 1
		}
		h.Finish()
		close(ended)
		return 0
	}}
	t.Cleanup(func() { delete(commands, "redact-close-stuck") })
	done := make(chan error, 1)
	go func() {
		var out bytes.Buffer
		done <- runCommand(commands["redact-close-stuck"], []string{"redact-close-stuck"}, &out, blocked)
	}()
	select {
	case <-ended:
	case <-time.After(15 * time.Second):
		release()
		t.Fatal("probe command did not end")
	}
	start := time.Now()
	select {
	case err := <-done:
		if err != nil {
			release()
			t.Fatalf("runCommand: %v", err)
		}
		if elapsed := time.Since(start); elapsed > 10*time.Second {
			release()
			t.Fatalf("runCommand took %v after the command ended, want bounded redacting close", elapsed)
		}
	case <-time.After(10 * time.Second):
		release()
		<-done
		t.Fatal("runCommand hung closing the redacting stderr after the watchdog log wait timed out")
	}
	release()
}

func TestRedactingTailReachesSlowReader(t *testing.T) {
	const value = "sk-slow-Secret-value"
	for _, stream := range []string{"stderr", "stdout"} {
		t.Run(stream, func(t *testing.T) {
			withVerbKeychain(t, "T=s/a", mapKeychain{"s/a": value})
			slow := &slowStderrWriter{pause: 2 * time.Second}
			var fast bytes.Buffer
			name := "redact-slow-" + stream
			commands[name] = command{name: name, run: func(_ []string, _ io.Reader, stdout, stderr io.Writer) int {
				if stream == "stderr" {
					_, _ = io.WriteString(stderr, "visible "+value[:7])
				} else {
					_, _ = io.WriteString(stdout, "visible "+value[:7])
				}
				return 0
			}}
			t.Cleanup(func() { delete(commands, name) })
			start := time.Now()
			var err error
			if stream == "stderr" {
				err = runCommand(commands[name], []string{name}, &fast, slow)
			} else {
				err = runCommand(commands[name], []string{name}, slow, &fast)
			}
			if err != nil {
				t.Fatalf("runCommand: %v", err)
			}
			if elapsed := time.Since(start); elapsed < 2*time.Second {
				t.Fatalf("runCommand returned after %v, before the slow reader finished", elapsed)
			}
			got := slow.String()
			if !strings.Contains(got, "visible "+secrets.Marker) || strings.Contains(got, value[:7]) {
				t.Fatalf("%s tail = %q, want the redacted tail after the slow reader", stream, got)
			}
		})
	}
}

func TestRedactingTailReachesSlowReaderWithHealthyWatchdog(t *testing.T) {
	const value = "sk-healthy-Secret-value"
	withVerbKeychain(t, "T=s/a", mapKeychain{"s/a": value})
	oldBudgets, oldInterval := watchdogTestBudgets, watchdogTestInterval
	t.Cleanup(func() { watchdogTestBudgets, watchdogTestInterval = oldBudgets, oldInterval })
	watchdogTestBudgets = &limits.File{Schema: 1, Entries: []limits.Entry{{OS: runtime.GOOS, Arch: runtime.GOARCH, Command: "web", Scenario: "idle",
		Watchdog: limits.WatchdogBudget{PeakRSSBytes: 1 << 50}}}}
	watchdogTestInterval = 10 * time.Millisecond
	t.Setenv("HERDSMAN_WATCHDOG", "warn")
	slow := &slowStderrWriter{pause: 2 * time.Second}
	var out bytes.Buffer
	name := "redact-healthy-slow"
	commands[name] = command{name: name, run: func(_ []string, _ io.Reader, stdout, stderr io.Writer) int {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		h, code := startWatchdog(ctx, "web", "idle", "", os.Getenv, stderr, func() <-chan struct{} { cancel(); return nil }, false)
		if code != 0 {
			return code
		}
		_, _ = io.WriteString(stderr, "visible "+value[:7])
		h.Finish()
		return 0
	}}
	t.Cleanup(func() { delete(commands, name) })
	start := time.Now()
	if err := runCommand(commands[name], []string{name}, &out, slow); err != nil {
		t.Fatalf("runCommand: %v", err)
	}
	if elapsed := time.Since(start); elapsed < 2*time.Second {
		t.Fatalf("runCommand returned after %v, before the slow reader finished", elapsed)
	}
	got := slow.String()
	if !strings.Contains(got, "visible "+secrets.Marker) || strings.Contains(got, value[:7]) {
		t.Fatalf("stderr tail = %q, want the redacted tail after the slow reader", got)
	}
}
