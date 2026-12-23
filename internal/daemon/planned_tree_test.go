package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/ledger"
	"github.com/arafathusayn/herdsman/internal/ops"
	"github.com/arafathusayn/herdsman/internal/wtree"
)

// hook configures and approves hooks, by event.
func (f *cleanFixture) hook(commands map[string]string) {
	f.t.Helper()
	config, err := json.Marshal(map[string]any{"hooks": commands})
	if err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.root, "herdsman.config.json"), config, 0o600); err != nil {
		f.t.Fatal(err)
	}
	var templates []string
	for _, command := range commands {
		templates = append(templates, command)
	}
	approveHooks(f.t, f.svc, f.main, templates...)
}

// folder makes an empty folder below the fixture's root.
func (f *cleanFixture) folder(name string) string {
	f.t.Helper()
	path := filepath.Join(f.root, name)
	if err := os.MkdirAll(path, 0o755); err != nil {
		f.t.Fatal(err)
	}
	return path
}

func (f *cleanFixture) move(from, to string) {
	f.t.Helper()
	fixtureGit(f.t, f.main, "worktree", "move", from, to)
}

// swap is the shell command that puts a/foo where b/foo stands, once.
func (f *cleanFixture) swap(trees map[string]string) string {
	return fmt.Sprintf("if test -d '%[2]s'; then cd '%[1]s' && git worktree move '%[3]s' '%[3]s-saved' && git worktree move '%[2]s' '%[3]s'; fi", f.main, trees["a"], trees["b"])
}

// serve records a server of the task that runs in dir, and returns the world it
// runs in.
func (f *cleanFixture) serve(dir string) *ledgerWorld {
	f.t.Helper()
	world := setupLedger(f.t)
	useLedger(f.t, world.service)
	world.pids = []ledger.Process{{Pid: 5, Group: 5, Parent: 1, Start: ledgerStart, Command: "server"}}
	if _, err := f.svc.ResourceAdd(context.Background(), WorktreeResourceAddRequest{Dir: dir, Execution: "zz", Kind: ledger.KindProcess, ID: "5"}); err != nil {
		f.t.Fatal(err)
	}
	return world
}

func (f *cleanFixture) stopPlan(request WorktreeTeardownPlanRequest) ([]ledger.Plan, error) {
	request.Dir = f.main
	planned, err := f.svc.TeardownPlan(context.Background(), request)
	return planned.Plans, err
}

func (f *cleanFixture) stop(plans []ledger.Plan) []WorktreeTeardownReport {
	f.t.Helper()
	done, err := f.svc.Teardown(context.Background(), WorktreeTeardownRequest{Dir: f.main, Plans: plans})
	if err != nil {
		f.t.Fatal(err)
	}
	return done.Reports
}

// The record of a tree that git moved is that tree's, and not that of another
// one that carries the name.
func TestARecordFollowsOnlyItsOwnMovedTree(t *testing.T) {
	f, trees := namesakes(t, "b")
	world := f.serve(trees["b"])
	moved := filepath.Join(f.folder("c"), "foo")
	f.move(trees["b"], moved)

	if plans, err := f.stopPlan(WorktreeTeardownPlanRequest{Selector: trees["a"]}); err == nil {
		t.Fatalf("a/foo was given the ledger of b/foo: %+v", plans)
	}
	plans, err := f.stopPlan(WorktreeTeardownPlanRequest{Selector: moved})
	if err != nil || len(plans) != 1 || len(plans[0].Lines) != 1 || plans[0].Worktree != moved {
		t.Fatalf("%+v %v", plans, err)
	}
	plans, err = f.stopPlan(WorktreeTeardownPlanRequest{All: true})
	if err != nil || len(plans) != 1 || plans[0].Worktree != moved {
		t.Fatalf("%+v %v", plans, err)
	}
	if reports := f.stop(plans); reports[0].Error != "" || len(world.calls) == 0 {
		t.Fatalf("%+v %v", reports, world.calls)
	}
	world.pids = nil
	cleaned := f.plan(WorktreeCleanPlanRequest{All: true}).Plans
	if len(cleaned) != 1 || cleaned[0].Path != moved {
		t.Fatalf("%+v", cleaned)
	}
	if reports := f.cleanPlanned(cleaned); reports[0].Error != "" || stands(t, moved) || !stands(t, trees["a"]) {
		t.Fatalf("%+v", reports)
	}
}

