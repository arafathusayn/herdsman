package main

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
	"github.com/arafathusayn/herdsman/sdk/rpc"
)

// upRoutes is the part of a daemon's RouteService that up needs before it
// starts a route; it counts the starts.
type upRoutes struct {
	daemonv1.RouteService
	ups int
}

func (*upRoutes) List(context.Context, *daemonv1.RouteServiceListRequest) (*daemonv1.RouteServiceListResponse, error) {
	return &daemonv1.RouteServiceListResponse{}, nil
}

func (r *upRoutes) Up(context.Context, *daemonv1.UpRequest) (*daemonv1.UpResponse, error) {
	r.ups++
	return nil, rpc.Errorf(rpc.FailedPrecondition, "this daemon starts nothing")
}

// upDaemonWith serves f and routes as the daemon of a scratch account, with a
// scratch repository as the working folder.
func upDaemonWith(t *testing.T, f *fakeRuntime, routes *upRoutes) {
	t.Helper()
	base, err := os.MkdirTemp("", "ud")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	private, repo := filepath.Join(base, "p"), filepath.Join(base, "repo")
	for _, dir := range []string{private, filepath.Join(private, "run"), repo} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if out, err := exec.Command("git", "-C", repo, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	l, err := net.Listen("unix", filepath.Join(private, "run", "daemon.sock"))
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle(rpc.BasePath+"herdsman.daemon.v1.RouteService/", daemonv1.NewRouteServiceHandler(routes))
	mux.Handle(rpc.BasePath+"herdsman.daemon.v1.RuntimeService/", daemonv1.NewRuntimeServiceHandler(f))
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(func() { _ = srv.Close() })
	t.Setenv("HOME", base)
	t.Setenv("HERDSMAN_PRIVATE_HOME", private)
	t.Setenv("HERDSMAN_STATE_DIR", "")
	t.Chdir(repo)
}

// up passes on the doctor's line on a default that nobody chose, and records
// no route on a backend that does not answer: the route would keep it. A
// start whose backend was chosen hears nothing of it.
func TestUpSaysHowToChangeADefaultNobodyChose(t *testing.T) {
	const line = "herdr-core was not chosen; to change it, run: herdsman runtime default herdr-tui"
	f := &fakeRuntime{backend: "herdr-core", source: "new-store", unchosen: line}
	routes := &upRoutes{}
	upDaemonWith(t, f, routes)
	up := func(args ...string) (int, string) {
		var stdout, stderr bytes.Buffer
		code := runUp(append([]string{"harbor", "--no-tui", "--no-adjutant", "-o", "codex --no-daemon", "-p", "ship it"}, args...), nil, &stdout, &stderr)
		return code, stderr.String()
	}
	code, errOut := up()
	if code != 1 || strings.Count(errOut, line) != 1 || !strings.Contains(errOut, "nothing was started") || routes.ups != 0 {
		t.Fatalf("exit %d, %d starts: %q", code, routes.ups, errOut)
	}
	if _, errOut = up("--dry-run"); strings.Count(errOut, line) != 1 || routes.ups != 1 {
		t.Fatalf("a dry run: %d starts: %q", routes.ups, errOut)
	}
	f.selection = &daemonv1.RuntimeSelection{Backend: "herdr-core", Source: "flag"}
	if _, errOut = up("--backend", "herdr-core"); strings.Contains(errOut, line) || routes.ups != 2 {
		t.Fatalf("a chosen core: %d starts: %q", routes.ups, errOut)
	}
}
