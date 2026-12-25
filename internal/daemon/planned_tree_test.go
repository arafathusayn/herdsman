package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/gitrefs"
	"github.com/arafathusayn/herdsman/internal/gitrun"
	"github.com/arafathusayn/herdsman/internal/ledger"
	"github.com/arafathusayn/herdsman/internal/ops"
	"github.com/arafathusayn/herdsman/internal/snapshot"
	"github.com/arafathusayn/herdsman/internal/wtree"
)

// hook configures and approves hooks of one command, by event.
func (f *cleanFixture) hook(commands map[string]string) {
	f.t.Helper()
	lists := map[string][]string{}
	for event, command := range commands {
		lists[event] = []string{command}
	}
	f.hookSteps(lists)
}

// hookSteps configures and approves hooks whose commands run in turn.
func (f *cleanFixture) hookSteps(steps map[string][]string) {
	f.t.Helper()
	config, err := json.Marshal(map[string]any{"hooks": steps})
	if err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.root, "herdsman.config.json"), config, 0o600); err != nil {
		f.t.Fatal(err)
	}
	var templates []string
	for _, commands := range steps {
		templates = append(templates, commands...)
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

// madeLater has git's record of a worktree say that it was made a minute from
// now, because the records of tasks count whole seconds.
func (f *cleanFixture) madeLater(tree string) {
	f.t.Helper()
	later := time.Now().Add(time.Minute)
	if err := os.Chtimes(filepath.Join(fixtureGit(f.t, tree, "rev-parse", "--absolute-git-dir"), "commondir"), later, later); err != nil {
		f.t.Fatal(err)
	}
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

// The record of a tree that git moved is not that of another one with the name,
// and it does not lead a command to where the tree stands now either. Back in
// its place, the tree is the task's as before.
func TestARecordDoesNotFollowItsMovedTree(t *testing.T) {
	f, trees := namesakes(t, "b")
	world := f.serve(trees["b"])
	moved := filepath.Join(f.folder("c"), "foo")
	f.move(trees["b"], moved)

	if plans, err := f.stopPlan(WorktreeTeardownPlanRequest{Selector: trees["a"]}); err == nil {
		t.Fatalf("a/foo was given the ledger of b/foo: %+v", plans)
	}
	advice := "git worktree move " + moved + " " + trees["b"]
	if plans, err := f.stopPlan(WorktreeTeardownPlanRequest{Selector: moved}); err == nil || !strings.Contains(err.Error(), advice) {
		t.Fatalf("%+v %v", plans, err)
	}
	if plans, err := f.stopPlan(WorktreeTeardownPlanRequest{All: true}); err != nil || len(plans) != 0 {
		t.Fatalf("%+v %v", plans, err)
	}
	if skipped := f.plan(WorktreeCleanPlanRequest{All: true}); len(skipped.Plans) != 0 || !strings.Contains(strings.Join(skipped.Warnings, "\n"), advice) {
		t.Fatalf("%+v", skipped)
	}
	f.move(moved, trees["b"])
	plans, err := f.stopPlan(WorktreeTeardownPlanRequest{All: true})
	if err != nil || len(plans) != 1 || len(plans[0].Lines) != 1 || plans[0].Worktree != trees["b"] {
		t.Fatalf("%+v %v", plans, err)
	}
	if reports := f.stop(plans); reports[0].Error != "" || len(world.calls) == 0 {
		t.Fatalf("%+v %v", reports, world.calls)
	}
	world.pids = nil
	cleaned := f.plan(WorktreeCleanPlanRequest{All: true}).Plans
	if len(cleaned) != 1 || cleaned[0].Path != trees["b"] {
		t.Fatalf("%+v", cleaned)
	}
	if reports := f.cleanPlanned(cleaned); reports[0].Error != "" || stands(t, trees["b"]) || !stands(t, trees["a"]) {
		t.Fatalf("%+v", reports)
	}
}

// A record is only the tree's that it was made for, and only while that stands
// where it is recorded. One of an earlier version does not say which tree that
// is, so it is nobody's once anything speaks against the tree at its path.
func TestARecordIsOnlyItsOwnTrees(t *testing.T) {
	// Each returns where the recorded tree is by now, and the others that have
	// its name, its path or its branch.
	for name, change := range map[string]func(*testing.T, *cleanFixture, map[string]string) (string, []string){
		"the tree was removed": func(t *testing.T, f *cleanFixture, trees map[string]string) (string, []string) {
			fixtureGit(t, f.main, "worktree", "remove", trees["b"])
			return "", []string{trees["a"]}
		},
		"a new tree took its path": func(t *testing.T, f *cleanFixture, trees map[string]string) (string, []string) {
			moved := filepath.Join(f.folder("c"), "foo")
			f.move(trees["b"], moved)
			fixtureGit(t, f.main, "worktree", "add", "-q", "-b", "newer", trees["b"])
			return moved, []string{trees["a"], trees["b"]}
		},
		"two trees have its name and branch": func(t *testing.T, f *cleanFixture, trees map[string]string) (string, []string) {
			moved, twin := filepath.Join(f.folder("c"), "foo"), filepath.Join(f.folder("d"), "foo")
			f.move(trees["b"], moved)
			fixtureGit(t, f.main, "worktree", "add", "-q", "--force", twin, "b/foo")
			return moved, []string{trees["a"], twin}
		},
		"it was moved to another name": func(t *testing.T, f *cleanFixture, trees map[string]string) (string, []string) {
			f.move(trees["b"], trees["b"]+"-saved")
			fixtureGit(t, f.main, "worktree", "add", "-q", "-b", "newer", trees["b"])
			return trees["b"] + "-saved", []string{trees["a"], trees["b"]}
		},
		"its branch is out in two places": func(t *testing.T, f *cleanFixture, trees map[string]string) (string, []string) {
			f.move(trees["b"], trees["b"]+"-saved")
			fixtureGit(t, f.main, "worktree", "add", "-q", "--force", trees["b"], "b/foo")
			return trees["b"] + "-saved", []string{trees["a"], trees["b"]}
		},
		"a later tree took its path when it had left its branch": func(t *testing.T, f *cleanFixture, trees map[string]string) (string, []string) {
			fixtureGit(t, trees["b"], "switch", "-q", "--detach")
			f.move(trees["b"], trees["b"]+"-saved")
			fixtureGit(t, f.main, "worktree", "add", "-q", "-b", "newer", trees["b"])
			return trees["b"] + "-saved", []string{trees["a"], trees["b"]}
		},
		"a later tree took its path and branch": func(t *testing.T, f *cleanFixture, trees map[string]string) (string, []string) {
			fixtureGit(t, f.main, "worktree", "remove", trees["b"])
			fixtureGit(t, f.main, "worktree", "add", "-q", trees["b"], "b/foo")
			f.madeLater(trees["b"])
			return "", []string{trees["a"], trees["b"]}
		},
		"a later tree took its name and branch": func(t *testing.T, f *cleanFixture, trees map[string]string) (string, []string) {
			later := filepath.Join(f.folder("c"), "foo")
			fixtureGit(t, f.main, "worktree", "remove", trees["b"])
			fixtureGit(t, f.main, "worktree", "add", "-q", later, "b/foo")
			return "", []string{trees["a"], later}
		},
		"a clone has its name and branch": func(t *testing.T, f *cleanFixture, trees map[string]string) (string, []string) {
			clone := filepath.Join(f.folder("c"), "foo")
			fixtureGit(t, f.main, "clone", "-q", "-b", "b/foo", f.main, clone)
			f.record("clone", "b/foo", clone)
			f.move(trees["b"], trees["b"]+"-saved")
			return trees["b"] + "-saved", []string{trees["a"]}
		},
	} {
		for _, earlier := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, of an earlier version %t", name, earlier), func(t *testing.T) {
				f, trees := namesakes(t, "b")
				f.serve(trees["b"])
				if earlier {
					f.recordEarlier("foo", "b/foo", trees["b"])
				}
				own, others := change(t, f, trees)
				for _, path := range others {
					if plans, err := f.stopPlan(WorktreeTeardownPlanRequest{Selector: path}); err == nil || !strings.Contains(err.Error(), trees["b"]) || !strings.Contains(err.Error(), path) {
						t.Errorf("%s: %+v %v", path, plans, err)
					}
					if _, err := f.svc.LedgerHealth(t.Context(), WorktreeLedgerHealthRequest{Dir: path}); err == nil {
						t.Errorf("%s: its health was answered with another tree's records", path)
					}
					if _, err := f.svc.ResourceAdd(t.Context(), WorktreeResourceAddRequest{Dir: path, Execution: "zz", Kind: ledger.KindPort, ID: "5"}); err == nil {
						t.Errorf("%s: a resource was recorded for another tree", path)
					}
				}
				// The clone of one case is a task of its own.
				ofTask := func(plans []string) []string {
					return slices.DeleteFunc(plans, func(path string) bool { return path == filepath.Join(f.root, "c", "foo") && path != own })
				}
				if own != "" {
					if plans, err := f.stopPlan(WorktreeTeardownPlanRequest{Selector: own}); err == nil && len(plans) == 1 && len(plans[0].Lines) > 0 {
						t.Errorf("%s: %+v", own, plans)
					}
				}
				stops, err := f.svc.TeardownPlan(t.Context(), WorktreeTeardownPlanRequest{Dir: f.main, All: true})
				if err != nil {
					t.Fatal(err)
				}
				cleans := f.plan(WorktreeCleanPlanRequest{All: true})
				var stopped, cleaned []string
				for _, plan := range stops.Plans {
					stopped = append(stopped, plan.Worktree)
				}
				for _, plan := range cleans.Plans {
					cleaned = append(cleaned, plan.Path)
				}
				if len(ofTask(stopped)) != 0 || len(ofTask(cleaned)) != 0 {
					t.Errorf("a pass stops %v and cleans %v", stopped, cleaned)
				}
				for _, path := range others {
					skipped := func(warning string) bool { return strings.HasPrefix(warning, "skipped "+path+": ledger: task \"foo\"") }
					if !slices.ContainsFunc(stops.Warnings, skipped) || !slices.ContainsFunc(cleans.Warnings, skipped) {
						t.Errorf("nothing says why %s was skipped: %q %q", path, stops.Warnings, cleans.Warnings)
					}
				}
			})
		}
	}
}

