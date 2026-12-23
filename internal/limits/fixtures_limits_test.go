//go:build limits

package limits_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/coreview"
	"github.com/arafathusayn/herdsman/internal/daemon"
	"github.com/arafathusayn/herdsman/internal/hc/hctest"
	"github.com/arafathusayn/herdsman/internal/herdr/herdrtest"
	"github.com/arafathusayn/herdsman/internal/inbox"
	"github.com/arafathusayn/herdsman/internal/inbox/inboxtest"
	"github.com/arafathusayn/herdsman/internal/limits"
	hruntime "github.com/arafathusayn/herdsman/internal/runtime"
	"github.com/arafathusayn/herdsman/internal/runtime/core"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
)

const fixtureLifetimeSeconds = 3600

func flockExclusive(f *os.File) error {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
}
func unlockFile(f *os.File) error { return syscall.Flock(int(f.Fd()), syscall.LOCK_UN) }

type scenarioSpec struct {
	name     string
	command  string
	scenario string
	startup  bool
	setup    func(t *testing.T, r *repeatEnv) *fixture
}

func scenarioSpecs() []scenarioSpec {
	return []scenarioSpec{
		{name: "web-idle", command: "web", scenario: "idle", setup: func(t *testing.T, r *repeatEnv) *fixture { return webFixture(t, r, false) }},
		{name: "web-light", command: "web", scenario: "light", setup: func(t *testing.T, r *repeatEnv) *fixture { return webFixture(t, r, true) }},
		{name: "wait-idle", command: "wait", scenario: "idle", setup: waitFixture},
		{name: "watch-implementers", command: "watch implementers", scenario: "idle", setup: watchImplementersFixture},
		{name: "watch-reviewer", command: "watch reviewer", scenario: "idle", setup: watchReviewerFixture},
		{name: "watch-prs", command: "watch prs", scenario: "idle", setup: watchPRsFixture},
		{name: "run-check-publish", command: "run-check --publish", scenario: "idle", setup: runCheckPublishFixture},
		{name: "run-check-cmd", command: "run-check", scenario: "idle", setup: runCheckCmdFixture},
		{name: "checkpointer", command: "checkpointer", scenario: "idle", setup: checkpointerFixture},
		{name: "message-wait-file", command: "message wait", scenario: "idle", setup: messageWaitFileFixture},
		{name: "message-wait-daemon", command: "message wait daemon", scenario: "idle", setup: messageWaitDaemonFixture},
		{name: "message-courier", command: "message courier", scenario: "idle", setup: messageCourierFixture},
		{name: "message-card-watch", command: "message card-watch", scenario: "idle", setup: messageCardWatchFixture},
		{name: "notice-wait", command: "notice wait", scenario: "idle", setup: noticeWaitFixture},
		{name: "daemon-run-idle", command: "daemon run", scenario: "idle", setup: daemonRunIdleFixture},
		{name: "daemon-run-light", command: "daemon run", scenario: "light", setup: daemonRunLightFixture},
		{name: "mcp-idle", command: "mcp", scenario: "idle", setup: mcpFixture},
		{name: "up-startup", command: "up", scenario: "startup", startup: true, setup: upFixture},
		{name: "eval-startup", command: "eval run", scenario: "startup", startup: true, setup: evalFixture},
		{name: "launch-view-idle", command: "launch --view", scenario: "idle", setup: launchViewFixture},
	}
}

func osVersion() string {
	if runtime.GOOS == "linux" {
		if b, err := os.ReadFile("/etc/os-release"); err == nil {
			for _, line := range strings.Split(string(b), "\n") {
				if v, ok := strings.CutPrefix(line, "PRETTY_NAME="); ok {
					return strings.Trim(strings.TrimSpace(v), `"`)
				}
			}
		}
	}
	if out, err := exec.Command("sw_vers", "-productVersion").Output(); err == nil {
		return strings.TrimSpace(string(out))
	}
	return runtime.GOOS
}

func kernelVersion() string {
	if b, err := os.ReadFile("/proc/sys/kernel/osrelease"); err == nil {
		return strings.TrimSpace(string(b))
	}
	if out, err := exec.Command("uname", "-r").Output(); err == nil {
		return strings.TrimSpace(string(out))
	}
	return "unknown"
}

func cpuModel() string {
	if b, err := os.ReadFile("/proc/cpuinfo"); err == nil {
		for _, line := range strings.Split(string(b), "\n") {
			if k, v, ok := strings.Cut(line, ":"); ok && strings.TrimSpace(k) == "model name" {
				return strings.TrimSpace(v)
			}
		}
	}
	if out, err := exec.Command("sysctl", "-n", "machdep.cpu.brand_string").Output(); err == nil {
		return strings.TrimSpace(string(out))
	}
	return "unknown"
}

func memTotalBytes() int64 {
	if b, err := os.ReadFile("/proc/meminfo"); err == nil {
		for _, line := range strings.Split(string(b), "\n") {
			if v, ok := strings.CutPrefix(line, "MemTotal:"); ok {
				fields := strings.Fields(v)
				if len(fields) > 0 {
					if n, err := strconv.ParseInt(fields[0], 10, 64); err == nil {
						return n * 1024
					}
				}
			}
		}
	}
	if out, err := exec.Command("sysctl", "-n", "hw.memsize").Output(); err == nil {
		if n, err := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64); err == nil {
			return n
		}
	}
	return 0
}

