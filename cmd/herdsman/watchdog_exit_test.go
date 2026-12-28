package main

import (
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/daemon"
	"github.com/arafathusayn/herdsman/internal/herdr/herdrtest"
	"github.com/arafathusayn/herdsman/internal/inbox"
	"github.com/arafathusayn/herdsman/internal/inbox/inboxtest"
	"github.com/arafathusayn/herdsman/internal/limits"
	"github.com/arafathusayn/herdsman/internal/tui"
)

const (
	testWatchdogGateEnv   = "HERDSMAN_TEST_WATCHDOG_GATE"
	testWatchdogGateBytes = 256 << 20
)

var testWatchdogGateBlock []byte

var testOpenFDs []*os.File

func mapAndTouch(size int) []byte {
	block, err := syscall.Mmap(-1, 0, size, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_ANON|syscall.MAP_PRIVATE)
	if err != nil {
		panic(err)
	}
	for i := 0; i < len(block); i += 4096 {
		block[i] = 1
	}
	return block
}

func watchdogFastBudgets() *limits.File {
	f := &limits.File{Schema: 1}
	for _, command := range []string{
		"web", "wait", "watch implementers", "watch reviewer", "watch prs",
		"run-check --publish", "checkpointer", "message wait", "message wait daemon",
		"message courier", "message card-watch", "notice wait", "daemon run", "mcp", "launch --view",
	} {
		f.Entries = append(f.Entries, limits.Entry{
			OS: runtime.GOOS, Arch: runtime.GOARCH, Command: command, Scenario: "idle",
			Watchdog: limits.WatchdogBudget{PeakRSSBytes: 256 << 20},
		})
	}
	return f
}

func testWatchdogWarnBudgets() *limits.File {
	f := &limits.File{Schema: 1}
	for _, command := range []string{
		"web", "wait", "watch implementers", "watch reviewer", "watch prs",
		"run-check --publish", "checkpointer", "message wait", "message wait daemon",
		"message courier", "message card-watch", "notice wait", "daemon run", "mcp", "launch --view",
	} {
		f.Entries = append(f.Entries, limits.Entry{
			OS: runtime.GOOS, Arch: runtime.GOARCH, Command: command, Scenario: "idle",
			Watchdog: limits.WatchdogBudget{PeakRSSBytes: 1},
		})
	}
	return f
}

