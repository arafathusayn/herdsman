package daemon

import (
	"context"
	"errors"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/hc/hctest"
	"github.com/arafathusayn/herdsman/internal/runtime"
	"github.com/arafathusayn/herdsman/internal/runtime/core"
)

// oldAgent is a process that stands in for the agent of a task, and the record of
// it in the account of the fixture.
type oldAgent struct {
	*cleanFixture
	process *exec.Cmd
	row     store.Execution
}

func newOldAgent(t *testing.T, f *cleanFixture, task, folder string) *oldAgent {
	t.Helper()
	process := exec.Command("/bin/sleep", "600")
	process.Dir = "/"
	if err := process.Start(); err != nil {
		t.Fatal(err)
	}
	a := &oldAgent{cleanFixture: f, process: process}
	t.Cleanup(a.end)
	evidence, err := core.Evidence(core.SystemProcs{}, process.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	a.row = store.Execution{ID: runtime.NewExecutionID(), SchemaVersion: runtime.SchemaVersion, Repo: f.main, Agent: task, Role: "task-agent", LaunchIntent: "task:" + task,
		Backend: runtime.BackendCore, EndpointID: "core-1", TerminalAddress: "t1", PID: int64(evidence.PID), ProcessStart: evidence.Start, Cwd: folder, HarnessKind: "claude",
		DesiredState: "running", Process: "live", Readiness: "waiting", Program: "unknown", Visibility: "unverified", Orchestration: "active",
		AppBinding: `{"socket":"/tmp/the core.sock"}`}
	return a
}

func (a *oldAgent) end() {
	_ = a.process.Process.Kill()
	_ = a.process.Wait()
}

func (a *oldAgent) save(row store.Execution) {
	a.t.Helper()
	path := accountIn(a.svc.StateDir)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		a.t.Fatal(err)
	}
	c, err := store.Open(path, store.Writer, store.KindAccount)
	if err != nil {
		a.t.Fatal(err)
	}
	defer c.Close()
	if _, err := store.PutExecution(c, row, 1); err != nil {
		a.t.Fatal(err)
	}
}

// state is what is in the folder of the account. The -shm is not data.
func (f *cleanFixture) state() map[string]string {
	f.t.Helper()
	all := map[string]string{}
	found, err := filepath.Glob(filepath.Join(filepath.Dir(accountIn(f.svc.StateDir)), "*"))
	if err != nil {
		f.t.Fatal(err)
	}
	for _, path := range found {
		if !strings.HasSuffix(path, "-shm") {
			all[filepath.Base(path)] = mustRead(f.t, path)
		}
	}
	return all
}

