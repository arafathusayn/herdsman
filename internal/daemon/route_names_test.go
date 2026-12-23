package daemon

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/herdr/herdrtest"
	corev1 "github.com/arafathusayn/herdsman/sdk/core/v1"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
)

func TestTwoCheckoutsWithOneFolderNameStartTheirOwnAgents(t *testing.T) {
	h := newHarness(t)
	c := routeClient(t, h)
	world := herdrtest.ServeWorld(h.fx)
	ctx := context.Background()
	start := func(parent string) *daemonv1.RouteStart {
		repo := filepath.Join(h.ph, parent, "proj")
		if err := os.MkdirAll(filepath.Join(repo, ".git", "info"), 0o755); err != nil {
			t.Fatal(err)
		}
		q := upRequest(repo)
		q.DryRun, q.NoAdjutant, q.AdjutantCommand = false, true, ""
		q.Caller = &daemonv1.UpCaller{Pid: int64(os.Getpid())}
		if _, err := c.Route.Up(ctx, q); err != nil {
			t.Fatal(err)
		}
		var start *daemonv1.RouteStart
		for i := 0; i < 500 && (start == nil || start.GetState() == "running"); i++ {
			time.Sleep(10 * time.Millisecond)
			res, err := c.Route.Get(ctx, &daemonv1.RouteServiceGetRequest{Route: &corev1.RouteId{Value: "harbor"}, Repo: repo})
			if err != nil {
				t.Fatal(err)
			}
			start = res.GetStart()
		}
		if start.GetState() != "done" {
			t.Fatalf("%s: %s: %s", parent, start.GetState(), start.GetReason())
		}
		return start
	}
	first, second := start("work"), start("review")
	if first.GetWorkspace() != "proj-harbor" || second.GetWorkspace() == first.GetWorkspace() {
		t.Fatalf("workspaces %s and %s", first.GetWorkspace(), second.GetWorkspace())
	}
	names := map[string]bool{}
	for _, parent := range []string{"work", "review"} {
		name := h.d.orchestratorOf(filepath.Join(h.ph, parent, "proj"), "harbor")
		if name == "" || names[name] || world.Starts(name) != 1 {
			t.Errorf("%s: the orchestrator %q was started %d times", parent, name, world.Starts(name))
		}
		names[name] = true
	}
	// The same command again finds the start it made.
	if again := start("review"); again.GetWorkspace() != second.GetWorkspace() {
		t.Fatalf("the second route moved from %s to %s", second.GetWorkspace(), again.GetWorkspace())
	}
	if got := h.d.orchestratorOf(filepath.Join(h.ph, "other"), "harbor"); got != "" {
		t.Fatalf("a route with no start has the orchestrator %q", got)
	}
}
