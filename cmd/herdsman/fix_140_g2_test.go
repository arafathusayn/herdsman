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
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/herdr/herdrtest"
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
			watchdogTestBudgets = &limits.File{Schema: 1, Entries: []limits.Entry{{OS: runtime.GOOS, Arch: runtime.GOARCH, Command: tc.command, Scenario: "idle",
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

func TestG2RealCommandsNoFDS(t *testing.T) {
	type tc struct {
		name     string
		args     []string
		stdin    bool
		setup    func(t *testing.T) []string
		wantWarn bool
	}
	cases := []tc{
		{name: "web", args: []string{"web", "--port", "0", "--no-qr", "--client", "none", "--host", "127.0.0.1"},
			setup: func(t *testing.T) []string {
				srv := herdrtest.Start(t)
				fx := herdrtest.Serve(srv)
				herdrtest.ServeWorld(fx)
				return []string{"HERDR_SOCKET_PATH=" + srv.Socket}
			}},
		{name: "daemon run", args: []string{"daemon", "run"},
			setup: func(t *testing.T) []string {
				srv := herdrtest.Start(t)
				fx := herdrtest.Serve(srv)
				herdrtest.ServeWorld(fx)
				ph := g2ShortDir(t)
				return []string{"HERDSMAN_PRIVATE_HOME=" + ph, "HERDR_SOCKET_PATH=" + srv.Socket}
			}},
		{name: "mcp", args: []string{"mcp"}, stdin: true,
			setup: func(t *testing.T) []string {
				return []string{"HERDR_SOCKET_PATH=" + filepath.Join(t.TempDir(), "none.sock")}
			}},
		{name: "wait", args: []string{"wait"}, wantWarn: true,
			setup: func(t *testing.T) []string {
				srv := herdrtest.Start(t)
				fx := herdrtest.Serve(srv)
				fx.SetAgent("w9:pR", herdrtest.Agent("w9:pR", "sess-r"))
				return []string{"HERDR_SOCKET_PATH=" + srv.Socket, "HERDSMAN_IMPLEMENTERS=", "HERDSMAN_REVIEWERS=rv-1:w9:pR",
					"HERDSMAN_REVIEWER_PANE=w9:pR", "HERDSMAN_REPORTS=" + t.TempDir(), "HERDSMAN_STATE=" + t.TempDir(),
					"POLL=2", "DEADLINE=30"}
			}},
	}
	flagsText := func(dir string) string {
		flags, _ := filepath.Glob(filepath.Join(dir, "*.flag"))
		var b strings.Builder
		for _, f := range flags {
			c, _ := os.ReadFile(f)
			b.Write(c)
		}
		return b.String()
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			wdDir := t.TempDir()
			_ = os.Chmod(wdDir, 0o700)
			marker := filepath.Join(wdDir, "fds-open")
			cmd := exec.Command(os.Args[0], c.args...)
			env := append(c.setup(t), "HERDSMAN_TEST_MAIN=1", "HERDSMAN_TEST_WATCHDOG_FAST=1",
				"HERDSMAN_TEST_FDS_BUDGET=1", "HERDSMAN_TEST_OPEN_FDS=4", "HERDSMAN_TEST_OPEN_FDS_MARKER="+marker,
				"HERDSMAN_TEST_WATCHDOG_INTERVAL_MS=100", "HERDSMAN_WATCHDOG=warn", "HERDSMAN_WATCHDOG_DIR="+wdDir, "HOME="+t.TempDir())
			cmd.Env = subprocessEnv(env...)
			var stdout, stderr lockedBuffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			var stdin io.WriteCloser
			if c.stdin {
				p, err := cmd.StdinPipe()
				if err != nil {
					t.Fatal(err)
				}
				stdin = p
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if stdin != nil {
					_ = stdin.Close()
				}
				if cmd.ProcessState == nil {
					_ = cmd.Process.Kill()
				}
			})
			done := make(chan error, 1)
			go func() { done <- cmd.Wait() }()
			waitFileOrFail := func(path string, timeout time.Duration) {
				deadline := time.Now().Add(timeout)
				for {
					if _, err := os.Stat(path); err == nil {
						return
					}
					select {
					case err := <-done:
						t.Fatalf("%s exited early: %v stdout=%q stderr=%q", c.name, err, stdout.String(), stderr.String())
					default:
					}
					if time.Now().After(deadline) {
						t.Fatalf("%s did not reach %s; flags=%q stderr=%q", c.name, path, flagsText(wdDir), stderr.String())
					}
					time.Sleep(10 * time.Millisecond)
				}
			}
			wait := func(timeout time.Duration, f func() bool) {
				deadline := time.Now().Add(timeout)
				for !f() {
					select {
					case err := <-done:
						t.Fatalf("%s exited early: %v stdout=%q stderr=%q", c.name, err, stdout.String(), stderr.String())
					default:
					}
					if time.Now().After(deadline) {
						t.Fatalf("%s wait timed out; flags=%q stderr=%q", c.name, flagsText(wdDir), stderr.String())
					}
					time.Sleep(10 * time.Millisecond)
				}
			}
			waitFileOrFail(marker, 10*time.Second)
			wait(10*time.Second, func() bool { return strings.Contains(flagsText(wdDir), " RSS ") })
			if c.wantWarn {
				wait(10*time.Second, func() bool { return strings.Contains(flagsText(wdDir), " FDS ") })
				if !strings.Contains(stderr.String(), "FDS=") {
					t.Fatalf("%s did not warn FDS: %q", c.name, stderr.String())
				}
			} else {
				time.Sleep(500 * time.Millisecond)
				if got := flagsText(wdDir); strings.Contains(got, " FDS ") || strings.Contains(stderr.String(), "FDS=") {
					t.Fatalf("%s warned on descriptors: flags=%q stderr=%q", c.name, got, stderr.String())
				}
			}
			_ = cmd.Process.Kill()
			<-done
		})
	}
}

func g2ShortDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "g2d")
	if err != nil {
		t.Fatal(err)
	}
	_ = os.Chmod(dir, 0o700)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}