func runnerInfo() limits.Runner {
	env := map[string]string{}
	for _, k := range []string{"RUNNER_OS", "RUNNER_ARCH", "RUNNER_NAME", "GITHUB_RUN_ID", "GITHUB_RUN_ATTEMPT"} {
		if v := os.Getenv(k); v != "" {
			env[k] = v
		}
	}
	label := os.Getenv("RUNNER_LABEL")
	if label == "" {
		label = "local"
	}
	return limits.Runner{Label: label, ImageOS: os.Getenv("ImageOS"), ImageVersion: os.Getenv("ImageVersion"), Env: env}
}

func runnerImage() string {
	r := runnerInfo()
	if r.ImageOS != "" || r.ImageVersion != "" {
		return r.ImageOS + "/" + r.ImageVersion + "/" + osVersion()
	}
	return "local/" + osVersion()
}

func writeFileMode(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

func writeJSONFile(t *testing.T, path string, v any) {
	t.Helper()
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	writeFileMode(t, path, string(append(b, '\n')), 0o644)
}

func startHerdr(t *testing.T, world bool) (*herdrtest.Server, *herdrtest.Fixture) {
	t.Helper()
	srv := herdrtest.Start(t)
	fx := herdrtest.Serve(srv)
	if world {
		herdrtest.ServeWorld(fx)
	}
	return srv, fx
}

func newHTTPClient() *http.Client {
	tr := &http.Transport{Proxy: nil, DialContext: (&net.Dialer{Timeout: time.Second}).DialContext}
	return &http.Client{Transport: tr}
}

func webStreamRequest(ctx context.Context, client *http.Client, base, device string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/stream", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+device)
	return client.Do(req)
}

func serveUnixHTTP(t *testing.T, socket string, handler http.Handler) *http.Server {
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
	return srv
}

func webFixture(t *testing.T, r *repeatEnv, light bool) *fixture {
	srv, fx := startHerdr(t, true)
	herdrtest.ServeWorld(fx)
	env := map[string]string{"HERDR_SOCKET_PATH": srv.Socket}
	client := newHTTPClient()
	urlRE := regexp.MustCompile(`(http://127\.0\.0\.1:\d+)/#t=([0-9A-Za-z_-]+)`)
	var base, token, pairSecret, device string
	var streamOpened bool
	ready := func(ctx context.Context) (bool, error) {
		out := r.out.String()
		if base == "" {
			m := urlRE.FindStringSubmatch(out)
			if m == nil {
				return false, nil
			}
			base, token = m[1], m[2]
		}
		if !light {
			reqCtx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			req, _ := http.NewRequestWithContext(reqCtx, http.MethodGet, base+"/", nil)
			resp, err := client.Do(req)
			if err != nil {
				return false, nil
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				return false, fmt.Errorf("web GET / status %d", resp.StatusCode)
			}
			return true, nil
		}
		if pairSecret == "" {
			reqCtx, cancel := context.WithTimeout(context.Background(), time.Second)
			req, _ := http.NewRequestWithContext(reqCtx, http.MethodPost, base+"/api/session", nil)
			req.Header.Set("X-Herdsman-Token", token)
			resp, err := client.Do(req)
			cancel()
			if err != nil {
				return false, nil
			}
			var st struct{ Status, Pair, Device, Error string }
			_ = json.NewDecoder(resp.Body).Decode(&st)
			_ = resp.Body.Close()
			if st.Pair == "" {
				return false, nil
			}
			pairSecret = st.Pair
		}
		if device == "" {
			code, ok := parsePairCode(out)
			if !ok {
				return false, nil
			}
			reqCtx, cancel := context.WithTimeout(context.Background(), time.Second)
			req, _ := http.NewRequestWithContext(reqCtx, http.MethodPost, base+"/api/pair", strings.NewReader(`{"code":"`+code+`"}`))
			req.Header.Set("X-Herdsman-Pair", pairSecret)
			resp, err := client.Do(req)
			cancel()
			if err != nil {
				return false, nil
			}
			var st struct{ Status, Pair, Device, Error string }
			_ = json.NewDecoder(resp.Body).Decode(&st)
			_ = resp.Body.Close()
			if st.Device == "" {
				return false, nil
			}
			device = st.Device
		}
		if !streamOpened {
			resp, err := webStreamRequest(ctx, client, base, device)
			if err != nil {
				return false, nil
			}
			if resp.StatusCode != http.StatusOK {
				_ = resp.Body.Close()
				return false, fmt.Errorf("web stream status %d", resp.StatusCode)
			}
			done := make(chan bool, 1)
			go func() {
				br := bufio.NewReader(resp.Body)
				for {
					line, err := br.ReadString('\n')
					if err != nil {
						done <- false
						return
					}
					if strings.HasPrefix(line, "event: state") {
						done <- true
						_, _ = io.Copy(io.Discard, br)
						return
					}
				}
			}()
			select {
			case ok := <-done:
				if !ok {
					_ = resp.Body.Close()
					return false, errors.New("web stream ended before state")
				}
			case <-time.After(2 * time.Second):
				_ = resp.Body.Close()
				return false, nil
			}
			t.Cleanup(func() { _ = resp.Body.Close() })
			streamOpened = true
		}
		return true, nil
	}
	return &fixture{dir: r.repo, args: []string{"web", "--port", "0", "--no-qr", "--client", "none", "--host", "127.0.0.1"},
		env: env, ready: ready}
}

func waitFixture(t *testing.T, r *repeatEnv) *fixture {
	srv, fx := startHerdr(t, false)
	fx.SetAgent("w9:pR", herdrtest.Agent("w9:pR", "sess-r"))
	fx.SetScreen("w9:pR", "idle\n")
	reports := filepath.Join(r.home, "reports")
	state := filepath.Join(r.home, "state")
	_ = os.MkdirAll(reports, 0o755)
	_ = os.MkdirAll(state, 0o755)
	env := map[string]string{
		"HERDR_SOCKET_PATH": srv.Socket, "POLL": "2", "DEADLINE": strconv.Itoa(fixtureLifetimeSeconds),
		"HERDSMAN_IMPLEMENTERS": "", "HERDSMAN_REVIEWERS": "rv-1:w9:pR", "HERDSMAN_REVIEWER_PANE": "w9:pR",
		"HERDSMAN_REPORTS": reports, "HERDSMAN_STATE": state,
	}
	return &fixture{dir: r.repo, args: []string{"wait"}, env: env, ready: func(context.Context) (bool, error) {
		return srv.Subscribers() >= 1, nil
	}}
}

func watchImplementersFixture(t *testing.T, r *repeatEnv) *fixture {
	srv, fx := startHerdr(t, false)
	fx.SetAgent("w9:pA", herdrtest.Agent("w9:pA", "sess-a"))
	fx.SetScreen("w9:pA", "working\n")
	reports := filepath.Join(r.home, "reports")
	state := filepath.Join(r.home, "state")
	_ = os.MkdirAll(reports, 0o755)
	_ = os.MkdirAll(state, 0o755)
	env := map[string]string{
		"HERDR_SOCKET_PATH": srv.Socket, "HERDSMAN_IMPLEMENTERS": "im-a", "HERDSMAN_PANE_im_a": "w9:pA",
		"HERDSMAN_IMPLEMENTERS_POLL": "2", "HERDSMAN_REPORTS": reports, "HERDSMAN_STATE": state,
	}
	return &fixture{dir: r.repo, args: []string{"watch", "implementers"}, env: env, ready: func(context.Context) (bool, error) {
		return srv.Subscribers() >= 1, nil
	}}
}

func watchReviewerFixture(t *testing.T, r *repeatEnv) *fixture {
	srv, fx := startHerdr(t, false)
	fx.SetAgent("w9:pR", herdrtest.Agent("w9:pR", "sess-r"))
	fx.SetScreen("w9:pR", "working\n")
	reports := filepath.Join(r.home, "reports")
	state := filepath.Join(r.home, "state")
	_ = os.MkdirAll(reports, 0o755)
	_ = os.MkdirAll(state, 0o755)
	env := map[string]string{
		"HERDR_SOCKET_PATH": srv.Socket, "HERDSMAN_REVIEWER_PANE": "w9:pR",
		"HERDSMAN_REVIEWER_POLL": "2", "HERDSMAN_REPORTS": reports, "HERDSMAN_STATE": state,
	}
	return &fixture{dir: r.repo, args: []string{"watch", "reviewer"}, env: env, ready: func(context.Context) (bool, error) {
		return srv.Subscribers() >= 1, nil
	}}
}

func watchPRsFixture(t *testing.T, r *repeatEnv) *fixture {
	prState := filepath.Join(r.home, "prstate")
	_ = os.MkdirAll(prState, 0o755)
	logPath := filepath.Join(r.tmp, "gh.log")
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
if [ "$1" = api ]; then
  printf '[]\n'
  exit 0
fi
if [ "$1" = pr ]; then
  printf '{"state":"OPEN","headRefOid":"abc123","statusCheckRollup":[]}\n'
  exit 0
fi
exit 0
`, logPath)
	writeFileMode(t, filepath.Join(r.bin, "gh"), script, 0o755)
	env := map[string]string{
		"HERDSMAN_PRS": "1", "HERDSMAN_REPO": "o/r", "HERDSMAN_PR_STATE": prState,
		"HERDSMAN_PR_INTERVAL": "2", "HERDSMAN_PR_DEADLINE": strconv.Itoa(fixtureLifetimeSeconds), "HERDR_SOCKET_PATH": filepath.Join(r.tmp, "none.sock"),
	}
	ready := func(context.Context) (bool, error) {
		if _, err := os.Stat(filepath.Join(prState, "pr-1.txt")); err != nil {
			return false, nil
		}
		b, err := os.ReadFile(logPath)
		if err != nil {
			return false, nil
		}
		s := string(b)
		return strings.Contains(s, "api") && strings.Contains(s, "view"), nil
	}
	return &fixture{dir: r.repo, args: []string{"watch", "prs"}, env: env, ready: ready}
}

func runCheckPublishFixture(t *testing.T, r *repeatEnv) *fixture {
	reading := filepath.Join(r.tmp, "load")
	lock := filepath.Join(r.tmp, "checks.lock")
	env := map[string]string{
		"HERDR_SOCKET_PATH":      filepath.Join(r.tmp, "none.sock"),
		"HERDSMAN_PUBLISH_EVERY": "2", "HERDSMAN_PUBLISH_SECONDS": strconv.Itoa(fixtureLifetimeSeconds),
		"HERDSMAN_READING": reading, "HERDSMAN_LOCK": lock,
	}
	ready := func(context.Context) (bool, error) {
		st, err := os.Stat(reading)
		return err == nil && st.Size() > 0, nil
	}
	return &fixture{dir: r.repo, args: []string{"run-check", "--publish", "1"}, env: env, ready: ready}
}

func runCheckCmdFixture(t *testing.T, r *repeatEnv) *fixture {
	lock := filepath.Join(r.tmp, "checks.lock")
	reading := filepath.Join(r.tmp, "load")
	f, err := os.OpenFile(lock, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if err := flockExclusive(f); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = unlockFile(f)
		_ = f.Close()
	})
	env := map[string]string{
		"HERDR_SOCKET_PATH": filepath.Join(r.tmp, "none.sock"),
		"HERDSMAN_LOCK":     lock, "HERDSMAN_READING": reading, "HERDSMAN_LOCK_WAIT": strconv.Itoa(fixtureLifetimeSeconds),
	}
	ready := func(context.Context) (bool, error) {
		return strings.Contains(r.out.String(), "waiting for the machine lock"), nil
	}
	return &fixture{dir: r.repo, args: []string{"run-check", "true"}, env: env, ready: ready}
}

func checkpointerFixture(t *testing.T, r *repeatEnv) *fixture {
	srv, fx := startHerdr(t, false)
	fx.SetAgent("w9:pA", herdrtest.Agent("w9:pA", "sess-a"))
	fx.SetScreen("w9:pA", "idle\n")
	env := map[string]string{
		"HERDR_SOCKET_PATH": srv.Socket, "TARGET": "w9:pA", "INTERVAL": "2",
		"LOG": filepath.Join(r.tmp, "checkpointer.log"),
	}
	ready := func(context.Context) (bool, error) {
		for _, req := range srv.Requests() {
			if req.Method == "agent.get" {
				return true, nil
			}
		}
		return false, nil
	}
	return &fixture{dir: r.repo, args: []string{"checkpointer"}, env: env, ready: ready}
}

func newInboxFixture(t *testing.T, r *repeatEnv, agents bool) (*inboxtest.Case, *herdrtest.Server) {
	t.Helper()
	srv, fx := startHerdr(t, false)
	if agents {
		fx.SetAgent("w9:pA", herdrtest.Agent("w9:pA", "sess-adj"))
		fx.SetAgent("w9:pO", herdrtest.Agent("w9:pO", "sess-orch"))
		fx.SetScreen("w9:pA", "idle\n")
		fx.SetScreen("w9:pO", "idle\n")
	}
	c := inboxtest.New(t)
	c.Enroll("w9:pA", "sess-adj", "w9:pO", "sess-orch")
	c.RelayBoundary(herdrtest.Agent("w9:pA", "sess-adj"), herdrtest.Agent("w9:pO", "sess-orch"))
	proof := c.ReadJSON(c.Proof)
	sum, err := inbox.DigestFile(limitsBin)
	if err != nil {
		t.Fatal(err)
	}
	proof["binary"] = map[string]any{"path": limitsBin, "checksum": sum}
	c.WriteJSON(c.Proof, proof)
	c.Write(filepath.Join(c.Dir, "state", "watch-heartbeat"), "")
	return c, srv
}

func messageWaitFileFixture(t *testing.T, r *repeatEnv) *fixture {
	c, srv := newInboxFixture(t, r, true)
	env := map[string]string{
		"HERDSMAN_INBOX": c.Dir, "HERDSMAN_PREFLIGHT": c.Proof,
		"HERDSMAN_NAME": inboxtest.Orchestrator, "HERDR_PANE_ID": "w9:pO",
		"HERDR_SOCKET_PATH": srv.Socket, "RECHECK": "2", "DEADLINE": strconv.Itoa(fixtureLifetimeSeconds),
		"HEALTH_AFTER": strconv.Itoa(fixtureLifetimeSeconds),
	}
	return &fixture{dir: r.repo, args: []string{"message", "wait"}, env: env, ready: func(context.Context) (bool, error) {
		return srv.Subscribers() >= 1, nil
	}}
}

func messageCourierFixture(t *testing.T, r *repeatEnv) *fixture {
	c, srv := newInboxFixture(t, r, true)
	env := map[string]string{
		"HERDSMAN_INBOX": c.Dir, "HERDSMAN_PREFLIGHT": c.Proof,
		"HERDR_SOCKET_PATH": srv.Socket, "SWEEP": "2", "ALERT_AFTER": "600",
		"HEALTH_AFTER": "60", "RUN_FOR": "0",
	}
	return &fixture{dir: r.repo, args: []string{"message", "courier"}, env: env, ready: func(context.Context) (bool, error) {
		return srv.Subscribers() >= 1, nil
	}}
}

func messageCardWatchFixture(t *testing.T, r *repeatEnv) *fixture {
	c, srv := newInboxFixture(t, r, true)
	c.WriteJSON(filepath.Join(c.Dir, "watch-targets.json"), []any{
		map[string]any{"pane": "w9:pO", "session": map[string]any{"agent": "claude", "kind": "id", "source": "hook", "value": "sess-orch"}},
	})
	env := map[string]string{
		"HERDSMAN_INBOX": c.Dir, "HERDSMAN_PREFLIGHT": c.Proof,
		"HERDR_SOCKET_PATH": srv.Socket, "INTERVAL": "2", "RUN_FOR": "0",
		"HEALTH_AFTER": strconv.Itoa(fixtureLifetimeSeconds),
	}
	return &fixture{dir: r.repo, args: []string{"message", "card-watch"}, env: env, ready: func(context.Context) (bool, error) {
		return srv.Subscribers() >= 1, nil
	}}
}

func messageWaitDaemonFixture(t *testing.T, r *repeatEnv) *fixture {
	ph := shortPrivateHome(t, r.root)
	sock := filepath.Join(ph, "run", "daemon.sock")
	inboxDir := filepath.Join(ph, "inbox")
	writeFileMode(t, filepath.Join(inboxDir, "state", "owner.json"), `{"owner":"daemon","epoch":"e1","contract":2}`+"\n", 0o600)
	writeJSONFile(t, filepath.Join(ph, "daemon", "routes.json"), map[string]any{
		"version": 1,
		"routes": map[string]any{
			"harbor": map[string]any{"inbox": inboxDir, "repo": "repo", "herdr_socket": "", "created": 1},
		},
	})
	svc := &fakeMessageService{}
	handler := daemonv1.NewMessageServiceHandler(svc)
	capture := &headerCapture{handler: handler}
	svc.versionFn = capture.version
	serveUnixHTTP(t, sock, capture)
	env := map[string]string{
		"HERDSMAN_PRIVATE_HOME": ph, "HERDSMAN_ROUTE": "harbor", "HERDSMAN_NAME": "adj-1",
		"DEADLINE": strconv.Itoa(fixtureLifetimeSeconds), "HEALTH_GRACE": "10", "HERDR_SOCKET_PATH": filepath.Join(r.tmp, "none.sock"),
	}
	return &fixture{dir: r.repo, args: []string{"message", "wait"}, env: env, ready: func(context.Context) (bool, error) {
		return svc.waitCount() > 0, nil
	}}
}

func noticeWaitFixture(t *testing.T, r *repeatEnv) *fixture {
	sock := filepath.Join(r.root, "notice.sock")
	svc := &fakeNoticeService{}
	serveUnixHTTP(t, sock, daemonv1.NewNoticeServiceHandler(svc))
	env := map[string]string{
		"HERDSMAN_NOTICE_SOCKET": sock, "HERDR_SOCKET_PATH": filepath.Join(r.tmp, "none.sock"),
	}
	return &fixture{dir: r.repo, args: []string{"notice", "wait"}, env: env, ready: func(context.Context) (bool, error) {
		return svc.waitCount() > 0, nil
	}}
}

func daemonEnv(t *testing.T, r *repeatEnv, srv *herdrtest.Server) (map[string]string, string) {
	ph := shortPrivateHome(t, r.root)
	env := baseEnvMap(r.home, r.tmp, r.bin)
	env["HERDR_SOCKET_PATH"] = srv.Socket
	env["HERDSMAN_PRIVATE_HOME"] = ph
	return env, ph
}

func socketDialable(path string) bool {
	conn, err := net.DialTimeout("unix", path, 100*time.Millisecond)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

func daemonRunIdleFixture(t *testing.T, r *repeatEnv) *fixture {
	srv, _ := startHerdr(t, true)
	env, ph := daemonEnv(t, r, srv)
	ready := func(context.Context) (bool, error) {
		return socketDialable(daemon.SocketPath(ph)) && socketDialable(daemon.NoticeSocketPath(ph)), nil
	}
	return &fixture{dir: r.repo, args: []string{"daemon", "run"}, env: env, ready: ready}
}

func daemonRunLightFixture(t *testing.T, r *repeatEnv) *fixture {
	srv, fx := startHerdr(t, true)
	herdrtest.ServeWorld(fx)
	fx.SetAgent("w9:pA", herdrtest.Agent("w9:pA", "sess-adj"))
	fx.SetAgent("w9:pO", herdrtest.Agent("w9:pO", "sess-orch"))
	env, ph := daemonEnv(t, r, srv)
	var once sync.Once
	var setupErr error
	var setupDone bool
	ready := func(ctx context.Context) (bool, error) {
		if !socketDialable(daemon.SocketPath(ph)) || !socketDialable(daemon.NoticeSocketPath(ph)) {
			return false, nil
		}
		if setupDone {
			return true, nil
		}
		once.Do(func() {
			setupDone = true
			setupErr = setupDaemonLight(t, ctx, env, r, ph, srv.Socket)
		})
		if setupErr != nil {
			return false, setupErr
		}
		return true, nil
	}
	return &fixture{dir: r.repo, args: []string{"daemon", "run"}, env: env, ready: ready}
}

func setupDaemonLight(t *testing.T, ctx context.Context, env map[string]string, r *repeatEnv, ph, herdrSocket string) error {
	runDefault := exec.Command(limitsBin, "runtime", "default", "herdr-tui")
	runDefault.Dir = r.repo
	runDefault.Env = envSlice(env)
	if out, err := runDefault.CombinedOutput(); err != nil {
		return fmt.Errorf("runtime default: %v: %s", err, out)
	}
	var info daemon.DaemonInfo
	deadline := time.Now().Add(5 * time.Second)
	for {
		if b, err := os.ReadFile(filepath.Join(ph, "daemon", "daemon.json")); err == nil && json.Unmarshal(b, &info) == nil && info.Version != "" {
			break
		}
		if time.Now().After(deadline) {
			return errors.New("daemon.json version not readable")
		}
		time.Sleep(20 * time.Millisecond)
	}
	sock := daemon.SocketPath(ph)
	c := daemon.NewClient(sock, info.Version)
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cr, err := c.CreateRoute(cctx, daemon.CreateRequest{Repo: "repo", Route: "harbor", HerdrSocket: herdrSocket})
	if err != nil {
		c.Close()
		return fmt.Errorf("CreateRoute: %w", err)
	}
	sum := ""
	for _, p := range []struct{ name, role, pane string }{{"adj-1", "adjutant", "w9:pA"}, {"orch-1", "orchestrator", "w9:pO"}} {
		c.Pane = p.pane
		var err error
		sum, err = c.Enroll(cctx, "harbor", daemon.EnrollRequest{Name: p.name, Role: p.role})
		if err != nil {
			c.Close()
			return fmt.Errorf("Enroll %s: %w", p.name, err)
		}
	}
	if _, err := c.ApprovePair(cctx, "harbor", daemon.ApproveRequest{SHA256: sum}); err != nil {
		c.Close()
		return fmt.Errorf("ApprovePair: %w", err)
	}
	credPath := filepath.Join(cr.Inbox, "state", "credentials", "orch-1")
	cred, err := os.ReadFile(credPath)
	if err != nil || len(strings.TrimSpace(string(cred))) == 0 {
		c.Close()
		return fmt.Errorf("read credential %s: %w", credPath, err)
	}
	pc := daemon.NewClient(sock, info.Version)
	pc.Pane, pc.Name, pc.Credential = "w9:pO", "orch-1", strings.TrimSpace(string(cred))
	wctx, wcancel := context.WithCancel(context.Background())
	ev, err := pc.Events(wctx, "harbor", "")
	if err != nil {
		wcancel()
		pc.Close()
		c.Close()
		return fmt.Errorf("party Wait: %w", err)
	}
	go func() {
		for {
			if _, err := ev.Next(); err != nil {
				return
			}
		}
	}()
	t.Cleanup(func() {
		wcancel()
		ev.Close()
		pc.Close()
		c.Close()
	})
	return nil
}

func mcpFixture(t *testing.T, r *repeatEnv) *fixture {
	sock := filepath.Join(r.tmp, "none.sock")
	env := map[string]string{"HERDR_SOCKET_PATH": sock}
	ready := func(context.Context) (bool, error) {
		out := r.out.String()
		lines := strings.Split(strings.TrimSpace(out), "\n")
		inited, listed := false, false
		for _, line := range lines {
			if strings.Contains(line, `"id":1`) && strings.Contains(line, `"protocolVersion"`) {
				inited = true
			}
			if strings.Contains(line, `"id":2`) && strings.Contains(line, `"tools"`) {
				listed = true
			}
		}
		return inited && listed, nil
	}
	interact := func(w io.WriteCloser) error {
		_, err := io.WriteString(w, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`+"\n"+
			`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`+"\n")
		return err
	}
	return &fixture{dir: r.repo, args: []string{"mcp", "--socket", sock}, env: env, ready: ready, interact: interact}
}

