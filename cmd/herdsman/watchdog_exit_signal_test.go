package main

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/daemon"
	"github.com/arafathusayn/herdsman/internal/herdr/herdrtest"
	"github.com/arafathusayn/herdsman/internal/inbox"
	"github.com/arafathusayn/herdsman/internal/inbox/inboxtest"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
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

func serveTestUnixHTTP(t *testing.T, socket string, handler http.Handler) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(socket), 0o700); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: handler}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() {
		_ = srv.Close()
		_ = ln.Close()
		_ = os.Remove(socket)
	})
}

type testNoticeWait struct {
	daemonv1.NoticeService
	waits atomic.Int32
}

func (f *testNoticeWait) Wait(ctx context.Context, _ *daemonv1.NoticeServiceWaitRequest) (*daemonv1.NoticeServiceWaitResponse, error) {
	f.waits.Add(1)
	timer := time.NewTimer(30 * time.Second)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-timer.C:
		return &daemonv1.NoticeServiceWaitResponse{Answer: "none", WaitGeneration: 1}, nil
	}
}

type testMessageWait struct {
	daemonv1.MessageService
	versionFn func() string
	waits     atomic.Int32
}

func (f *testMessageWait) Hello(context.Context, *daemonv1.HelloRequest) (*daemonv1.HelloResponse, error) {
	v := ""
	if f.versionFn != nil {
		v = f.versionFn()
	}
	return &daemonv1.HelloResponse{DaemonVersion: v, CredentialOptions: []string{"file"}, DefaultCredential: "file"}, nil
}

func (f *testMessageWait) Wait(ctx context.Context, req *daemonv1.WaitRequest) (*daemonv1.WaitResponse, error) {
	f.waits.Add(1)
	if req.GetWaitMs() == 0 {
		return &daemonv1.WaitResponse{}, nil
	}
	timer := time.NewTimer(time.Duration(req.GetWaitMs()) * time.Millisecond)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-timer.C:
		return &daemonv1.WaitResponse{}, nil
	}
}

type testVersionCapture struct {
	h   http.Handler
	mu  sync.Mutex
	ver string
}

func (c *testVersionCapture) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if v := r.Header.Get("Herdsman-Version"); v != "" {
		c.mu.Lock()
		c.ver = v
		c.mu.Unlock()
	}
	c.h.ServeHTTP(w, r)
}

func (c *testVersionCapture) version() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ver
}