// The agent has left the worktree, so nothing in the ledger shows it. The tree
// stays, also with force, and the other trees go.
func TestCleanLeavesATreeWhoseAgentLives(t *testing.T) {
	f := newCleanFixture(t, "[]")
	tree, _ := f.addTask("one", true, time.Unix(1000, 0))
	other, _ := f.addTask("two", true, time.Unix(1000, 0))
	before := f.plan(WorktreeCleanPlanRequest{Selector: "one"})
	if _, err := os.Lstat(f.svc.StateDir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the plan made a state folder: %v", err)
	}
	a := newOldAgent(t, f, "one", tree)
	a.save(a.row)
	had := f.state()
	plan := f.plan(WorktreeCleanPlanRequest{Selector: "one"}).Plans[0]
	for _, want := range []string{"agent of task one", "terminal t1", "process " + strconv.FormatInt(a.row.PID, 10), "HC_SOCKET='/tmp/the core.sock' hc kill t1"} {
		if !strings.Contains(plan.Blocked, want) {
			t.Errorf("%q does not say %q", plan.Blocked, want)
		}
	}
	if strings.Contains(plan.Blocked, "teardown") || len(plan.Running) != 0 {
		t.Errorf("it advises what cannot help: %+v", plan)
	}
	for _, req := range []WorktreeCleanPlanRequest{{All: true}, {Merged: true}} {
		for _, p := range f.plan(req).Plans {
			if (p.Blocked != "") != (p.Task == "one") {
				t.Errorf("%+v: %s is blocked by %q", req, p.Task, p.Blocked)
			}
		}
	}
	if !maps.Equal(f.state(), had) {
		t.Error("a plan changed the account")
	}
	// The plan was made before the agent started.
	clean := WorktreeCleanRequest{Dir: f.main, Trees: plannedTrees(t, before.Plans), Force: true, PullRequestHeads: map[string]string{}}
	resp, err := f.svc.Clean(context.Background(), clean)
	if err != nil || len(resp.Reports) != 1 || !strings.Contains(resp.Reports[0].Error, "still runs (terminal t1") {
		t.Fatalf("%+v %v", resp, err)
	}
	for _, path := range []string{tree, other} {
		if _, err := os.Lstat(path); err != nil {
			t.Error(err)
		}
	}
	if ended, err := syscall.Wait4(a.process.Process.Pid, nil, syscall.WNOHANG, nil); ended != 0 || err != nil {
		t.Errorf("the agent was ended: %d %v", ended, err)
	}
	// The record still says that it runs. The process decides.
	a.end()
	if resp, err = f.svc.Clean(context.Background(), clean); err != nil || resp.Reports[0].Error != "" {
		t.Fatalf("after the end of the agent: %+v %v", resp, err)
	}
	if _, err := os.Lstat(tree); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the worktree is still there: %v", err)
	}
}

// An agent is the task's by repository and name, or by the folder it was started
// in. Only a process with the recorded start time is that agent.
func TestWhichAgentKeepsAWorktree(t *testing.T) {
	for name, c := range map[string]struct {
		edit    func(a *oldAgent, tree string)
		blocked bool
	}{
		"moved worktree":        {func(a *oldAgent, _ string) { a.row.Cwd = filepath.Join(a.root, "old place") }, true},
		"repository by a link":  {func(a *oldAgent, _ string) { a.row.Cwd, a.row.Repo = "/", a.link(a.main) }, true},
		"another task's folder": {func(a *oldAgent, tree string) { a.row.Agent, a.row.Cwd = "other", a.link(tree) }, true},
		"stopped on record":     {func(a *oldAgent, _ string) { a.row.DesiredState, a.row.Process = "stopped", "finished" }, true},
		"another repository":    {func(a *oldAgent, _ string) { a.row.Repo, a.row.Cwd = filepath.Join(a.root, "other"), "/" }, false},
		"another task":          {func(a *oldAgent, _ string) { a.row.Agent, a.row.Cwd = "other", "/" }, false},
		"agent of a route":      {func(a *oldAgent, _ string) { a.row.Route, a.row.Role = "harbor", "orchestrator" }, false},
		"number used again":     {func(a *oldAgent, _ string) { a.row.ProcessStart = core.StartString(time.Unix(1000, 0)) }, false},
		"never registered":      {func(a *oldAgent, _ string) { a.row.PID, a.row.ProcessStart = 0, "" }, false},
	} {
		t.Run(name, func(t *testing.T) {
			f := newCleanFixture(t, "[]")
			tree, _ := f.addTask("one", true, time.Unix(1000, 0))
			a := newOldAgent(t, f, "one", tree)
			c.edit(a, tree)
			a.save(a.row)
			if got := f.plan(WorktreeCleanPlanRequest{Selector: "one"}).Plans[0].Blocked; (got != "") != c.blocked {
				t.Errorf("blocked by %q", got)
			}
		})
	}
}

// link is another path to a folder of the fixture.
func (f *cleanFixture) link(folder string) string {
	f.t.Helper()
	path := filepath.Join(f.root, "link")
	if err := os.Symlink(f.root, path); err != nil {
		f.t.Fatal(err)
	}
	return path + strings.TrimPrefix(folder, f.root)
}

