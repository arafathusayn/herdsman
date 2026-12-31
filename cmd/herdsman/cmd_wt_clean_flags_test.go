package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/daemon"
	"github.com/arafathusayn/herdsman/internal/daemon/store"
)

func TestArchiveOnlyNeedsNoForceAndNoTerminal(t *testing.T) {
	withCleanTerminal(t, false)
	calls := stubWorktree(t, map[string]string{
		"CleanPlan": `{"plans":[{"task":"a","needs_force":true,"reason":"dirty"}]}`,
		"Clean":     `{"reports":[{"task":"a","snapshot":"S1","archive_only":true}]}`,
	})
	code, out, errText := runVerb(runClean, "a", "--archive-only", "-y")
	if code != 0 || !strings.Contains(out, "archived") || !strings.Contains(out, "S1") {
		t.Fatalf("%d %q %q", code, out, errText)
	}
	if (*calls)[1].body["archive_only"] != true {
		t.Fatalf("calls %+v", *calls)
	}
}

func TestTheWorkInSubmodulesIsNotCalledSaved(t *testing.T) {
	withCleanTerminal(t, false)
	const unsaved = `"unsaved_submodules":[{"submodule":"dep","work":["it has untracked files","it has commits on no remote"]}]`
	stubWorktree(t, map[string]string{
		"CleanPlan": `{"plans":[{"task":"a","needs_force":true,"reason":"dirty",` + unsaved + `}]}`,
		"Clean":     `{"reports":[{"task":"a","snapshot":"S1","archive_only":true,"warnings":["odd"],` + unsaved + `}]}`,
	})
	const named = "the submodule dep (it has untracked files; it has commits on no remote)"
	code, out, errText := runVerb(runClean, "a", "--archive-only", "-y")
	if code != 0 || !strings.Contains(out, "not in the snapshot: "+named) || !strings.Contains(errText, "odd") {
		t.Errorf("%d %q %q", code, out, errText)
	}
	if code, out, _ := runVerb(runClean, "a", "--archive-only", "-y", "--json"); code != 0 || strings.Count(out, `"unsaved_submodules"`) != 2 {
		t.Errorf("%d %q", code, out)
	}
	code, _, errText = runVerb(runClean, "a", "-y")
	if code != 1 || !strings.Contains(errText, "does not hold what these have: "+named) || strings.Contains(errText, "snapshot holds it") {
		t.Errorf("%d %q", code, errText)
	}

	// Nothing was found, and that does not say that all is saved.
	for submodules, holds := range map[string]bool{"": true, `,"has_submodules":true`: false} {
		stubWorktree(t, map[string]string{"CleanPlan": `{"plans":[{"task":"a","needs_force":true,"reason":"dirty"` + submodules + `}]}`})
		code, _, errText := runVerb(runClean, "a", "-y")
		if code != 1 || strings.Contains(errText, "the snapshot holds it") != holds || strings.Contains(errText, "only which commit each submodule is at") == holds {
			t.Errorf("%s: %d %q", submodules, code, errText)
		}
	}
}

func TestForceRunsUnattendedOnlyWithArchiveOnly(t *testing.T) {
	withCleanTerminal(t, false)
	stubWorktree(t, map[string]string{"CleanPlan": safeCleanPlan, "Clean": `{"reports":[{"task":"a","snapshot":"S1","archive_only":true}]}`})
	if code, _, _ := runVerb(runClean, "a", "--force", "--archive-only", "-y"); code != 0 {
		t.Fatalf("with archive-only: %d", code)
	}
	if code, _, errText := runVerb(runClean, "a", "--force", "-y"); code != 2 || !strings.Contains(errText, "terminal") {
		t.Fatalf("alone: %d %q", code, errText)
	}
}

func TestDeleteBranchReachesPlanAndClean(t *testing.T) {
	calls := stubWorktree(t, map[string]string{"CleanPlan": safeCleanPlan, "Clean": `{"reports":[{"task":"a","snapshot":"S1"}]}`})
	if code, _, errText := runVerb(runClean, "a", "--delete-branch", "-y"); code != 0 {
		t.Fatalf("%d %q", code, errText)
	}
	if (*calls)[0].body["delete_branch"] != true || (*calls)[1].body["delete_branch"] != true {
		t.Fatalf("calls %+v", *calls)
	}
}

func TestContradictoryBranchFlagsAreBadUsage(t *testing.T) {
	stubWorktree(t, nil)
	for _, args := range [][]string{{"a", "--delete-branch", "--keep-branch"}, {"a", "--archive-only", "--delete-branch"}} {
		if code, _, _ := runVerb(runClean, args...); code != 2 {
			t.Errorf("%v: %d", args, code)
		}
		if code, _, _ := runVerb(runDown, args...); code != 2 {
			t.Errorf("down %v: %d", args, code)
		}
	}
}

func TestTheFirstRebuildableSetIsPrintedApartFromTheDocument(t *testing.T) {
	stubWorktree(t, map[string]string{
		"CleanPlan": `{"plans":[{"task":"a"}],"first_rebuildable":["node_modules","dist"]}`,
		"Clean":     `{"reports":[{"task":"a","snapshot":"S1"}]}`,
	})
	code, out, errText := runVerb(runClean, "a", "-y", "--json")
	if code != 0 || !strings.Contains(errText, "node_modules, dist") || strings.Contains(out, "treated as rebuildable") {
		t.Fatalf("%d %q %q", code, out, errText)
	}
}

