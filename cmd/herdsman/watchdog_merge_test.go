package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/daemon"
	"github.com/arafathusayn/herdsman/internal/herdr/herdrtest"
	"github.com/arafathusayn/herdsman/internal/inbox/inboxtest"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
)

func waitBlockedInFinish(t *testing.T, done <-chan int, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	buf := make([]byte, 1<<20)
	for {
		select {
		case code := <-done:
			t.Fatalf("message wait returned %d while exit 76 was still pending", code)
		default:
		}
		n := runtime.Stack(buf, true)
		for _, block := range strings.Split(string(buf[:n]), "\n\n") {
			if strings.Contains(block, "cmd/herdsman.runMessage") && strings.Contains(block, "watchdog.(*Handle).Finish") {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("message wait did not reach watchdog Finish")
		}
		time.Sleep(time.Millisecond)
	}
}

// TestMessageWatchdogExitBeatsCommandReturn: a watchdog exit releases the
// command, which makes its main return its own code; the process must still
// exit 76. The test hooks the process exit to pause it after 76 is requested
// and checks that runMessage does not return its command code first.
func TestMessageWatchdogExitBeatsCommandReturn(t *testing.T) {
	// Make the socket folder before the scrub so its TMPDIR is short (a Mac allows 103 characters).
	ph, err := os.MkdirTemp("", "wdr")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(ph) })
	scrubWatchdogTestEnv(t)
	inboxDir := filepath.Join(ph, "inbox")
	if err := os.MkdirAll(filepath.Join(inboxDir, "state"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(inboxDir, "state", "owner.json"),
		[]byte(`{"owner":"daemon","epoch":"e1","contract":2}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(ph, "daemon"), 0o700); err != nil {
		t.Fatal(err)
	}
	routes := fmt.Sprintf(`{"version":1,"routes":{"harbor":{"inbox":%q,"repo":"repo","herdr_socket":"","created":1}}}`+"\n", inboxDir)
	if err := os.WriteFile(filepath.Join(ph, "daemon", "routes.json"), []byte(routes), 0o600); err != nil {
		t.Fatal(err)
	}
	svc := &testMessageWait{}
	capture := &testVersionCapture{h: daemonv1.NewMessageServiceHandler(svc)}
	svc.versionFn = capture.version
	serveTestUnixHTTP(t, daemon.SocketPath(ph), capture)
	t.Setenv("HERDSMAN_PRIVATE_HOME", ph)
	t.Setenv("HERDSMAN_ROUTE", "harbor")
	t.Setenv("HERDSMAN_NAME", "adj-1")
	t.Setenv("DEADLINE", "120")
	t.Setenv("HEALTH_GRACE", "10")
	t.Setenv("HERDR_SOCKET_PATH", filepath.Join(ph, "none.sock"))
	t.Setenv("HERDSMAN_WATCHDOG", "exit")
	t.Setenv("HERDSMAN_WATCHDOG_DIR", t.TempDir())
	t.Setenv("HERDSMAN_INBOX", inboxDir)
	oldBudgets, oldInterval, oldExit := watchdogTestBudgets, watchdogTestInterval, watchdogExit
	watchdogTestBudgets = testWatchdogWarnBudgets()
	watchdogTestInterval = 10 * time.Millisecond
	exitCalled := make(chan int, 1)
	releaseExit := make(chan struct{})
	watchdogExit = func(code int) {
		exitCalled <- code
		<-releaseExit
	}
	t.Cleanup(func() {
		watchdogTestBudgets, watchdogTestInterval, watchdogExit = oldBudgets, oldInterval, oldExit
	})
	done := make(chan int, 1)
	go func() {
		done <- runMessage([]string{"wait"}, nil, io.Discard, io.Discard)
	}()
	select {
	case code := <-exitCalled:
		if code != 76 {
			t.Fatalf("watchdog exit code %d, want 76", code)
		}
	case code := <-done:
		t.Fatalf("message wait returned %d before the watchdog exit 76", code)
	case <-time.After(10 * time.Second):
		t.Fatal("the watchdog did not request exit 76")
	}
	waitBlockedInFinish(t, done, 10*time.Second)
	select {
	case code := <-done:
		t.Fatalf("message wait returned %d while exit 76 was still pending", code)
	case <-time.After(200 * time.Millisecond):
	}
	close(releaseExit)
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("message wait did not return after the test exit hook was released")
	}
}

// TestWatchdogDaemonSocketStopIsNormalEnd: a daemon asked over its socket to
// stop ends normally under HERDSMAN_WATCHDOG=exit: exit 0, no report, no
// flag file left and no second release.
func TestWatchdogDaemonSocketStopIsNormalEnd(t *testing.T) {
	base, err := os.MkdirTemp("", "wds")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	home, ph := filepath.Join(base, "h"), filepath.Join(base, "p")
	for _, dir := range []string{home, ph} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command(os.Args[0], "daemon", "run", "--private-home", ph)
	cmd.Env = subprocessEnv("HERDSMAN_TEST_MAIN=1", "HERDSMAN_TEST_WATCHDOG_FAST=1",
		"HERDSMAN_TEST_WATCHDOG_INTERVAL_MS=100", "HERDSMAN_WATCHDOG=exit",
		"HOME="+home, "HERDR_SOCKET_PATH="+filepath.Join(base, "no-herdr.sock"))
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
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
	c := daemon.NewClient(socket, daemonVersion())
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := c.Shutdown(ctx, "stop"); err != nil {
		t.Fatalf("shutdown over the socket: %v", err)
	}
	code, _ := waitCommand(t, cmd, 10*time.Second)
	if code != 0 {
		t.Fatalf("daemon exit %d, want 0; stderr %q", code, stderr.String())
	}
	if _, err := os.Stat(socket); !os.IsNotExist(err) {
		t.Fatalf("daemon socket still exists after a normal stop: %v", err)
	}
	if flags, _ := filepath.Glob(filepath.Join(ph, "watchdog", "*.flag")); len(flags) != 0 {
		t.Fatalf("a normal stop left watchdog flags: %v", flags)
	}
	log, _ := os.ReadFile(filepath.Join(ph, "daemon", "daemon.log"))
	if strings.Contains(string(log), "herdsman watchdog:") || strings.Contains(stderr.String(), "herdsman watchdog:") {
		t.Fatalf("a normal stop reported the watchdog: log %q stderr %q", log, stderr.String())
	}
}

// TestWatchdogExitAndDaemonSocketStopTogether: a watchdog exit paused at its
// test gate and a stop asked over the daemon's socket at the same time end
// the process with 76, without a hang or a double close.
func TestWatchdogExitAndDaemonSocketStopTogether(t *testing.T) {
	base, err := os.MkdirTemp("", "wdt")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	home, ph := filepath.Join(base, "h"), filepath.Join(base, "p")
	for _, dir := range []string{home, ph} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	gate, exitGate := filepath.Join(base, "gate"), filepath.Join(base, "exitgate")
	cmd := exec.Command(os.Args[0], "daemon", "run", "--private-home", ph)
	cmd.Env = subprocessEnv("HERDSMAN_TEST_MAIN=1", "HERDSMAN_TEST_WATCHDOG_FAST=1",
		testWatchdogGateEnv+"="+gate, "HERDSMAN_TEST_WATCHDOG_INTERVAL_MS=100", "HERDSMAN_WATCHDOG=exit",
		"HERDSMAN_TEST_WATCHDOG_EXIT_GATE="+exitGate,
		"HOME="+home, "HERDR_SOCKET_PATH="+filepath.Join(base, "no-herdr.sock"))
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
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
	waitAnyFlagTime(t, filepath.Join(ph, "watchdog"), 10*time.Second)
	waitFile(t, exitGate+".started", 10*time.Second)
	waiter := startWait(cmd)
	c := daemon.NewClient(socket, daemonVersion())
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := c.Shutdown(ctx, "stop"); err != nil {
		t.Fatalf("shutdown over the socket during the watchdog exit: %v", err)
	}
	waitFileGone(t, socket, 10*time.Second)
	lockPath := daemon.AccountLockPath(home)
	deadline := time.Now().Add(10 * time.Second)
	for {
		lock, err := os.OpenFile(lockPath, os.O_RDWR, 0o600)
		if err == nil {
			err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
			_ = lock.Close()
			if err == nil {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("the account lock was not released after the socket stop")
		}
		time.Sleep(10 * time.Millisecond)
	}
	select {
	case err := <-waiter:
		t.Fatalf("the process ended before the exit 76 gate opened: %v; stderr %q", err, stderr.String())
	case <-time.After(200 * time.Millisecond):
	}
	if err := os.WriteFile(exitGate+".release", []byte("go\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, _ := waitCode(t, cmd, waiter, 12*time.Second)
	if code != 76 {
		t.Fatalf("daemon exit %d, want 76; stderr %q", code, stderr.String())
	}
	if _, err := os.Stat(socket); !os.IsNotExist(err) {
		t.Fatalf("daemon socket still exists after exit 76: %v", err)
	}
	lock, err := os.OpenFile(daemon.AccountLockPath(home), os.O_RDWR, 0o600)
	if err != nil {
		t.Fatalf("open account lock: %v", err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatalf("the account lock is still held after exit 76: %v", err)
	}
	_ = syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	log, _ := os.ReadFile(filepath.Join(ph, "daemon", "daemon.log"))
	for _, s := range []string{"panic:", "close of closed channel", "all goroutines are asleep"} {
		if strings.Contains(string(log), s) || strings.Contains(stderr.String(), s) {
			t.Fatalf("exit 76 with a socket stop at the same time hit %q: log %q stderr %q", s, log, stderr.String())
		}
	}
}

type tickWriter struct {
	mu   sync.Mutex
	buf  bytes.Buffer
	tick chan struct{}
	once sync.Once
}

func (w *tickWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n, err := w.buf.Write(p)
	if strings.Contains(w.buf.String(), "TICK message-wait deadline") {
		w.once.Do(func() { close(w.tick) })
	}
	return n, err
}

// TestMessageFileModeWatchdogExitBeatsReturn: the file-mode branch of
// runMessage returns from e.Main at its deadline while a watchdog exit 76 is
// pending; its deferred wd.Finish must keep the command's own code from
// winning.
func TestMessageFileModeWatchdogExitBeatsReturn(t *testing.T) {
	// Start the fake Herdr before the scrub so its socket stays under the short TMPDIR (a Mac allows 103 characters).
	srv := herdrtest.Start(t)
	scrubWatchdogTestEnv(t)
	fx := herdrtest.Serve(srv)
	c := inboxtest.New(t)
	c.Enroll("sender-pane", "sender-session", "receiver-pane", "receiver-session")
	for _, a := range []map[string]any{herdrtest.Agent("sender-pane", "sender-session"), herdrtest.Agent("receiver-pane", "receiver-session")} {
		fx.SetAgent(a["pane_id"].(string), a)
	}
	c.Write(filepath.Join(c.Dir, "state", "watch-heartbeat"), "")
	for _, kv := range c.Env() {
		k, v, _ := strings.Cut(kv, "=")
		t.Setenv(k, v)
	}
	t.Setenv("HERDSMAN_ROUTE", "")
	t.Setenv("HERDSMAN_NAME", inboxtest.Orchestrator)
	t.Setenv("HERDR_PANE_ID", "receiver-pane")
	t.Setenv("HERDR_SOCKET_PATH", srv.Socket)
	t.Setenv("RECHECK", "1")
	t.Setenv("DEADLINE", "3")
	t.Setenv("HERDSMAN_WATCHDOG", "exit")
	t.Setenv("HERDSMAN_WATCHDOG_DIR", t.TempDir())
	oldBudgets, oldInterval, oldExit := watchdogTestBudgets, watchdogTestInterval, watchdogExit
	watchdogTestBudgets = testWatchdogWarnBudgets()
	watchdogTestInterval = 10 * time.Millisecond
	exitCalled := make(chan int, 1)
	releaseExit := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseExit) }) }
	watchdogExit = func(code int) {
		exitCalled <- code
		<-releaseExit
	}
	t.Cleanup(func() {
		release()
		watchdogTestBudgets, watchdogTestInterval, watchdogExit = oldBudgets, oldInterval, oldExit
	})
	out := &tickWriter{tick: make(chan struct{})}
	done := make(chan int, 1)
	go func() {
		done <- runMessage([]string{"wait"}, nil, out, io.Discard)
	}()
	select {
	case code := <-exitCalled:
		if code != 76 {
			t.Fatalf("watchdog exit code %d, want 76", code)
		}
	case code := <-done:
		t.Fatalf("file-mode message wait returned %d before watchdog exit 76", code)
	case <-time.After(10 * time.Second):
		t.Fatal("watchdog did not request exit 76")
	}
	select {
	case <-out.tick:
	case code := <-done:
		t.Fatalf("file-mode message wait returned %d before its deadline tick", code)
	case <-time.After(10 * time.Second):
		t.Fatal("file-mode message wait did not reach its deadline tick")
	}
	waitBlockedInFinish(t, done, 10*time.Second)
	select {
	case code := <-done:
		t.Fatalf("file-mode message wait returned %d while exit 76 was pending", code)
	case <-time.After(200 * time.Millisecond):
	}
	release()
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("file-mode message wait returned %d after the deadline, want 0", code)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("file-mode message wait did not return after releaseExit")
	}
}