// A list of merged trees does not name each task that somebody still works on.
func TestAMergedListLeavesOutAnUnmergedTreeWithItsAgent(t *testing.T) {
	f := newCleanFixture(t, "[]")
	tree, _ := f.addTask("one", false, time.Unix(1000, 0))
	a := newOldAgent(t, f, "one", tree)
	a.save(a.row)
	if plans := f.plan(WorktreeCleanPlanRequest{Merged: true}).Plans; len(plans) != 0 {
		t.Errorf("listed: %+v", plans)
	}
}

type unreadableProcs struct{ core.SystemProcs }

func (unreadableProcs) Identify(int) (time.Time, error) { return time.Time{}, errors.New("no table") }

// What cannot be read is no proof that the agent has ended. Nothing is removed and
// nothing is converted.
func TestCleanStopsWhenTheAgentsCannotBeRead(t *testing.T) {
	newest := store.Newest(store.KindAccount)
	for name, c := range map[string]struct {
		spoil func(t *testing.T, a *oldAgent)
		want  error
		says  string
	}{
		"older data": {func(t *testing.T, a *oldAgent) { accountOf(newest-1, true)(t, accountIn(a.svc.StateDir)) }, store.ErrSchemaOlder, ""},
		"newer data": {func(t *testing.T, a *oldAgent) { accountOf(newest+1, true)(t, accountIn(a.svc.StateDir)) }, store.ErrSchemaNewer, "install"},
		"no database": {func(t *testing.T, a *oldAgent) {
			if err := os.WriteFile(accountIn(a.svc.StateDir), []byte("something else"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, nil, "cannot be read"},
		"no process table": {func(_ *testing.T, a *oldAgent) { a.svc.Procs = unreadableProcs{} }, nil, "no table"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newCleanFixture(t, "[]")
			tree, _ := f.addTask("one", true, time.Unix(1000, 0))
			a := newOldAgent(t, f, "one", tree)
			a.save(a.row)
			c.spoil(t, a)
			had := f.state()
			_, err := f.svc.CleanPlan(context.Background(), WorktreeCleanPlanRequest{Dir: f.main, Selector: "one"})
			if err == nil || c.want != nil && !errors.Is(err, c.want) || !strings.Contains(err.Error(), c.says) {
				t.Errorf("err = %v", err)
			}
			if !maps.Equal(f.state(), had) {
				t.Error("the data changed")
			}
			if _, err := os.Lstat(tree); err != nil {
				t.Error(err)
			}
		})
	}
	t.Run("an empty file", func(t *testing.T) {
		f := newCleanFixture(t, "[]")
		f.addTask("one", true, time.Unix(1000, 0))
		if err := os.MkdirAll(filepath.Dir(accountIn(f.svc.StateDir)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(accountIn(f.svc.StateDir), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		f.plan(WorktreeCleanPlanRequest{Selector: "one"})
	})
}

// A command that cannot read the data names the export before the start, as up does.
func TestUnreadAgentsHaveAWayOn(t *testing.T) {
	c := newEnsureCase(t, "linux")
	r := &repository{service: &WorktreeService{StateDir: c.ph}}
	read := func(want error) error {
		t.Helper()
		had := c.files()
		_, err := r.liveAgent("one", "")
		if !errors.Is(err, ErrAgentsUnread) || want != nil && !errors.Is(err, want) {
			t.Fatalf("err = %v", err)
		}
		if !maps.Equal(c.files(), had) {
			t.Error("the data changed")
		}
		return err
	}
	olderData(c)
	older := read(store.ErrSchemaOlder)
	says(t, c.advice().Unread(older).Error(), "from an earlier herdsman", "The daemon is not running (socket "+SocketPath(c.ph)+")", "herdsman export <new folder>", " daemon ", "not", "to migrate it")
	// Without its side files, nothing says which version the data has.
	c.dropSides("-wal", "-shm")
	says(t, c.advice().Unread(read(nil)).Error(), "is missing", "If an earlier herdsman ran here last", "make an export", " daemon ", "not", "(start the daemon)")
	c.clear()
	accountOf(store.Newest(store.KindAccount)+1, true)(t, c.account())
	says(t, c.advice().Unread(read(store.ErrSchemaNewer)).Error(), "newer than this herdsman", "; install ", "not", "export")
	other := errors.New("something else")
	if got := c.advice().Unread(other); got != other {
		t.Errorf("another error became %v", got)
	}
	// A daemon that answers has read its data, so nobody is told to start one.
	socket, err := net.Listen("unix", SocketPath(c.ph))
	if err != nil {
		t.Fatal(err)
	}
	defer socket.Close()
	says(t, c.advice().Unread(older).Error(), "from an earlier herdsman", "herdsman daemon status", "not", "is not running", "daemon install")
}

// An agent that outlived its worktree would become the agent of the new one, with
// its old command and prompt.
func TestNewRefusesWhileAnAgentOfAnEarlierWorktreeLives(t *testing.T) {
	h, w := newCoreHarness(t)
	w.OpenApp()
	h.setDefaultBackend(runtime.BackendCore)
	_, repo := shareRepo(t, "")
	s := h.d.worktrees
	req := WorktreeNewRequest{Dir: repo, Task: "one", Base: "main", NoSetup: true, Agent: "claude"}
	made, err := s.New(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	// The same request again, as after a lost connection, hears of the worktree.
	if _, err := s.New(context.Background(), req); err == nil || !strings.Contains(err.Error(), "is already the worktree of one") {
		t.Errorf("a repeated request: %v", err)
	}
	gitIn(t, repo, "worktree", "remove", "--force", made.Path)
	if err := os.MkdirAll(made.Path, 0o700); err != nil {
		t.Fatal(err)
	}
	writeShareFile(t, filepath.Join(made.Path, "mine"), "")
	req.Clobber, req.Agent = true, "claude --model other"
	if _, err := s.New(context.Background(), req); err == nil || !strings.Contains(err.Error(), "still runs (terminal ") {
		t.Fatalf("a new worktree beside the old agent: %v", err)
	}
	if !exists(filepath.Join(made.Path, "mine")) || w.Core.Calls("terminal.run") != 1 || len(w.Core.Live()) != 1 {
		t.Errorf("something changed: %d terminals were started, %d live", w.Core.Calls("terminal.run"), len(w.Core.Live()))
	}
	// Without an agent there is nothing to take over.
	gitIn(t, repo, "branch", "-q", "-D", "feat/one")
	free := req
	free.Agent = ""
	if _, err := s.New(context.Background(), free); err != nil {
		t.Errorf("a worktree without an agent: %v", err)
	}
}

// After a kill by a signal and after its own restart, herdr-core opens a shell in
// the terminal of the agent. Teardown and down do not know that shell.
func TestCleanNamesTheTerminalOfAShell(t *testing.T) {
	f := newCleanFixture(t, "[]")
	tree, _ := f.addTask("one", true, time.Unix(1000, 0))
	f.addTask("two", true, time.Unix(1000, 0))
	ledgerService = NewLedgerService() // It looks at the machine. The fixture puts it back.
	fake := hctest.Start(t)
	a := newOldAgent(t, f, "one", tree)
	a.end()
	// The shell has left the worktree. What it started is there. The shell
	// that starts it ends at once, so nobody has to wait for its end.
	start := exec.Command("/bin/sh", "-c", `/bin/sh -c '(cd "$1" && exec /bin/sleep 600) & wait' sh "$1" > /dev/null 2>&1 & echo $!`, "sh", tree)
	start.Dir, start.SysProcAttr = "/", &syscall.SysProcAttr{Setpgid: true}
	out, err := start.Output()
	if err != nil {
		t.Fatal(err)
	}
	shell, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		t.Fatal(err)
	}
	end := func() { _ = syscall.Kill(-start.Process.Pid, syscall.SIGKILL) }
	t.Cleanup(end)
	a.row.EndpointID, a.row.AppBinding = fake.ID, `{"socket":"`+fake.Socket+`"}`
	a.row.TerminalAddress = fake.AddPID(nil, uint32(shell))
	a.save(a.row)
	plan := func() WorktreeCleanPlan {
		t.Helper()
		return f.plan(WorktreeCleanPlanRequest{Selector: "one"}).Plans[0]
	}
	for deadline := time.Now().Add(10 * time.Second); len(plan().Running) == 0; {
		if time.Now().After(deadline) {
			t.Fatal("the process in the worktree is not seen")
		}
	}
	want := "its terminal " + a.row.TerminalAddress + " still runs process " + strconv.Itoa(shell)
	if got := plan().Blocked; !strings.Contains(got, want) || !strings.Contains(got, "HC_SOCKET="+fake.Socket+" hc kill "+a.row.TerminalAddress) {
		t.Errorf("%q does not say %q and the way on", got, want)
	}
	if other := f.plan(WorktreeCleanPlanRequest{Selector: "two"}).Plans[0]; other.Blocked != "" {
		t.Errorf("another task: %q", other.Blocked)
	}
	// What runs in the worktree is not of this terminal, so the usual advice stays.
	fake.Mutate(a.row.TerminalAddress, func(t map[string]any) { t["pid"] = uint32(1) })
	if got := plan(); got.Blocked != "" || len(got.Running) == 0 {
		t.Errorf("a process of its own: %+v", got)
	}
	fake.Mutate(a.row.TerminalAddress, func(t map[string]any) { t["pid"] = uint32(shell) })
	fake.Wipe("another core")
	if got := plan(); got.Blocked != "" || len(got.Running) == 0 {
		t.Errorf("a core that is another one now: %+v", got)
	}
	end()
	for deadline := time.Now().Add(10 * time.Second); len(plan().Running) != 0; {
		if time.Now().After(deadline) {
			t.Fatalf("after the end of the shell: %+v", plan())
		}
	}
}

// The start would be refused after the worktree is made. It is refused before, with
// the way on.
func TestNewNamesTheTerminalOfAShell(t *testing.T) {
	h, w := newCoreHarness(t)
	w.OpenApp()
	h.setDefaultBackend(runtime.BackendCore)
	_, repo := shareRepo(t, "")
	s := h.d.worktrees
	req := WorktreeNewRequest{Dir: repo, Task: "one", Base: "main", NoSetup: true, Agent: "claude"}
	made, err := s.New(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := s.executions()
	if err != nil || len(rows) != 1 || rows[0].PID == 0 {
		t.Fatalf("%+v %v", rows, err)
	}
	address := rows[0].TerminalAddress
	gitIn(t, repo, "worktree", "remove", "--force", made.Path)
	gitIn(t, repo, "branch", "-q", "-D", "feat/one")
	if err := w.Procs.Signal(int(rows[0].PID), syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	w.SetProcess(address, 4242)
	_, err = s.New(context.Background(), req)
	if err == nil || !strings.Contains(err.Error(), "its terminal "+address+" still runs process 4242") || !strings.Contains(err.Error(), "hc kill "+address) {
		t.Fatalf("err = %v", err)
	}
	if exists(made.Path) || w.Core.Calls("terminal.run") != 1 {
		t.Error("something was made")
	}
	other := req
	other.Task = "two"
	if _, err := s.New(context.Background(), other); err != nil {
		t.Errorf("another task: %v", err)
	}
	// Without a shell this check has nothing to say, and the start decides as before.
	w.Core.Mutate(address, func(t map[string]any) { t["state"] = "finished" })
	if _, err := s.New(context.Background(), req); err != nil && strings.Contains(err.Error(), "still runs process") {
		t.Errorf("after the end of the terminal: %v", err)
	}
}