// A tree's record says what it is known by from the start, whether the tree was
// made or restored, and is linked or a clone.
func TestARecordIsMadeWithWhatItsTreeIsKnownBy(t *testing.T) {
	f, trees := namesakes(t, "b")
	known := func(task, tree string) {
		t.Helper()
		now, err := gitrefs.IdentityAt(filepath.Join(f.main, ".git"), tree)
		if err != nil {
			t.Fatal(err)
		}
		if got := f.recorded(task); !got.Tree.SameTree(now) || got.Path != tree {
			t.Errorf("%s is recorded as %+v, and is %+v", tree, got, now)
		}
	}
	made, err := f.svc.New(t.Context(), WorktreeNewRequest{Dir: f.main, Task: "made"})
	if err != nil {
		t.Fatal(err)
	}
	known("made", made.Path)
	clone := filepath.Join(f.root, "clone")
	fixtureGit(t, f.main, "clone", "-q", f.main, clone)
	r, err := f.svc.open(t.Context(), f.main)
	if err != nil {
		t.Fatal(err)
	}
	defer r.close()
	if err := os.WriteFile(filepath.Join(clone, ".git", taskMarkerName), []byte("op\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := applyRecord(t.Context(), r, treeSpec{Main: f.main, Task: "clone", Branch: "main", Path: clone, OwnClone: true}, "op"); err != nil {
		t.Fatal(err)
	}
	known("clone", clone)

	reports := f.cleanPlanned(f.plan(WorktreeCleanPlanRequest{Selector: trees["b"]}).Plans)
	if reports[0].Error != "" {
		t.Fatalf("%+v", reports)
	}
	recovery, closeStore, err := f.svc.recovery()
	if err != nil {
		t.Fatal(err)
	}
	defer closeStore()
	restored, err := recovery.Undo(t.Context(), ops.UndoRequest{Snapshot: reports[0].Snapshot})
	if err != nil {
		t.Fatal(err)
	}
	if err := RecordRestoredTree(t.Context(), recovery, reports[0].Snapshot, restored); err != nil {
		t.Fatal(err)
	}
	known("foo", trees["b"])
}

// Another worktree can stand at the path when the record of a new or a restored
// one is written, after a crash or a move by hand. It is not recorded as that one.
func TestATreeThatTookThePathIsNotRecordedAsTheNewOne(t *testing.T) {
	for _, point := range []string{"step:0:done", "step:1:applied", "undo", "a hook moves one", "a hook makes one"} {
		t.Run(point, func(t *testing.T) {
			f := newCleanFixture(t, "[]")
			other := filepath.Join(f.root, "personal")
			if point != "a hook makes one" {
				fixtureGit(t, f.main, "worktree", "add", "-q", "-b", "personal", other)
			}
			// exchange puts the other tree in the place of the task's for as
			// long as act takes.
			exchange := func(tree string, act func()) {
				f.move(tree, tree+"-parked")
				f.move(other, tree)
				act()
				f.move(tree, other)
				f.move(tree+"-parked", tree)
			}
			var tree string
			switch point {
			case "a hook moves one", "a hook makes one":
				tree = filepath.Join(f.root, "repo.worktrees", "zulu")
				hook := filepath.Join(f.main, ".git", "hooks", "post-checkout")
				act := "git worktree move '" + other + "' '" + tree + "'"
				if point == "a hook makes one" {
					act = "git -c core.hooksPath=/dev/null worktree add -q -b personal '" + tree + "' main"
				}
				script := "#!/bin/sh\nunset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE\ncd '" + f.main + "' && git worktree move '" + tree + "' '" + tree + "-parked' && " + act + "\n"
				if err := errors.Join(os.MkdirAll(filepath.Dir(hook), 0o755), os.WriteFile(hook, []byte(script), 0o755)); err != nil {
					t.Fatal(err)
				}
				made, err := f.svc.New(t.Context(), WorktreeNewRequest{Dir: f.main, Task: "zulu"})
				if err != nil {
					t.Fatal(err)
				}
				if made.Path != tree || !stands(t, tree+"-parked") {
					t.Fatalf("made %s, and the hook did not move it", made.Path)
				}
				if err := os.Remove(hook); err != nil {
					t.Fatal(err)
				}
				f.move(tree, other)
				f.move(tree+"-parked", tree)
			case "undo":
				made, err := f.svc.New(t.Context(), WorktreeNewRequest{Dir: f.main, Task: "zulu"})
				if err != nil {
					t.Fatal(err)
				}
				tree = made.Path
				reports := f.cleanPlanned(f.plan(WorktreeCleanPlanRequest{Selector: tree}).Plans)
				recovery, closeStore, err := f.svc.recovery()
				if err != nil {
					t.Fatal(err)
				}
				defer closeStore()
				restored, err := recovery.Undo(t.Context(), ops.UndoRequest{Snapshot: reports[0].Snapshot})
				if err != nil {
					t.Fatal(err)
				}
				exchange(tree, func() {
					if err := RecordRestoredTree(t.Context(), recovery, reports[0].Snapshot, restored); err != nil {
						t.Fatal(err)
					}
				})
			default:
				db := journalFor(t, f.svc).db
				engineWith := func(fault func(string)) *ops.Engine {
					var engine *ops.Engine
					journal := &taskJournal{engine: func() *ops.Engine { return engine }}
					engine = ops.NewEngine(db, ops.Options{Effects: journal.effects(), Fault: fault})
					f.svc.tasks = journal
					return engine
				}
				crashed := engineWith(func(at string) {
					if at == point {
						panic(at)
					}
				})
				func() {
					defer func() {
						if got := recover(); got != point {
							t.Fatalf("the crash: %v", got)
						}
					}()
					_, err := f.svc.New(t.Context(), WorktreeNewRequest{Dir: f.main, Task: "zulu"})
					t.Fatalf("no crash: %v", err)
				}()
				var spec treeSpec
				if err := json.Unmarshal([]byte(oneOperation(t, crashed).Steps[0].Spec), &spec); err != nil {
					t.Fatal(err)
				}
				tree = spec.Path
				exchange(tree, func() {
					engine := engineWith(func(string) {})
					if err := engine.Recover(t.Context()); err != nil {
						t.Fatal(err)
					}
					if op := oneOperation(t, engine); op.State != ops.OpDone {
						t.Fatalf("%s: %s", op.State, op.Reason)
					}
				})
			}
			theirs, err := gitrefs.IdentityAt(filepath.Join(f.main, ".git"), other)
			if err != nil {
				t.Fatal(err)
			}
			plans := f.plan(WorktreeCleanPlanRequest{All: true}).Plans
			if point == "a hook makes one" {
				// Nothing tells it from the task's own, so neither is touched.
				if len(plans) != 0 {
					t.Errorf("clean would take %+v", plans)
				}
				return
			}
			if got := f.recorded("zulu"); got.Path != tree || got.Tree.SameTree(theirs) {
				t.Errorf("recorded %+v; the other tree is %+v", got, theirs)
			}
			if len(plans) != 1 || plans[0].Task != "zulu" || plans[0].Path != tree {
				t.Errorf("clean would take %+v", plans)
			}
		})
	}
}

// What is done with the worktree of an earlier version's record does not tie the
// record to it: another one can have the recorded path and branch for a while.
func TestARecordOfAnEarlierVersionIsNeverTiedToATree(t *testing.T) {
	f, trees := namesakes(t, "b")
	f.recordEarlier("foo", "b/foo", trees["b"])
	if _, err := f.svc.Go(t.Context(), WorktreeGoRequest{Dir: f.main, Selector: trees["b"]}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.ResourceAdd(t.Context(), WorktreeResourceAddRequest{Dir: trees["b"], Execution: "zz", Kind: ledger.KindPort, ID: "5"}); err != nil {
		t.Fatal(err)
	}
	plans, err := f.stopPlan(WorktreeTeardownPlanRequest{Selector: trees["b"]})
	if err != nil {
		t.Fatal(err)
	}
	if reports := f.stop(plans); reports[0].Error != "" {
		t.Fatalf("%+v", reports)
	}
	if known := f.recorded("foo").Tree; known.GitDirID != "" {
		t.Errorf("the record was tied to %+v", known)
	}
}

// Two worktrees can trade places for a while and be back later. What is done in
// between must not tie one of them to the other's task for good.
func TestATreeInAnothersPlaceIsNotTiedToItsTask(t *testing.T) {
	for name, known := range map[string]bool{"the visitor is known": true, "nothing is known of either": false} {
		t.Run(name, func(t *testing.T) {
			f := newCleanFixture(t, "[]")
			useLedger(t, setupLedger(t).service)
			journalFor(t, f.svc)
			visitor, host := filepath.Join(f.root, "alpha"), filepath.Join(f.root, "zulu")
			fixtureGit(t, f.main, "worktree", "add", "-q", "-b", "feat/alpha", visitor)
			f.recordEarlier("alpha", "feat/alpha", visitor)
			if known {
				f.record("alpha", "feat/alpha", visitor)
			}
			fixtureGit(t, f.main, "worktree", "add", "-q", "-b", "feat/zulu", host)
			f.recordEarlier("zulu", "feat/zulu", host)

			fixtureGit(t, host, "switch", "-q", "--detach")
			f.move(host, host+"-parked")
			f.move(visitor, host)
			fixtureGit(t, host, "switch", "-q", "feat/zulu")
			if _, err := f.svc.Go(t.Context(), WorktreeGoRequest{Dir: f.main, Selector: host}); err != nil {
				t.Fatal(err)
			}
			if plans, err := f.stopPlan(WorktreeTeardownPlanRequest{Selector: host}); known != (err != nil) {
				t.Fatalf("%+v %v", plans, err)
			} else if known {
				// It is alpha's, and not in its place.
			} else if reports := f.stop(plans); reports[0].Error != "" {
				t.Fatalf("%+v", reports)
			}
			if got := f.recorded("zulu").Tree; got.GitDirID != "" {
				t.Errorf("zulu was tied to the visitor: %+v", got)
			}
			fixtureGit(t, host, "switch", "-q", "feat/alpha")
			f.move(host, visitor)
			f.move(host+"-parked", host)
			fixtureGit(t, host, "switch", "-q", "feat/zulu")

			for task, tree := range map[string]string{"alpha": visitor, "zulu": host} {
				if plans := f.plan(WorktreeCleanPlanRequest{Selector: tree}).Plans; len(plans) != 1 || plans[0].Task != task {
					t.Errorf("%s is taken for %+v", tree, plans)
				}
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

// The path of a planned tree can hold a folder that is no worktree, a worktree's
// link file without its folder, or a new clone. Nothing runs there and nothing
// is freed.
func TestOnlyALiveCheckoutTakesThePlaceOfAPlannedTree(t *testing.T) {
	aside := func(t *testing.T, tree string) {
		if err := os.Rename(tree, tree+"-saved"); err != nil {
			t.Fatal(err)
		}
	}
	for name, put := range map[string]func(*testing.T, *cleanFixture, string){
		"an empty folder": func(t *testing.T, _ *cleanFixture, tree string) {
			aside(t, tree)
			if err := os.Mkdir(tree, 0o755); err != nil {
				t.Fatal(err)
			}
		},
		"another folder with its link file": func(t *testing.T, _ *cleanFixture, tree string) {
			aside(t, tree)
			if err := os.Mkdir(tree, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(tree, ".git"), []byte(mustRead(t, tree+"-saved/.git")), 0o644); err != nil {
				t.Fatal(err)
			}
		},
		"a clone of the same branch": func(t *testing.T, f *cleanFixture, tree string) {
			aside(t, tree)
			fixtureGit(t, f.main, "clone", "-q", "-b", "b/foo", f.main, tree)
		},
	} {
		t.Run(name, func(t *testing.T) {
			f, trees := hookedNamesakes(t, "b")
			cleaned := f.plan(WorktreeCleanPlanRequest{Selector: trees["b"]}).Plans
			stopped, err := f.stopPlan(WorktreeTeardownPlanRequest{Selector: trees["b"]})
			if err != nil {
				t.Fatal(err)
			}
			put(t, f, trees["b"])
			untouched := func(step string) {
				t.Helper()
				if !stands(t, trees["b"]) || stands(t, filepath.Join(trees["b"], "before")) || !strings.Contains(f.branches(), "b/foo") {
					t.Fatalf("%s acted on what stands at the path", step)
				}
			}
			if reports := f.stop(stopped); reports[0].Error == "" {
				t.Errorf("%+v", reports)
			}
			untouched("teardown")
			if reports := f.cleanPlanned(cleaned); reports[0].Error == "" || reports[0].Snapshot != "" {
				t.Errorf("%+v", reports)
			}
			untouched("clean")

			// A plan made now is not for the worktree that git lists there either.
			if stopped, err = f.stopPlan(WorktreeTeardownPlanRequest{Selector: trees["b"]}); err != nil {
				t.Fatal(err)
			}
			f.stop(stopped)
			if name == "another folder with its link file" {
				return // Git takes this one for the worktree now, and so does a new plan.
			}
			untouched("a new teardown")
			if plans := f.plan(WorktreeCleanPlanRequest{Selector: trees["b"]}).Plans; plans[0].Blocked == "" {
				t.Errorf("%+v", plans)
			}
		})
	}
}

// A task can be a repository of its own, and another one at its path can have
// the same branch and commit.
func TestAPlanForACloneIsNotForTheNextOne(t *testing.T) {
	f := newCleanFixture(t, "[]")
	useLedger(t, setupLedger(t).service)
	journalFor(t, f.svc)
	tree := filepath.Join(f.root, "foo")
	fixtureGit(t, f.main, "branch", "feat/foo")
	clone := func() { fixtureGit(t, f.main, "clone", "-q", "-b", "feat/foo", f.main, tree) }
	clone()
	f.record("foo", "feat/foo", tree)
	f.hook(map[string]string{"pre-teardown": "touch before"})
	cleaned := f.plan(WorktreeCleanPlanRequest{Selector: tree}).Plans
	stopped, err := f.stopPlan(WorktreeTeardownPlanRequest{Selector: tree})
	if err != nil || len(cleaned) != 1 || cleaned[0].Blocked != "" {
		t.Fatalf("%+v %v", cleaned, err)
	}
	if err := os.Rename(tree, tree+"-saved"); err != nil {
		t.Fatal(err)
	}
	clone()
	if reports := f.stop(stopped); !strings.Contains(reports[0].Error, "no longer") || stands(t, filepath.Join(tree, "before")) {
		t.Errorf("%+v", reports)
	}
	if reports := f.cleanPlanned(cleaned); !strings.Contains(reports[0].Error, "no longer") || !stands(t, tree) || !strings.Contains(f.branches(), "feat/foo") {
		t.Fatalf("%+v", reports)
	}
	if plans, err := f.svc.CleanPlan(t.Context(), WorktreeCleanPlanRequest{Dir: f.main, Selector: tree}); err == nil || !strings.Contains(err.Error(), "not for "+tree) {
		t.Errorf("the new clone was taken for the recorded one: %+v %v", plans, err)
	}
	f.record("foo", "feat/foo", tree)
	cleaned = f.plan(WorktreeCleanPlanRequest{Selector: tree}).Plans
	if reports := f.cleanPlanned(cleaned); reports[0].Error != "" || stands(t, tree) {
		t.Errorf("a new plan did not free the new clone: %+v", reports)
	}
}

// A hook's commands can move trees too, so each is checked on its own turn.
func TestEachCommandOfAHookIsCheckedOnItsTurn(t *testing.T) {
	for _, event := range []string{"pre-teardown", "post-teardown", "pre-clean"} {
		t.Run(event, func(t *testing.T) {
			f, trees := namesakes(t, "b")
			f.hookSteps(map[string][]string{event: {f.swap(trees), "touch second"}})
			if event == "pre-clean" {
				if reports := f.cleanPlanned(f.plan(WorktreeCleanPlanRequest{Selector: trees["b"]}).Plans); !strings.Contains(reports[0].Error, "no longer") {
					t.Errorf("%+v", reports)
				}
			} else {
				plans, err := f.stopPlan(WorktreeTeardownPlanRequest{Selector: trees["b"]})
				if err != nil {
					t.Fatal(err)
				}
				reports := f.stop(plans)
				if (event == "pre-teardown") != strings.Contains(reports[0].Error, "no longer") {
					t.Errorf("%+v", reports)
				}
			}
			// A hook in the background writes its result when it is done.
			var results []string
			eventually(t, func() bool {
				var err error
				results, err = filepath.Glob(filepath.Join(f.main, ".git", wtree.StateFolder, "logs", "foo", event, "*", "result.json"))
				return err == nil && len(results) == 1
			})
			if result := mustRead(t, results[0]); !strings.Contains(result, `"ok": false`) {
				t.Error(result)
			}
			for _, tree := range []string{trees["b"], trees["b"] + "-saved"} {
				if !stands(t, tree) || stands(t, filepath.Join(tree, "second")) {
					t.Errorf("%s is gone, or the second command ran in it", tree)
				}
			}
		})
	}
}

// An approved stop is about the record as it was then. Neither the tree at the
// recorded path nor its absence says anything about it, before the stop is
// journaled or after.
func TestAnApprovedStopFollowsTheRecordItWasApprovedWith(t *testing.T) {
	reused := func(t *testing.T, f *cleanFixture, trees map[string]string, _ string) {
		fixtureGit(t, f.main, "worktree", "add", "-q", "-b", "unrelated", trees["b"])
	}
	for name, change := range map[string]func(t *testing.T, f *cleanFixture, trees map[string]string, moved string){
		"the recorded path was reused": reused,
		"the tree was removed": func(t *testing.T, f *cleanFixture, _ map[string]string, moved string) {
			fixtureGit(t, f.main, "worktree", "remove", moved)
		},
		"both": func(t *testing.T, f *cleanFixture, trees map[string]string, moved string) {
			fixtureGit(t, f.main, "worktree", "remove", moved)
			reused(t, f, trees, moved)
		},
	} {
		for _, journaled := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, journaled %t", name, journaled), func(t *testing.T) {
				f, trees := namesakes(t, "b")
				world := f.serve(trees["b"])
				moved := filepath.Join(f.folder("c"), "foo")
				plans, err := f.stopPlan(WorktreeTeardownPlanRequest{Selector: trees["b"]})
				if err != nil || len(plans) != 1 || len(plans[0].Lines) != 1 {
					t.Fatalf("%+v %v", plans, err)
				}
				if journaled {
					bench := journalFor(t, f.svc)
					bench.crash(t, f.svc, "step:0:intended", WorktreeTeardownRequest{Dir: f.main, Plans: plans})
					f.move(trees["b"], moved)
					change(t, f, trees, moved)
					engine := bench.restart(f.svc)
					if err := engine.Recover(t.Context()); err != nil {
						t.Fatal(err)
					}
					if op := oneOperation(t, engine); op.State != ops.OpDone {
						t.Errorf("%s: %s", op.State, op.Reason)
					}
				} else {
					f.move(trees["b"], moved)
					change(t, f, trees, moved)
					if reports := f.stop(plans); reports[0].Error != "" {
						t.Errorf("%+v", reports)
					}
				}
				if len(world.calls) == 0 {
					t.Error("the approved process was not stopped")
				}
			})
		}
	}
	t.Run("the record is another tree's now", func(t *testing.T) {
		f, trees := namesakes(t, "b")
		world := f.serve(trees["b"])
		plans, err := f.stopPlan(WorktreeTeardownPlanRequest{Selector: trees["b"]})
		if err != nil {
			t.Fatal(err)
		}
		fixtureGit(t, f.main, "worktree", "remove", trees["b"])
		f.record("foo", "a/foo", trees["a"])
		if reports := f.stop(plans); !strings.Contains(reports[0].Error, trees["a"]) || len(world.calls) != 0 {
			t.Errorf("%+v %v", reports, world.calls)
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

// An earlier version journaled the folder of the caller, which can be the tree
// that is gone by the time the stop runs again.
func TestAnOldStopWhoseFolderIsGone(t *testing.T) {
	for name, test := range map[string]struct {
		tree   string
		around func(t *testing.T, f *cleanFixture)
		stops  bool
	}{
		"the tree stood in its repository": {"repo/trees/foo", func(*testing.T, *cleanFixture) {}, true},
		"it stood elsewhere":               {"c/foo", func(*testing.T, *cleanFixture) {}, false},
		"it stood in another repository": {"c/foo", func(t *testing.T, f *cleanFixture) {
			fixtureGit(t, filepath.Join(f.root, "c"), "init", "-q")
		}, false},
		"that one has a task of this name": {"c/foo", func(t *testing.T, f *cleanFixture) {
			outer := filepath.Join(f.root, "c")
			fixtureGit(t, outer, "init", "-q")
			state, err := wtree.OpenState(filepath.Join(outer, ".git"))
			if err != nil {
				t.Fatal(err)
			}
			defer state.Close()
			if err := state.PutWorktree(t.Context(), wtree.Worktree{Task: "foo", Branch: "feat/foo", Path: filepath.Join(outer, "foo")}); err != nil {
				t.Fatal(err)
			}
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			f := newCleanFixture(t, "[]")
			tree := filepath.Join(f.root, test.tree)
			fixtureGit(t, f.main, "worktree", "add", "-q", "-b", "feat/foo", tree)
			f.record("foo", "feat/foo", tree)
			world := f.serve(tree)
			bench := journalFor(t, f.svc)
			plans, err := f.stopPlan(WorktreeTeardownPlanRequest{Selector: tree})
			if err != nil {
				t.Fatal(err)
			}
			plans[0].Identity, plans[0].Recorded = nil, ""
			spec, err := json.Marshal(teardownStep{Dir: tree, Plan: plans[0], GraceSeconds: 1})
			if err != nil {
				t.Fatal(err)
			}
			op, err := f.svc.engine.Submit(t.Context(), ops.Spec{Kind: "teardown", Plan: "teardown of foo", Steps: []ops.StepSpec{{Name: "stop", Effect: effectTeardownStop, Key: "stop", Spec: string(spec), Retry: ops.RetryIdempotent}}})
			if err != nil {
				t.Fatal(err)
			}
			bench.stop = "step:0:intended"
			func() {
				defer func() { _ = recover() }()
				_, _ = f.svc.engine.Drive(t.Context(), op.ID)
			}()
			bench.stop = ""
			fixtureGit(t, f.main, "worktree", "remove", tree)
			test.around(t, f)

			engine := bench.restart(f.svc)
			_ = engine.Recover(t.Context())
			got := oneOperation(t, engine)
			if test.stops {
				if got.State != ops.OpDone || len(world.calls) == 0 {
					t.Errorf("%s: %s, signalled %v", got.State, got.Reason, world.calls)
				}
				return
			}
			if got.State != ops.OpFailed || len(world.calls) != 0 {
				t.Errorf("%s, signalled %v", got.State, world.calls)
			}
			for _, want := range []string{`task "foo" was not stopped`, "stop by hand", "process 5"} {
				if !strings.Contains(got.Reason, want) {
					t.Errorf("%q does not say %q", got.Reason, want)
				}
			}
		})
	}
}

// Whoever takes a route down is told of a task whose tree is in doubt, because
// it can still run something.
func TestARouteWithATaskInDoubtIsNotTakenDownSilently(t *testing.T) {
	f, trees := namesakes(t, "b")
	folder := filepath.Join(f.root, ".herdsman", "harbor")
	state, err := wtree.OpenState(filepath.Join(f.main, ".git"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = state.DB().Exec(`INSERT INTO tasks (task, route, created_at) VALUES ('foo', ?, 1)`, folder)
	state.Close()
	if err != nil {
		t.Fatal(err)
	}
	world := f.serve(trees["b"])
	f.recordEarlier("foo", "b/foo", trees["b"])
	fixtureGit(t, trees["b"], "switch", "-q", "-c", "elsewhere")
	for name, take := range map[string]func(*WorktreeService) func(context.Context, string, string) error{"teardown": teardownRoute, "deletion": noRouteTasks} {
		if err := take(f.svc)(t.Context(), f.main, folder); err == nil || strings.Count(err.Error(), "foo") == 0 {
			t.Errorf("%s: %v", name, err)
		}
	}
	if len(world.calls) != 0 {
		t.Errorf("signalled %v", world.calls)
	}
}

// A route that is not deleted because of a task in doubt says why it is in
// doubt, and what to do is what ends the refusal.
func TestTheRefusedDeletionSaysWhyATaskIsInDoubt(t *testing.T) {
	f, trees := namesakes(t, "b")
	folder := filepath.Join(f.root, ".herdsman", "harbor")
	state, err := wtree.OpenState(filepath.Join(f.main, ".git"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = state.DB().Exec(`INSERT INTO tasks (task, route, created_at) VALUES ('foo', ?, 1)`, folder)
	state.Close()
	if err != nil {
		t.Fatal(err)
	}
	refusal := func() string {
		t.Helper()
		err := noRouteTasks(f.svc)(t.Context(), f.main, folder)
		if err == nil {
			t.Fatal("the route has no task")
		}
		return err.Error()
	}
	down := "herdsman down --route " + folder
	if got := refusal(); !strings.Contains(got, "foo; free them first with: "+down) {
		t.Errorf("%q", got)
	}
	moved := trees["b"] + "-moved"
	f.move(trees["b"], moved)
	got := refusal()
	for _, want := range []string{"git moved that one to ", "git worktree move ", "settle that first", down, "keep-worktrees"} {
		if !strings.Contains(got, want) {
			t.Errorf("%q does not say %q", got, want)
		}
	}
	f.move(moved, trees["b"])
	if got := refusal(); strings.Contains(got, "settle") {
		t.Errorf("%q", got)
	}
}

// A task's own clone has a common folder of its own, which goes with it, and
// what is committed there is not known to the main repository.
func TestTheSnapshotOfACloneOutlivesIt(t *testing.T) {
	f, _ := namesakes(t, "b")
	clone := filepath.Join(f.root, "clone")
	fixtureGit(t, f.main, "clone", "-q", f.main, clone)
	fixtureGit(t, clone, "switch", "-q", "-c", "feat/clone")
	if err := os.WriteFile(filepath.Join(clone, "work.txt"), []byte("work\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, clone, "add", ".")
	fixtureGit(t, clone, "commit", "-qm", "work")
	mark := filepath.Join(clone, ".git", taskMarkerName)
	if err := os.WriteFile(mark, []byte("01MADE\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.record("clone", "feat/clone", clone)
	plans := f.plan(WorktreeCleanPlanRequest{Selector: clone}).Plans
	if len(plans) != 1 || !plans[0].NeedsForce {
		t.Fatalf("%+v", plans)
	}
	plan := plans[0]
	done, err := f.svc.Clean(t.Context(), WorktreeCleanRequest{Dir: f.main, Force: true, PullRequestHeads: map[string]string{},
		Trees: []WorktreeCleanTree{{Task: plan.Task, Branch: plan.Branch, Path: plan.Path, Head: plan.Head, Identity: plan.Identity}}})
	if err != nil || done.Reports[0].Error != "" || stands(t, clone) {
		t.Fatalf("%+v %v", done, err)
	}
	recovery, closeStore, err := f.svc.recovery()
	if err != nil {
		t.Fatal(err)
	}
	defer closeStore()
	records, err := recovery.Snapshots()
	if err != nil || len(records) != 1 || !strings.HasPrefix(records[0].Dir, filepath.Join(f.main, ".git")+string(filepath.Separator)) {
		t.Fatalf("%+v %v", records, err)
	}
	if _, err := recovery.Undo(t.Context(), ops.UndoRequest{Snapshot: records[0].ID}); err != nil {
		t.Fatal(err)
	}
	if got := fixtureGit(t, clone, "show", "feat/clone:work.txt"); strings.TrimSpace(got) != "work" {
		t.Errorf("work.txt = %q", got)
	}
	if _, err := os.Lstat(mark); !os.IsNotExist(err) {
		t.Errorf("the restored clone is marked as made by the task: %v", err)
	}
}

// repositoriesTree is a task's tree with a repository in it for each folder in
// tips. That repository alone has the commit there, which its branch topic has
// left.
type repositoriesTree struct {
	path string
	mode string
	tips map[string]string
}

func (f *cleanFixture) treeWithRepositories(mode string) repositoriesTree {
	t := f.t
	t.Helper()
	tree := repositoriesTree{path: filepath.Join(f.root, "task"), mode: mode, tips: map[string]string{}}
	if strings.Contains(mode, "clone") {
		fixtureGit(t, f.main, "clone", "-q", f.main, tree.path)
		fixtureGit(t, tree.path, "switch", "-qc", "feat/task")
		f.record("task", "feat/task", tree.path)
		tree.tips["."] = ""
	} else {
		tree.path, _ = f.addTask("task", true, time.Now())
	}
	if strings.Contains(mode, "submodule") {
		local, source := filepath.Join(tree.path, "dep"), filepath.Join(f.root, "source")
		fixtureGit(t, f.main, "init", "-q", "-b", "main", source)
		if err := os.WriteFile(filepath.Join(source, "dep.txt"), []byte("dep\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		fixtureGit(t, source, "add", ".")
		fixtureGit(t, source, "commit", "-qm", "base")
		if strings.Contains(mode, "its own folder") {
			fixtureGit(t, f.main, "clone", "-q", source, local)
		}
		fixtureGit(t, tree.path, "-c", "protocol.file.allow=always", "submodule", "add", "-q", source, "dep")
		fixtureGit(t, tree.path, "commit", "-qam", "submodule")
		tree.tips["dep"] = ""
	}
	for folder := range tree.tips {
		local := filepath.Join(tree.path, folder)
		tip := strings.TrimSpace(fixtureGit(t, local, "commit-tree", "-m", "draft", "HEAD^{tree}"))
		fixtureGit(t, local, "branch", "topic", tip)
		fixtureGit(t, local, "branch", "-f", "topic", "HEAD")
		tree.tips[folder] = tip
	}
	return tree
}

// isBackAt checks that the restored tree has the repositories, and that what the
// notes say about them is all there is to do.
func (tree repositoriesTree) isBackAt(t *testing.T, target string, notes []string) {
	t.Helper()
	for folder, tip := range tree.tips {
		gitDir := strings.TrimSpace(fixtureGit(t, target, "rev-parse", "--absolute-git-dir"))
		switch {
		case folder != "." && strings.Contains(tree.mode, "its own folder"):
			gitDir = filepath.Join(target, folder, ".git")
		case folder != ".":
			gitDir = filepath.Join(gitDir, "modules", folder)
		}
		if got := fixtureGit(t, gitDir, "--git-dir=.", "--work-tree=.", "rev-parse", "topic@{1}"); strings.TrimSpace(got) != tip {
			t.Errorf("topic@{1} in %s is %q, want %s", gitDir, got, tip)
		}
	}
	switch dep := filepath.Join(target, "dep"); {
	case strings.Contains(tree.mode, "its own folder"):
		if len(notes) != 1 || !strings.Contains(notes[0], dep) || !strings.Contains(notes[0], "git restore .") {
			t.Fatalf("notes %q", notes)
		}
		fixtureGit(t, dep, "restore", ".")
	case len(notes) != 0:
		t.Errorf("notes %q", notes)
	case strings.Contains(tree.mode, "submodule"):
		fixtureGit(t, target, "-c", "protocol.file.allow=always", "submodule", "update", "-q", "--init")
		if got := fixtureGit(t, dep, "rev-parse", "topic@{1}"); strings.TrimSpace(got) != tree.tips["dep"] {
			t.Errorf("the submodule does not use its repository: %q", got)
		}
	}
	if got := fixtureGit(t, target, "status", "--porcelain"); strings.TrimSpace(got) != "" {
		t.Errorf("the restored tree is not clean:\n%s", got)
	}
}

// killedClean leaves what a clean does that is killed when the tree is in the
// trash and so many of its git directories are where they are kept.
func (f *cleanFixture) killedClean(recovery *ops.Recovery, path string, moved int) (id, trashed, kept string) {
	t := f.t
	t.Helper()
	common := filepath.Join(f.main, ".git")
	id, manifest, err := takeSnapshot(recovery, common)(t.Context(), wtree.SnapshotQuery{Task: "task", Path: path})
	if err != nil {
		t.Fatal(err)
	}
	identity, err := gitrefs.IdentityAt(common, path)
	if err != nil {
		t.Fatal(err)
	}
	dirs, err := snapshot.GitDirsIn(path, manifest)
	if err != nil {
		t.Fatal(err)
	}
	if len(dirs) < moved {
		t.Skip("the tree has no such git directory")
	}
	if !slices.ContainsFunc(dirs, func(dir snapshot.GitDir) bool { return dir.Place == snapshot.KeptOwn }) {
		dirs = append(dirs, snapshot.GitDir{Path: identity.GitDir, Place: snapshot.KeptOwn})
		done, err := identity.Lock(gitrefs.CleanLock(id), nil)
		if err != nil {
			t.Fatal(err)
		}
		done()
	}
	repositories, err := snapshot.Repositories(dirs)
	if err != nil {
		t.Fatal(err)
	}
	kept = snapshot.KeptGitDirs(common, "task", id)
	if err := (snapshot.Owner{Snapshot: id, Folder: snapshot.Folder(common, id), RootID: identity.RootID, Repositories: repositories}).Claim(kept); err != nil {
		t.Fatal(err)
	}
	for _, dir := range dirs[:moved] {
		to := filepath.Join(kept, dir.Place)
		if err := errors.Join(os.MkdirAll(filepath.Dir(to), 0o700), os.Rename(dir.Path, to)); err != nil {
			t.Fatal(err)
		}
	}
	if trashed, err = wtree.MoveToTrash(common, path, "task-"+id); err != nil {
		t.Fatal(err)
	}
	return id, trashed, kept
}

func TestUndoFinishesACleanThatWasKilled(t *testing.T) {
	for _, mode := range []string{"clone", "submodule", "submodule in its own folder", "clone with a submodule in its own folder"} {
		for moved := range 2 {
			for _, elsewhere := range []string{"", "-copy"} {
				t.Run(fmt.Sprintf("%s/%d moved/to it%s", mode, moved, elsewhere), func(t *testing.T) {
					f := newCleanFixture(t, "[]")
					tree := f.treeWithRepositories(mode)
					recovery, closeStore, err := f.svc.recovery()
					if err != nil {
						t.Fatal(err)
					}
					defer closeStore()
					id, _, _ := f.killedClean(recovery, tree.path, moved)
					fixtureGit(t, f.main, "worktree", "prune", "--expire=now")
					target := tree.path + elsewhere
					restored, err := recovery.Undo(t.Context(), ops.UndoRequest{Snapshot: id, Target: target})
					if err != nil {
						t.Fatal(err)
					}
					tree.isBackAt(t, target, restored.Notes)
				})
			}
		}
	}
}

// A clean that was killed before it took the tree left its lock, which is no
// person's.
func TestATreeThatAKilledCleanLockedCanBeCleaned(t *testing.T) {
	f := newCleanFixture(t, "[]")
	tree, _ := f.addTask("task", true, time.Now())
	common := filepath.Join(f.main, ".git")
	identity, err := gitrefs.IdentityAt(common, tree)
	if err != nil {
		t.Fatal(err)
	}
	recovery, closeStore, err := f.svc.recovery()
	if err != nil {
		t.Fatal(err)
	}
	defer closeStore()
	id, _, err := takeSnapshot(recovery, common)(t.Context(), wtree.SnapshotQuery{Task: "task", Path: tree})
	if err != nil {
		t.Fatal(err)
	}
	done, err := identity.Lock(gitrefs.CleanLock(id), nil)
	if err != nil {
		t.Fatal(err)
	}
	// The reason alone can be a person's, and what is kept can be of another tree.
	kept := snapshot.KeptGitDirs(common, "task", id)
	for _, root := range []string{"", "another", identity.RootID} {
		if root != "" {
			if err := (snapshot.Owner{Snapshot: id, Folder: snapshot.Folder(common, id), RootID: root, Repositories: []string{"git"}}).Claim(kept); err != nil {
				t.Fatal(err)
			}
		}
		if root != identity.RootID {
			if plans := f.plan(WorktreeCleanPlanRequest{Selector: tree}).Plans; len(plans) != 1 || !strings.Contains(plans[0].Blocked, "locked") {
				t.Errorf("root %q: %+v", root, plans)
			}
			if err := os.RemoveAll(kept); err != nil {
				t.Fatal(err)
			}
		}
	}
	plans := f.plan(WorktreeCleanPlanRequest{Selector: tree}).Plans
	if reports := f.cleanPlanned(plans); !strings.Contains(reports[0].Error, "in use") || !stands(t, tree) {
		t.Errorf("two cleans have one tree: %+v", reports)
	}
	done()
	if reports := f.cleanPlanned(plans); reports[0].Error != "" || len(reports[0].Warnings) != 0 || stands(t, tree) {
		t.Errorf("%+v", reports)
	}
}

// The main repository has the task again once the undo is done, and not the clone.
func TestARestoredCloneIsATaskAgain(t *testing.T) {
	f := newCleanFixture(t, "[]")
	tree := f.treeWithRepositories("clone")
	recovery, closeStore, err := f.svc.recovery()
	if err != nil {
		t.Fatal(err)
	}
	defer closeStore()
	listed := func() bool {
		t.Helper()
		list, err := f.svc.List(t.Context(), WorktreeListRequest{Dir: f.main, Skeleton: true})
		if err != nil {
			t.Fatal(err)
		}
		return slices.ContainsFunc(list.Rows, func(row WorktreeRow) bool { return row.Task == "task" && row.Path == tree.path })
	}
	for _, old := range []bool{false, false, true} { // The last snapshot was in the clone.
		var id string
		if old {
			op, err := recovery.Snapshot(t.Context(), ops.SnapshotRequest{Task: "task", Worktree: tree.path})
			if err != nil {
				t.Fatal(err)
			}
			id = op.ID
		}
		report := f.cleanTask("task", WorktreeCleanRequest{Force: true, PullRequestHeads: map[string]string{}})
		if report.Error != "" || stands(t, tree.path) || listed() {
			t.Fatalf("%+v", report)
		}
		if !old {
			id = report.Snapshot
		}
		restored, err := recovery.Undo(t.Context(), ops.UndoRequest{Snapshot: id})
		if err != nil {
			t.Fatal(err)
		}
		if err := RecordRestoredTree(t.Context(), recovery, id, restored); err != nil {
			t.Fatal(err)
		}
		now, err := gitrefs.IdentityAt(filepath.Join(f.main, ".git"), tree.path)
		if err != nil {
			t.Fatal(err)
		}
		if got := f.recorded("task"); !listed() || !got.Tree.SameTree(now) || got.Branch != "feat/task" {
			t.Errorf("listed %t, %+v", listed(), got)
		}
		if _, err := os.Lstat(filepath.Join(tree.path, ".git", "herdsman", "state.db")); !os.IsNotExist(err) {
			t.Errorf("the clone has records of its own: %v", err)
		}
		// Down stops what the task runs by this plan, and then cleans it.
		down, err := f.svc.TeardownPlan(t.Context(), WorktreeTeardownPlanRequest{Dir: f.main, Selector: "task"})
		if err != nil || len(down.Plans) != 1 || down.Plans[0].Task != "task" {
			t.Errorf("%+v %v", down, err)
		}
	}
}

// A clone used to keep its own snapshots, and a submodule still does. They outlive
// the tree, and each has its own time.
func TestCleanKeepsTheSnapshotsThatAreInTheTree(t *testing.T) {
	for _, mode := range []string{"clone", "submodule", "submodule in its own folder"} {
		for _, first := range []string{"old", "new"} {
			t.Run(mode+"/"+first+" expires first", func(t *testing.T) {
				f := newCleanFixture(t, "[]")
				tree := f.treeWithRepositories(mode)
				recovery, closeStore, err := f.svc.recovery()
				if err != nil {
					t.Fatal(err)
				}
				defer closeStore()
				of, common := tree.path, filepath.Join(f.main, ".git")
				if mode != "clone" {
					of = filepath.Join(tree.path, "dep")
				}
				writeFile(t, of, "private.txt", "mine\n")
				op, err := recovery.Snapshot(t.Context(), ops.SnapshotRequest{Task: "task", Worktree: of})
				if err != nil {
					t.Fatal(err)
				}
				if err := os.Remove(filepath.Join(of, "private.txt")); err != nil {
					t.Fatal(err)
				}

				// Something else is in its place, so nothing may be moved.
				inTheWay := snapshot.Folder(common, op.ID)
				if err := os.MkdirAll(inTheWay, 0o700); err != nil {
					t.Fatal(err)
				}
				clean := func() WorktreeCleanReport {
					return f.cleanTask("task", WorktreeCleanRequest{Force: true, PullRequestHeads: map[string]string{}})
				}
				if report := clean(); !strings.Contains(report.Error, op.ID) || !stands(t, tree.path) {
					t.Fatalf("%+v", report)
				}
				if err := os.Remove(inTheWay); err != nil {
					t.Fatal(err)
				}
				report := clean()
				if report.Error != "" || stands(t, tree.path) {
					t.Fatalf("%+v", report)
				}

				ids := map[string]string{"old": op.ID, "new": report.Snapshot}
				undo := func(which, target string) {
					t.Helper()
					if _, err := recovery.Undo(t.Context(), ops.UndoRequest{Snapshot: ids[which], Target: target}); err != nil {
						t.Fatal(err)
					}
					file := map[string]string{"old": "private.txt", "new": ".git"}[which]
					if _, err := os.Lstat(filepath.Join(target, file)); err != nil {
						t.Error(err)
					}
				}
				undo("old", tree.path+"-old")
				undo("new", tree.path+"-new")
				if _, err := recovery.Export(t.Context(), filepath.Join(f.root, "export")); err != nil {
					t.Error(err)
				}

				db, err := store.Open(filepath.Join(f.svc.StateDir, "daemon", "account.db"), store.Writer, store.KindAccount)
				if err != nil {
					t.Fatal(err)
				}
				defer db.Close()
				expire := func(which string) {
					t.Helper()
					if _, err := db.Exec("UPDATE snapshots SET created = 1 WHERE id = ?", ids[which]); err != nil {
						t.Fatal(err)
					}
					if gone, err := recovery.Sweep(t.Context()); err != nil || !slices.Equal(gone, []string{ids[which]}) {
						t.Fatalf("%v %v", gone, err)
					}
				}
				second := map[string]string{"old": "new", "new": "old"}[first]
				expire(first)
				undo(second, tree.path+"-again")
				expire(second)
				// The refused clean keeps the snapshot that it took.
				records, err := recovery.Snapshots()
				if err != nil || len(records) != 1 || records[0].ID == ids["old"] || records[0].ID == ids["new"] {
					t.Fatalf("%+v %v", records, err)
				}
				if left, _ := filepath.Glob(filepath.Join(common, "herdsman", "snapshots", "*")); !slices.Equal(left, []string{records[0].Dir}) {
					t.Errorf("left %v", left)
				}
				if left, _ := filepath.Glob(filepath.Join(common, "herdsman", "trash", "*-repositories")); len(left) != 0 {
					t.Errorf("left %v", left)
				}
			})
		}
	}
}

// A person can start a reason with the same words, also between plan and clean.
func TestCleanTakesNoTreeThatAPersonLocked(t *testing.T) {
	f := newCleanFixture(t, "[]")
	tree, _ := f.addTask("task", true, time.Now())
	plans := f.plan(WorktreeCleanPlanRequest{Selector: tree}).Plans
	fixtureGit(t, f.main, "worktree", "lock", "--reason", "herdsman clean must wait for release", tree)
	if reports := f.cleanPlanned(plans); !strings.Contains(reports[0].Error, "locked") || !stands(t, tree) {
		t.Errorf("%+v", reports)
	}
}

// What cannot be moved out of the trash goes with the snapshot, so undo stops.
func TestUndoStopsAtARepositoryInTheTrash(t *testing.T) {
	f := newCleanFixture(t, "[]")
	tree := f.treeWithRepositories("clone")
	recovery, closeStore, err := f.svc.recovery()
	if err != nil {
		t.Fatal(err)
	}
	defer closeStore()
	id, trashed, kept := f.killedClean(recovery, tree.path, 0)
	inTheWay := filepath.Join(kept, snapshot.KeptOwn, "other")
	if err := os.MkdirAll(inTheWay, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := recovery.Undo(t.Context(), ops.UndoRequest{Snapshot: id}); err == nil || !strings.Contains(err.Error(), trashed) || stands(t, tree.path) {
		t.Fatalf("%v does not name %s", err, trashed)
	}
	if err := os.RemoveAll(filepath.Dir(inTheWay)); err != nil {
		t.Fatal(err)
	}
	restored, err := recovery.Undo(t.Context(), ops.UndoRequest{Snapshot: id})
	if err != nil {
		t.Fatal(err)
	}
	tree.isBackAt(t, tree.path, restored.Notes)
}

// Another folder can have come to the place in the trash.
func TestUndoTakesNothingFromAnotherTreeInTheTrash(t *testing.T) {
	f := newCleanFixture(t, "[]")
	tree := f.treeWithRepositories("clone")
	recovery, closeStore, err := f.svc.recovery()
	if err != nil {
		t.Fatal(err)
	}
	defer closeStore()
	id, trashed, _ := f.killedClean(recovery, tree.path, 0)
	if err := os.Rename(trashed, trashed+"-aside"); err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, f.main, "init", "-q", trashed)
	restored, err := recovery.Undo(t.Context(), ops.UndoRequest{Snapshot: id})
	if err != nil {
		t.Fatal(err)
	}
	if !stands(t, filepath.Join(trashed, ".git")) {
		t.Error("the git directory of another tree was taken")
	}
	if len(restored.Notes) != 1 || !strings.Contains(restored.Notes[0], "not put back") {
		t.Errorf("notes %q", restored.Notes)
	}
}

// A submodule that is not checked out is in no snapshot, but its repository was
// there.
func TestUndoSaysThatTheRepositoryOfADeinitializedSubmoduleIsGone(t *testing.T) {
	f := newCleanFixture(t, "[]")
	tree := f.treeWithRepositories("submodule")
	fixtureGit(t, f.main, "merge", "-q", "--ff-only", "feat/task")
	fixtureGit(t, tree.path, "submodule", "deinit", "-q", "-f", "dep")
	done := f.cleanPlanned(f.plan(WorktreeCleanPlanRequest{Selector: tree.path}).Plans)[0]
	recovery, closeStore, err := f.svc.recovery()
	if err != nil {
		t.Fatal(err)
	}
	defer closeStore()
	restored, err := recovery.Undo(t.Context(), ops.UndoRequest{Snapshot: done.Snapshot})
	if err != nil || len(restored.Notes) != 0 {
		t.Fatalf("%+v %v", restored, err)
	}
	kept := snapshot.KeptGitDirs(filepath.Join(f.main, ".git"), "task", done.Snapshot)
	for gone, want := range map[string]string{filepath.Join(kept, "git", "modules", "dep"): "git/modules/dep", kept: "submodules dep"} {
		if err := os.Rename(gone, gone+"-aside"); err != nil {
			t.Fatal(err)
		}
		restored, err := recovery.Undo(t.Context(), ops.UndoRequest{Snapshot: done.Snapshot, Target: tree.path + "-" + filepath.Base(gone)})
		if err != nil || len(restored.Notes) != 1 || !strings.Contains(restored.Notes[0], want) || !strings.Contains(restored.Notes[0], "only there") {
			t.Fatalf("%+v %v", restored, err)
		}
		if err := os.Rename(gone+"-aside", gone); err != nil {
			t.Fatal(err)
		}
	}
}

// The clean finds nothing to refuse here, and undo gives back what only the
// repositories had, or says that it did not.
func TestUndoPutsBackTheRepositoriesOfACleanedTree(t *testing.T) {
	for _, mode := range []string{"clone", "submodule", "submodule in its own folder"} {
		t.Run(mode, func(t *testing.T) {
			f := newCleanFixture(t, "[]")
			ctx, tree := t.Context(), f.treeWithRepositories(mode)
			path := tree.path
			if mode != "clone" {
				fixtureGit(t, f.main, "merge", "-q", "--ff-only", "feat/task")
			}
			// The main repository's branch of the same name is another one.
			before := fixtureGit(t, f.main, "for-each-ref", "refs/heads/feat")
			if mode == "clone" {
				fixtureGit(t, f.main, "branch", "feat/task", "main")
				before = fixtureGit(t, f.main, "for-each-ref", "refs/heads/feat")
			}
			plans := f.plan(WorktreeCleanPlanRequest{Selector: path}).Plans
			if len(plans) != 1 || plans[0].NeedsForce || (plans[0].BranchAction == "keep") != (mode == "clone") {
				t.Fatalf("%+v", plans)
			}
			plan := plans[0]
			done, err := f.svc.Clean(ctx, WorktreeCleanRequest{Dir: f.main, PullRequestHeads: map[string]string{},
				Trees: []WorktreeCleanTree{{Task: plan.Task, Branch: plan.Branch, Path: path, Head: plan.Head, Identity: plan.Identity}}})
			if err != nil || done.Reports[0].Error != "" || len(done.Reports[0].Kept) != 1 || stands(t, path) {
				t.Fatalf("%+v %v", done, err)
			}
			if after := fixtureGit(t, f.main, "for-each-ref", "refs/heads/feat"); (after == before) != (mode == "clone") || done.Reports[0].BranchDeleted == (mode == "clone") {
				t.Errorf("the branches %q became %q, %+v", before, after, done.Reports[0])
			}
			recovery, closeStore, err := f.svc.recovery()
			if err != nil {
				t.Fatal(err)
			}
			defer closeStore()
			// The repositories stay with the snapshot, so it can be restored twice.
			for _, target := range []string{path, path + "-copy"} {
				restored, err := recovery.Undo(ctx, ops.UndoRequest{Snapshot: done.Reports[0].Snapshot, Target: target})
				if err != nil {
					t.Fatal(err)
				}
				tree.isBackAt(t, target, restored.Notes)
			}
			if err := os.RemoveAll(snapshot.KeptGitDirs(filepath.Join(f.main, ".git"), "task", done.Reports[0].Snapshot)); err != nil {
				t.Fatal(err)
			}
			restored, err := recovery.Undo(ctx, ops.UndoRequest{Snapshot: done.Reports[0].Snapshot, Target: path + "-without"})
			if err != nil {
				t.Fatal(err)
			}
			advice := "git submodule update --init"
			if mode == "clone" {
				advice = "git fetch"
			}
			if len(restored.Notes) != 1 || !strings.Contains(restored.Notes[0], "not put back") || !strings.Contains(restored.Notes[0], advice) {
				t.Errorf("notes %q", restored.Notes)
			}
		})
	}
}

// A snapshot holds nothing of what is in a submodule. Who only archives a tree
// has to know which of them have work.
func TestAnArchiveNamesTheWorkInSubmodules(t *testing.T) {
	for name, test := range map[string]struct {
		leave func(t *testing.T, dep string)
		work  []string
		plan  bool // The plan knows of it too.
	}{
		"nothing": {func(*testing.T, string) {}, nil, false},
		"an edit": {func(t *testing.T, dep string) { writeFile(t, dep, "dep.txt", "mine\n") }, []string{"it has uncommitted changes"}, true},
		"a file":  {func(t *testing.T, dep string) { writeFile(t, dep, "new.txt", "mine\n") }, []string{"it has untracked files"}, true},
		"a commit": {func(t *testing.T, dep string) {
			fixtureGit(t, dep, "switch", "-q", "-c", "mine")
			fixtureGit(t, dep, "commit", "-q", "--allow-empty", "-m", "mine")
		}, []string{"it moved from the recorded commit", "it has commits on no remote, on refs/heads/mine"}, true},
		"a stash": {func(t *testing.T, dep string) {
			writeFile(t, dep, "dep.txt", "mine\n")
			fixtureGit(t, dep, "stash", "-q")
		}, []string{"it has commits on no remote, on refs/stash"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			f := newCleanFixture(t, "[]")
			tree := f.treeWithRepositories("submodule")
			test.leave(t, filepath.Join(tree.path, "dep"))
			var want []wtree.UnsavedSubmodule
			if test.work != nil {
				want = []wtree.UnsavedSubmodule{{Submodule: "dep", Work: test.work}}
			}
			plans := f.plan(WorktreeCleanPlanRequest{Selector: tree.path}).Plans
			if len(plans) != 1 || !plans[0].NeedsForce || !plans[0].HasSubmodules || len(plans[0].UnsavedSubmodules) == 1 != test.plan {
				t.Errorf("plans %+v", plans)
			}
			report := f.cleanTask("task", WorktreeCleanRequest{ArchiveOnly: true, Force: true, PullRequestHeads: map[string]string{}})
			if report.Error != "" || report.Snapshot == "" || !stands(t, tree.path) || !reflect.DeepEqual(report.UnsavedSubmodules, want) {
				t.Fatalf("%+v, want %+v", report, want)
			}
			recovery, closeStore, err := f.svc.recovery()
			if err != nil {
				t.Fatal(err)
			}
			defer closeStore()
			restored, err := recovery.Undo(t.Context(), ops.UndoRequest{Snapshot: report.Snapshot, Target: tree.path + "-copy"})
			if err != nil || len(restored.Notes) != 1 || !strings.Contains(restored.Notes[0], "submodules dep are empty: a snapshot does not hold what is in them") {
				t.Errorf("%+v %v", restored, err)
			}
			if left, _ := filepath.Glob(filepath.Join(tree.path+"-copy", "dep", "*")); len(left) > 0 {
				t.Errorf("the submodule has %q", left)
			}
		})
	}
}

// A tree can hold the repository that would keep its snapshot.
func TestNothingIsCleanedWithASnapshotInsideTheTree(t *testing.T) {
	f, trees := namesakes(t, "b")
	recovery, closeStore, err := f.svc.recovery()
	if err != nil {
		t.Fatal(err)
	}
	defer closeStore()
	link := filepath.Join(f.root, "link")
	if err := os.Symlink(trees["b"], link); err != nil {
		t.Fatal(err)
	}
	for _, store := range []string{trees["b"], filepath.Join(link, "deeper")} {
		_, _, err := takeSnapshot(recovery, store)(t.Context(), wtree.SnapshotQuery{Task: "foo", Path: trees["b"]})
		if err == nil || !strings.Contains(err.Error(), "inside") {
			t.Errorf("%s: %v", store, err)
		}
	}
	if _, _, err := takeSnapshot(recovery, filepath.Join(f.main, ".git"))(t.Context(), wtree.SnapshotQuery{Task: "foo", Path: trees["b"]}); err != nil {
		t.Error(err)
	}
}

// Clobber is for a stale folder, and a worktree is none by any of its paths.
func TestClobberTakesNoWorktreeForAStaleFolder(t *testing.T) {
	f, trees := namesakes(t, "b")
	link := filepath.Join(f.root, "link")
	if err := os.Symlink(filepath.Dir(trees["b"]), link); err != nil {
		t.Fatal(err)
	}
	r, err := f.svc.open(t.Context(), f.main)
	if err != nil {
		t.Fatal(err)
	}
	defer r.close()
	if err := r.clearPath(filepath.Join(link, "foo"), true); err == nil || !stands(t, trees["b"]) {
		t.Errorf("the worktree was moved aside: %v", err)
	}
}

// The branch is moved only from the commit it was judged at.
func TestAPullRequestDoesNotMoveABranchThatGotWork(t *testing.T) {
	f := newCleanFixture(t, "[]")
	origin := filepath.Join(f.root, "origin")
	fixtureGit(t, f.main, "clone", "-q", f.main, origin)
	fixtureGit(t, f.main, "remote", "set-url", "origin", origin)
	fixtureGit(t, f.main, "branch", "topic")
	commit := func(dir, message string) string {
		fixtureGit(t, dir, "commit", "-q", "--allow-empty", "-m", message)
		return strings.TrimSpace(fixtureGit(t, dir, "rev-parse", "HEAD"))
	}
	request := commit(origin, "request")
	fixtureGit(t, origin, "update-ref", "refs/pull/7/head", request)
	fixtureGit(t, f.main, "switch", "-q", "--detach")
	work := commit(f.main, "work")
	fixtureGit(t, f.main, "switch", "-q", "main")
	script := filepath.Join(f.root, "git")
	body := "#!/bin/sh\ncase \"$*\" in *is-ancestor*) git \"$@\" || exit; exec git -C '" + f.main + "' update-ref refs/heads/topic " + work + ";; esac\nexec git \"$@\"\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	r, err := f.svc.open(t.Context(), f.main)
	if err != nil {
		t.Fatal(err)
	}
	defer r.close()
	r.git = &gitrun.Runner{Git: script}
	pr := &pullRequest{Number: 7, sameRepo: true}
	pr.Head.Ref, pr.Head.SHA = "topic", request
	_, _, err = r.fetchRequest(t.Context(), pr)
	if at := strings.TrimSpace(fixtureGit(t, f.main, "rev-parse", "topic")); err == nil || at != work {
		t.Errorf("topic is at %s, not at %s: %v", at, work, err)
	}
}

// The ref that a pull request is fetched to is no way to a branch.
func TestAPullRequestIsNotFetchedThroughASymbolicRef(t *testing.T) {
	f := newCleanFixture(t, "[]")
	origin := filepath.Join(f.root, "origin")
	fixtureGit(t, f.main, "clone", "-q", f.main, origin)
	fixtureGit(t, f.main, "remote", "set-url", "origin", origin)
	fixtureGit(t, origin, "commit", "-q", "--allow-empty", "-m", "request")
	request := strings.TrimSpace(fixtureGit(t, origin, "rev-parse", "HEAD"))
	fixtureGit(t, origin, "update-ref", "refs/pull/7/head", request)
	fixtureGit(t, f.main, "branch", "keep")
	heads := fixtureGit(t, f.main, "for-each-ref", "refs/heads")
	r, err := f.svc.open(t.Context(), f.main)
	if err != nil {
		t.Fatal(err)
	}
	defer r.close()
	pr := &pullRequest{Number: 7, sameRepo: true}
	pr.Head.Ref, pr.Head.SHA = "topic", request
	const private = "refs/herdsman/pull/7"
	fixtureGit(t, f.main, "symbolic-ref", private, "refs/heads/keep")
	if _, _, err := r.fetchRequest(t.Context(), pr); err == nil || !strings.Contains(err.Error(), "symbolic") {
		t.Errorf("%v", err)
	}
	if got := fixtureGit(t, f.main, "for-each-ref", "refs/heads"); got != heads {
		t.Errorf("the branches changed from\n%s\nto\n%s", heads, got)
	}
	// One that an interrupted fetch left is in no way.
	fixtureGit(t, f.main, "update-ref", "--no-deref", private, "HEAD")
	if branch, start, err := r.fetchRequest(t.Context(), pr); err != nil || branch != "topic" || start != request {
		t.Errorf("%s at %s, %v", branch, start, err)
	}
	if got := fixtureGit(t, f.main, "for-each-ref", "refs/herdsman"); got != "" {
		t.Errorf("left %s", got)
	}
}

// What a task runs can outlive its tree, and then no tree leads to it.
func TestARouteWithATaskWhoseTreeIsGoneIsNotTakenDownSilently(t *testing.T) {
	for name, serves := range map[string]bool{"it runs": true, "nothing runs": false} {
		t.Run(name, func(t *testing.T) {
			f, trees := namesakes(t, "b")
			folder := filepath.Join(f.root, ".herdsman", "harbor")
			state, err := wtree.OpenState(filepath.Join(f.main, ".git"))
			if err != nil {
				t.Fatal(err)
			}
			_, err = state.DB().Exec(`INSERT INTO tasks (task, route, created_at) VALUES ('foo', ?, 1)`, folder)
			state.Close()
			if err != nil {
				t.Fatal(err)
			}
			world := f.serve(trees["b"])
			if !serves {
				world.pids = nil
			}
			for _, tree := range trees {
				fixtureGit(t, f.main, "worktree", "remove", "--force", tree)
			}
			plan, err := f.svc.TeardownPlan(t.Context(), WorktreeTeardownPlanRequest{Dir: f.main, All: true})
			if err != nil || len(plan.Plans) != 0 || (len(plan.Unplanned) == 1) != serves || !strings.Contains(strings.Join(plan.Warnings, " "), trees["b"]) {
				t.Errorf("%+v %v", plan, err)
			}
			if cleaned := f.plan(WorktreeCleanPlanRequest{All: true}); !strings.Contains(strings.Join(cleaned.Warnings, " "), trees["b"]) {
				t.Errorf("%+v", cleaned)
			}
			for name, take := range map[string]func(*WorktreeService) func(context.Context, string, string) error{"teardown": teardownRoute, "deletion": noRouteTasks} {
				if err := take(f.svc)(t.Context(), f.main, folder); (err != nil) != serves || serves && !strings.Contains(err.Error(), "foo") {
					t.Errorf("%s: %v", name, err)
				}
			}
			if len(world.calls) != 0 {
				t.Errorf("signalled %v", world.calls)
			}
		})
	}
}

// Of two records of one tree the one that has it by its identity is planned for,
// and the other is not passed over in silence.
func TestTheTaskThatGotNoTreeIsReported(t *testing.T) {
	f, trees := namesakes(t, "b")
	link := filepath.Join(f.root, "link")
	if err := os.Symlink(filepath.Dir(trees["b"]), link); err != nil {
		t.Fatal(err)
	}
	f.put(wtree.Worktree{Task: "second", Branch: "b/foo", Path: filepath.Join(link, "foo")})
	for name, req := range map[string]WorktreeTeardownPlanRequest{"all": {All: true}, "one": {Selector: trees["b"]}} {
		req.Dir = f.main
		plan, err := f.svc.TeardownPlan(t.Context(), req)
		if err != nil || len(plan.Plans) != 1 || plan.Plans[0].Task != "foo" || !strings.Contains(strings.Join(plan.Warnings, " "), `"second"`) {
			t.Errorf("%s: %+v %v", name, plan, err)
		}
	}
}

// The record goes to a new tree with all that is known of the task, so it is not
// taken from one that only moved.
func TestATaskWithAMovedTreeIsNotMadeAgain(t *testing.T) {
	f, trees := namesakes(t, "b")
	f.move(trees["b"], trees["b"]+"-moved")
	if made, err := f.svc.New(t.Context(), WorktreeNewRequest{Dir: f.main, Task: "foo"}); err == nil || !strings.Contains(err.Error(), trees["b"]+"-moved") {
		t.Fatalf("%+v %v", made, err)
	}
	if got := f.recorded("foo"); got.Path != trees["b"] {
		t.Errorf("%+v", got)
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

// A tree that git moved to another name still has the record of its old path, so
// a tree restored to that path does not take it.
func TestARestoredTreeDoesNotTakeTheRecordAtItsPath(t *testing.T) {
	ctx := context.Background()
	f, trees := namesakes(t, "b")
	reports := f.cleanPlanned(f.plan(WorktreeCleanPlanRequest{Selector: trees["b"]}).Plans)
	if reports[0].Error != "" {
		t.Fatalf("%+v", reports)
	}
	fixtureGit(t, f.main, "worktree", "add", "-q", "-b", "newer", trees["b"])
	f.record("foo", "newer", trees["b"])
	f.serve(trees["b"])
	f.move(trees["b"], trees["b"]+"-saved")
	recovery, closeStore, err := f.svc.recovery()
	if err != nil {
		t.Fatal(err)
	}
	defer closeStore()
	restored, err := recovery.Undo(ctx, ops.UndoRequest{Snapshot: reports[0].Snapshot})
	if err != nil || restored.Target != trees["b"] {
		t.Fatalf("%+v %v", restored, err)
	}
	if err := RecordRestoredTree(ctx, recovery, reports[0].Snapshot, restored); err != nil {
		t.Fatal(err)
	}
	if plans, err := f.stopPlan(WorktreeTeardownPlanRequest{Selector: trees["b"]}); err == nil {
		t.Fatalf("the restored tree was given what the moved one runs: %+v", plans)
	}
}

// Git can find a tree that was moved by hand for as long as it keeps its record
// of it, which freeing or restoring another tree has no part in.
func TestATreeMovedByHandCanStillBeRepairedAfterAnotherIsFreed(t *testing.T) {
	ctx := context.Background()
	f, trees := namesakes(t, "b")
	if err := os.Rename(trees["a"], trees["a"]+"-moved"); err != nil {
		t.Fatal(err)
	}
	listed := func(after string) {
		t.Helper()
		if list := fixtureGit(t, f.main, "worktree", "list", "--porcelain"); !strings.Contains(list, "worktree "+trees["a"]+"\n") {
			t.Fatalf("%s: git lost the tree that was moved by hand:\n%s", after, list)
		}
	}
	reports := f.cleanPlanned(f.plan(WorktreeCleanPlanRequest{Selector: trees["b"]}).Plans)
	if reports[0].Error != "" || !reports[0].BranchDeleted {
		t.Fatalf("%+v", reports)
	}
	listed("clean")
	recovery, closeStore, err := f.svc.recovery()
	if err != nil {
		t.Fatal(err)
	}
	defer closeStore()
	if restored, err := recovery.Undo(ctx, ops.UndoRequest{Snapshot: reports[0].Snapshot}); err != nil || restored.Target != trees["b"] {
		t.Fatalf("%+v %v", restored, err)
	}
	listed("undo")
	fixtureGit(t, trees["a"]+"-moved", "worktree", "repair")
	if branch := fixtureGit(t, trees["a"]+"-moved", "branch", "--show-current"); branch != "a/foo" {
		t.Errorf("the tree is on %q", branch)
	}
	if list := fixtureGit(t, f.main, "worktree", "list"); !strings.Contains(list, trees["a"]+"-moved ") {
		t.Errorf("the tree was not repaired:\n%s", list)
	}
}

// A path that is a link holds nothing to free: only the link would go.
func TestCleanDoesNotFreeALinkToItsTree(t *testing.T) {
	f, trees := namesakes(t, "b")
	if err := os.Rename(trees["b"], trees["b"]+"-moved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(trees["b"]+"-moved", trees["b"]); err != nil {
		t.Fatal(err)
	}
	if plans := f.plan(WorktreeCleanPlanRequest{Selector: trees["b"]}).Plans; len(plans) != 1 || !strings.Contains(plans[0].Blocked, "link") {
		t.Fatalf("%+v", plans)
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
	if err := RecordRestoredTree(ctx, recovery, reports[0].Snapshot, restored); err != nil {
		t.Fatal(err)
	}
	if got := f.recorded("foo"); got.Path != trees["a"] {
		t.Fatalf("%+v", got)
	}
	if plans := f.plan(WorktreeCleanPlanRequest{All: true}).Plans; len(plans) != 0 {
		t.Fatalf("%+v", plans)
	}
}
