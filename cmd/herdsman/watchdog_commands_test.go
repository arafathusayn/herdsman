package main

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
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

// watchedCase is one watched command in its long-running state.
type watchedCase struct {
	locks bool // of an inbox
	name  string
	args  []string
	// setup gives the settings, and says when the command runs.
	setup func(t *testing.T) (env []string, ready func(*watchedProc) bool)
	// after checks what the command leaves behind.
	after func(t *testing.T, p *watchedProc)
}

const mcpInitialize = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}` + "\n"

func watchedCases() []watchedCase {
	return []watchedCase{
		{name: "wait", args: []string{"wait"}, setup: setupWait},
		{name: "watch implementers", args: []string{"watch", "implementers"}, setup: setupWait},
		{name: "watch reviewer", args: []string{"watch", "reviewer"}, setup: setupWait},
		{name: "watch prs", args: []string{"watch", "prs"}, setup: setupPRs},
		{name: "run-check --publish", args: []string{"run-check", "--publish", "1"}, setup: setupPublish},
		{name: "checkpointer", args: []string{"checkpointer"}, setup: setupCheckpointer, locks: true},
		{name: "notice wait", args: []string{"notice", "wait"}, setup: setupNotice},
		{name: "message wait daemon", args: []string{"message", "wait"}, setup: setupMessageDaemon},
		{name: "message wait", args: []string{"message", "wait"}, setup: setupMessages, after: noLocksLeft, locks: true},
		{name: "message courier", args: []string{"message", "courier"}, setup: setupMessages, after: noLocksLeft, locks: true},
		{name: "message card-watch", args: []string{"message", "card-watch"}, setup: setupMessages, after: noLocksLeft, locks: true},
		{name: "mcp", args: []string{"mcp"}, setup: func(t *testing.T) ([]string, func(*watchedProc) bool) {
			var once sync.Once
			return nil, func(p *watchedProc) bool {
				once.Do(func() { _, _ = p.in.Write([]byte(mcpInitialize)) })
				return strings.Contains(p.out.String(), `"protocolVersion"`)
			}
		}},
		{name: "web", args: []string{"web", "--backend", "herdr-tui", "--port", "0", "--no-qr", "--client", "none"},
			setup: func(t *testing.T) ([]string, func(*watchedProc) bool) {
				home := t.TempDir()
				return []string{"HERDR_SOCKET_PATH=" + herdrtest.Start(t).Socket, "HOME=" + home, "XDG_CONFIG_HOME=" + filepath.Join(home, ".config"),
						"XDG_STATE_HOME=" + filepath.Join(home, ".state")},
					func(p *watchedProc) bool { return strings.Contains(p.out.String(), "/#t=") }
			}},
		{name: "daemon run", args: []string{"daemon", "run"}, setup: setupDaemon, after: daemonStartsAgain},
	}
}

func setupWait(t *testing.T) ([]string, func(*watchedProc) bool) {
	srv := herdrtest.Start(t)
	fx := herdrtest.Serve(srv)
	fx.SetAgent("w9:p1", herdrtest.Agent("w9:p1", "sess-a"))
	return []string{"HERDR_SOCKET_PATH=" + srv.Socket, "HERDSMAN_IMPLEMENTERS=im-a", "HERDSMAN_PANE_im_a=w9:p1", "HERDSMAN_REVIEWERS=",
			"HERDSMAN_REVIEWER_PANE=w9:p1", "HERDSMAN_REPORTS=" + t.TempDir(), "HERDSMAN_STATE=" + t.TempDir(), "DEADLINE=1500", "POLL=1",
			"HERDSMAN_IMPLEMENTERS_POLL=2", "HERDSMAN_REVIEWER_POLL=2"},
		func(*watchedProc) bool { return srv.Subscribers() > 0 }
}

func setupPRs(t *testing.T) ([]string, func(*watchedProc) bool) {
	dir := t.TempDir()
	script := "#!/bin/sh\nif [ \"$1\" = pr ]; then echo '{\"state\":\"OPEN\",\"headRefOid\":\"abc123\",\"statusCheckRollup\":[]}'; else echo '[]'; fi\n"
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(dir, "state")
	return []string{"PATH=" + dir + ":" + os.Getenv("PATH"), "HERDSMAN_PRS=1", "HERDSMAN_REPO=o/r", "HERDSMAN_PR_STATE=" + state,
			"HERDSMAN_PR_INTERVAL=2", "HERDSMAN_PR_DEADLINE=120"},
		func(*watchedProc) bool { return inbox.Exists(filepath.Join(state, "pr-1.txt")) }
}

func setupPublish(t *testing.T) ([]string, func(*watchedProc) bool) {
	reading := filepath.Join(t.TempDir(), "load")
	return []string{"HERDSMAN_PUBLISH_EVERY=1", "HERDSMAN_PUBLISH_SECONDS=120", "HERDSMAN_READING=" + reading,
		"HERDSMAN_LOCK=" + filepath.Join(t.TempDir(), "checks.lock")}, func(*watchedProc) bool { return inbox.Exists(reading) }
}

func setupCheckpointer(t *testing.T) ([]string, func(*watchedProc) bool) {
	srv := herdrtest.Start(t)
	fx := herdrtest.Serve(srv)
	fx.SetAgent("w9:pA", herdrtest.Agent("w9:pA", "sess-a"))
	return []string{"HERDR_SOCKET_PATH=" + srv.Socket, "TARGET=w9:pA", "INTERVAL=1", "LOG=" + filepath.Join(t.TempDir(), "log")},
		func(*watchedProc) bool { return len(srv.Requests()) > 0 }
}

func setupMessages(t *testing.T) ([]string, func(*watchedProc) bool) {
	srv := herdrtest.Start(t)
	fx := herdrtest.Serve(srv)
	c := inboxtest.New(t)
	c.Enroll("sender-pane", "sender-session", "receiver-pane", "receiver-session")
	for _, a := range []map[string]any{herdrtest.Agent("sender-pane", "sender-session"), herdrtest.Agent("receiver-pane", "receiver-session")} {
		fx.SetAgent(a["pane_id"].(string), a)
	}
	c.Write(filepath.Join(c.Dir, "state", "watch-heartbeat"), "")
	c.WriteJSON(filepath.Join(c.Dir, "watch-targets.json"), []any{
		map[string]any{"pane": "receiver-pane", "session": map[string]any{"agent": "claude", "kind": "id", "source": "hook", "value": "receiver-session"}},
	})
	return append(c.Env(), "HERDSMAN_NAME="+inboxtest.Orchestrator, "HERDR_PANE_ID=receiver-pane", "HERDR_SOCKET_PATH="+srv.Socket,
		"RECHECK=2", "DEADLINE=120", "INTERVAL=2", "SWEEP=60", "RUN_FOR=0"), func(*watchedProc) bool { return srv.Subscribers() > 0 }
}

// setting is what the process was given for a name.
func (p *watchedProc) setting(name string) string {
	value := ""
	for _, kv := range p.cmd.Env {
		if v, ok := strings.CutPrefix(kv, name+"="); ok {
			value = v
		}
	}
	return value
}

func noLocksLeft(t *testing.T, p *watchedProc) {
	t.Helper()
	locks, err := filepath.Glob(filepath.Join(p.setting("HERDSMAN_INBOX"), "*.lock"))
	if err != nil || len(locks) > 0 {
		t.Fatalf("locks are left behind: %v, %v", locks, err)
	}
}

type waitingNotices struct {
	daemonv1.NoticeService
	waits atomic.Int32
}

func (s *waitingNotices) Wait(ctx context.Context, _ *daemonv1.NoticeServiceWaitRequest) (*daemonv1.NoticeServiceWaitResponse, error) {
	s.waits.Add(1)
	<-ctx.Done()
	return nil, ctx.Err()
}

func setupNotice(t *testing.T) ([]string, func(*watchedProc) bool) {
	svc := &waitingNotices{}
	sock := filepath.Join(shortSocketDir(t), "notice.sock")
	serveUnixHTTP(t, sock, daemonv1.NewNoticeServiceHandler(svc))
	return []string{"HERDSMAN_NOTICE_SOCKET=" + sock}, func(*watchedProc) bool { return svc.waits.Load() > 0 }
}

type waitingMessages struct {
	daemonv1.MessageService
	version atomic.Value
	waits   atomic.Int32
}

func (s *waitingMessages) Hello(context.Context, *daemonv1.HelloRequest) (*daemonv1.HelloResponse, error) {
	v, _ := s.version.Load().(string)
	return &daemonv1.HelloResponse{DaemonVersion: v, CredentialOptions: []string{"file"}, DefaultCredential: "file"}, nil
}

func (s *waitingMessages) Wait(ctx context.Context, req *daemonv1.WaitRequest) (*daemonv1.WaitResponse, error) {
	if req.GetWaitMs() == 0 {
		return &daemonv1.WaitResponse{}, nil
	}
	s.waits.Add(1)
	<-ctx.Done()
	return nil, ctx.Err()
}

func setupMessageDaemon(t *testing.T) ([]string, func(*watchedProc) bool) {
	ph := shortSocketDir(t)
	box := filepath.Join(ph, "inbox")
	writeTestFile(t, filepath.Join(box, "state", "owner.json"), `{"owner":"daemon","epoch":"e1","contract":2}`)
	writeTestFile(t, filepath.Join(ph, "daemon", "routes.json"),
		fmt.Sprintf(`{"version":1,"routes":{"harbor":{"inbox":%q,"repo":"repo","herdr_socket":"","created":1}}}`, box))
	svc := &waitingMessages{}
	inner := daemonv1.NewMessageServiceHandler(svc)
	serveUnixHTTP(t, daemon.SocketPath(ph), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if v := r.Header.Get("Herdsman-Version"); v != "" {
			svc.version.Store(v)
		}
		inner.ServeHTTP(w, r)
	}))
	return []string{"HERDSMAN_PRIVATE_HOME=" + ph, "HERDSMAN_ROUTE=harbor", "HERDSMAN_NAME=adj-1", "DEADLINE=120", "HEALTH_GRACE=10"},
		func(*watchedProc) bool { return svc.waits.Load() > 0 }
}

func setupDaemon(t *testing.T) ([]string, func(*watchedProc) bool) {
	base := shortSocketDir(t)
	home, ph := filepath.Join(base, "h"), filepath.Join(base, "p")
	for _, dir := range []string{home, ph} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return []string{"HOME=" + home, "HERDSMAN_PRIVATE_HOME=" + ph, "HERDR_SOCKET_PATH=" + filepath.Join(base, "none.sock")},
		func(*watchedProc) bool { return inbox.Exists(daemon.SocketPath(ph)) }
}

// daemonStartsAgain checks that the socket is gone and the locks are free: a
// second daemon of the account runs and ends as usual.
func daemonStartsAgain(t *testing.T, p *watchedProc) {
	t.Helper()
	socket := daemon.SocketPath(p.setting("HERDSMAN_PRIVATE_HOME"))
	if inbox.Exists(socket) {
		t.Fatal("the socket is left behind")
	}
	again := newWatched(t, "off", p.cmd.Args[1:], p.cmd.Env...)
	again.cmd.Env = append(again.cmd.Env, "HERDSMAN_WATCHDOG=off")
	again.start()
	c := daemon.NewClient(socket, daemonVersion())
	defer c.Close()
	again.until("answer", func() bool { _, err := c.Hello(context.Background()); return err == nil })
	again.signal(syscall.SIGTERM)
	again.ends(0, 20*time.Second)
}

func writeTestFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func serveUnixHTTP(t *testing.T, socket string, handler http.Handler) {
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
	t.Cleanup(func() { _ = srv.Close() })
}