// A record whose tree cannot be told is nobody's.
func TestARecordWhoseTreeCannotBeToldIsRefused(t *testing.T) {
	for name, change := range map[string]func(*testing.T, *cleanFixture, map[string]string) []string{
		"the tree was removed": func(t *testing.T, f *cleanFixture, trees map[string]string) []string {
			fixtureGit(t, f.main, "worktree", "remove", trees["b"])
			return []string{trees["a"]}
		},
		"a new tree took its path": func(t *testing.T, f *cleanFixture, trees map[string]string) []string {
			moved := filepath.Join(f.folder("c"), "foo")
			f.move(trees["b"], moved)
			fixtureGit(t, f.main, "worktree", "add", "-q", "-b", "newer", trees["b"])
			return []string{trees["a"], trees["b"], moved}
		},
		"two trees have its name and branch": func(t *testing.T, f *cleanFixture, trees map[string]string) []string {
			moved, twin := filepath.Join(f.folder("c"), "foo"), filepath.Join(f.folder("d"), "foo")
			f.move(trees["b"], moved)
			fixtureGit(t, f.main, "worktree", "add", "-q", "--force", twin, "b/foo")
			return []string{trees["a"], moved, twin}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f, trees := namesakes(t, "b")
			f.serve(trees["b"])
			for _, path := range change(t, f, trees) {
				if plans, err := f.stopPlan(WorktreeTeardownPlanRequest{Selector: path}); err == nil || !strings.Contains(err.Error(), trees["b"]) {
					t.Errorf("%s: %+v %v", path, plans, err)
				}
				if _, err := f.svc.LedgerHealth(context.Background(), WorktreeLedgerHealthRequest{Dir: path}); err == nil {
					t.Errorf("%s: its health was answered with another tree's records", path)
				}
				if _, err := f.svc.ResourceAdd(context.Background(), WorktreeResourceAddRequest{Dir: path, Execution: "zz", Kind: ledger.KindPort, ID: "5"}); err == nil {
					t.Errorf("%s: a resource was recorded for another tree", path)
				}
			}
			if plans, err := f.stopPlan(WorktreeTeardownPlanRequest{All: true}); err != nil || len(plans) != 0 {
				t.Errorf("%+v %v", plans, err)
			}
			if plans := f.plan(WorktreeCleanPlanRequest{All: true}).Plans; len(plans) != 0 {
				t.Errorf("%+v", plans)
			}
		})
	}
}

// Freeing one tree takes time and runs hooks, so the next is looked up again.
func TestEachTreeOfAPassIsLookedUpWhenItsTurnComes(t *testing.T) {
	f, trees := namesakes(t, "b")
	first, _ := f.addTask("first", true, time.Now())
	early := filepath.Join(f.folder("00"), "first")
	f.move(first, early)
	f.record("first", "feat/first", early)
	f.hook(map[string]string{"pre-clean": f.swap(trees)})
	plans := f.plan(WorktreeCleanPlanRequest{All: true}).Plans
	if len(plans) != 2 || plans[0].Task != "first" {
		t.Fatalf("%+v", plans)
	}
	reports := f.cleanPlanned(plans)
	if reports[0].Error != "" || !strings.Contains(reports[1].Error, "no longer") || reports[1].Snapshot != "" {
		t.Fatalf("%+v", reports)
	}
	if !stands(t, trees["b"]+"-saved") || !stands(t, trees["b"]) {
		t.Fatal("a tree nobody planned to free is gone")
	}
}

func TestCleanLooksAgainAfterItsHooks(t *testing.T) {
	for name, test := range map[string]struct {
		hook func(*cleanFixture, map[string]string) string
		want string
	}{
		"another tree at the path": {func(f *cleanFixture, trees map[string]string) string { return f.swap(trees) }, "after pre-clean"},
		"the tree was locked": {func(f *cleanFixture, trees map[string]string) string {
			return fmt.Sprintf("git -C '%s' worktree lock --reason held '%s'", f.main, trees["b"])
		}, "locked"},
		"another branch": {func(*cleanFixture, map[string]string) string { return "git switch -q -c elsewhere" }, "no longer"},
	} {
		t.Run(name, func(t *testing.T) {
			f, trees := namesakes(t, "b")
			f.hook(map[string]string{"pre-clean": test.hook(f, trees)})
			plans := f.plan(WorktreeCleanPlanRequest{Selector: trees["b"]}).Plans
			if reports := f.cleanPlanned(plans); !strings.Contains(reports[0].Error, test.want) {
				t.Errorf("%+v", reports)
			}
			if !stands(t, trees["b"]) || !strings.Contains(f.branches(), "b/foo") {
				t.Fatal("the tree or its branch is gone")
			}
		})
	}
}

