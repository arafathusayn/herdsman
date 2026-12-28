package daemon

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/ops"
)

// Entering, stopping and cleaning a pull request's worktree runs no approved
// hook by itself, whichever command made it, and also after it was brought
// back. The user's own worktree keeps its hooks, also on a branch that has the
// name of an earlier pull request's.
func TestNoHookRunsByItselfInAPullRequestsWorktree(t *testing.T) {
	const hooked = "[hooks]\npre-switch = \"touch ran-pre-switch\"\npost-switch = \"touch ran-post-switch\"\n" +
		"pre-teardown = \"touch ran-pre-teardown\"\npost-teardown = \"touch ran-post-teardown\"\npre-clean = \"touch $SEEN/pre-clean\"\n"
	for name, open := range map[string]func(*cleanFixture) (string, error){
		"new": func(f *cleanFixture) (string, error) {
			resp, err := f.svc.New(f.t.Context(), WorktreeNewRequest{Dir: f.main, Task: "review", From: "pr:7"})
			return resp.Path, err
		},
		"go": func(f *cleanFixture) (string, error) {
			resp, err := f.svc.Go(f.t.Context(), WorktreeGoRequest{Dir: f.main, Selector: "pr:7"})
			return resp.Path, err
		},
	} {
		for _, head := range []string{"stranger/web", "acme/web"} {
			t.Run(name+" "+head, func(t *testing.T) {
				ctx, seen := t.Context(), t.TempDir()
				t.Setenv("SEEN", seen)
				f := installRepo(t, head, hooked)
				f.t = t
				approveAll(t, f, f.main)
				path, err := open(f)
				if err != nil {
					t.Fatal(err)
				}
				quiet := func(when string, selectors ...string) {
					t.Helper()
					for _, selector := range selectors {
						entered, err := f.svc.Go(ctx, WorktreeGoRequest{Dir: f.main, Selector: selector})
						if err != nil || entered.Path != path || !strings.Contains(strings.Join(entered.Warnings, "\n"), "pre-switch, post-switch did not run") {
							t.Errorf("%s: %+v %v", when, entered, err)
						}
					}
					if ran := whatRan(t, path); len(ran) != 0 {
						t.Errorf("%s: ran %v", when, ran)
					}
				}
				quiet("entered", path, "pr:7")

				// A tree of an earlier version, which only its branch marks, gets
				// its own mark when it is entered as the pull request's.
				mark := filepath.Join(fixtureGit(t, path, "rev-parse", "--absolute-git-dir"), "herdsman-pr")
				if err := os.Remove(mark); err != nil {
					t.Fatal(err)
				}
				quiet("entered as an older one", "pr:7")
				if _, err := os.Stat(mark); err != nil {
					t.Error(err)
				}

				// Neither another branch nor none makes it another tree.
				fixtureGit(t, path, "switch", "-q", "-c", "mine")
				if entered, err := f.svc.Go(ctx, WorktreeGoRequest{Dir: f.main, Selector: path}); err != nil || len(entered.Warnings) == 0 || len(whatRan(t, path)) != 0 {
					t.Errorf("on another branch: %+v %v, ran %v", entered, err, whatRan(t, path))
				}
				fixtureGit(t, path, "switch", "-q", "--detach")
				if entered, err := f.svc.Go(ctx, WorktreeGoRequest{Dir: f.main, Selector: path}); err != nil || len(entered.Warnings) == 0 || len(whatRan(t, path)) != 0 {
					t.Errorf("on no branch: %+v %v, ran %v", entered, err, whatRan(t, path))
				}

				planned, err := f.svc.TeardownPlan(ctx, WorktreeTeardownPlanRequest{Dir: f.main, Selector: path})
				if err != nil || planned.Hooks || !strings.Contains(strings.Join(planned.Warnings, "\n"), "pre-teardown, post-teardown do not run") {
					t.Fatalf("%+v %v", planned, err)
				}
				r, err := f.svc.open(ctx, f.main)
				if err != nil {
					t.Fatal(err)
				}
				steps, err := f.svc.teardownSteps(ctx, r, WorktreeTeardownRequest{Dir: f.main}, planned.Plans[0])
				r.close()
				if err != nil || len(steps) != 1 {
					t.Fatalf("%+v %v", steps, err)
				}

				report := f.cleanTask(path, WorktreeCleanRequest{Force: true, DeleteBranch: true, PullRequestHeads: map[string]string{}})
				if report.Error != "" || !strings.Contains(strings.Join(report.Warnings, "\n"), "pre-clean did not run") {
					t.Fatalf("%+v", report)
				}
				if ran, _ := filepath.Glob(filepath.Join(seen, "*")); len(ran) != 0 {
					t.Errorf("clean ran %v", ran)
				}
				recovery, closeStore, err := f.svc.recovery()
				if err != nil {
					t.Fatal(err)
				}
				defer closeStore()
				restored, err := recovery.Undo(ctx, ops.UndoRequest{Snapshot: report.Snapshot})
				if err != nil || restored.Target != path {
					t.Fatalf("%+v %v", restored, err)
				}
				if err := RecordRestoredTree(ctx, recovery, report.Snapshot, restored); err != nil {
					t.Fatal(err)
				}
				quiet("brought back", path) // Detached, as it was cleaned.

				fixtureGit(t, f.main, "config", requestMarker("feat/own"), "acme/web#3")
				own, err := f.svc.New(ctx, WorktreeNewRequest{Dir: f.main, Task: "own", Base: "main", NoSetup: true})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := f.svc.Go(ctx, WorktreeGoRequest{Dir: f.main, Selector: "own"}); err != nil || !slices.Contains(whatRan(t, own.Path), "ran-pre-switch") {
					t.Errorf("the user's own worktree lost its hooks: %v %v", whatRan(t, own.Path), err)
				}
			})
		}
	}
}
