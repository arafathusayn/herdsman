package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/gitrefs"
	"github.com/arafathusayn/herdsman/internal/ledger"
	"github.com/arafathusayn/herdsman/internal/ops"
	"github.com/arafathusayn/herdsman/internal/wtree"
)

// namesakes makes two landed worktrees whose folders have one name, a/foo and
// b/foo, and records the chosen one as the task "foo".
func namesakes(t *testing.T, recorded string) (*cleanFixture, map[string]string) {
	t.Helper()
	f := newCleanFixture(t, "[]")
	trees := map[string]string{}
	for _, folder := range []string{"a", "b"} {
		tree := filepath.Join(f.root, folder, "foo")
		fixtureGit(t, f.main, "worktree", "add", "-q", "-b", folder+"/foo", tree)
		trees[folder] = tree
	}
	f.record("foo", recorded+"/foo", trees[recorded])
	useLedger(t, setupLedger(t).service)
	journalFor(t, f.svc)
	return f, trees
}

// record records the tree at path for a task, as its making does.
func (f *cleanFixture) record(task, branch, path string) {
	f.t.Helper()
	identity, err := gitrefs.IdentityAt(filepath.Join(f.main, ".git"), path)
	if err != nil {
		f.t.Fatal(err)
	}
	f.put(wtree.Worktree{Task: task, Branch: branch, Path: path, Tree: identity})
}

// recordEarlier records a tree as versions did that kept only its path and
// branch.
func (f *cleanFixture) recordEarlier(task, branch, path string) {
	f.t.Helper()
	f.put(wtree.Worktree{Task: task, Branch: branch, Path: path})
}

func (f *cleanFixture) put(record wtree.Worktree) {
	f.t.Helper()
	state, err := wtree.OpenState(filepath.Join(f.main, ".git"))
	if err != nil {
		f.t.Fatal(err)
	}
	defer state.Close()
	if err := state.PutWorktree(context.Background(), record); err != nil {
		f.t.Fatal(err)
	}
}

// recorded reads the record of a task.
func (f *cleanFixture) recorded(task string) wtree.Worktree {
	f.t.Helper()
	state, err := wtree.OpenState(filepath.Join(f.main, ".git"))
	if err != nil {
		f.t.Fatal(err)
	}
	defer state.Close()
	records, err := state.Worktrees(context.Background())
	if err != nil {
		f.t.Fatal(err)
	}
	for _, record := range records {
		if record.Task == task {
			return record
		}
	}
	f.t.Fatalf("no record of %s in %+v", task, records)
	return wtree.Worktree{}
}

func (f *cleanFixture) branches() string {
	return fixtureGit(f.t, f.main, "branch", "--format=%(refname:short)")
}

// cleanPlanned hands a plan's own words back to Clean, as the command does.
func (f *cleanFixture) cleanPlanned(plans []WorktreeCleanPlan) []WorktreeCleanReport {
	f.t.Helper()
	names := []string{}
	for _, plan := range plans {
		names = append(names, plan.Task)
	}
	request, err := json.Marshal(map[string]any{"dir": f.main, "tasks": names, "trees": plans, "pull_request_heads": map[string]string{}})
	if err != nil {
		f.t.Fatal(err)
	}
	raw, err := f.svc.Call(context.Background(), "Clean", request)
	if err != nil {
		f.t.Fatal(err)
	}
	var resp WorktreeCleanResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		f.t.Fatal(err)
	}
	return resp.Reports
}