// Git's own record of a worktree tells it from another one that has the same
// task, branch, path and commit by now.
func TestCleanTellsTreesApartThatLookTheSame(t *testing.T) {
	for name, replace := range map[string]func(*testing.T, *cleanFixture, map[string]string){
		"the other tree took its place": func(t *testing.T, f *cleanFixture, trees map[string]string) {
			f.move(trees["b"], trees["b"]+"-saved")
			fixtureGit(t, trees["b"]+"-saved", "switch", "-q", "--detach")
			fixtureGit(t, trees["a"], "switch", "-q", "b/foo")
			f.move(trees["a"], trees["b"])
		},
		"it was made again under the same name": func(t *testing.T, f *cleanFixture, trees map[string]string) {
			fixtureGit(t, f.main, "worktree", "remove", trees["b"])
			fixtureGit(t, f.main, "worktree", "add", "-q", trees["b"], "b/foo")
		},
	} {
		t.Run(name, func(t *testing.T) {
			f, trees := namesakes(t, "b")
			plans := f.plan(WorktreeCleanPlanRequest{Selector: trees["b"]}).Plans
			replace(t, f, trees)
			if reports := f.cleanPlanned(plans); !strings.Contains(reports[0].Error, "no longer") || reports[0].Snapshot != "" {
				t.Errorf("%+v", reports)
			}
			if !stands(t, trees["b"]) {
				t.Fatal("another worktree was freed")
			}
		})
	}
}

// putInPlace is every way in which another worktree comes to answer at the
// planned path.
var putInPlace = map[string]func(*testing.T, *cleanFixture, map[string]string){
	"the other tree was moved there": func(_ *testing.T, f *cleanFixture, trees map[string]string) {
		f.move(trees["b"], trees["b"]+"-saved")
		f.move(trees["a"], trees["b"])
	},
	"the path leads to the other tree": func(t *testing.T, f *cleanFixture, trees map[string]string) {
		f.move(trees["b"], trees["b"]+"-saved")
		if err := os.Symlink(trees["a"], trees["b"]); err != nil {
			t.Fatal(err)
		}
	},
	"the other folder was put there by hand": func(t *testing.T, _ *cleanFixture, trees map[string]string) {
		if err := os.Rename(trees["b"], trees["b"]+"-saved"); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(trees["a"], trees["b"]); err != nil {
			t.Fatal(err)
		}
	},
}

func TestTeardownHooksDoNotRunInATreeThatTookThePlace(t *testing.T) {
	for name, replace := range putInPlace {
		t.Run(name, func(t *testing.T) {
			f, trees := hookedNamesakes(t, "b")
			plans, err := f.stopPlan(WorktreeTeardownPlanRequest{Selector: trees["b"]})
			if err != nil || len(plans) != 1 {
				t.Fatalf("%+v %v", plans, err)
			}
			replace(t, f, trees)
			if reports := f.stop(plans); reports[0].Error == "" {
				t.Errorf("%+v", reports)
			}
			if stands(t, filepath.Join(trees["b"], "before")) {
				t.Fatal("a hook ran in another tree")
			}
		})
	}
	t.Run("a hook moved it", func(t *testing.T) {
		f, trees := namesakes(t, "b")
		f.hook(map[string]string{"pre-teardown": f.swap(trees), "post-teardown": "touch after"})
		plans, err := f.stopPlan(WorktreeTeardownPlanRequest{Selector: trees["b"]})
		if err != nil {
			t.Fatal(err)
		}
		if reports := f.stop(plans); !strings.Contains(reports[0].Error, "no longer") {
			t.Errorf("%+v", reports)
		}
		// The hook runs on its own once it was started, so its folder tells
		// sooner than its file.
		if stands(t, filepath.Join(f.main, ".git", wtree.StateFolder, "logs", "foo", "post-teardown")) {
			t.Fatal("the last hook ran for another tree")
		}
	})
}

// What was approved to stop is stopped even when its folder is gone, and what a
// tree in its place runs is left alone.
func TestAnApprovedStopFinishesWithoutItsTree(t *testing.T) {
	changes := map[string]func(*testing.T, *cleanFixture, map[string]string){
		"the tree was removed": func(t *testing.T, f *cleanFixture, trees map[string]string) {
			fixtureGit(t, f.main, "worktree", "remove", trees["b"])
		},
	}
	for name, change := range putInPlace {
		changes[name] = change
	}
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			f, trees := namesakes(t, "b")
			world := f.serve(trees["b"])
			plans, err := f.stopPlan(WorktreeTeardownPlanRequest{Selector: trees["b"]})
			if err != nil || len(plans) != 1 || len(plans[0].Lines) != 1 {
				t.Fatalf("%+v %v", plans, err)
			}
			bench := journalFor(t, f.svc)
			// The caller stands in the tree, as one does who takes it down.
			bench.crash(t, f.svc, "step:0:intended", WorktreeTeardownRequest{Dir: trees["b"], Plans: plans})
			change(t, f, trees)

			world.pids = append(world.pids, ledger.Process{Pid: 6, Group: 6, Parent: 1, Start: ledgerStart, Command: "other server"})
			read := world.service.Read
			world.service.Read = func(ctx context.Context, base ledger.Snapshot) (ledger.Snapshot, error) {
				base.Cwds = []ledger.CwdEntry{{Pid: 6, Path: resolved(trees["a"])}, {Pid: 6, Path: resolved(trees["b"])}}
				return read(ctx, base)
			}
			engine := bench.restart(f.svc)
			if err := engine.Recover(context.Background()); err != nil {
				t.Fatal(err)
			}
			if op := oneOperation(t, engine); op.State != ops.OpDone {
				t.Errorf("%s: %s", op.State, op.Reason)
			}
			if len(world.calls) == 0 {
				t.Error("the approved process was not stopped")
			}
			for _, pid := range world.calls {
				if pid != 5 && pid != -5 {
					t.Errorf("%d was signalled", pid)
				}
			}
		})
	}
}