func configureWatchdogTestHooks() {
	configureSignalCleanupTestHooks()
	if v := os.Getenv("HERDSMAN_TEST_SECRET_VALUE"); v != "" {
		verbKeychain = mapKeychain{"s/a": v}
	}
	if gate := os.Getenv("HERDSMAN_TEST_WATCHDOG_EXIT_GATE"); gate != "" {
		watchdogTestExitGate = func() {
			_ = os.WriteFile(gate+".started", []byte("started\n"), 0o600)
			for {
				if _, err := os.Stat(gate + ".release"); err == nil {
					return
				}
				time.Sleep(5 * time.Millisecond)
			}
		}
	}
	if n, err := strconv.Atoi(os.Getenv("HERDSMAN_TEST_OPEN_FDS")); err == nil && n > 0 {
		debug.FreeOSMemory()
		go func() {
			dir := os.Getenv("HERDSMAN_WATCHDOG_DIR")
			deadline := time.Now().Add(10 * time.Second)
			for {
				if strings.Contains(watchdogFlagsText(dir), " RSS ") || time.Now().After(deadline) {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			for i := 0; i < n; i++ {
				if f, err := os.Open("/dev/null"); err == nil {
					testOpenFDs = append(testOpenFDs, f)
				}
			}
			if m := os.Getenv("HERDSMAN_TEST_OPEN_FDS_MARKER"); m != "" {
				_ = os.WriteFile(m, []byte("open\n"), 0o600)
			}
			var blocks [][]byte
			deadline = time.Now().Add(10 * time.Second)
			for !strings.Contains(watchdogFlagsText(dir), " GROWTH ") {
				if len(blocks) < 32 {
					blocks = append(blocks, mapAndTouch(32<<20))
				}
				if time.Now().After(deadline) {
					break
				}
				time.Sleep(100 * time.Millisecond)
			}
		}()
	}
	if os.Getenv("HERDSMAN_TEST_WATCHDOG_FAST") != "1" {
		return
	}
	watchdogTestBudgets = watchdogFastBudgets()
	if os.Getenv("HERDSMAN_TEST_FDS_BUDGET") == "1" {
		f := &limits.File{Schema: 1}
		for _, command := range []string{"web", "daemon run", "mcp", "wait"} {
			f.Entries = append(f.Entries, limits.Entry{OS: runtime.GOOS, Arch: runtime.GOARCH, Command: command, Scenario: "idle",
				Watchdog: limits.WatchdogBudget{PeakRSSBytes: 1, GrowthBytes: 16 << 20, FDelta: 1}})
		}
		watchdogTestBudgets = f
	}
	ms := 20
	if v := os.Getenv("HERDSMAN_TEST_WATCHDOG_INTERVAL_MS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			ms = n
		}
	}
	watchdogTestInterval = time.Duration(ms) * time.Millisecond
	if gate := os.Getenv(testWatchdogGateEnv); gate != "" {
		go func() {
			for {
				if _, err := os.Stat(gate); err == nil {
					break
				}
				time.Sleep(2 * time.Millisecond)
			}
			block := make([]byte, testWatchdogGateBytes)
			for i := 0; i < len(block); i += 4096 {
				block[i] = 1
			}
			testWatchdogGateBlock = block
		}()
	}
}

func openWatchdogGate(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(path, []byte("go\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// fakeHCAttach is the fake hc attach used by the launch --view terminal test:
// it puts its terminal into raw mode, records both transitions, and restores
// the terminal when the helper interrupts it.
func fakeHCAttach() int {
	restore, err := tui.NewTerminal(os.Stdin).MakeRaw()
	if err != nil {
		fmt.Fprintln(os.Stderr, "fake hc:", err)
		return 1
	}
	dir := os.Getenv("HERDSMAN_TEST_FAKE_HC_DIR")
	_ = os.WriteFile(filepath.Join(dir, "raw"), []byte("raw\n"), 0o644)
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	<-sigs
	if err := restore(); err != nil {
		fmt.Fprintln(os.Stderr, "fake hc restore:", err)
		return 1
	}
	_ = os.WriteFile(filepath.Join(dir, "restored"), []byte("restored\n"), 0o644)
	return 0
}

func subprocessEnv(extra ...string) []string {
	out := make([]string, 0, len(os.Environ())+len(extra))
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(k, "HERDR_") || strings.HasPrefix(k, "HC_") || strings.HasPrefix(k, "HERDSMAN_") {
			continue
		}
		out = append(out, kv)
	}
	return append(out, extra...)
}

func waitFile(t *testing.T, path string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if _, err := os.Stat(path); err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("file %s did not appear", path)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func waitFileGone(t *testing.T, path string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if _, err := os.Stat(path); os.IsNotExist(err) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("file %s still exists", path)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func startWait(cmd *exec.Cmd) <-chan error {
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	return done
}

func waitCode(t *testing.T, cmd *exec.Cmd, done <-chan error, timeout time.Duration) (int, time.Duration) {
	t.Helper()
	start := time.Now()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
		return cmd.ProcessState.ExitCode(), time.Since(start)
	case <-timer.C:
		_ = cmd.Process.Kill()
		<-done
		t.Fatal("command did not exit before timeout")
		return 0, 0
	}
}

func waitCommand(t *testing.T, cmd *exec.Cmd, timeout time.Duration) (int, time.Duration) {
	t.Helper()
	done := make(chan error, 1)
	start := time.Now()
	go func() { done <- cmd.Wait() }()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
		return cmd.ProcessState.ExitCode(), time.Since(start)
	case <-timer.C:
		_ = cmd.Process.Kill()
		<-done
		t.Fatal("command did not exit before timeout")
		return 0, 0
	}
}

func TestWatchdogExitFileMessageReleasesLocks(t *testing.T) {
	srv := herdrtest.Start(t)
	fx := herdrtest.Serve(srv)
	c := inboxtest.New(t)
	c.Enroll("sender-pane", "sender-session", "receiver-pane", "receiver-session")
	for _, a := range []map[string]any{herdrtest.Agent("sender-pane", "sender-session"), herdrtest.Agent("receiver-pane", "receiver-session")} {
		fx.SetAgent(a["pane_id"].(string), a)
	}
	wdDir, gate := t.TempDir(), filepath.Join(t.TempDir(), "gate")
	_ = os.Chmod(wdDir, 0o700)
	cmd := exec.Command(os.Args[0], "message", "courier")
	cmd.Env = subprocessEnv(append(c.Env(), "HERDSMAN_TEST_MAIN=1", "HERDSMAN_TEST_WATCHDOG_FAST=1",
		testWatchdogGateEnv+"="+gate, "HERDSMAN_TEST_WATCHDOG_INTERVAL_MS=500", "HERDSMAN_WATCHDOG=exit", "HERDSMAN_WATCHDOG_DIR="+wdDir,
		"HERDR_SOCKET_PATH="+srv.Socket, "HERDR_PANE_ID=sender-pane", "HERDSMAN_NAME=route-adjutant",
		"RUN_FOR=0", "SWEEP=60", "HOME="+t.TempDir())...)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
		}
	})
	lock := filepath.Join(c.Dir, "courier.lock")
	deadline := time.Now().Add(10 * time.Second)
	for !inbox.Exists(lock) || srv.Subscribers() == 0 {
		if time.Now().After(deadline) {
			_ = cmd.Process.Kill()
			t.Fatal("the courier never took its lock and subscribed")
		}
		time.Sleep(20 * time.Millisecond)
	}
	openWatchdogGate(t, gate)
	at := waitAnyFlagTime(t, wdDir, 10*time.Second)
	elapsed := exitAfterFlagTime(t, cmd, at, nil, nil)
	t.Logf("message courier: exit after flag %v", elapsed)
	if inbox.Exists(lock) {
		t.Fatal("the courier lock is left behind after watchdog exit 76")
	}
	flags, _ := filepath.Glob(filepath.Join(wdDir, "*.flag"))
	if len(flags) == 0 {
		t.Fatalf("flag file did not stay in %s after exit 76", wdDir)
	}
	b, err := os.ReadFile(flags[0])
	if err != nil || !strings.HasPrefix(string(b), "watchdog message courier RSS ") {
		t.Fatalf("flag file = %q, %v", b, err)
	}
}

