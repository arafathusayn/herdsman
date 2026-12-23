package daemon

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/herdr/herdrtest"
	corev1 "github.com/arafathusayn/herdsman/sdk/core/v1"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
	"github.com/arafathusayn/herdsman/sdk/rpc"
)

const policyAgent = "proj-harbor-orchestrator"

func writeRepoConfig(t *testing.T, repo, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(repo, "herdsman.config.toml"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

const (
	restrictedConfig = "[schema]\nversion = \"1.0.0\"\n[policy]\nprofile = \"restricted\"\n"
	unreadableConfig = "[broken"
)

// A start the daemon was stopped in goes on by itself when the daemon is back,
// under the policy the repository has then.
func TestAStartGoesOnAfterARestartUnderTheRepositorysPolicyOfThatTime(t *testing.T) {
	for name, tc := range map[string]struct {
		config, state, reason string
		starts                int
	}{
		"unchanged":  {"", "done", "", 1},
		"restricted": {restrictedConfig, "failed", "no sandbox", 0},
		"unreadable": {unreadableConfig, "failed", "cannot be read", 0},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.stop()
			stopped := make(chan struct{})
			h.cfg.OpsFault = func(point string) {
				if point != "step:0:done" {
					return
				}
				h.d.mu.Lock()
				cancel := h.d.opsCancel
				h.d.mu.Unlock()
				cancel() // the driver stops before its next step
				close(stopped)
			}
			h.start()
			c := routeClient(t, h)
			world := herdrtest.ServeWorld(h.fx)
			repo := filepath.Join(h.ph, "proj")
			if err := os.MkdirAll(filepath.Join(repo, ".git", "info"), 0o755); err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			q := upRequest(repo)
			q.DryRun, q.NoAdjutant, q.AdjutantCommand = false, true, ""
			q.Caller = &daemonv1.UpCaller{Pid: int64(os.Getpid())}
			if _, err := c.Route.Up(ctx, q); err != nil {
				t.Fatal(err)
			}
			<-stopped
			h.stop()
			if tc.config != "" {
				writeRepoConfig(t, repo, tc.config)
			}
			h.cfg.OpsFault = nil
			h.start()
			c = routeClient(t, h)
			var start *daemonv1.RouteStart
			for i := 0; i < 500 && (start == nil || start.GetState() == "running"); i++ {
				time.Sleep(10 * time.Millisecond)
				res, err := c.Route.Get(ctx, &daemonv1.RouteServiceGetRequest{Route: q.GetRoute(), Repo: repo})
				if err != nil {
					t.Fatal(err)
				}
				start = res.GetStart()
			}
			if n := world.Starts(policyAgent); n != tc.starts {
				t.Errorf("the agent was started %d times, want %d", n, tc.starts)
			}
			if start.GetState() != tc.state || !strings.Contains(start.GetReason(), tc.reason) {
				t.Errorf("state %s: %s", start.GetState(), start.GetReason())
			}
		})
	}
}

func TestResumeOfAStoppedRouteIsHeldToTheRepositorysPolicyOfToday(t *testing.T) {
	h := newHarness(t)
	c := routeClient(t, h)
	repo, world := upNoAdjutant(t, h, c)
	ctx := context.Background()
	id := &corev1.RouteId{Value: "harbor"}
	if _, err := c.Route.Stop(ctx, &daemonv1.RouteServiceStopRequest{Route: id, Repo: repo}); err != nil {
		t.Fatal(err)
	}
	before := world.Starts(policyAgent)
	resume := func(dry bool) error {
		_, err := c.Route.Resume(ctx, &daemonv1.RouteServiceResumeRequest{Route: id, Repo: repo, DryRun: dry, Caller: &daemonv1.UpCaller{Pid: int64(os.Getpid())}})
		return err
	}
	for config, want := range map[string]string{restrictedConfig: "no sandbox", unreadableConfig: "configuration"} {
		writeRepoConfig(t, repo, config)
		for _, dry := range []bool{true, false} {
			if err := resume(dry); codeOf(err) != rpc.FailedPrecondition || !strings.Contains(err.Error(), want) {
				t.Errorf("dry run %v: err = %v, want %q", dry, err, want)
			}
		}
	}
	if n := world.Starts(policyAgent); n != before {
		t.Fatalf("the agent was started again: %d, was %d", n, before)
	}
	if err := os.Remove(filepath.Join(repo, "herdsman.config.toml")); err != nil {
		t.Fatal(err)
	}
	if err := resume(false); err != nil {
		t.Fatal(err)
	}
	if n := world.Starts(policyAgent); n != before+1 {
		t.Fatalf("the agent was started %d times, want %d", n, before+1)
	}
}