// A plan from before plans carried an identity can still stop what it lists,
// because each line proves itself. It does not show which tree it was made for,
// so nothing runs in that tree and nothing of it is removed.
func TestAPlanWithoutAnIdentityOnlyStops(t *testing.T) {
	ctx := context.Background()
	f, trees := namesakes(t, "b")
	cleaned := f.plan(WorktreeCleanPlanRequest{Selector: trees["b"]}).Plans
	cleaned[0].Identity = nil
	if reports := f.cleanPlanned(cleaned); !strings.Contains(reports[0].Error, "plan it again") || reports[0].Snapshot != "" || !stands(t, trees["b"]) {
		t.Fatalf("%+v", reports)
	}

	world := f.serve(trees["b"])
	plans, err := f.stopPlan(WorktreeTeardownPlanRequest{Selector: trees["b"]})
	if err != nil {
		t.Fatal(err)
	}
	plans[0].Identity = nil
	f.hook(map[string]string{"pre-teardown": "touch before", "post-teardown": "touch after"})
	if reports := f.stop(plans); !strings.Contains(reports[0].Error, "plan it again") || len(world.calls) != 0 {
		t.Fatalf("%+v %v", reports, world.calls)
	}

	// What an earlier version left in the journal, with another tree in place.
	putInPlace["the other tree was moved there"](t, f, trees)
	spec, err := json.Marshal(teardownStep{Dir: f.main, Plan: plans[0]})
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		effect string
		want   ops.OpState
	}{{effectTeardownBefore, ops.OpFailed}, {effectTeardownStop, ops.OpDone}, {effectTeardownAfter, ops.OpFailed}} {
		op, err := f.svc.engine.Submit(ctx, ops.Spec{Kind: "teardown", Plan: step.effect, Steps: []ops.StepSpec{{Name: step.effect, Effect: step.effect, Key: "step", Spec: string(spec), Retry: ops.RetryNever}}})
		if err != nil {
			t.Fatal(err)
		}
		if op, err = f.svc.engine.DriveWaiting(ctx, op.ID); err != nil || op.State != step.want {
			t.Errorf("%s: %+v %v", step.effect, op, err)
		}
	}
	if len(world.calls) == 0 {
		t.Error("the approved process was not stopped")
	}
	for _, name := range []string{trees["b"] + "/before", filepath.Join(f.main, ".git", wtree.StateFolder, "logs", "foo", "post-teardown")} {
		if stands(t, name) {
			t.Errorf("a hook left %s", name)
		}
	}
	plans[0].Lines = nil
	f.hook(map[string]string{})
	if reports := f.stop(plans); reports[0].Error != "" {
		t.Errorf("a plan with no hooks to run was refused: %+v", reports)
	}
}

// A restored tree does not take the record of another one that was moved.
func TestARestoredTreeDoesNotTakeAMovedTreesRecord(t *testing.T) {
	ctx := context.Background()
	f, trees := namesakes(t, "b")
	reports := f.cleanPlanned(f.plan(WorktreeCleanPlanRequest{Selector: trees["b"]}).Plans)
	if reports[0].Error != "" {
		t.Fatalf("%+v", reports)
	}
	f.record("foo", "a/foo", trees["a"])
	moved := filepath.Join(f.folder("c"), "foo")
	f.move(trees["a"], moved)
	recovery, closeStore, err := f.svc.recovery()
	if err != nil {
		t.Fatal(err)
	}
	defer closeStore()
	restored, err := recovery.Undo(ctx, ops.UndoRequest{Snapshot: reports[0].Snapshot})
	if err != nil || restored.Target != trees["b"] {
		t.Fatalf("%+v %v", restored, err)
	}
	if err := RecordRestoredTree(ctx, recovery, reports[0].Snapshot, restored.Target); err != nil {
		t.Fatal(err)
	}
	if plans := f.plan(WorktreeCleanPlanRequest{All: true}).Plans; len(plans) != 1 || plans[0].Path != moved {
		t.Fatalf("%+v", plans)
	}
}