func stands(t *testing.T, path string) bool {
	t.Helper()
	_, err := os.Lstat(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return err == nil
}

func namesBoth(err error, trees map[string]string) bool {
	return err != nil && strings.Contains(err.Error(), trees["a"]) && strings.Contains(err.Error(), trees["b"])
}

func other(folder string) string { return map[string]string{"a": "b", "b": "a"}[folder] }

func TestCleanFreesThePlannedOneOfTwoTreesWithOneName(t *testing.T) {
	for _, folder := range []string{"a", "b"} {
		t.Run(folder, func(t *testing.T) {
			f, trees := namesakes(t, folder)
			plans := f.plan(WorktreeCleanPlanRequest{Selector: trees[folder]}).Plans
			if len(plans) != 1 || plans[0].Path != trees[folder] {
				t.Fatalf("%+v", plans)
			}
			if reports := f.cleanPlanned(plans); len(reports) != 1 || reports[0].Error != "" || !reports[0].BranchDeleted {
				t.Fatalf("%+v", reports)
			}
			if stands(t, trees[folder]) || !stands(t, trees[other(folder)]) {
				t.Fatal("the other tree was freed")
			}
			if left := f.branches(); strings.Contains(left, folder+"/foo") || !strings.Contains(left, other(folder)+"/foo") {
				t.Fatalf("branches %q", left)
			}
		})
	}
}

func TestABulkCleanPlansOnlyTheRecordedOneOfTwoTreesWithOneName(t *testing.T) {
	for _, folder := range []string{"a", "b"} {
		f, trees := namesakes(t, folder)
		for _, request := range []WorktreeCleanPlanRequest{{All: true}, {Merged: true, MinAgeSeconds: 0}} {
			if plans := f.plan(request).Plans; len(plans) != 1 || plans[0].Path != trees[folder] {
				t.Fatalf("%s: %+v", folder, plans)
			}
		}
		planned, err := f.svc.TeardownPlan(context.Background(), WorktreeTeardownPlanRequest{Dir: f.main, All: true})
		if err != nil || len(planned.Plans) != 1 || planned.Plans[0].Worktree != trees[folder] {
			t.Fatalf("%s: %+v %v", folder, planned, err)
		}
	}
}

func TestANameTwoTreesShareIsRefusedWithBothPaths(t *testing.T) {
	ctx := context.Background()
	for _, folder := range []string{"a", "b"} {
		f, trees := namesakes(t, folder)
		for verb, ask := range map[string]func() error{
			"clean plan": func() error {
				_, err := f.svc.CleanPlan(ctx, WorktreeCleanPlanRequest{Dir: f.main, Selector: "foo"})
				return err
			},
			"teardown plan": func() error {
				_, err := f.svc.TeardownPlan(ctx, WorktreeTeardownPlanRequest{Dir: f.main, Selector: "foo"})
				return err
			},
			"go":   func() error { _, err := f.svc.Go(ctx, WorktreeGoRequest{Dir: f.main, Selector: "foo"}); return err },
			"diff": func() error { _, err := f.svc.Diff(ctx, WorktreeDiffRequest{Dir: f.main, Selector: "foo"}); return err },
			"hook": func() error {
				_, err := f.svc.Hook(ctx, WorktreeHookRequest{Dir: f.main, From: "foo", DryRun: true})
				return err
			},
			"resource add": func() error {
				_, err := f.svc.ResourceAdd(ctx, WorktreeResourceAddRequest{Dir: f.main, Task: "foo", Execution: "zz", Kind: ledger.KindPort, ID: "5"})
				return err
			},
		} {
			if err := ask(); !namesBoth(err, trees) {
				t.Errorf("%s: %v", verb, err)
			}
		}
		if !stands(t, trees["a"]) || !stands(t, trees["b"]) {
			t.Fatal("a tree was freed")
		}
	}
}

// A command line of an earlier version sends the names of tasks alone. They do
// not say which tree was looked at, even when only one has the name now.
func TestWhatNamesOnlyATaskIsRefused(t *testing.T) {
	ctx := context.Background()
	f, trees := namesakes(t, "a")
	fixtureGit(t, f.main, "worktree", "remove", trees["b"])
	f.hook(map[string]string{"pre-clean": "touch before", "pre-teardown": "touch before"})
	const want = "upgrade the herdsman command line and plan again"
	if cleaned, err := f.svc.Clean(ctx, WorktreeCleanRequest{Dir: f.main, Tasks: []string{"foo"}, Force: true}); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("clean: %+v %v", cleaned, err)
	}
	for name, plan := range map[string]ledger.Plan{"no path": {Task: "foo"}, "no path, but a record": {Task: "foo", Recorded: trees["a"]}} {
		if reports := f.stop([]ledger.Plan{plan}); !strings.Contains(reports[0].Error, want) {
			t.Errorf("teardown, %s: %+v", name, reports)
		}
	}
	if !stands(t, trees["a"]) || stands(t, filepath.Join(trees["a"], "before")) || !strings.Contains(f.branches(), "a/foo") {
		t.Fatal("the tree was acted on")
	}
}

