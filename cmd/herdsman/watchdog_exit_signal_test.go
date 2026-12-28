package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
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
		canceled := false
		for {
			if _, err := os.Stat(filepath.Join(dir, "release")); err == nil {
				break
			}
			if !canceled && ctx.Err() != nil {
				canceled = true
				_ = os.WriteFile(filepath.Join(dir, "canceled"), []byte("canceled\n"), 0o600)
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

func exitWithinAfterFlag(t *testing.T, cmd *exec.Cmd, flag string, stderr, stdout fmt.Stringer) time.Duration {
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

func waitWebRefuses(t *testing.T, hostport string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		c, err := net.DialTimeout("tcp", hostport, 500*time.Millisecond)
		if err == nil {
			_ = c.Close()
		} else if errors.Is(err, syscall.ECONNREFUSED) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("web still accepted connections after the first signal")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func stringerVal(s fmt.Stringer) string {
	if s == nil {
		return ""
	}
	return s.String()
}

func exitAfterFlagTime(t *testing.T, cmd *exec.Cmd, at time.Time, stderr, stdout fmt.Stringer) time.Duration {
	t.Helper()
	code, _ := waitCommand(t, cmd, 12*time.Second)
	if code != 76 {
		t.Fatalf("exit %d, want 76; stderr %q stdout %q", code, stringerVal(stderr), stringerVal(stdout))
	}
	elapsed := time.Since(at)
	if elapsed >= 6*time.Second {
		t.Fatalf("exit took %v after flag file, want under 6s (fallback is 10s); stderr %q stdout %q", elapsed, stringerVal(stderr), stringerVal(stdout))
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
	_ = os.Chmod(wdDir, 0o700)
	gate := filepath.Join(markers, "gate")
	exitGate := filepath.Join(wdDir, "exitgate")
	cmd := exec.Command(os.Args[0], "checkpointer")
	cmd.Env = subprocessEnv(append(box.Env(), "HERDSMAN_TEST_MAIN=1", "HERDSMAN_TEST_WATCHDOG_FAST=1",
		testWatchdogGateEnv+"="+gate, "HERDSMAN_TEST_WATCHDOG_INTERVAL_MS=400", "HERDSMAN_TEST_CHECKPOINTER_PROMPT_DIR="+markers,
		"HERDSMAN_WATCHDOG=exit", "HERDSMAN_WATCHDOG_DIR="+wdDir, "HERDSMAN_TEST_WATCHDOG_EXIT_GATE="+exitGate, "HERDR_SOCKET_PATH="+srv.Socket,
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
	waitFile(t, exitGate+".started", 10*time.Second)
	waiter := startWait(cmd)
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	waitFile(t, filepath.Join(markers, "canceled"), 10*time.Second)
	if err := os.WriteFile(exitGate+".release", []byte("go\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-waiter:
		t.Fatalf("signal ended the checkpointer during cleanup: %v; stderr %q", err, stderr.String())
	case <-time.After(150 * time.Millisecond):
	}
	if err := os.WriteFile(filepath.Join(markers, "release"), []byte("release\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, _ := waitCode(t, cmd, waiter, 10*time.Second)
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
		name    string
		args    []string
		stdin   bool
		mcpInit bool
		setup   func(t *testing.T) (env []string, ready func() bool)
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
		{
			name: "watch reviewer",
			args: []string{"watch", "reviewer"},
			setup: func(t *testing.T) ([]string, func() bool) {
				fake := herdrtest.Start(t)
				fx := herdrtest.Serve(fake)
				fx.SetAgent("w9:pR", herdrtest.Agent("w9:pR", "sess-r"))
				return []string{
					"HERDR_SOCKET_PATH=" + fake.Socket, "HOME=" + t.TempDir(),
					"HERDSMAN_REVIEWER_PANE=w9:pR", "HERDSMAN_REVIEWER_POLL=2",
					"HERDSMAN_REPORTS=" + t.TempDir(), "HERDSMAN_STATE=" + t.TempDir(),
				}, func() bool { return fake.Subscribers() >= 1 }
			},
		},
		{
			name: "watch prs",
			args: []string{"watch", "prs"},
			setup: func(t *testing.T) ([]string, func() bool) {
				dir := t.TempDir()
				bin := filepath.Join(dir, "bin")
				_ = os.MkdirAll(bin, 0o755)
				script := "#!/bin/sh\nif [ \"$1\" = api ]; then printf '[]\\n'; exit 0; fi\nif [ \"$1\" = pr ]; then printf '{\"state\":\"OPEN\",\"headRefOid\":\"abc123\",\"statusCheckRollup\":[]}\\n'; exit 0; fi\nexit 0\n"
				if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(script), 0o755); err != nil {
					t.Fatal(err)
				}
				st := filepath.Join(dir, "state")
				return []string{
					"PATH=" + bin + ":" + os.Getenv("PATH"), "HOME=" + t.TempDir(),
					"HERDSMAN_PRS=1", "HERDSMAN_REPO=o/r", "HERDSMAN_PR_STATE=" + st,
					"HERDSMAN_PR_INTERVAL=2", "HERDSMAN_PR_DEADLINE=120",
				}, func() bool { _, err := os.Stat(filepath.Join(st, "pr-1.txt")); return err == nil }
			},
		},
		{
			name: "mcp", args: []string{"mcp"}, stdin: true, mcpInit: true,
			setup: func(t *testing.T) ([]string, func() bool) {
				return []string{"HOME=" + t.TempDir(), "HERDR_SOCKET_PATH=" + filepath.Join(t.TempDir(), "none.sock")}, nil
			},
		},
		{
			name: "message wait file", args: []string{"message", "wait"},
			setup: func(t *testing.T) ([]string, func() bool) {
				srv := herdrtest.Start(t)
				fx := herdrtest.Serve(srv)
				c := inboxtest.New(t)
				c.Enroll("sender-pane", "sender-session", "receiver-pane", "receiver-session")
				for _, a := range []map[string]any{herdrtest.Agent("sender-pane", "sender-session"), herdrtest.Agent("receiver-pane", "receiver-session")} {
					fx.SetAgent(a["pane_id"].(string), a)
				}
				c.Write(filepath.Join(c.Dir, "state", "watch-heartbeat"), "")
				return append(c.Env(), "HERDSMAN_NAME="+inboxtest.Orchestrator, "HERDR_PANE_ID=receiver-pane",
					"HERDR_SOCKET_PATH="+srv.Socket, "RECHECK=2", "DEADLINE=120"), func() bool { return srv.Subscribers() >= 1 }
			},
		},
		{
			name: "message card-watch", args: []string{"message", "card-watch"},
			setup: func(t *testing.T) ([]string, func() bool) {
				srv := herdrtest.Start(t)
				fx := herdrtest.Serve(srv)
				c := inboxtest.New(t)
				c.Enroll("sender-pane", "sender-session", "receiver-pane", "receiver-session")
				for _, a := range []map[string]any{herdrtest.Agent("sender-pane", "sender-session"), herdrtest.Agent("receiver-pane", "receiver-session")} {
					fx.SetAgent(a["pane_id"].(string), a)
				}
				c.WriteJSON(filepath.Join(c.Dir, "watch-targets.json"), []any{
					map[string]any{"pane": "receiver-pane", "session": map[string]any{"agent": "claude", "kind": "id", "source": "hook", "value": "receiver-session"}},
				})
				return append(c.Env(), "HERDR_SOCKET_PATH="+srv.Socket, "INTERVAL=2", "RUN_FOR=0"),
					func() bool { return srv.Subscribers() >= 1 }
			},
		},
	}
	for _, tc := range cases {
		for _, signalDuring := range []bool{false, true} {
			label := tc.name
			if signalDuring {
				label += " + signal during exit"
			}
			t.Run(label, func(t *testing.T) {
				wdDir := t.TempDir()
				_ = os.Chmod(wdDir, 0o700)
				gate := filepath.Join(wdDir, "gate")
				exitGate := filepath.Join(wdDir, "exitgate")
				extra, ready := tc.setup(t)
				cmd := exec.Command(os.Args[0], tc.args...)
				var stdout, stderr lockedBuffer
				cmd.Stdout, cmd.Stderr = &stdout, &stderr
				var stdin io.WriteCloser
				if tc.stdin {
					p, err := cmd.StdinPipe()
					if err != nil {
						t.Fatal(err)
					}
					stdin = p
				}
				env := append(extra, "HERDSMAN_TEST_MAIN=1", "HERDSMAN_TEST_WATCHDOG_FAST=1",
					testWatchdogGateEnv+"="+gate, "HERDSMAN_TEST_WATCHDOG_INTERVAL_MS=50", "HERDSMAN_WATCHDOG=exit", "HERDSMAN_WATCHDOG_DIR="+wdDir)
				if signalDuring {
					env = append(env, "HERDSMAN_TEST_WATCHDOG_EXIT_GATE="+exitGate)
				}
				cmd.Env = subprocessEnv(env...)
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
				if tc.mcpInit {
					if _, err := io.WriteString(stdin, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`+"\n"); err != nil {
						t.Fatal(err)
					}
					deadline := time.Now().Add(10 * time.Second)
					for !strings.Contains(stdout.String(), `"protocolVersion"`) {
						if time.Now().After(deadline) {
							_ = cmd.Process.Kill()
							t.Fatalf("mcp did not answer initialize; stdout %q stderr %q", stdout.String(), stderr.String())
						}
						time.Sleep(5 * time.Millisecond)
					}
				}
				openWatchdogGate(t, gate)
				if signalDuring {
					waitFile(t, exitGate+".started", 10*time.Second)
					waiter := startWait(cmd)
					if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
						t.Fatalf("signal during exit was too late: %v", err)
					}
					select {
					case err := <-waiter:
						t.Fatalf("signal ended the process during exit: %v; stderr %q", err, stderr.String())
					case <-time.After(150 * time.Millisecond):
					}
					if err := os.WriteFile(exitGate+".release", []byte("go\n"), 0o600); err != nil {
						t.Fatal(err)
					}
					code, _ := waitCode(t, cmd, waiter, 12*time.Second)
					if code != 76 {
						t.Fatalf("exit %d, want 76; stderr %q", code, stderr.String())
					}
					t.Logf("%s: signal during exit ended with 76", tc.name)
				} else {
					at := waitAnyFlagTime(t, wdDir, 10*time.Second)
					elapsed := exitAfterFlagTime(t, cmd, at, &stderr, &stdout)
					t.Logf("%s: exit after flag %v", tc.name, elapsed)
				}
			})
		}
	}
}

func TestWatchdogExitNoSignalWeb(t *testing.T) {
	fake := herdrtest.Start(t)
	home, wdDir := t.TempDir(), t.TempDir()
	_ = os.Chmod(wdDir, 0o700)
	gate := filepath.Join(wdDir, "gate")
	cmd := exec.Command(os.Args[0], "web", "--backend", "herdr-tui", "--port", "0", "--no-qr", "--client", "none")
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
	exitWithinAfterFlag(t, cmd, filepath.Join(wdDir, fmt.Sprintf("web-%d.flag", cmd.Process.Pid)), &stderr, out)
}

func TestWatchdogExitSignalDuringCleanupWeb(t *testing.T) {
	fake := herdrtest.Start(t)
	home, wdDir := t.TempDir(), t.TempDir()
	_ = os.Chmod(wdDir, 0o700)
	gate := filepath.Join(wdDir, "gate")
	exitGate := filepath.Join(wdDir, "exitgate")
	cmd := exec.Command(os.Args[0], "web", "--backend", "herdr-tui", "--port", "0", "--no-qr", "--client", "none")
	out := &webStdout{url: make(chan string, 1)}
	cmd.Stdout = out
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	cmd.Env = subprocessEnv("HERDSMAN_TEST_MAIN=1", "HERDSMAN_TEST_WATCHDOG_FAST=1",
		testWatchdogGateEnv+"="+gate, "HERDSMAN_TEST_WATCHDOG_INTERVAL_MS=400", "HERDSMAN_WATCHDOG=exit", "HERDSMAN_WATCHDOG_DIR="+wdDir,
		"HERDSMAN_TEST_WATCHDOG_EXIT_GATE="+exitGate,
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
	waitFile(t, exitGate+".started", 10*time.Second)
	waiter := startWait(cmd)
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	waitWebRefuses(t, hostport)
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-waiter:
		t.Fatalf("signal ended web during cleanup: %v; stderr %q stdout %q", err, stderr.String(), out.String())
	case <-time.After(150 * time.Millisecond):
	}
	if err := os.WriteFile(exitGate+".release", []byte("go\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
	code, _ := waitCode(t, cmd, waiter, 10*time.Second)
	if code != 76 {
		t.Fatalf("web exit %d, want 76; stderr %q stdout %q", code, stderr.String(), out.String())
	}
}