func startDaemonHelper(t *testing.T, r *repeatEnv, env map[string]string, ph string) {
	t.Helper()
	cmd := exec.Command(limitsBin, "daemon", "run")
	cmd.Dir = r.repo
	cmd.Env = envSlice(env)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var mu sync.Mutex
	var buf strings.Builder
	cmd.Stdout = writerFunc(func(p []byte) (int, error) { mu.Lock(); defer mu.Unlock(); return buf.Write(p) })
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	trackGroup(cmd.Process.Pid)
	t.Cleanup(func() {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		_ = cmd.Wait()
		untrackGroup(cmd.Process.Pid)
	})
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if socketDialable(daemon.SocketPath(ph)) && socketDialable(daemon.NoticeSocketPath(ph)) {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	mu.Lock()
	log := buf.String()
	mu.Unlock()
	t.Fatalf("daemon helper did not listen:\n%s", log)
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

func upFixture(t *testing.T, r *repeatEnv) *fixture {
	srv, _ := startHerdr(t, true)
	writeFileMode(t, filepath.Join(r.home, ".codex", "config.toml"), "sandbox_mode = \"workspace-write\"\n", 0o600)
	writeFileMode(t, filepath.Join(r.bin, "herdr"), "#!/bin/sh\nif [ \"$1\" = agent ]; then echo '[possible values: claude, codex]'; fi\n", 0o755)
	for _, tool := range []string{"gh", "claude", "codex"} {
		writeFileMode(t, filepath.Join(r.bin, tool), "#!/bin/sh\nexit 0\n", 0o755)
	}
	env, ph := daemonEnv(t, r, srv)
	startDaemonHelper(t, r, env, ph)
	runDefault := exec.Command(limitsBin, "runtime", "default", "herdr-tui")
	runDefault.Dir = r.repo
	runDefault.Env = envSlice(env)
	if out, err := runDefault.CombinedOutput(); err != nil {
		t.Fatalf("runtime default: %v: %s", err, out)
	}
	answered := false
	step := func(master *os.File, out string) error {
		if master != nil && !answered && strings.Contains(out, "approve this pair?") {
			answered = true
			_, err := master.Write([]byte("y\n"))
			return err
		}
		return nil
	}
	return &fixture{
		dir: r.repo, args: []string{"up", "harbor", "-p", "ship it", "-a", "claude", "-o", "codex", "--pair", "manual", "--no-attach"},
		env: env, startup: true, pty: true, pidfile: filepath.Join(r.tmp, "up.pid"),
		barrier: func(s string) bool { return strings.Contains(s, "route harbor is up") },
		step:    step,
	}
}

func evalFixture(t *testing.T, r *repeatEnv) *fixture {
	srv, _ := startHerdr(t, true)
	env, ph := daemonEnv(t, r, srv)
	startDaemonHelper(t, r, env, ph)
	suiteDir := filepath.Join(r.root, "suite")
	_ = os.MkdirAll(suiteDir, 0o755)
	writeJSONFile(t, filepath.Join(suiteDir, "suite.json"), map[string]any{
		"tasks": []any{map[string]any{"id": "t", "prompt": "x", "check": "true"}},
		"arms": []any{
			map[string]any{"name": "a", "command": "sleep 1; true"},
			map[string]any{"name": "b", "command": "true"},
		},
		"runs": 1, "control_runs": 2, "timeout_seconds": 10,
	})
	return &fixture{
		dir: r.repo, args: []string{"eval", "--experimental-eval", "run", "--local", suiteDir, "--json"},
		env: env, startup: true,
	}
}

func launchViewFixture(t *testing.T, r *repeatEnv) *fixture {
	coreFake := hctest.Start(t)
	sleeper := exec.Command("sleep", strconv.Itoa(fixtureLifetimeSeconds))
	sleeper.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := sleeper.Start(); err != nil {
		t.Fatal(err)
	}
	trackGroup(sleeper.Process.Pid)
	t.Cleanup(func() {
		_ = syscall.Kill(-sleeper.Process.Pid, syscall.SIGKILL)
		_ = sleeper.Wait()
		untrackGroup(sleeper.Process.Pid)
	})
	ev, err := core.Evidence(core.SystemProcs{}, sleeper.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	termAddr := coreFake.AddPID(map[string]string{"role": "fixture"}, uint32(sleeper.Process.Pid))
	hcScript := filepath.Join(r.bin, "hc")
	writeFileMode(t, hcScript, fmt.Sprintf("#!/bin/sh\nexec sleep %d\n", fixtureLifetimeSeconds), 0o755)
	srv, _ := startHerdr(t, false)
	var helperPID atomic.Int64
	srv.Handle("session.snapshot", func(map[string]any) (any, string) {
		return map[string]any{"type": "session_snapshot", "snapshot": map[string]any{
			"version": "0.9.5", "protocol": 22,
			"workspaces": []any{}, "tabs": []any{}, "layouts": []any{}, "agents": []any{},
			"panes": []any{map[string]any{"pane_id": "w9:pV", "terminal_id": termAddr, "workspace_id": "w1", "tab_id": "t1", "label": "view"}},
		}}, ""
	})
	srv.Handle("pane.process_info", func(map[string]any) (any, string) {
		pid := int(helperPID.Load())
		if pid <= 0 {
			return nil, "pane_not_found"
		}
		return map[string]any{"type": "pane_process_info", "process_info": map[string]any{
			"pane_id": "w9:pV", "tty": "/dev/pts/0",
			"foreground_processes": []any{map[string]any{"pid": pid}},
		}}, ""
	})
	srv.Handle("pane.report_metadata", func(map[string]any) (any, string) {
		return map[string]any{"type": "ok"}, ""
	})
	st, err := os.Stat(srv.Socket)
	if err != nil {
		t.Fatal(err)
	}
	desc := coreview.Entry{
		Execution: hruntime.Execution{
			ID: "exec-view-fixture", Backend: hruntime.BackendCore, EndpointID: coreFake.ID,
			TerminalAddress: termAddr, Evidence: ev, Agent: "claude", HarnessKind: "claude",
			Desired: hruntime.DesiredRunning, Observation: hruntime.Observation{Program: hruntime.ProgramWorking},
		},
		CoreSocket: coreFake.Socket, CoreBinary: hcScript, Socket: srv.Socket,
		Session: st.ModTime().UTC().Format(time.RFC3339Nano), Label: "fixture-view",
		Terminal: termAddr, Pane: "w9:pV", Phase: "starting", Helper: "herdsman",
	}
	path := filepath.Join(r.root, "view.json")
	writeJSONFile(t, path, desc)
	writeJSONFile(t, path+".lease", map[string]any{"until": time.Now().Add(time.Hour), "state": "working"})
	ready := func(context.Context) (bool, error) {
		b, err := os.ReadFile(path + ".helper")
		if err != nil {
			return false, nil
		}
		var state struct {
			Seq      uint64 `json:"seq"`
			Detached bool   `json:"detached"`
		}
		if json.Unmarshal(b, &state) != nil {
			return false, nil
		}
		return state.Seq > 0 && !state.Detached, nil
	}
	return &fixture{
		dir: r.repo, args: []string{"launch", "--view", path},
		env: map[string]string{"HERDR_SOCKET_PATH": srv.Socket}, ready: ready,
		started: func(pid int) { helperPID.Store(int64(pid)) },
	}
}

type headerCapture struct {
	handler http.Handler
	mu      sync.Mutex
	ver     string
}

func (c *headerCapture) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if v := r.Header.Get("Herdsman-Version"); v != "" {
		c.mu.Lock()
		c.ver = v
		c.mu.Unlock()
	}
	c.handler.ServeHTTP(w, r)
}

func (c *headerCapture) version() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ver
}

type fakeNoticeService struct {
	waitCalls atomic.Int32
}

func (f *fakeNoticeService) Wait(ctx context.Context, _ *daemonv1.NoticeServiceWaitRequest) (*daemonv1.NoticeServiceWaitResponse, error) {
	f.waitCalls.Add(1)
	// Return so the command polls again and exercises the poll-again path.
	timer := time.NewTimer(30 * time.Second)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-timer.C:
		return &daemonv1.NoticeServiceWaitResponse{Answer: "none", WaitGeneration: 1}, nil
	}
}