func runWatchdogExitDaemon(t *testing.T, signalDuring, inspect bool) {
	t.Helper()
	base, err := os.MkdirTemp("", "wdd")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	home, ph := filepath.Join(base, "h"), filepath.Join(base, "p")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(ph, 0o700); err != nil {
		t.Fatal(err)
	}
	gate := filepath.Join(base, "gate")
	exitGate := filepath.Join(base, "exitgate")
	args := []string{"daemon", "run", "--private-home", ph}
	if inspect {
		args = append(args, "--inspect")
	}
	cmd := exec.Command(os.Args[0], args...)
	env := []string{"HERDSMAN_TEST_MAIN=1", "HERDSMAN_TEST_WATCHDOG_FAST=1",
		testWatchdogGateEnv + "=" + gate, "HERDSMAN_TEST_WATCHDOG_INTERVAL_MS=100", "HERDSMAN_WATCHDOG=exit",
		"HOME=" + home, "HERDR_SOCKET_PATH=" + filepath.Join(base, "no-herdr.sock")}
	if signalDuring {
		env = append(env, "HERDSMAN_TEST_WATCHDOG_EXIT_GATE="+exitGate)
	}
	cmd.Env = subprocessEnv(env...)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
		}
	})
	socket := daemon.SocketPath(ph)
	waitFile(t, socket, 10*time.Second)
	openWatchdogGate(t, gate)
	var flagAt time.Time
	var waiter <-chan error
	if signalDuring {
		waitAnyFlagTime(t, filepath.Join(ph, "watchdog"), 10*time.Second)
		waitFile(t, exitGate+".started", 10*time.Second)
		waiter = startWait(cmd)
		if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
			t.Fatalf("signal during exit was too late: %v", err)
		}
		deadline := time.Now().Add(10 * time.Second)
		for {
			select {
			case err := <-waiter:
				t.Fatalf("signal ended daemon during exit: %v", err)
			default:
			}
			if _, err := os.Stat(socket); os.IsNotExist(err) {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("daemon did not react to SIGTERM during exit")
			}
			time.Sleep(10 * time.Millisecond)
		}
		select {
		case err := <-waiter:
			t.Fatalf("signal ended daemon during exit: %v", err)
		case <-time.After(200 * time.Millisecond):
		}
		if err := os.WriteFile(exitGate+".release", []byte("go\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		flagAt = time.Now()
	} else {
		flagAt = waitAnyFlagTime(t, filepath.Join(ph, "watchdog"), 10*time.Second)
	}
	var code int
	var elapsed time.Duration
	if waiter != nil {
		code, elapsed = waitCode(t, cmd, waiter, 10*time.Second)
	} else {
		code, elapsed = waitCommand(t, cmd, 10*time.Second)
	}
	if code != 76 {
		t.Fatalf("daemon run exit %d, want 76", code)
	}
	if signalDuring && elapsed > 5*time.Second {
		t.Fatalf("signal during exit took %v", elapsed)
	}
	if after := time.Since(flagAt); after >= 6*time.Second {
		t.Fatalf("daemon run exit took %v after flag file, want under 6s", after)
	} else {
		t.Logf("daemon run: exit after flag %v", after)
	}
	if _, err := os.Stat(socket); !os.IsNotExist(err) {
		t.Fatalf("daemon socket still exists after exit 76: %v", err)
	}
	flags, _ := filepath.Glob(filepath.Join(ph, "watchdog", "*.flag"))
	if len(flags) == 0 {
		t.Fatal("daemon flag file did not stay after exit 76")
	}
}

func TestWatchdogExitDaemonRemovesSocket(t *testing.T) {
	runWatchdogExitDaemon(t, false, false)
}

func TestWatchdogExitSignalDuringExit(t *testing.T) {
	runWatchdogExitDaemon(t, true, false)
}

func TestWatchdogExitDaemonInspectRemovesSocket(t *testing.T) {
	runWatchdogExitDaemon(t, false, true)
}
