package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/ops"
	"github.com/arafathusayn/herdsman/internal/route"
	"github.com/arafathusayn/herdsman/internal/runtime/core"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
	"github.com/arafathusayn/herdsman/sdk/rpc"
)

// Every plan on herdr-core has fresh launches, so up after a failed start would
// put a second set of agents next to the first. It is refused for as long as an
// agent of the failed start may run, and nothing is journaled. Both ways on that
// the refusal names lead on, and so does the end of the agent.
func TestUpDoesNotLaunchASecondPairAfterAFailedCoreStart(t *testing.T) {
	for _, way := range []string{"ended", "continue", "delete"} {
		t.Run(way, func(t *testing.T) { upAfterAFailedCoreStart(t, way) })
	}
}

func upAfterAFailedCoreStart(t *testing.T, way string) {
	h, w := newCoreHarness(t)
	c := routeClient(t, h)
	w.OpenApp()
	repo := filepath.Join(h.ph, "proj")
	if err := os.MkdirAll(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "init", "-q")
	git(t, repo, "-c", "user.name=t", "-c", "user.email=t@e", "commit", "-q", "--allow-empty", "-m", "base")
	up := func(edit func(*daemonv1.UpRequest)) error {
		req := coreUp(repo)
		if edit != nil {
			edit(req)
		}
		_, err := c.Route.Up(t.Context(), req)
		return err
	}
	starts := func() int {
		t.Helper()
		list, err := h.d.ops.List()
		if err != nil {
			t.Fatal(err)
		}
		return len(list)
	}
	if err := up(nil); err != nil {
		t.Fatal(err)
	}
	if start := waitHalt(t, c, repo); !strings.Contains(start.GetReason(), core.ClaudeStartLine) {
		t.Fatalf("the first start: %+v", start)
	}
	// The adjutant runs; the check of the orchestrator's launch fails.
	goOn := func(r *daemonv1.UpRequest) { r.Continue = true }
	w.Core.Fail("machine.exec", "internal")
	if err := up(goOn); err != nil {
		t.Fatal(err)
	}
	if start := waitHalt(t, c, repo); start.GetState() != "failed" {
		t.Fatalf("the start did not fail: %s: %s", start.GetState(), start.GetReason())
	}
	journaled, launched := starts(), w.Core.Calls("terminal.run")
	refused := func(when string, err error) {
		t.Helper()
		if codeOf(err) != rpc.FailedPrecondition {
			t.Fatalf("%s: %v", when, err)
		}
		for _, want := range []string{"adjutant", "herdsman up harbor --continue, or " + route.BeginAgain("harbor")} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%s: %v does not say %q", when, err, want)
			}
		}
		if strings.Contains(err.Error(), "orchestrator") {
			t.Errorf("%s: names an agent that was never launched: %v", when, err)
		}
	}
	refused("up", up(nil))
	refused("a dry run", up(func(r *daemonv1.UpRequest) { r.DryRun = true }))

	var rows []store.Execution
	if err := h.d.ops.Read(func(c store.Conn) error {
		var err error
		rows, err = store.Executions(c, repo, "harbor")
		return err
	}); err != nil || len(rows) != 1 {
		t.Fatalf("%d executions: %v", len(rows), err)
	}
	w.Core.Fail("terminal.list", "internal")
	refused("an unreadable core", up(nil))
	if n := starts(); n != journaled || w.Core.Calls("terminal.run") != launched {
		t.Fatalf("a refused up journaled %d operations and launched %d agents", n-journaled, w.Core.Calls("terminal.run")-launched)
	}

	switch way {
	case "ended":
		// The harness is gone and a recovery shell has its address, but as
		// long as core does not say so the agent counts as running.
		w.Procs.Kill(int(rows[0].PID))
		w.Core.Mutate(rows[0].TerminalAddress, func(term map[string]any) { term["pid"] = uint32(1) })
		w.Core.Fail("terminal.list", "internal")
		refused("an unreadable core with an ended agent", up(nil))
	case "delete":
		res, err := c.Route.Delete(t.Context(), &daemonv1.RouteServiceDeleteRequest{Route: coreUp(repo).Route, Repo: repo, Force: true, KeepFolder: true, KeepWorktrees: true})
		if err != nil || res.GetResult().GetState() != "done" {
			t.Fatalf("delete: %+v %v", res, err)
		}
	case "continue":
		// The adjutant is kept. Only a person can say that its start line was
		// submitted, so the start asks once more and then goes on to the
		// orchestrator.
		for _, line := range []string{core.ClaudeStartLine, core.CodexStartLine} {
			if err := up(goOn); err != nil {
				t.Fatal(err)
			}
			if start := waitHalt(t, c, repo); start.GetState() != string(ops.OpStopped) || !strings.Contains(start.GetReason(), line) {
				t.Fatalf("the continued start: %+v", start)
			}
		}
		if n := w.Core.Calls("terminal.run"); n != launched+1 {
			t.Errorf("%d agents were launched, not the orchestrator alone", n-launched)
		}
		return
	}
	if err := up(nil); err != nil {
		t.Fatalf("up with no agent of the failed start left: %v", err)
	}
	if start := waitHalt(t, c, repo); start.GetState() != string(ops.OpStopped) || !strings.Contains(start.GetReason(), core.ClaudeStartLine) {
		t.Fatalf("the new start: %+v", start)
	}
	if n := w.Core.Calls("terminal.run"); n != launched+1 {
		t.Errorf("%d agents were launched", n-launched)
	}
}
