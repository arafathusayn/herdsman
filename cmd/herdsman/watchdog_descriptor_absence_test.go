package main

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/herdr/herdrtest"
	"github.com/arafathusayn/herdsman/internal/limits"
)

func watchdogFlagsText(dir string) string {
	flags, _ := filepath.Glob(filepath.Join(dir, "*.flag"))
	var b strings.Builder
	for _, f := range flags {
		c, _ := os.ReadFile(f)
		b.Write(c)
	}
	return b.String()
}

func TestClientsHaveNoDescriptorCheck(t *testing.T) {
	oldBudgets, oldInterval, oldExit := watchdogTestBudgets, watchdogTestInterval, watchdogExit
	t.Cleanup(func() { watchdogTestBudgets, watchdogTestInterval, watchdogExit = oldBudgets, oldInterval, oldExit })
	watchdogTestInterval = 10 * time.Millisecond
	watchdogExit = func(int) {}
	cases := []struct {
		command string
		noFDS   bool
		breach  bool
	}{
		{"web", true, false}, {"daemon run", true, false}, {"mcp", true, false}, {"wait", false, true},
	}
	for _, tc := range cases {
		t.Run(tc.command, func(t *testing.T) {
			budget := limits.WatchdogBudget{PeakRSSBytes: 1 << 60, FDelta: 1}
			if !tc.breach {
				budget = limits.WatchdogBudget{PeakRSSBytes: 1, GrowthBytes: 16 << 20, FDelta: 1}
			}
			watchdogTestBudgets = &limits.File{Schema: 1, Entries: []limits.Entry{{OS: runtime.GOOS, Arch: runtime.GOARCH, Command: tc.command, Scenario: "idle",
				Watchdog: budget}}}
			dir := filepath.Join(t.TempDir(), "watchdog")
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			var stderr lockedBuffer
			t.Setenv("HERDSMAN_WATCHDOG", "warn")
			debug.FreeOSMemory()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			h, code := startWatchdog(ctx, tc.command, "idle", dir, os.Getenv, &stderr, func() <-chan struct{} { cancel(); return nil }, tc.noFDS)
			if code != 0 {
				t.Fatalf("start code %d", code)
			}
			defer h.Stop()
			waitFlag := func(metric string) {
				t.Helper()
				deadline := time.Now().Add(10 * time.Second)
				for {
					if strings.Contains(watchdogFlagsText(dir), metric) {
						return
					}
					if time.Now().After(deadline) {
						t.Fatalf("no %s flag; flags=%q stderr=%q", metric, watchdogFlagsText(dir), stderr.String())
					}
					time.Sleep(10 * time.Millisecond)
				}
			}
			waitStderr := func(sub string) {
				t.Helper()
				deadline := time.Now().Add(10 * time.Second)
				for {
					if strings.Contains(stderr.String(), sub) {
						return
					}
					if time.Now().After(deadline) {
						t.Fatalf("no %q in stderr; flags=%q stderr=%q", sub, watchdogFlagsText(dir), stderr.String())
					}
					time.Sleep(10 * time.Millisecond)
				}
			}
			fdDir := t.TempDir()
			var files []*os.File
			defer func() {
				for _, f := range files {
					_ = f.Close()
				}
			}()
			if tc.breach {
				deadline := time.Now().Add(10 * time.Second)
				for !h.Breached() {
					if len(files) < 150 {
						f, err := os.CreateTemp(fdDir, "fd")
						if err != nil {
							t.Fatal(err)
						}
						files = append(files, f)
					}
					if time.Now().After(deadline) {
						break
					}
					time.Sleep(50 * time.Millisecond)
				}
				if !h.Breached() {
					t.Fatalf("breached=false want true; stderr=%q", stderr.String())
				}
				waitStderr("FDS=")
				return
			}
			waitFlag(" RSS ")
			for i := 0; i < 10; i++ {
				f, err := os.CreateTemp(fdDir, "fd")
				if err != nil {
					t.Fatal(err)
				}
				files = append(files, f)
			}
			var blocks [][]byte
			t.Cleanup(func() {
				for _, b := range blocks {
					_ = syscall.Munmap(b)
				}
			})
			deadline := time.Now().Add(10 * time.Second)
			for !strings.Contains(watchdogFlagsText(dir), " GROWTH ") {
				if len(blocks) < 32 {
					blocks = append(blocks, mapAndTouch(32<<20))
				}
				if time.Now().After(deadline) {
					break
				}
				time.Sleep(100 * time.Millisecond)
			}
			if !strings.Contains(watchdogFlagsText(dir), " GROWTH ") {
				t.Fatalf("no GROWTH flag after %d blocks; flags=%q stderr=%q", len(blocks), watchdogFlagsText(dir), stderr.String())
			}
			waitStderr("GROWTH=")
			if got := watchdogFlagsText(dir); strings.Contains(got, " FDS ") || strings.Contains(stderr.String(), "FDS=") {
				t.Fatalf("%s warned on descriptors: flags=%q stderr=%q", tc.command, got, stderr.String())
			}
		})
	}
}

func TestRealCommandsNoFDS(t *testing.T) {
	type tc struct {
		name     string
		args     []string
		stdin    bool
		setup    func(t *testing.T) []string
		wantWarn bool
	}
	cases := []tc{
		{name: "web", args: []string{"web", "--backend", "herdr-tui", "--port", "0", "--no-qr", "--client", "none", "--host", "127.0.0.1"},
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
				ph := shortSocketDir(t)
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
						t.Fatalf("%s did not reach %s; flags=%q stderr=%q", c.name, path, watchdogFlagsText(wdDir), stderr.String())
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
						t.Fatalf("%s wait timed out; flags=%q stderr=%q", c.name, watchdogFlagsText(wdDir), stderr.String())
					}
					time.Sleep(10 * time.Millisecond)
				}
			}
			waitFileOrFail(marker, 10*time.Second)
			wait(10*time.Second, func() bool { return strings.Contains(watchdogFlagsText(wdDir), " RSS ") })
			if c.wantWarn {
				wait(10*time.Second, func() bool {
					return strings.Contains(watchdogFlagsText(wdDir), " FDS ") && strings.Contains(stderr.String(), "FDS=")
				})
			} else {
				wait(10*time.Second, func() bool {
					return strings.Contains(watchdogFlagsText(wdDir), " GROWTH ") && strings.Contains(stderr.String(), "GROWTH=")
				})
				if got := watchdogFlagsText(wdDir); strings.Contains(got, " FDS ") || strings.Contains(stderr.String(), "FDS=") {
					t.Fatalf("%s warned on descriptors: flags=%q stderr=%q", c.name, got, stderr.String())
				}
			}
			_ = cmd.Process.Kill()
			<-done
		})
	}
}

func shortSocketDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "g2d")
	if err != nil {
		t.Fatal(err)
	}
	_ = os.Chmod(dir, 0o700)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}
