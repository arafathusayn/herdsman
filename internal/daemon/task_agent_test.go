package daemon

import (
	"context"
	"errors"
	"io"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/hc/hctest"
	"github.com/arafathusayn/herdsman/internal/herdrapp"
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

// onCore gives the agent a terminal of its own, with this process, on a core.
func (a *oldAgent) onCore(pid uint32) *hctest.Core {
	a.t.Helper()
	fake := hctest.Start(a.t)
	a.row.EndpointID, a.row.AppBinding = fake.ID, `{"socket":"`+fake.Socket+`"}`
	a.row.TerminalAddress = fake.AddPID(map[string]string{herdrapp.LabelExecution: a.row.ID}, pid)
	return fake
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
	fake := a.onCore(uint32(a.row.PID))
	a.save(a.row)
	had := f.state()
	plan := f.plan(WorktreeCleanPlanRequest{Selector: "one"}).Plans[0]
	for _, want := range []string{"agent of task one", "terminal t1", "process " + strconv.FormatInt(a.row.PID, 10), "\n  HC_SOCKET=" + fake.Socket + " hc kill t1"} {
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
		"no folder":             {func(a *oldAgent, _ string) { a.row.Agent, a.row.Cwd = "other", "" }, false},
		"no repository":         {func(a *oldAgent, _ string) { a.row.Repo, a.row.Cwd = "", "/" }, false},
		"never registered":      {func(a *oldAgent, _ string) { a.row.PID, a.row.ProcessStart = 0, "" }, false},
	} {
		t.Run(name, func(t *testing.T) {
			f := newCleanFixture(t, "[]")
			tree, _ := f.addTask("one", true, time.Unix(1000, 0))
			a := newOldAgent(t, f, "one", tree)
			c.edit(a, tree)
			a.save(a.row)
			// An empty path would be this folder.
			t.Chdir(tree)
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
		"no process table": {func(_ *testing.T, a *oldAgent) { a.svc.Procs = unreadableProcs{} }, nil, "no table\nTry again. When this stays so, look at the process:\n  ps -o"},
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
		_, err := r.liveAgent(t.Context(), "one", "")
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
	// One that may not be asked is no proof that there is none.
	if err := os.Chmod(SocketPath(c.ph), 0); err != nil {
		t.Fatal(err)
	}
	says(t, c.advice().Unread(older).Error(), "herdsman daemon status", "not", "is not running", "daemon install")
	// The second read of one plan has the same way on.
	r.service.Executions = func() ([]store.Execution, error) { return nil, other }
	if _, err := r.shellOf(t.Context(), "one", "", nil); !errors.Is(err, ErrAgentsUnread) || !errors.Is(err, other) {
		t.Errorf("the second read: %v", err)
	}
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

// shellFor starts a shell that has left the worktree. What it started is there. The
// shell that starts it ends at once, so nobody has to wait for its end.
func shellFor(t *testing.T, tree string) (shell int, end func()) {
	t.Helper()
	start := exec.Command("/bin/sh", "-c", `/bin/sh -c '(cd "$1" && exec /bin/sleep 600) & wait' sh "$1" > /dev/null 2>&1 & echo $!`, "sh", tree)
	start.Dir, start.SysProcAttr = "/", &syscall.SysProcAttr{Setpgid: true}
	out, err := start.Output()
	if err != nil {
		t.Fatal(err)
	}
	if shell, err = strconv.Atoi(strings.TrimSpace(string(out))); err != nil {
		t.Fatal(err)
	}
	end = func() { _ = syscall.Kill(-start.Process.Pid, syscall.SIGKILL) }
	t.Cleanup(end)
	return shell, end
}

// After a kill by a signal and after its own restart, herdr-core opens a shell in
// the terminal of the agent. Teardown and down do not know that shell.
func TestCleanNamesTheTerminalOfAShell(t *testing.T) {
	f := newCleanFixture(t, "[]")
	tree, _ := f.addTask("one", true, time.Unix(1000, 0))
	f.addTask("two", true, time.Unix(1000, 0))
	ledgerService = NewLedgerService() // It looks at the machine. The fixture puts it back.
	a := newOldAgent(t, f, "one", tree)
	a.end()
	shell, end := shellFor(t, tree)
	fake := a.onCore(uint32(shell))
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
	// The same shell, in the terminal of another task that was started here.
	there := a.row
	there.Agent = "other"
	f.svc.Executions = func() ([]store.Execution, error) { return []store.Execution{there}, nil }
	says(t, plan().Blocked, "the agent of another task, other of ", "its terminal "+a.row.TerminalAddress+" runs process "+strconv.Itoa(shell), "Look into that terminal", "not", "hc kill")
	// A setup has no agent on record yet, and its end would be the end of the start.
	setup := a.row
	setup.PID, setup.ProcessStart = 0, ""
	f.svc.Executions = func() ([]store.Execution, error) { return []store.Execution{setup}, nil }
	says(t, plan().Blocked, "the setup of the agent of task one can still run (terminal "+a.row.TerminalAddress+", process "+strconv.Itoa(shell)+")", "Wait for its end", "not", "hc kill")
	f.svc.Executions = nil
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

// The process proves that the agent lives. What the recorded address leads to now
// can be somebody else's, so only its own terminal is named for an end.
func TestOnlyTheAgentsOwnTerminalIsNamedForAnEnd(t *testing.T) {
	for name, c := range map[string]struct {
		change func(a *oldAgent, fake *hctest.Core)
		says   string
	}{
		"another core": {func(_ *oldAgent, fake *hctest.Core) { fake.Wipe("another core") }, "does not confirm its terminal"},
		"another process": {func(a *oldAgent, fake *hctest.Core) {
			fake.Mutate("t1", func(t map[string]any) { t["pid"] = uint32(1) })
		}, "does not confirm its terminal"},
		"another execution": {func(a *oldAgent, fake *hctest.Core) {
			fake.Mutate("t1", func(t map[string]any) { t["labels"] = map[string]string{} })
		}, "does not confirm its terminal"},
		"another address": {func(a *oldAgent, fake *hctest.Core) {
			fake.Mutate("t1", func(t map[string]any) { t["address"] = "t9" })
		}, "does not confirm its terminal"},
		"no core":               {func(a *oldAgent, _ *hctest.Core) { a.row.AppBinding = `{"socket":"/nowhere.sock"}` }, "does not confirm its terminal"},
		"no core on record":     {func(a *oldAgent, _ *hctest.Core) { a.row.EndpointID = "" }, "does not confirm its terminal"},
		"another task's folder": {func(a *oldAgent, _ *hctest.Core) { a.row.Agent = "other" }, "the agent of another task, other of "},
	} {
		t.Run(name, func(t *testing.T) {
			f := newCleanFixture(t, "[]")
			tree, _ := f.addTask("one", true, time.Unix(1000, 0))
			a := newOldAgent(t, f, "one", tree)
			fake := a.onCore(uint32(a.row.PID))
			c.change(a, fake)
			a.save(a.row)
			says(t, f.plan(WorktreeCleanPlanRequest{Selector: "one"}).Plans[0].Blocked, c.says, "still runs (process "+strconv.FormatInt(a.row.PID, 10), "before you end it", "ps -o", "not", "hc kill")
			if name == "another task's folder" {
				says(t, f.plan(WorktreeCleanPlanRequest{Selector: "one"}).Plans[0].Blocked, "("+tree+")")
			}
		})
	}
}

// The task's own agent goes before one that was only started in the folder.
func TestTheOwnAgentIsNamedFirst(t *testing.T) {
	f := newCleanFixture(t, "[]")
	tree, _ := f.addTask("one", true, time.Unix(1000, 0))
	other := newOldAgent(t, f, "other", tree)
	other.row.ID = "00000000-0000-4000-8000-000000000000" // The records come in the order of their ids.
	other.save(other.row)
	own := newOldAgent(t, f, "one", tree)
	own.save(own.row)
	says(t, f.plan(WorktreeCleanPlanRequest{Selector: "one"}).Plans[0].Blocked, "the agent of task one still runs")
}

// An empty path is this folder to the comparison, so it must not reach it.
func TestAnEmptyPathInARecordMatchesNothing(t *testing.T) {
	r := &repository{main: "."}
	row := store.Execution{Agent: "one", Role: "task-agent", Backend: runtime.BackendCore}
	if own, here := r.agentOf(row, "one", "."); own || here {
		t.Errorf("own %v, here %v", own, here)
	}
}

// muteCore takes connections and says nothing. With hangUp it ends them at once.
func muteCore(t *testing.T, hangUp bool) (socket string, asked *atomic.Int32) {
	t.Helper()
	folder, err := os.MkdirTemp("", "hc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(folder) })
	listener, err := net.Listen("unix", filepath.Join(folder, "c.sock"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	asked = &atomic.Int32{}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			asked.Add(1)
			if hangUp {
				_ = conn.Close()
			} else {
				defer conn.Close()
			}
		}
	}()
	return listener.Addr().String(), asked
}

// A silent core says nothing about a shell, and leaves time to ask the next one. The
// list goes on with what is free.
func TestASilentCoreHidesNoShell(t *testing.T) {
	f := newCleanFixture(t, "[]")
	ledgerService = NewLedgerService() // It looks at the machine. The fixture puts it back.
	silent, _ := muteCore(t, false)
	var first, second *oldAgent
	for _, task := range []string{"one", "three", "two"} {
		tree, _ := f.addTask(task, true, time.Unix(1000, 0))
		if task == "three" {
			continue
		}
		a := newOldAgent(t, f, task, tree)
		a.end()
		shell, _ := shellFor(t, tree)
		if a.onCore(uint32(shell)); task == "one" {
			a.row.AppBinding, first = `{"socket":"`+silent+`"}`, a
		} else {
			second = a
		}
	}
	// The silent one is asked first.
	f.svc.Executions = func() ([]store.Execution, error) { return []store.Execution{first.row, second.row}, nil }
	var blocked map[string]string
	for deadline := time.Now().Add(20 * time.Second); blocked["one"] == "" || blocked["two"] == ""; {
		if time.Now().After(deadline) {
			t.Fatalf("%v", blocked)
		}
		blocked = map[string]string{}
		for _, plan := range f.plan(WorktreeCleanPlanRequest{All: true}).Plans {
			if blocked[plan.Task] = plan.Blocked; plan.Blocked == "" && len(plan.Running) > 0 {
				t.Fatalf("%s stops the whole list: %+v", plan.Task, plan)
			}
		}
	}
	says(t, blocked["one"], "the plan lists process ", "herdr-core could not confirm its terminal", "the agent of task one", "Try this task alone", "ps -o", "not", "hc kill")
	says(t, blocked["two"], "its terminal "+second.row.TerminalAddress+" still runs process", "hc kill")
	if free, planned := blocked["three"]; free != "" || !planned {
		t.Errorf("the free one: %q, planned %v", free, planned)
	}
	alone := f.plan(WorktreeCleanPlanRequest{Selector: "one"}).Plans[0].Blocked
	says(t, alone, "could not confirm its terminal", "Look at the process before you end it", "ps -o", "not", "Try this task alone", "hc kill")
	// It is not asked twice, and what it hides stays unknown.
	r := &repository{service: f.svc, silent: map[string]bool{silent: true}}
	if _, ok, known := r.terminalOf(t.Context(), executionOf(first.row)); ok || known {
		t.Errorf("the second question: ok %v, known %v", ok, known)
	}
	// Where no core listens, no shell of it runs.
	first.row.AppBinding = `{"socket":"/nowhere.sock"}`
	if plan := f.plan(WorktreeCleanPlanRequest{Selector: "one"}).Plans[0]; plan.Blocked != "" || len(plan.Running) == 0 {
		t.Errorf("no core: %+v", plan)
	}
}

// One task has all the time that is left, so a slow core is still heard. In a list it
// has half of it. A second of the two is used up here, so that the test is short.
func TestASlowCoreIsHeardForOneTask(t *testing.T) {
	f := newCleanFixture(t, "[]")
	a := newOldAgent(t, f, "one", "/")
	fake := a.onCore(uint32(a.row.PID))
	folder, err := os.MkdirTemp("", "hc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(folder) })
	slow, err := net.Listen("unix", filepath.Join(folder, "c.sock"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = slow.Close() })
	go func() {
		for {
			conn, err := slow.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				time.Sleep(600 * time.Millisecond)
				core, err := net.Dial("unix", fake.Socket)
				if err != nil {
					return
				}
				defer core.Close()
				go func() { _, _ = io.Copy(core, conn) }()
				_, _ = io.Copy(conn, core)
			}()
		}
	}()
	a.row.AppBinding = `{"socket":"` + slow.Addr().String() + `"}`
	for several, heard := range map[bool]bool{false: true, true: false} {
		r := &repository{service: f.svc, main: f.main, waited: coreWait - time.Second, several: several}
		if _, ok, known := r.terminalOf(t.Context(), executionOf(a.row)); ok != heard || known != heard {
			t.Errorf("several %v: ok %v, known %v", several, ok, known)
		}
	}
}

// A clean of more than one tree leaves time for the core of the next one too.
func TestACleanOfTwoTreesAsksBothCores(t *testing.T) {
	f := newCleanFixture(t, "[]")
	trees := map[string]string{}
	for _, task := range []string{"one", "two"} {
		trees[task], _ = f.addTask(task, true, time.Unix(1000, 0))
	}
	planned := plannedTrees(t, f.plan(WorktreeCleanPlanRequest{All: true}).Plans)
	silent, _ := muteCore(t, false)
	for _, task := range []string{"one", "two"} {
		a := newOldAgent(t, f, task, trees[task])
		if a.onCore(uint32(a.row.PID)); task == planned[0].Task {
			a.row.AppBinding = "{\"socket\":\"" + silent + "\"}"
		}
		a.save(a.row)
	}
	resp, err := f.svc.Clean(t.Context(), WorktreeCleanRequest{Dir: f.main, Trees: planned, Force: true, PullRequestHeads: map[string]string{}})
	if err != nil || len(resp.Reports) != 2 {
		t.Fatalf("%+v %v", resp, err)
	}
	says(t, resp.Reports[0].Error, "still runs", "does not confirm its terminal", "not", "hc kill")
	says(t, resp.Reports[1].Error, "still runs (terminal ", "hc kill")
}

// A core that accepts and does not answer costs one wait for a whole plan.
func TestASilentCoreIsWaitedForOnce(t *testing.T) {
	plans := func(sockets map[string]string) (*cleanFixture, time.Duration) {
		f := newCleanFixture(t, "[]")
		for task, socket := range sockets {
			tree, _ := f.addTask(task, true, time.Unix(1000, 0))
			a := newOldAgent(t, f, task, tree)
			a.row.AppBinding = `{"socket":"` + socket + `"}`
			a.save(a.row)
		}
		start := time.Now()
		for _, plan := range f.plan(WorktreeCleanPlanRequest{All: true}).Plans {
			says(t, plan.Blocked, "still runs", "not", "hc kill")
		}
		return f, time.Since(start)
	}
	// One that fails at once uses up no time, and is still not asked again.
	broken, asked := muteCore(t, true)
	if plans(map[string]string{"one": broken, "two": broken, "three": broken}); asked.Load() != 1 {
		t.Errorf("a core that hangs up was asked %d times", asked.Load())
	}
	// Two silent ones share the one wait.
	address, asked := muteCore(t, false)
	other, _ := muteCore(t, false)
	f, took := plans(map[string]string{"one": address, "two": other})
	if took < coreWait*3/4 || took >= 2*coreWait {
		t.Errorf("the plan took %s", took)
	}
	asked.Store(0)
	// A record that cannot count is no reason to ask.
	r := &repository{service: f.svc, main: f.main}
	if reason, err := r.shellOf(t.Context(), "one", "", nil); reason != "" || err != nil || asked.Load() != 1 {
		t.Errorf("a record that runs: %q %v, asked %d times", reason, err, asked.Load())
	}
	a := newOldAgent(t, f, "four", "/")
	a.row.AppBinding, a.row.DesiredState = `{"socket":"`+address+`"}`, "stopped"
	a.save(a.row)
	r = &repository{service: f.svc, main: f.main}
	if reason, err := r.shellOf(t.Context(), "four", "", nil); reason != "" || err != nil || asked.Load() != 1 {
		t.Errorf("a stopped record: %q %v, asked %d times", reason, err, asked.Load())
	}
	a.row.Process = "finished"
	a.save(a.row)
	if reason, err := r.shellOf(t.Context(), "four", "", []string{"process 1"}); reason != "" || err != nil || asked.Load() != 1 {
		t.Errorf("a finished record: %q %v, asked %d times", reason, err, asked.Load())
	}
}
