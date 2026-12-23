package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/ops"
	"github.com/arafathusayn/herdsman/internal/wtree"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
	"github.com/arafathusayn/herdsman/sdk/rpc"
)

func taskRepo(t *testing.T) (repo string, environ []string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo = filepath.Join(root, "work", "repo")
	os.MkdirAll(repo, 0o755)
	for _, args := range [][]string{
		{"init", "-q", "-b", "main"},
		{"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "--allow-empty", "-m", "first"},
	} {
		if out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	return repo, []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + root, "XDG_CONFIG_HOME=" + filepath.Join(root, "config"),
		"HERDR_SOCKET_PATH=" + filepath.Join(root, "none.sock"), "CALLER_ONLY=from-caller",
	}
}

func TestNewAndGoThroughTheDaemon(t *testing.T) {
	sdk := dialHarness(t, newHarness(t))
	repo, environ := taskRepo(t)
	ctx := context.Background()
	made, err := sdk.Task.New(ctx, &daemonv1.TaskServiceNewRequest{Dir: repo, Task: "one", NoSetup: true, Environ: environ})
	if err != nil {
		t.Fatal(err)
	}
	if made.GetTask() != "one" || made.GetBranch() != "feat/one" || made.GetSchemaVersion() != worktreeSchemaVersion {
		t.Fatalf("%+v", made)
	}
	if _, err := os.Stat(filepath.Join(made.GetPath(), ".git")); err != nil {
		t.Fatal(err)
	}
	found, err := sdk.Task.Go(ctx, &daemonv1.TaskServiceGoRequest{Dir: repo, Selector: "one", Environ: environ})
	if err != nil || found.GetPath() != made.GetPath() || found.GetCreated() {
		t.Fatalf("%+v %v", found, err)
	}
}

func TestNewRunsHooksInTheCallersEnvironment(t *testing.T) {
	sdk := dialHarness(t, newHarness(t))
	repo, environ := taskRepo(t)
	config := `{"hooks":{"pre-start":"echo \"$CALLER_ONLY\" > seen"}}`
	if err := os.WriteFile(filepath.Join(filepath.Dir(repo), "herdsman.config.json"), []byte(config), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	service := (&WorktreeService{}).forCaller(environ)
	if _, err := service.Hook(ctx, WorktreeHookRequest{Dir: repo, Type: "pre-start", Approve: true}); err != nil {
		t.Fatal(err)
	}
	made, err := sdk.Task.New(ctx, &daemonv1.TaskServiceNewRequest{Dir: repo, Task: "one", NoSetup: true, Environ: environ})
	if err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(filepath.Join(made.GetPath(), "seen")); string(data) != "from-caller\n" {
		t.Fatalf("%q", data)
	}
}

func TestNewReportsAFailureAsARefusal(t *testing.T) {
	sdk := dialHarness(t, newHarness(t))
	_, environ := taskRepo(t)
	_, err := sdk.Task.New(context.Background(), &daemonv1.TaskServiceNewRequest{Dir: "relative", Task: "one", Environ: environ})
	var failure *rpc.Error
	if !errors.As(err, &failure) || failure.Code != rpc.FailedPrecondition {
		t.Fatalf("%v", err)
	}
}

func TestLocalTaskServiceServesTheSameCalls(t *testing.T) {
	repo, environ := taskRepo(t)
	made, err := LocalTaskService().New(context.Background(), &daemonv1.TaskServiceNewRequest{Dir: repo, Task: "one", NoSetup: true, Environ: environ})
	if err != nil || made.GetBranch() != "feat/one" {
		t.Fatalf("%+v %v", made, err)
	}
}

func awaitWorktreeRow(t *testing.T, repo, task string) string {
	t.Helper()
	state, err := wtree.OpenState(filepath.Join(repo, ".git"))
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()
	deadline := time.Now().Add(20 * time.Second)
	for {
		rows, err := state.Worktrees(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range rows {
			if row.Task == task {
				return row.Path
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("no record of %s: %+v", task, rows)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// A crash after the tree exists and before it is recorded must not strand it:
// the restarted daemon sees the tree and writes the record, once.
func TestACrashBetweenTheTreeAndItsRecordIsFinishedOnRestart(t *testing.T) {
	h := newHarness(t)
	h.stop()
	var crashed atomic.Bool
	h.cfg.OpsFault = func(point string) {
		if strings.HasPrefix(point, "step:") && strings.HasSuffix(point, ":applied") && crashed.CompareAndSwap(false, true) {
			panic("crash after the first effect")
		}
	}
	h.start()
	repo, environ := taskRepo(t)
	sdk := dialHarness(t, h)
	if _, err := sdk.Task.New(context.Background(), &daemonv1.TaskServiceNewRequest{Dir: repo, Task: "one", NoSetup: true, Environ: environ}); err == nil {
		t.Fatal("the crash did not reach the caller")
	}
	if !crashed.Load() {
		t.Fatal("no crash")
	}
	state, err := wtree.OpenState(filepath.Join(repo, ".git"))
	if err != nil {
		t.Fatal(err)
	}
	rows, _ := state.Worktrees(context.Background())
	state.Close()
	if len(rows) != 0 {
		t.Fatalf("recorded before the crash: %+v", rows)
	}
	h.stop()
	h.cfg.OpsFault = nil
	h.start()
	path := awaitWorktreeRow(t, repo, "one")
	if _, err := os.Stat(filepath.Join(path, ".git")); err != nil {
		t.Fatal(err)
	}
	listing, err := exec.Command("git", "-C", repo, "worktree", "list", "--porcelain").Output()
	if err != nil || strings.Count(string(listing), path) != 1 {
		t.Fatalf("%s %v", listing, err)
	}
}

// A crash after the branch is made and before its worktree is leaves a branch
// that nothing shows to be the task's. The next call says how to go on.
func TestACrashBetweenTheBranchAndItsTreeIsExplained(t *testing.T) {
	h := newHarness(t)
	h.stop()
	repo, environ := taskRepo(t)
	h.cfg.OpsFault = func(point string) {
		if point == "step:0:intended" {
			_ = exec.Command("git", "-C", repo, "branch", "feat/one").Run()
			panic("crash after the branch")
		}
	}
	h.start()
	ctx, request := context.Background(), &daemonv1.TaskServiceNewRequest{Dir: repo, Task: "one", NoSetup: true, Environ: environ}
	if _, err := dialHarness(t, h).Task.New(ctx, request); err == nil {
		t.Fatal("the crash did not reach the caller")
	}
	h.stop()
	h.cfg.OpsFault = nil
	h.start()
	sdk := dialHarness(t, h)
	_, err := sdk.Task.New(ctx, request)
	// The restarted daemon tries the interrupted call again first.
	for deadline := time.Now().Add(20 * time.Second); err != nil && strings.Contains(err.Error(), "is held by operation") && time.Now().Before(deadline); {
		time.Sleep(20 * time.Millisecond)
		_, err = sdk.Task.New(ctx, request)
	}
	if err == nil || !strings.Contains(err.Error(), "already exists") || !strings.Contains(err.Error(), branchAdvice(t, repo, "feat/one")) {
		t.Fatalf("%v", err)
	}
	request.Task = "two"
	if _, err := sdk.Task.New(ctx, request); err != nil {
		t.Fatal(err)
	}
}

// branchAdvice is what the error of a task that is not made says of its branch.
func branchAdvice(t *testing.T, repo, branch string) string {
	t.Helper()
	return "; the branch " + branch + " is there: it is at " + fixtureGit(t, repo, "rev-parse", "refs/heads/"+branch) +
		", and a new task does not go on from it; look at it with git branch -vv, and give the task another name"
}

// Of some hundred calls that add worktrees at the same time git fails one, so
// it takes a loop (-count) to see this fail when a call is not repeated.
func TestTasksMadeAtTheSameTimeAreAllMade(t *testing.T) {
	sdk := dialHarness(t, newHarness(t))
	repo, environ := taskRepo(t)
	newTask := func(task string) {
		made, err := sdk.Task.New(context.Background(), &daemonv1.TaskServiceNewRequest{Dir: repo, Task: task, NoSetup: true, Environ: environ})
		if err != nil {
			t.Errorf("%s: %v", task, err)
		} else if _, err := os.Stat(filepath.Join(made.GetPath(), ".git")); err != nil {
			t.Error(err)
		}
	}
	newTask("first") // Creates the repository's state.
	for round := range 3 {
		var all sync.WaitGroup
		for i := range 12 {
			all.Go(func() { newTask(fmt.Sprintf("t%d-%d", round, i)) })
		}
		all.Wait()
	}
}

// halfTree puts what git has written of another worktree when its commondir
// file is still empty into the repository. The result takes it away again.
func halfTree(t *testing.T, repo string) func() {
	t.Helper()
	admin := filepath.Join(repo, ".git", "worktrees", "half")
	if err := os.MkdirAll(admin, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{"gitdir": filepath.Join(filepath.Dir(repo), "half", ".git") + "\n", "commondir": ""} {
		if err := os.WriteFile(filepath.Join(admin, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return func() { _ = os.RemoveAll(admin) }
}

// Git makes the branch before it fails on another worktree that is half made.
func TestATaskIsMadeBesideAWorktreeThatIsHalfMade(t *testing.T) {
	for name, gitOnly := range map[string]bool{"through herdr or git": false, "through git": true} {
		t.Run(name, func(t *testing.T) {
			repo, environ := taskRepo(t)
			service := (&WorktreeService{}).forCaller(environ)
			ctx := context.Background()
			r, err := service.open(ctx, repo)
			if err != nil {
				t.Fatal(err)
			}
			defer r.close()
			spec := treeSpec{Main: r.main, Task: "t", Branch: "feat/t", Path: filepath.Join(filepath.Dir(repo), "tree"), Start: "main", GitOnly: gitOnly}
			finish := halfTree(t, repo)
			go func() {
				for !r.branchExists(ctx, spec.Branch) {
					time.Sleep(5 * time.Millisecond)
				}
				time.Sleep(50 * time.Millisecond)
				finish()
			}()
			if err := service.makeTree(ctx, r, spec, &WorktreeNewResponse{}); err != nil {
				t.Fatal(err)
			}
			if out, err := r.git.Run(ctx, spec.Path, "symbolic-ref", "--short", "HEAD"); err != nil || string(out.Stdout) != "feat/t\n" {
				t.Fatalf("on %q, %v", out.Stdout, err)
			}
		})
	}
}

func TestTheProbeWaitsForAWorktreeThatIsHalfMade(t *testing.T) {
	repo, _ := taskRepo(t)
	spec, err := json.Marshal(treeSpec{Main: repo, Branch: "feat/t", Path: filepath.Join(filepath.Dir(repo), "tree")})
	if err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(500*time.Millisecond, halfTree(t, repo))
	if got, _, err := (&taskJournal{}).effects()[effectTree].Probe(context.Background(), ops.Step{StepSpec: ops.StepSpec{Spec: string(spec)}}); err != nil || got != ops.Absent {
		t.Fatalf("%v %v", got, err)
	}
}

// A branch that was there before is other work, and stays refused.
func TestATaskNeverTakesABranchThatWasThere(t *testing.T) {
	repo, environ := taskRepo(t)
	service := (&WorktreeService{}).forCaller(environ)
	r, err := service.open(context.Background(), repo)
	if err != nil {
		t.Fatal(err)
	}
	defer r.close()
	if out, err := exec.Command("git", "-C", repo, "branch", "feat/t").CombinedOutput(); err != nil {
		t.Fatalf("%s", out)
	}
	time.AfterFunc(100*time.Millisecond, halfTree(t, repo))
	spec := treeSpec{Main: r.main, Task: "t", Branch: "feat/t", Path: filepath.Join(filepath.Dir(repo), "tree"), Start: "main", GitOnly: true}
	if err := service.makeTree(context.Background(), r, spec, &WorktreeNewResponse{}); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("%v", err)
	}
	if _, err := os.Lstat(spec.Path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("made a worktree of it: %v", err)
	}
}

// A task whose branch moved before it was checked out starts at another commit
// than it was asked for. That is told, and nothing is recorded.
func TestATaskIsNotRecordedAtAnotherCommit(t *testing.T) {
	sdk := dialHarness(t, newHarness(t))
	for _, name := range []string{"through the daemon", "without it"} {
		t.Run(name, func(t *testing.T) {
			repo, environ := taskRepo(t)
			ctx := context.Background()
			r, err := (&WorktreeService{}).forCaller(environ).open(ctx, repo)
			if err != nil {
				t.Fatal(err)
			}
			defer r.close()
			other := fixtureGit(t, repo, "commit-tree", "-p", "main", "-m", "other", "main^{tree}")
			finish := halfTree(t, repo)
			go func() {
				for !r.branchExists(ctx, "feat/t") {
					time.Sleep(5 * time.Millisecond)
				}
				if _, err := r.git.Run(ctx, repo, "update-ref", "refs/heads/feat/t", other); err != nil {
					t.Error(err)
				}
				finish()
			}()
			service := LocalTaskService()
			if name == "through the daemon" {
				service = sdk.Task
			}
			_, err = service.New(ctx, &daemonv1.TaskServiceNewRequest{Dir: repo, Task: "t", NoSetup: true, Environ: environ})
			if err == nil || !strings.Contains(err.Error(), other) || !strings.Contains(err.Error(), fixtureGit(t, repo, "rev-parse", "main")) {
				t.Fatalf("%v", err)
			}
			if rows, err := r.state.Worktrees(ctx); err != nil || len(rows) != 0 {
				t.Fatalf("%+v %v", rows, err)
			}
			if at := fixtureGit(t, repo, "rev-parse", "refs/heads/feat/t"); at != other {
				t.Fatalf("the branch is at %s", at)
			}
		})
	}
}

// One of git's hooks can commit in the new worktree, which started right.
func TestAHookMayCommitInANewWorktree(t *testing.T) {
	repo, environ := taskRepo(t)
	hook := "#!/bin/sh\ngit -c user.name=t -c user.email=t@t commit -q --allow-empty -m hook\n"
	if err := os.WriteFile(filepath.Join(repo, ".git", "hooks", "post-checkout"), []byte(hook), 0o755); err != nil {
		t.Fatal(err)
	}
	made, err := LocalTaskService().New(context.Background(), &daemonv1.TaskServiceNewRequest{Dir: repo, Task: "t", NoSetup: true, Environ: environ})
	if err != nil || fixtureGit(t, made.GetPath(), "log", "-1", "--format=%s") != "hook" {
		t.Fatalf("%+v %v", made, err)
	}
}

// A worktree that cannot be made leaves the branch, because something else can
// have come to use it. The error tells where it is and how to go on.
func TestTheBranchOfATaskThatIsNotMadeIsExplained(t *testing.T) {
	for name, during := range map[string]string{ // What a hook does once the branch is there.
		"nothing else uses it": ":",
		"it moved":             "git update-ref refs/heads/feat/t $(git -c user.name=t -c user.email=t@t commit-tree -p main -m other 'main^{tree}')",
		"a worktree is on it":  "git worktree add -q ../elsewhere feat/t",
		"a bisect uses it":     "unset GIT_DIR; git switch -q feat/t; git bisect start -q; git switch -q --detach",
	} {
		t.Run(name, func(t *testing.T) {
			repo, environ := taskRepo(t)
			service := (&WorktreeService{}).forCaller(environ)
			r, err := service.open(context.Background(), repo)
			if err != nil {
				t.Fatal(err)
			}
			defer r.close()
			hook := "#!/bin/sh\nread -r old new ref\nif test \"$1 $ref\" = 'committed refs/heads/feat/t' && test ! -e .git/once; then touch .git/once; " + during + "; fi\n"
			if err := os.WriteFile(filepath.Join(repo, ".git", "hooks", "reference-transaction"), []byte(hook), 0o755); err != nil {
				t.Fatal(err)
			}
			blocked := filepath.Join(filepath.Dir(repo), "file")
			if err := os.WriteFile(blocked, nil, 0o644); err != nil {
				t.Fatal(err)
			}
			spec := treeSpec{Main: r.main, Task: "t", Branch: "feat/t", Path: filepath.Join(blocked, "tree"), Start: "main", GitOnly: true}
			err = service.makeTree(context.Background(), r, spec, &WorktreeNewResponse{})
			if err == nil {
				t.Fatal("made it below a file")
			}
			if !strings.HasSuffix(err.Error(), branchAdvice(t, repo, "feat/t")) {
				t.Errorf("%v", err)
			}
		})
	}
}

// A branch that was there, as that of a pull request, can move between two
// calls, so its worktree is asked for once.
func TestAWorktreeOnABranchThatExistsIsAskedForOnce(t *testing.T) {
	for name, gitOnly := range map[string]bool{"through herdr or git": false, "through git": true} {
		t.Run(name, func(t *testing.T) {
			repo, environ := taskRepo(t)
			service := (&WorktreeService{}).forCaller(environ)
			ctx := context.Background()
			r, err := service.open(ctx, repo)
			if err != nil {
				t.Fatal(err)
			}
			defer r.close()
			fixtureGit(t, repo, "branch", "topic")
			time.AfterFunc(500*time.Millisecond, halfTree(t, repo))
			spec := treeSpec{Main: r.main, Task: "t", Branch: "topic", Path: filepath.Join(filepath.Dir(repo), "tree"), GitOnly: gitOnly}
			if err := service.makeTree(ctx, r, spec, &WorktreeNewResponse{}); err == nil || !strings.Contains(err.Error(), "/commondir") {
				t.Fatalf("%v", err)
			}
			if rows, err := r.state.Worktrees(ctx); err != nil || len(rows) != 0 {
				t.Fatalf("%+v %v", rows, err)
			}
		})
	}
}

func TestTreeProbeTellsAbsentMatchingAndForeign(t *testing.T) {
	repo, environ := taskRepo(t)
	service := (&WorktreeService{}).forCaller(environ)
	r, err := service.open(context.Background(), repo)
	if err != nil {
		t.Fatal(err)
	}
	defer r.close()
	path := filepath.Join(filepath.Dir(repo), "tree")
	spec := treeSpec{Main: r.main, Task: "t", Branch: "feat/t", Path: path}
	check := func(want ops.Verdict) {
		t.Helper()
		if got, _, err := probeTree(context.Background(), r, spec, ""); err != nil || got != want {
			t.Fatalf("%v, want %v, %v", got, want, err)
		}
	}
	check(ops.Absent)
	if out, err := exec.Command("git", "-C", repo, "worktree", "add", "-q", "-b", "feat/t", path).CombinedOutput(); err != nil {
		t.Fatalf("%s", out)
	}
	check(ops.Matches)
	spec.Branch = "feat/other"
	check(ops.Different)
	spec.Path = filepath.Join(filepath.Dir(repo), "stray")
	os.Mkdir(spec.Path, 0o755)
	check(ops.Different)
}

func TestTheCallCarriesTheIntegratorRequest(t *testing.T) {
	repo, environ := taskRepo(t)
	made, err := (&worktreeRPC{service: &WorktreeService{}}).New(context.Background(), &daemonv1.TaskServiceNewRequest{Dir: repo, Task: "one", Integrator: true, Environ: environ})
	if err != nil || !slices.ContainsFunc(made.GetWarnings(), func(line string) bool { return strings.Contains(line, "integrator") }) {
		t.Fatalf("%v %v", made, err)
	}
}

func TestTheProbeKnowsATasksOwnClone(t *testing.T) {
	repo, environ := taskRepo(t)
	service := (&WorktreeService{}).forCaller(environ)
	r, err := service.open(context.Background(), repo)
	if err != nil {
		t.Fatal(err)
	}
	defer r.close()
	path := filepath.Join(t.TempDir(), "clone")
	spec := treeSpec{Main: repo, Task: "one", Branch: "feat/one", Path: path, OwnClone: true}
	check := func(want ops.Verdict) {
		t.Helper()
		if got, detail, err := probeTree(context.Background(), r, spec, ""); err != nil || got != want {
			t.Fatalf("%s %q %v", got, detail, err)
		}
	}
	check(ops.Absent)
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
	check(ops.Different)
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", path}, args...)...)
		cmd.Env = environ
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	git("init", "-q", "-b", "other")
	check(ops.Different)
	git("symbolic-ref", "HEAD", "refs/heads/feat/one")
	check(ops.Matches)
}

// Recovery must not take another kind of checkout for the task's own clone,
// even one on the expected branch: the agent's sandbox would open the
// repository it shares.
func TestTheProbeTakesOnlyAnOwnClone(t *testing.T) {
	repo, environ := taskRepo(t)
	service := (&WorktreeService{}).forCaller(environ)
	r, err := service.open(context.Background(), repo)
	if err != nil {
		t.Fatal(err)
	}
	defer r.close()
	dir := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Env = environ
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	worktree, borrowing, own, link := filepath.Join(dir, "worktree"), filepath.Join(dir, "borrowing"), filepath.Join(dir, "own"), filepath.Join(dir, "link")
	git("-C", repo, "worktree", "add", "-q", "-b", "feat/one", worktree)
	git("clone", "-q", "--shared", "-b", "feat/one", repo, borrowing)
	git("clone", "-q", "--no-hardlinks", "-b", "feat/one", repo, own)
	if err := os.Symlink(own, link); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]ops.Verdict{worktree: ops.Different, borrowing: ops.Different, link: ops.Different, own: ops.Matches} {
		spec := treeSpec{Main: repo, Task: "one", Branch: "feat/one", Path: path, OwnClone: true}
		got, detail, err := probeTree(context.Background(), r, spec, "")
		if err != nil || got != want || (want == ops.Different) != strings.Contains(detail, path) {
			t.Errorf("%s: %s %q %v", filepath.Base(path), got, detail, err)
		}
	}
}

func TestLocalTaskServiceRefusesAgentLaunchBeforeCreatingWorktree(t *testing.T) {
	repo, environ := taskRepo(t)
	_, err := LocalTaskService().New(context.Background(), &daemonv1.TaskServiceNewRequest{Dir: repo, Task: "one", Agent: "claude", Environ: environ})
	if err == nil || !strings.Contains(err.Error(), "running daemon") {
		t.Fatalf("%v", err)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(repo), "repo.worktrees", "one")); !os.IsNotExist(err) {
		t.Fatalf("local fallback created a worktree: %v", err)
	}
}

// Recovery can run an operation before Submit returns to its caller.
func TestTaskCreationKeepsResultWhenRecoveryWinsSubmission(t *testing.T) {
	repo, environ := taskRepo(t)
	r, err := (&WorktreeService{}).forCaller(environ).open(context.Background(), repo)
	if err != nil {
		t.Fatal(err)
	}
	defer r.close()
	db, err := store.Open(filepath.Join(shortDir(t), "account.db"), store.Writer, store.KindAccount)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var engine *ops.Engine
	journal := &taskJournal{engine: func() *ops.Engine { return engine }}
	engine = ops.NewEngine(db, ops.Options{Effects: map[string]ops.Effect{
		effectTree: taskResultEffect{journal}, effectRecord: taskResultEffect{},
	}, Fault: func(point string) {
		if point != "submit" {
			return
		}
		all, err := engine.List()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := engine.Drive(context.Background(), all[len(all)-1].ID); err != nil {
			t.Fatal(err)
		}
	}})
	response := WorktreeNewResponse{Base: "main", Warnings: []string{"before creation"}}
	if err := journal.run(context.Background(), r, treeSpec{Main: repo, Task: "one", Path: filepath.Join(repo, "tree"), Branch: "feat/one"}, &response); err != nil {
		t.Fatal(err)
	}
	if !response.Herdr || response.Base != "main" || !slices.Equal(response.Warnings, []string{"before creation", "created"}) {
		t.Fatalf("lost launch metadata: %+v", response)
	}
}

type taskResultEffect struct{ journal *taskJournal }

func (e taskResultEffect) Apply(_ context.Context, st ops.Step) error {
	if e.journal == nil {
		return nil
	}
	result, ok := e.journal.pending.Load(st.Key)
	if !ok {
		return errors.New("recovery ran before the result was published")
	}
	response := result.(*WorktreeNewResponse)
	response.Herdr = true
	response.Warnings = []string{"created"}
	return nil
}
func (taskResultEffect) Probe(context.Context, ops.Step) (ops.Verdict, string, error) {
	return ops.Matches, "", nil
}