func waitFlagTime(t *testing.T, path string, timeout time.Duration) time.Time {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if _, err := os.Stat(path); err == nil {
			return time.Now()
		}
		if time.Now().After(deadline) {
			t.Fatalf("flag %s did not appear", path)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func exitWithinAfterFlag(t *testing.T, cmd *exec.Cmd, flag string, stderr, stdout string) time.Duration {
	t.Helper()
	return exitAfterFlagTime(t, cmd, waitFlagTime(t, flag, 10*time.Second), stderr, stdout)
}

func waitAnyFlagTime(t *testing.T, dir string, timeout time.Duration) time.Time {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if flags, _ := filepath.Glob(filepath.Join(dir, "*.flag")); len(flags) > 0 {
			return time.Now()
		}
		if time.Now().After(deadline) {
			t.Fatalf("no flag file appeared in %s", dir)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func exitAfterFlagTime(t *testing.T, cmd *exec.Cmd, at time.Time, stderr, stdout string) time.Duration {
	t.Helper()
	code, _ := waitCommand(t, cmd, 12*time.Second)
	if code != 76 {
		t.Fatalf("exit %d, want 76; stderr %q stdout %q", code, stderr, stdout)
	}
	elapsed := time.Since(at)
	if elapsed >= 6*time.Second {
		t.Fatalf("exit took %v after flag file, want under 6s (fallback is 10s); stderr %q stdout %q", elapsed, stderr, stdout)
	}
	t.Logf("watchdog exit after flag: %v", elapsed)
	return elapsed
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
	gate := filepath.Join(markers, "gate")
	cmd := exec.Command(os.Args[0], "checkpointer")
	cmd.Env = subprocessEnv(append(box.Env(), "HERDSMAN_TEST_MAIN=1", "HERDSMAN_TEST_WATCHDOG_FAST=1",
		testWatchdogGateEnv+"="+gate, "HERDSMAN_TEST_WATCHDOG_INTERVAL_MS=400", "HERDSMAN_TEST_CHECKPOINTER_PROMPT_DIR="+markers,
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
	openWatchdogGate(t, gate)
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

func TestWatchdogExitNoSignalPrompt(t *testing.T) {
	type exitCase struct {
		name  string
		args  []string
		setup func(t *testing.T) (env []string, ready func() bool)
	}
	cases := []exitCase{
		{
			name: "wait",
			args: []string{"wait"},
			setup: func(t *testing.T) ([]string, func() bool) {
				fake := herdrtest.Start(t)
				fx := herdrtest.Serve(fake)
				fx.SetAgent("w9:p1", herdrtest.Agent("w9:p1", "sess-a"))
				return []string{
					"HERDR_SOCKET_PATH=" + fake.Socket, "HOME=" + t.TempDir(),
					"HERDSMAN_IMPLEMENTERS=im-a", "HERDSMAN_PANE_im_a=w9:p1",
					"HERDSMAN_REVIEWERS=", "HERDSMAN_STATUS_SPECS=",
					"HERDSMAN_REPORTS=" + t.TempDir(), "HERDSMAN_STATE=" + t.TempDir(),
					"DEADLINE=1500", "POLL=1",
				}, func() bool { return len(fake.Requests()) > 0 }
			},
		},
		{
			name: "watch implementers",
			args: []string{"watch", "implementers"},
			setup: func(t *testing.T) ([]string, func() bool) {
				fake := herdrtest.Start(t)
				fx := herdrtest.Serve(fake)
				fx.SetAgent("w9:pA", herdrtest.Agent("w9:pA", "sess-a"))
				return []string{
					"HERDR_SOCKET_PATH=" + fake.Socket, "HOME=" + t.TempDir(),
					"HERDSMAN_IMPLEMENTERS=im-a", "HERDSMAN_PANE_im_a=w9:pA",
					"HERDSMAN_IMPLEMENTERS_POLL=2",
					"HERDSMAN_REPORTS=" + t.TempDir(), "HERDSMAN_STATE=" + t.TempDir(),
				}, func() bool { return fake.Subscribers() >= 1 }
			},
		},
		{
			name: "checkpointer",
			args: []string{"checkpointer"},
			setup: func(t *testing.T) ([]string, func() bool) {
				fake := herdrtest.Start(t)
				fx := herdrtest.Serve(fake)
				fx.SetAgent("w9:pA", herdrtest.Agent("w9:pA", "sess-a"))
				return []string{
						"HERDR_SOCKET_PATH=" + fake.Socket, "HOME=" + t.TempDir(),
						"TARGET=w9:pA", "INTERVAL=1", "LOG=" + filepath.Join(t.TempDir(), "log"),
					}, func() bool {
						for _, r := range fake.Requests() {
							if r.Method == "agent.get" {
								return true
							}
						}
						return false
					}
			},
		},
		{
			name: "run-check --publish",
			args: []string{"run-check", "--publish", "1"},
			setup: func(t *testing.T) ([]string, func() bool) {
				dir := t.TempDir()
				reading := filepath.Join(dir, "load")
				return []string{
						"HERDR_SOCKET_PATH=" + filepath.Join(dir, "none.sock"), "HOME=" + t.TempDir(),
						"HERDSMAN_PUBLISH_EVERY=1", "HERDSMAN_PUBLISH_SECONDS=120",
						"HERDSMAN_READING=" + reading, "HERDSMAN_LOCK=" + filepath.Join(dir, "checks.lock"),
					}, func() bool {
						st, err := os.Stat(reading)
						return err == nil && st.Size() > 0
					}
			},
		},
		{
			name: "notice wait",
			args: []string{"notice", "wait"},
			setup: func(t *testing.T) ([]string, func() bool) {
				base, err := os.MkdirTemp("", "wdn")
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.RemoveAll(base) })
				svc := &testNoticeWait{}
				sock := filepath.Join(base, "notice.sock")
				serveTestUnixHTTP(t, sock, daemonv1.NewNoticeServiceHandler(svc))
				return []string{
					"HERDSMAN_NOTICE_SOCKET=" + sock, "HERDR_SOCKET_PATH=" + filepath.Join(base, "none.sock"),
					"HOME=" + t.TempDir(),
				}, func() bool { return svc.waits.Load() > 0 }
			},
		},
		{
			name: "message wait daemon",
			args: []string{"message", "wait"},
			setup: func(t *testing.T) ([]string, func() bool) {
				ph, err := os.MkdirTemp("", "wdm")
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.RemoveAll(ph) })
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
				return []string{
					"HERDSMAN_PRIVATE_HOME=" + ph, "HERDSMAN_ROUTE=harbor", "HERDSMAN_NAME=adj-1",
					"DEADLINE=120", "HEALTH_GRACE=10", "HERDR_SOCKET_PATH=" + filepath.Join(ph, "none.sock"),
					"HOME=" + t.TempDir(),
				}, func() bool { return svc.waits.Load() > 0 }
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			wdDir := t.TempDir()
			gate := filepath.Join(wdDir, "gate")
			extra, ready := tc.setup(t)
			cmd := exec.Command(os.Args[0], tc.args...)
			var stdout, stderr lockedBuffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			cmd.Env = subprocessEnv(append(extra, "HERDSMAN_TEST_MAIN=1", "HERDSMAN_TEST_WATCHDOG_FAST=1",
				testWatchdogGateEnv+"="+gate, "HERDSMAN_TEST_WATCHDOG_INTERVAL_MS=400", "HERDSMAN_WATCHDOG=exit", "HERDSMAN_WATCHDOG_DIR="+wdDir)...)
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if cmd.ProcessState == nil {
					_ = cmd.Process.Kill()
				}
			})
			if ready != nil {
				deadline := time.Now().Add(10 * time.Second)
				for !ready() {
					if time.Now().After(deadline) {
						_ = cmd.Process.Kill()
						t.Fatalf("%s did not become ready; stdout %q stderr %q", tc.name, stdout.String(), stderr.String())
					}
					time.Sleep(5 * time.Millisecond)
				}
			}
			openWatchdogGate(t, gate)
			at := waitAnyFlagTime(t, wdDir, 10*time.Second)
			elapsed := exitAfterFlagTime(t, cmd, at, stderr.String(), stdout.String())
			t.Logf("%s: exit after flag %v", tc.name, elapsed)
		})
	}
}

func TestWatchdogExitNoSignalWeb(t *testing.T) {
	fake := herdrtest.Start(t)
	home, wdDir := t.TempDir(), t.TempDir()
	gate := filepath.Join(wdDir, "gate")
	cmd := exec.Command(os.Args[0], "web", "--port", "0", "--no-qr", "--client", "none")
	out := &webStdout{url: make(chan string, 1)}
	cmd.Stdout = out
	var stderr lockedBuffer
	cmd.Stderr = &stderr
	cmd.Env = subprocessEnv("HERDSMAN_TEST_MAIN=1", "HERDSMAN_TEST_WATCHDOG_FAST=1",
		testWatchdogGateEnv+"="+gate, "HERDSMAN_TEST_WATCHDOG_INTERVAL_MS=300", "HERDSMAN_WATCHDOG=exit", "HERDSMAN_WATCHDOG_DIR="+wdDir,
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
	select {
	case <-out.url:
	case <-time.After(10 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatalf("web did not print a URL: stdout %q stderr %q", out.String(), stderr.String())
	}
	openWatchdogGate(t, gate)
	exitWithinAfterFlag(t, cmd, filepath.Join(wdDir, fmt.Sprintf("web-%d.flag", cmd.Process.Pid)), stderr.String(), out.String())
}

func TestWatchdogExitSignalDuringCleanupWeb(t *testing.T) {
	fake := herdrtest.Start(t)
	home, wdDir := t.TempDir(), t.TempDir()
	gate := filepath.Join(wdDir, "gate")
	cmd := exec.Command(os.Args[0], "web", "--port", "0", "--no-qr", "--client", "none")
	out := &webStdout{url: make(chan string, 1)}
	cmd.Stdout = out
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	cmd.Env = subprocessEnv("HERDSMAN_TEST_MAIN=1", "HERDSMAN_TEST_WATCHDOG_FAST=1",
		testWatchdogGateEnv+"="+gate, "HERDSMAN_TEST_WATCHDOG_INTERVAL_MS=400", "HERDSMAN_WATCHDOG=exit", "HERDSMAN_WATCHDOG_DIR="+wdDir,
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
	openWatchdogGate(t, gate)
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
