package main

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/herdr/herdrtest"
	"github.com/arafathusayn/herdsman/internal/inbox"
	"github.com/arafathusayn/herdsman/internal/inbox/inboxtest"
)

func configureSignalCleanupTestHooks() {
	dir := os.Getenv("HERDSMAN_TEST_CHECKPOINTER_PROMPT_DIR")
	if dir == "" {
		return
	}
	checkpointerPrompt = func(ctx context.Context, target, text string) error {
		_ = os.WriteFile(filepath.Join(dir, "prompting"), []byte("prompting\n"), 0o600)
		deadline := time.Now().Add(30 * time.Second)
		for {
			if _, err := os.Stat(filepath.Join(dir, "release")); err == nil {
				break
			}
			if time.Now().After(deadline) {
				return ctx.Err()
			}
			time.Sleep(5 * time.Millisecond)
		}
		_ = os.WriteFile(filepath.Join(dir, "cleaned"), []byte("cleaned\n"), 0o600)
		return ctx.Err()
	}
}

func waitProcessAlive(t *testing.T, cmd *exec.Cmd, d time.Duration) {
	t.Helper()
	time.Sleep(d)
	if err := syscall.Kill(cmd.Process.Pid, 0); err != nil {
		t.Fatalf("process died before cleanup was released: %v", err)
	}
}

func TestWatchdogExitSignalDuringCleanupCheckpointer(t *testing.T) {
	srv := herdrtest.Start(t)
	fx := herdrtest.Serve(srv)
	box := inboxtest.New(t)
	box.Enroll("sender-pane", "sender-session", "receiver-pane", "receiver-session")
	fx.SetAgent("receiver-pane", herdrtest.Agent("receiver-pane", "receiver-session"))
	dir := t.TempDir()
	tr := filepath.Join(dir, "t.jsonl")
	if err := os.WriteFile(tr, []byte(`{"type":"assistant","message":{"usage":{"input_tokens":7}}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	markers, wdDir := t.TempDir(), t.TempDir()
	cmd := exec.Command(os.Args[0], "checkpointer")
	cmd.Env = subprocessEnv(append(box.Env(), "HERDSMAN_TEST_MAIN=1", "HERDSMAN_TEST_WATCHDOG_FAST=1",
		"HERDSMAN_TEST_WATCHDOG_INTERVAL_MS=400", "HERDSMAN_TEST_CHECKPOINTER_PROMPT_DIR="+markers,
		"HERDSMAN_WATCHDOG=exit", "HERDSMAN_WATCHDOG_DIR="+wdDir, "HERDR_SOCKET_PATH="+srv.Socket,
		"TARGET=receiver-pane", "HERDSMAN_ORCHESTRATOR="+inboxtest.Orchestrator, "TRANSCRIPT="+tr,
		"LOG="+filepath.Join(dir, "log"), "PROMPT=/save-memory now", "LIMIT=1", "INTERVAL=1", "LOCK_WAIT=60",
		"HOME="+t.TempDir())...)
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
	waitFile(t, filepath.Join(markers, "prompting"), 10*time.Second)
	lock := filepath.Join(box.Dir, inbox.MutationLock)
	if !inbox.Exists(lock) {
		t.Fatal("checkpointer did not hold the input lock before exit")
	}
	flag := filepath.Join(wdDir, fmt.Sprintf("checkpointer-%d.flag", cmd.Process.Pid))
	waitFile(t, flag, 10*time.Second)
	time.Sleep(100 * time.Millisecond)
	_ = cmd.Process.Signal(syscall.SIGTERM)
	time.Sleep(50 * time.Millisecond)
	_ = cmd.Process.Signal(syscall.SIGTERM)
	waitProcessAlive(t, cmd, 150*time.Millisecond)
	if err := os.WriteFile(filepath.Join(markers, "release"), []byte("release\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, _ := waitCommand(t, cmd, 10*time.Second)
	if code != 76 {
		t.Fatalf("checkpointer exit %d, want 76; stderr %q", code, stderr.String())
	}
	if _, err := os.Stat(filepath.Join(markers, "cleaned")); err != nil {
		t.Fatalf("checkpointer cleanup did not finish: %v", err)
	}
	if inbox.Exists(lock) {
		t.Fatal("checkpointer input lock left behind after exit 76")
	}
}

type webStdout struct {
	mu   sync.Mutex
	buf  bytes.Buffer
	once sync.Once
	url  chan string
}

var webURLRE = regexp.MustCompile(`(http://127\.0\.0\.1:\d+)/#t=([0-9A-Za-z_-]+)`)

func (w *webStdout) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, _ = w.buf.Write(p)
	if m := webURLRE.FindStringSubmatch(w.buf.String()); m != nil {
		w.once.Do(func() { w.url <- m[1] + "\n" + m[2] })
	}
	return len(p), nil
}

func (w *webStdout) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

func TestWatchdogExitSignalDuringCleanupWeb(t *testing.T) {
	fake := herdrtest.Start(t)
	home, wdDir := t.TempDir(), t.TempDir()
	cmd := exec.Command(os.Args[0], "web", "--port", "0", "--no-qr", "--client", "none")
	out := &webStdout{url: make(chan string, 1)}
	cmd.Stdout = out
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	cmd.Env = subprocessEnv("HERDSMAN_TEST_MAIN=1", "HERDSMAN_TEST_WATCHDOG_FAST=1",
		"HERDSMAN_TEST_WATCHDOG_INTERVAL_MS=400", "HERDSMAN_WATCHDOG=exit", "HERDSMAN_WATCHDOG_DIR="+wdDir,
		"HERDR_SOCKET_PATH="+fake.Socket, "HOME="+home, "XDG_CONFIG_HOME="+filepath.Join(home, ".config"),
		"XDG_STATE_HOME="+filepath.Join(home, ".state"))
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
		}
	})
	var hostport, token string
	select {
	case s := <-out.url:
		hostport, token, _ = strings.Cut(s, "\n")
		hostport = strings.TrimPrefix(hostport, "http://")
	case <-time.After(10 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatalf("web did not print a URL: stdout %q stderr %q", out.String(), stderr.String())
	}
	conn, err := net.Dial("tcp", hostport)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := fmt.Fprintf(conn, "POST /api/pair HTTP/1.1\r\nHost: %s\r\nX-Herdsman-Token: %s\r\nContent-Type: application/json\r\nContent-Length: 100\r\n\r\n{", hostport, token); err != nil {
		t.Fatal(err)
	}
	waitFile(t, filepath.Join(wdDir, fmt.Sprintf("web-%d.flag", cmd.Process.Pid)), 10*time.Second)
	time.Sleep(100 * time.Millisecond)
	_ = cmd.Process.Signal(syscall.SIGTERM)
	time.Sleep(50 * time.Millisecond)
	_ = cmd.Process.Signal(syscall.SIGTERM)
	waitProcessAlive(t, cmd, 150*time.Millisecond)
	_ = conn.Close()
	code, _ := waitCommand(t, cmd, 10*time.Second)
	if code != 76 {
		t.Fatalf("web exit %d, want 76; stderr %q stdout %q", code, stderr.String(), out.String())
	}
}