// The records of "foo" are the recorded tree's. Its namesake has none, so what
// runs there is not known and nothing may be said or written for it.
func TestATreeIsNotAnsweredForWithItsNamesakesRecords(t *testing.T) {
	ctx := context.Background()
	f, trees := namesakes(t, "a")
	for verb, ask := range map[string]func() error{
		"clean plan": func() error {
			_, err := f.svc.CleanPlan(ctx, WorktreeCleanPlanRequest{Dir: f.main, Selector: trees["b"]})
			return err
		},
		"teardown plan": func() error {
			_, err := f.svc.TeardownPlan(ctx, WorktreeTeardownPlanRequest{Dir: trees["b"]})
			return err
		},
		"health": func() error {
			_, err := f.svc.LedgerHealth(ctx, WorktreeLedgerHealthRequest{Dir: trees["b"]})
			return err
		},
		"resource add": func() error {
			_, err := f.svc.ResourceAdd(ctx, WorktreeResourceAddRequest{Dir: trees["b"], Execution: "zz", Kind: ledger.KindPort, ID: "5"})
			return err
		},
	} {
		if err := ask(); !namesBoth(err, trees) {
			t.Errorf("%s: %v", verb, err)
		}
	}
	if _, err := f.svc.ResourceAdd(ctx, WorktreeResourceAddRequest{Dir: trees["a"], Execution: "zz", Kind: ledger.KindPort, ID: "5"}); err != nil {
		t.Fatal(err)
	}
	listed, err := f.svc.List(ctx, WorktreeListRequest{Dir: f.main, Full: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range listed.Rows {
		if want := map[string]int{trees["a"]: 1}[row.Path]; row.PortsHeld != want {
			t.Errorf("%s holds %d ports, want %d", row.Path, row.PortsHeld, want)
		}
	}
}

// A tree that was moved leaves its record at a path where nothing stands. Its
// task is refused by name until the tree is back there.
func TestAMovedTreeIsRefusedByName(t *testing.T) {
	f := newCleanFixture(t, "[]")
	// A record is made after its tree, and counts whole seconds.
	tree, _ := f.addTask("foo", true, time.Now().Add(time.Minute))
	moved := filepath.Join(f.root, "moved", "foo")
	if err := os.Mkdir(filepath.Dir(moved), 0o755); err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, f.main, "worktree", "move", tree, moved)
	if plan, err := f.svc.CleanPlan(t.Context(), WorktreeCleanPlanRequest{Dir: f.main, Selector: "foo"}); err == nil {
		t.Fatalf("%+v", plan)
	}
	if planned, err := f.svc.TeardownPlan(t.Context(), WorktreeTeardownPlanRequest{Dir: f.main, Selector: "foo"}); err == nil {
		t.Fatalf("%+v", planned)
	}
	fixtureGit(t, f.main, "worktree", "move", moved, tree)
	if reports := f.cleanPlanned(f.plan(WorktreeCleanPlanRequest{Selector: "foo"}).Plans); reports[0].Error != "" || stands(t, tree) {
		t.Fatalf("%+v", reports)
	}
}

func TestCleanRefusesATreeThatIsNoLongerTheOnePlanned(t *testing.T) {
	for name, change := range map[string]func(*testing.T, *cleanFixture, string){
		"a new commit": func(t *testing.T, _ *cleanFixture, tree string) {
			fixtureGit(t, tree, "commit", "-q", "--allow-empty", "-m", "more")
		},
		"another branch": func(t *testing.T, _ *cleanFixture, tree string) {
			fixtureGit(t, tree, "switch", "-q", "-c", "elsewhere")
		},
		"another tree at the path": func(t *testing.T, f *cleanFixture, tree string) {
			fixtureGit(t, f.main, "worktree", "move", tree, tree+"-old")
			fixtureGit(t, f.main, "worktree", "add", "-q", "-b", "newer", tree)
		},
		"no tree at the path": func(t *testing.T, f *cleanFixture, tree string) {
			fixtureGit(t, f.main, "worktree", "move", tree, tree+"-old")
		},
	} {
		t.Run(name, func(t *testing.T) {
			f, trees := namesakes(t, "b")
			plans := f.plan(WorktreeCleanPlanRequest{Selector: trees["b"]}).Plans
			change(t, f, trees["b"])
			reports := f.cleanPlanned(plans)
			if len(reports) != 1 || !strings.Contains(reports[0].Error, "no longer") || !strings.Contains(reports[0].Error, trees["b"]) || reports[0].Snapshot != "" {
				t.Fatalf("%+v", reports)
			}
			if !stands(t, trees["a"]) || !strings.Contains(f.branches(), "b/foo") {
				t.Fatal("something was freed")
			}
		})
	}
	f, _ := namesakes(t, "b")
	if reports := f.cleanPlanned([]WorktreeCleanPlan{{Task: "foo"}}); reports[0].Error == "" {
		t.Fatalf("a plan with no path was acted on: %+v", reports)
	}
}

// hookedNamesakes is namesakes with teardown hooks that leave a file behind in
// the tree they ran for.
func hookedNamesakes(t *testing.T, recorded string) (*cleanFixture, map[string]string) {
	t.Helper()
	f, trees := namesakes(t, recorded)
	const before, after = "touch before", "touch after"
	config := `{"hooks":{"pre-teardown":"` + before + `","post-teardown":"` + after + `"}}`
	if err := os.WriteFile(filepath.Join(f.root, "herdsman.config.json"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	approveHooks(t, f.svc, f.main, before, after)
	return f, trees
}

func TestTeardownActsOnThePlannedOneOfTwoTreesWithOneName(t *testing.T) {
	ctx := context.Background()
	for _, folder := range []string{"a", "b"} {
		t.Run(folder, func(t *testing.T) {
			f, trees := hookedNamesakes(t, folder)
			planned, err := f.svc.TeardownPlan(ctx, WorktreeTeardownPlanRequest{Dir: f.main, Selector: trees[folder]})
			if err != nil || len(planned.Plans) != 1 || planned.Plans[0].Worktree != trees[folder] {
				t.Fatalf("%+v %v", planned, err)
			}
			done, err := f.svc.Teardown(ctx, WorktreeTeardownRequest{Dir: f.main, Plans: planned.Plans})
			if err != nil || done.Reports[0].Error != "" {
				t.Fatalf("%+v %v", done, err)
			}
			// The last hook runs on its own, and writes its result when it is done.
			results := filepath.Join(f.main, ".git", wtree.StateFolder, "logs", "foo", "post-teardown", "*", "result.json")
			eventually(t, func() bool {
				found, err := filepath.Glob(results)
				return err == nil && len(found) == 1
			})
			for _, hook := range []string{"before", "after"} {
				if !stands(t, filepath.Join(trees[folder], hook)) || stands(t, filepath.Join(trees[other(folder)], hook)) {
					t.Fatal("the hooks ran in the other tree")
				}
			}
		})
	}
}

func TestTeardownRefusesATreeThatIsNoLongerTheOnePlanned(t *testing.T) {
	ctx := context.Background()
	for name, change := range map[string]func(*testing.T, *cleanFixture, map[string]string){
		"the name was given to the other tree": func(_ *testing.T, f *cleanFixture, trees map[string]string) {
			f.record("foo", "a/foo", trees["a"])
		},
		"no tree at the path": func(t *testing.T, f *cleanFixture, trees map[string]string) {
			fixtureGit(t, f.main, "worktree", "move", trees["b"], trees["b"]+"-old")
		},
		"another task at the path": func(t *testing.T, f *cleanFixture, trees map[string]string) {
			state, err := wtree.OpenState(filepath.Join(f.main, ".git"))
			if err != nil {
				t.Fatal(err)
			}
			defer state.Close()
			if err := state.DeleteWorktree(ctx, "foo"); err != nil {
				t.Fatal(err)
			}
			f.record("bar", "b/foo", trees["b"])
		},
	} {
		t.Run(name, func(t *testing.T) {
			f, trees := hookedNamesakes(t, "b")
			planned, err := f.svc.TeardownPlan(ctx, WorktreeTeardownPlanRequest{Dir: f.main, Selector: trees["b"]})
			if err != nil {
				t.Fatal(err)
			}
			change(t, f, trees)
			done, err := f.svc.Teardown(ctx, WorktreeTeardownRequest{Dir: f.main, Plans: planned.Plans})
			if err != nil || done.Reports[0].Error == "" || !strings.Contains(done.Reports[0].Error, trees["b"]) {
				t.Fatalf("%+v %v", done, err)
			}
			for _, tree := range []string{trees["a"], trees["b"], trees["b"] + "-old"} {
				if stands(t, filepath.Join(tree, "before")) {
					t.Fatalf("a hook ran in %s", tree)
				}
			}
		})
	}
}

// Here b/foo was moved away by hand and a link to a/foo left in its place. Git
// still lists b/foo at its old path, so that two listed paths lead to one folder,
// and only the tree listed at the folder itself may be taken for it.
func TestAPlannedTreeIsNotOneWhosePathLeadsIntoIt(t *testing.T) {
	ctx := context.Background()
	f, trees := hookedNamesakes(t, "b")
	planned := f.plan(WorktreeCleanPlanRequest{Selector: trees["b"]}).Plans
	if err := os.Rename(trees["b"], trees["b"]+"-moved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(trees["a"], trees["b"]); err != nil {
		t.Fatal(err)
	}
	untouched := func(step string) {
		t.Helper()
		if !stands(t, trees["a"]) || !stands(t, trees["b"]+"-moved") || stands(t, filepath.Join(trees["a"], "before")) || !strings.Contains(f.branches(), "a/foo") || !strings.Contains(f.branches(), "b/foo") {
			t.Fatalf("%s touched a tree", step)
		}
	}
	if reports := f.cleanPlanned(planned); !strings.Contains(reports[0].Error, "no longer") {
		t.Fatalf("%+v", reports)
	}
	untouched("clean")
	for _, path := range []string{trees["a"], trees["b"]} {
		done, err := f.svc.Teardown(ctx, WorktreeTeardownRequest{Dir: f.main, Plans: []ledger.Plan{{Task: "foo", Worktree: path}}})
		if err != nil || !strings.Contains(done.Reports[0].Error, "recorded for the worktree "+trees["b"]) {
			t.Fatalf("%+v %v", done, err)
		}
		untouched("teardown of " + path)
	}
	if plans := f.plan(WorktreeCleanPlanRequest{All: true}).Plans; len(plans) != 1 || !strings.Contains(plans[0].Blocked, "leads to the worktree "+trees["a"]) {
		t.Fatalf("%+v", plans)
	}
	// A plan of the tree that the link leads to is about that tree.
	f.record("foo", "a/foo", trees["a"])
	plans := f.plan(WorktreeCleanPlanRequest{Selector: trees["b"]}).Plans
	if len(plans) != 1 || plans[0].Path != trees["a"] {
		t.Fatalf("%+v", plans)
	}
	if reports := f.cleanPlanned(plans); reports[0].Error != "" || stands(t, trees["a"]) || !stands(t, trees["b"]+"-moved") || !strings.Contains(f.branches(), "b/foo") {
		t.Fatalf("%+v", reports)
	}
}

// A stop cut off by a crash is judged by what still runs in its own tree. When
// the name has gone to another tree, that one's silence proves nothing.
func TestRecoveryDoesNotJudgeAStopByTheOtherTree(t *testing.T) {
	ctx := context.Background()
	f, trees := namesakes(t, "b")
	planned, err := f.svc.TeardownPlan(ctx, WorktreeTeardownPlanRequest{Dir: f.main, Selector: trees["b"]})
	if err != nil {
		t.Fatal(err)
	}
	bench := journalFor(t, f.svc)
	bench.crash(t, f.svc, "step:0:intended", WorktreeTeardownRequest{Dir: f.main, Plans: planned.Plans})
	f.record("foo", "a/foo", trees["a"])
	engine := bench.restart(f.svc)
	if err := engine.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	if op := oneOperation(t, engine); op.State == ops.OpDone {
		t.Fatalf("%+v", op)
	}
}

// A snapshot is restored to its own tree's place, and a name that another tree
// was given since stays that tree's.
func TestARestoredTreeDoesNotTakeItsNamesakesRecord(t *testing.T) {
	ctx := context.Background()
	f, trees := namesakes(t, "b")
	reports := f.cleanPlanned(f.plan(WorktreeCleanPlanRequest{Selector: trees["b"]}).Plans)
	if reports[0].Error != "" {
		t.Fatalf("%+v", reports)
	}
	f.record("foo", "a/foo", trees["a"])
	recovery, closeStore, err := f.svc.recovery()
	if err != nil {
		t.Fatal(err)
	}
	defer closeStore()
	restored, err := recovery.Undo(ctx, ops.UndoRequest{Snapshot: reports[0].Snapshot})
	if err != nil || restored.Target != trees["b"] || !stands(t, trees["a"]) {
		t.Fatalf("%+v %v", restored, err)
	}
	if err := RecordRestoredTree(ctx, recovery, reports[0].Snapshot, restored); err != nil {
		t.Fatal(err)
	}
	if plans := f.plan(WorktreeCleanPlanRequest{All: true}).Plans; len(plans) != 1 || plans[0].Path != trees["a"] {
		t.Fatalf("%+v", plans)
	}
}

func TestThePreviousTreeIsTheOneThatWasLeft(t *testing.T) {
	ctx := context.Background()
	for _, folder := range []string{"a", "b"} {
		f, trees := namesakes(t, "a")
		if _, err := f.svc.Go(ctx, WorktreeGoRequest{Dir: trees[folder], Selector: "main"}); err != nil {
			t.Fatal(err)
		}
		back, err := f.svc.Go(ctx, WorktreeGoRequest{Dir: f.main, Selector: "-"})
		if err != nil || back.Path != trees[folder] {
			t.Fatalf("%+v %v", back, err)
		}
		if _, err := f.svc.Go(ctx, WorktreeGoRequest{Dir: trees[folder], Selector: "main"}); err != nil {
			t.Fatal(err)
		}
		fixtureGit(t, f.main, "worktree", "remove", trees[folder])
		if gone, err := f.svc.Go(ctx, WorktreeGoRequest{Dir: f.main, Selector: "-"}); err == nil {
			t.Fatalf("a removed tree was found as %+v", gone)
		}
	}
}
