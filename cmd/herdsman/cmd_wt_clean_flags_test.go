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
	private := filepath.Join(t.TempDir(), "private")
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
