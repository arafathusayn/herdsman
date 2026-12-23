package route_test

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/ops"
	"github.com/arafathusayn/herdsman/internal/route"
)

// swapForWorktree puts a linked worktree of repo where the clone was, so the
// sandbox root would open the repository it belongs to.
func swapForWorktree(t *testing.T, repo, clone string) {
	t.Helper()
	if err := os.Rename(clone, clone+".moved"); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "-C", repo, "worktree", "add", "-q", "-b", "swapped", clone).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
}

func TestACoreAgentStartsOnlyInAnOwnClone(t *testing.T) {
	for _, resume := range []bool{false, true} {
		t.Run(fmt.Sprintf("resume=%v", resume), func(t *testing.T) {
			r := newCoreRig(t)
			realRepo(t, r.rig)
			r.w.OpenApp()
			e, done := r.engine()
			defer done()
			clone := filepath.Join(filepath.Dir(r.repo), "proj.worktrees", "harbor-orchestrator")
			spec, before := r.plan(confinedCore(r)).Spec, 0
			if resume {
				spec = resumeOf(t, drive(t, e, spec))
				if before = harnessesRun(r); before != 1 {
					t.Fatalf("the start ran %d harnesses", before)
				}
				swapForWorktree(t, r.repo, clone)
			} else {
				afterStep(r, spec, "core.spawn", func() { swapForWorktree(t, r.repo, clone) })
			}
			op := drive(t, e, spec)
			if op.State != ops.OpFailed || !strings.Contains(lastError(op), "not a clone of its own") {
				t.Errorf("state %s: %s", op.State, lastError(op))
			}
			if n := harnessesRun(r); n != before {
				t.Errorf("%d harnesses ran, want %d", n, before)
			}
		})
	}
}

func TestATUIAgentStartsOnlyInAnOwnClone(t *testing.T) {
	r := newRig(t)
	realRepo(t, r)
	e, done := r.engine()
	defer done()
	p := r.plan(restrictedRequest(r))
	op := drive(t, e, p.Spec)
	if op.State != ops.OpDone {
		t.Fatalf("state %s: %s", op.State, op.Reason)
	}
	control := func(verb route.Verb, generation int, from string) *ops.Operation {
		t.Helper()
		plan, err := route.PlanControl(context.Background(), route.ControlRequest{Verb: verb, Start: op, Generation: generation, From: from, Date: "2026-11-13"})
		if err != nil {
			t.Fatal(err)
		}
		return drive(t, e, plan.Spec)
	}
	if got := control(route.VerbStop, 1, ""); got.State != ops.OpDone {
		t.Fatalf("stop: %s: %s", got.State, got.Reason)
	}
	starts := func() (n int) {
		for _, q := range r.srv.Requests() {
			if q.Method == "agent.start" {
				n++
			}
		}
		return n
	}
	before := starts()
	swapForWorktree(t, r.repo, filepath.Join(filepath.Dir(r.repo), "proj.worktrees", "harbor-orchestrator"))
	got := control(route.VerbResume, 2, route.ControlStopped)
	if got.State != ops.OpFailed || !strings.Contains(lastError(got), "not a clone of its own") {
		t.Errorf("resume: %s: %s", got.State, lastError(got))
	}
	if n := starts(); n != before {
		t.Errorf("the agent was started %d times, want %d", n, before)
	}
}