func (f *fakeNoticeService) waitCount() int { return int(f.waitCalls.Load()) }

func (f *fakeNoticeService) Read(context.Context, *daemonv1.NoticeServiceReadRequest) (*daemonv1.NoticeServiceReadResponse, error) {
	return nil, errors.New("unimplemented")
}

func (f *fakeNoticeService) Ack(context.Context, *daemonv1.NoticeServiceAckRequest) (*daemonv1.NoticeServiceAckResponse, error) {
	return nil, errors.New("unimplemented")
}

var errFakeUnimplemented = errors.New("unimplemented")

type fakeMessageService struct {
	versionFn func() string
	waitCalls atomic.Int32
}

func (f *fakeMessageService) waitCount() int { return int(f.waitCalls.Load()) }
func (f *fakeMessageService) Hello(context.Context, *daemonv1.HelloRequest) (*daemonv1.HelloResponse, error) {
	v := ""
	if f.versionFn != nil {
		v = f.versionFn()
	}
	return &daemonv1.HelloResponse{DaemonVersion: v, CredentialOptions: []string{"file"}, DefaultCredential: "file"}, nil
}
func (f *fakeMessageService) Health(context.Context, *daemonv1.HealthRequest) (*daemonv1.HealthResponse, error) {
	return nil, errFakeUnimplemented
}
func (f *fakeMessageService) Shutdown(context.Context, *daemonv1.ShutdownRequest) (*daemonv1.ShutdownResponse, error) {
	return nil, errFakeUnimplemented
}
func (f *fakeMessageService) ListRoutes(context.Context, *daemonv1.ListRoutesRequest) (*daemonv1.ListRoutesResponse, error) {
	return nil, errFakeUnimplemented
}
func (f *fakeMessageService) CreateRoute(context.Context, *daemonv1.CreateRouteRequest) (*daemonv1.CreateRouteResponse, error) {
	return nil, errFakeUnimplemented
}
func (f *fakeMessageService) AdoptRoute(context.Context, *daemonv1.AdoptRouteRequest) (*daemonv1.AdoptRouteResponse, error) {
	return nil, errFakeUnimplemented
}
func (f *fakeMessageService) RemoveRoute(context.Context, *daemonv1.RemoveRouteRequest) (*daemonv1.RemoveRouteResponse, error) {
	return nil, errFakeUnimplemented
}
func (f *fakeMessageService) ResetEvents(context.Context, *daemonv1.ResetEventsRequest) (*daemonv1.ResetEventsResponse, error) {
	return nil, errFakeUnimplemented
}
func (f *fakeMessageService) Status(context.Context, *daemonv1.StatusRequest) (*daemonv1.StatusResponse, error) {
	return nil, errFakeUnimplemented
}
func (f *fakeMessageService) GetSetup(context.Context, *daemonv1.GetSetupRequest) (*daemonv1.GetSetupResponse, error) {
	return nil, errFakeUnimplemented
}
func (f *fakeMessageService) PutSetup(context.Context, *daemonv1.PutSetupRequest) (*daemonv1.PutSetupResponse, error) {
	return nil, errFakeUnimplemented
}
func (f *fakeMessageService) Enroll(context.Context, *daemonv1.EnrollRequest) (*daemonv1.EnrollResponse, error) {
	return nil, errFakeUnimplemented
}
func (f *fakeMessageService) ApprovePair(context.Context, *daemonv1.ApprovePairRequest) (*daemonv1.ApprovePairResponse, error) {
	return nil, errFakeUnimplemented
}
func (f *fakeMessageService) RetirePair(context.Context, *daemonv1.RetirePairRequest) (*daemonv1.RetirePairResponse, error) {
	return nil, errFakeUnimplemented
}
func (f *fakeMessageService) RevokeCredential(context.Context, *daemonv1.RevokeCredentialRequest) (*daemonv1.RevokeCredentialResponse, error) {
	return nil, errFakeUnimplemented
}
func (f *fakeMessageService) Send(context.Context, *daemonv1.SendRequest) (*daemonv1.SendResponse, error) {
	return nil, errFakeUnimplemented
}
func (f *fakeMessageService) Claim(context.Context, *daemonv1.ClaimRequest) (*daemonv1.ClaimResponse, error) {
	return nil, errFakeUnimplemented
}
func (f *fakeMessageService) Ack(context.Context, *daemonv1.AckRequest) (*daemonv1.AckResponse, error) {
	return nil, errFakeUnimplemented
}
func (f *fakeMessageService) Release(context.Context, *daemonv1.ReleaseRequest) (*daemonv1.ReleaseResponse, error) {
	return nil, errFakeUnimplemented
}
func (f *fakeMessageService) Hold(context.Context, *daemonv1.HoldRequest) (*daemonv1.HoldResponse, error) {
	return nil, errFakeUnimplemented
}
func (f *fakeMessageService) Unhold(context.Context, *daemonv1.UnholdRequest) (*daemonv1.UnholdResponse, error) {
	return nil, errFakeUnimplemented
}
func (f *fakeMessageService) Authority(context.Context, *daemonv1.AuthorityRequest) (*daemonv1.AuthorityResponse, error) {
	return nil, errFakeUnimplemented
}
func (f *fakeMessageService) DaemonStatus(context.Context, *daemonv1.DaemonStatusRequest) (*daemonv1.DaemonStatusResponse, error) {
	return nil, errFakeUnimplemented
}
func (f *fakeMessageService) ListOperations(context.Context, *daemonv1.ListOperationsRequest) (*daemonv1.ListOperationsResponse, error) {
	return nil, errFakeUnimplemented
}
func (f *fakeMessageService) GetOperation(context.Context, *daemonv1.GetOperationRequest) (*daemonv1.GetOperationResponse, error) {
	return nil, errFakeUnimplemented
}
func (f *fakeMessageService) ResolveOperation(context.Context, *daemonv1.ResolveOperationRequest) (*daemonv1.ResolveOperationResponse, error) {
	return nil, errFakeUnimplemented
}
func (f *fakeMessageService) Wait(ctx context.Context, req *daemonv1.WaitRequest) (*daemonv1.WaitResponse, error) {
	f.waitCalls.Add(1)
	if req.GetWaitMs() == 0 {
		return &daemonv1.WaitResponse{}, nil
	}
	// Return so the command polls again and exercises the poll-again path.
	timer := time.NewTimer(time.Duration(req.GetWaitMs()) * time.Millisecond)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-timer.C:
		return &daemonv1.WaitResponse{}, nil
	}
}
func (f *fakeMessageService) ResumeGoal(context.Context, *daemonv1.ResumeGoalRequest) (*daemonv1.ResumeGoalResponse, error) {
	return nil, errFakeUnimplemented
}
