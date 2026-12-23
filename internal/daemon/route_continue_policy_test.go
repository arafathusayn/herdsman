package daemon

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/herdr/herdrtest"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
	"github.com/arafathusayn/herdsman/sdk/rpc"
)

func TestContinueRefusesAStartPlannedBeforeTheRepositoryWasRestricted(t *testing.T) {
	h := newHarness(t)
	c := routeClient(t, h)
	world := herdrtest.ServeWorld(h.fx)
	h.fx.Fail("agent.start", "agent_start_failed")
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
	get := &daemonv1.RouteServiceGetRequest{Route: q.GetRoute(), Repo: repo}
	state := "running"
	for i := 0; i < 500 && state == "running"; i++ {
		time.Sleep(10 * time.Millisecond)
		res, err := c.Route.Get(ctx, get)
		if err != nil {
			t.Fatal(err)
		}
		state = res.GetStart().GetState()
	}
	if state == "running" || state == "done" {
		t.Fatalf("the start is %s", state)
	}
	h.fx.Fail("agent.start", "")
	writeRestrictedConfig(t, repo)
	q.Continue = true
	if _, err := c.Route.Up(ctx, q); codeOf(err) != rpc.FailedPrecondition || !strings.Contains(err.Error(), "no sandbox") {
		t.Fatalf("err = %v", err)
	}
	if n := world.Starts("proj-harbor-orchestrator"); n != 0 {
		t.Fatalf("the agent was started %d times", n)
	}
}