// The commands that remove worktrees plan without a daemon, so the older data of an
// account can stop them. Each one says how to go on.
func TestOlderDataStopsACleanWithAWayOn(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("HERDSMAN_STATE_DIR", "")
	short, err := os.MkdirTemp("", "hs") // A socket has a short path.
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(short) })
	private := filepath.Join(short, "private")
	t.Setenv("HERDSMAN_PRIVATE_HOME", private)
	if err := os.MkdirAll(filepath.Join(private, "daemon"), 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(filepath.Join(private, "daemon", "account.db"), store.Writer, store.KindAccount)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(fmt.Sprintf("PRAGMA user_version = %d", store.Newest(store.KindAccount)-1)); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	calls := stubWorktree(t, nil)
	stub := worktreeCall
	worktreeCall = func(ctx context.Context, method string, request []byte) ([]byte, error) {
		_, _ = stub(ctx, method, request)
		return nil, fmt.Errorf("%w: %w", daemon.ErrAgentsUnread, store.ErrSchemaOlder)
	}
	for name, run := range map[string]func([]string, io.Reader, io.Writer, io.Writer) int{"clean": runClean, "down": runDown, "prune": runPrune} {
		*calls = nil
		args := []string{"a", "-y"}
		if name == "prune" {
			args = nil
		}
		code, _, errText := runVerb(run, args...)
		if code == 0 || !strings.Contains(errText, "from an earlier herdsman") || !strings.Contains(errText, "export") || !strings.Contains(errText, "The daemon is not running") {
			t.Errorf("%s: %d %q", name, code, errText)
		}
		for _, call := range *calls {
			if call.method == "Clean" {
				t.Errorf("%s went on", name)
			}
		}
	}
}

// A list says what it leaves out and how to go on, each command on a line of its
// own, also when nothing is left to do.
func TestASkippedTreeIsPrintedWithItsWayOn(t *testing.T) {
	withCleanTerminal(t, false)
	stubWorktree(t, map[string]string{"CleanPlan": `{"plans":[{"task":"a","branch":"feat/a","blocked":"the agent still runs\nEnd it with this command:\n  hc kill t1"}]}`})
	const next = "a: End it with this command:\n  hc kill t1\n"
	for name, c := range map[string]struct {
		run  func([]string, io.Reader, io.Writer, io.Writer) int
		args []string
		last string
	}{
		"clean": {runClean, []string{"--all", "-y"}, "nothing to clean\n"},
		"down":  {runDown, []string{"--all", "-y"}, "nothing to take down\n"},
		"prune": {runPrune, nil, "nothing to prune\n"},
	} {
		code, out, errText := runVerb(c.run, c.args...)
		if name == "prune" {
			out = strings.Replace(out, "a: skipped: the agent still runs\n", "skipped: the agent still runs\na: ", 1)
		}
		if code != 0 || !strings.Contains(out, "skipped: the agent still runs\n") || !strings.Contains(out, next) || !strings.HasSuffix(out, c.last) {
			t.Errorf("%s: %d %q %q", name, code, out, errText)
		}
	}
	code, out, errText := runVerb(runClean, "a", "-y")
	if strings.Count(out+errText, "the agent still runs") != 1 || !strings.Contains(out, "skipped") {
		t.Errorf("the reason is not there once: %q %q", out, errText)
	}
	if code != 1 || strings.Contains(out, "hc kill") || !strings.Contains(errText, "herdsman: a: the agent still runs\nEnd it with this command:\n  hc kill t1\n") {
		t.Errorf("one task: %d %q %q", code, out, errText)
	}
}

// Down can end before it asks. What it skips is said there as well, and once.
func TestDownThatEndsEarlySaysWhatItSkips(t *testing.T) {
	withCleanTerminal(t, false)
	const skipped = `{"task":"a","branch":"feat/a","blocked":"the agent still runs\nEnd it with this command:\n  hc kill t1"}`
	for name, c := range map[string]struct{ plans, teardown, says string }{
		"another tree needs force":   {skipped + `,{"task":"b","needs_force":true,"reason":"dirty"}`, stopPlan, "b: dirty; --force goes on"},
		"the plan of the stop fails": {skipped + `,{"task":"b"}`, "", "herdsman: "},
		"it goes on":                 {skipped + `,{"task":"b"}`, `{"plans":[{"task":"b","lines":[]}]}`, ""},
	} {
		answers := map[string]string{"CleanPlan": `{"plans":[` + c.plans + `]}`, "Clean": `{"reports":[{"task":"b","snapshot":"S1"}]}`}
		if c.teardown != "" {
			answers["TeardownPlan"] = c.teardown
		}
		stubWorktree(t, answers)
		code, out, errText := runVerb(runDown, "--all", "-y")
		if (code == 0) != (c.says == "") || !strings.Contains(errText, c.says) || strings.Count(out+errText, "the agent still runs") != 1 || strings.Count(out+errText, "dirty") > 1 || strings.Count(out, "a: End it with this command:\n  hc kill t1\n") != 1 {
			t.Errorf("%s: %d %q %q", name, code, out, errText)
		}
		if _, out, _ := runVerb(runDown, "--all", "-y", "--json"); strings.Contains(out, "skipped") {
			t.Errorf("%s: a table in the document: %q", name, out)
		}
	}
}
