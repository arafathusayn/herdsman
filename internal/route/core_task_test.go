package route_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/launch"
	"github.com/arafathusayn/herdsman/internal/notice"
	"github.com/arafathusayn/herdsman/internal/route"
	"github.com/arafathusayn/herdsman/internal/runtime"
	"github.com/arafathusayn/herdsman/internal/runtime/core"
)

// A task agent on core is a core execution started through the launch
// transaction; its prompt is a task notice and nothing is typed.
func TestCoreTaskLaunchIssuesItsPromptAsANotice(t *testing.T) {
	r := newCoreRig(t)
	r.w.OpenApp()
	ctx := context.Background()
	wt := filepath.Join(r.repo, "wt-fix-login")
	if err := os.MkdirAll(wt, 0o700); err != nil {
		t.Fatal(err)
	}
	q := route.TaskLaunch{Repo: r.repo, Path: wt, Task: "fix-login", Branch: "feat/fix-login", Command: []string{"claude"},
		Prompt: "fix the login redirect", StateDir: t.TempDir(), Core: r.request().Core}
	cp := r.w.NewProvider(r.w.Core.Socket)
	got, err := route.LaunchTask(ctx, cp, q)
	if err != nil {
		t.Fatal(err)
	}
	if got.Waiting != "" {
		t.Fatalf("the task waits on %s", got.Waiting)
	}
	e := got.Execution
	if e.Backend != runtime.BackendCore || e.Agent != "fix-login" || e.Role != "task-agent" || e.Evidence.PID == 0 {
		t.Fatalf("the task's execution: %+v", e)
	}
	n, ok, err := r.w.Notices.ByKey("task:" + r.repo + ":fix-login")
	if err != nil || !ok || n.ID != got.Notice || n.Kind != notice.KindTask || n.Execution != e.ID {
		t.Fatalf("the task notice: %+v %v %v", n, ok, err)
	}
	env := r.w.ExecEnv("task:" + r.repo + ":fix-login")
	for _, want := range []string{"HERDSMAN_TASK=fix-login", "HERDSMAN_BRANCH=feat/fix-login", "HERDSMAN_WORKTREE_PATH=" + wt} {
		if !slices.Contains(env, want) {
			t.Errorf("the harness's environment lacks %s: %v", want, env)
		}
	}
	started := false
	for _, ev := range r.w.EventsOf(notice.EventNeedsAttention) {
		if ev.Reason == core.AttentionStartLine && ev.Execution == e.ID {
			started = true
		}
	}
	if !started {
		t.Error("no needs_attention start_line for the task agent")
	}
	if len(got.Steps) == 0 || got.Steps[0].Reason != core.AttentionStartLine {
		t.Errorf("the person steps: %+v", got.Steps)
	}
	// A retry is the same launch: one execution, one notice.
	again, err := route.LaunchTask(ctx, cp, q)
	if err != nil {
		t.Fatal(err)
	}
	if again.Execution.ID != e.ID || again.Notice != got.Notice {
		t.Errorf("a retry launched again: %s/%s, was %s/%s", again.Execution.ID, again.Notice, e.ID, got.Notice)
	}
	if n := r.w.Core.Calls("terminal.send") + r.w.Core.Calls("terminal.keys"); n != 0 {
		t.Errorf("the task launch typed %d times", n)
	}
}

// A task prompt journaled under the old doubled key is the same notice: a
// retry reads it and issues no second prompt under the new key.
func TestCoreTaskLaunchReadsTheOldDoubledNoticeKey(t *testing.T) {
	r := newCoreRig(t)
	r.w.OpenApp()
	ctx := context.Background()
	wt := filepath.Join(r.repo, "wt-fix-login")
	if err := os.MkdirAll(wt, 0o700); err != nil {
		t.Fatal(err)
	}
	q := route.TaskLaunch{Repo: r.repo, Path: wt, Task: "fix-login", Branch: "feat/fix-login", Command: []string{"claude"},
		StateDir: t.TempDir(), Core: r.request().Core}
	cp := r.w.NewProvider(r.w.Core.Socket)
	first, err := route.LaunchTask(ctx, cp, q)
	if err != nil {
		t.Fatal(err)
	}
	if got := route.LegacyTaskNoticeKey(r.repo, "fix-login"); got != "task:task:"+r.repo+":fix-login" {
		t.Fatalf("the old key is %q", got)
	}
	old, err := r.w.Notices.Issue(ctx, notice.IssueRequest{Key: route.LegacyTaskNoticeKey(r.repo, "fix-login"), Kind: notice.KindTask,
		Execution: first.Execution.ID, Content: "fix the login redirect", Issuer: "task:fix-login"})
	if err != nil {
		t.Fatal(err)
	}
	q.Prompt = "fix the login redirect"
	again, err := route.LaunchTask(ctx, cp, q)
	if err != nil {
		t.Fatal(err)
	}
	if again.Notice != old.ID {
		t.Errorf("the retry's notice is %q, want the journaled %q", again.Notice, old.ID)
	}
	if _, ok, err := r.w.Notices.ByKey(route.TaskNoticeKey(r.repo, "fix-login")); err != nil || ok {
		t.Errorf("a second prompt was issued under the new key: %v %v", ok, err)
	}
}

func TestCoreTaskAfterStopUsesNewExecutionAndNotice(t *testing.T) {
	r := newCoreRig(t)
	r.w.OpenApp()
	ctx := context.Background()
	q := route.TaskLaunch{Repo: r.repo, Path: r.repo, Task: "again", Command: []string{"claude"}, Prompt: "task", StateDir: t.TempDir(), Core: r.request().Core}
	cp := r.w.NewProvider(r.w.Core.Socket)
	first, err := route.LaunchTask(ctx, cp, q)
	if err != nil {
		t.Fatal(err)
	}
	old := first.Execution
	old.Desired = runtime.DesiredStopped
	old.Observation.Process = runtime.ProcessFinished
	if _, err := r.w.Records.Put(ctx, old); err != nil {
		t.Fatal(err)
	}
	r.w.Procs.Kill(old.Evidence.PID)
	second, err := route.LaunchTask(ctx, cp, q)
	if err != nil {
		t.Fatal(err)
	}
	if second.Execution.ID == old.ID || second.Execution.Generation <= old.Generation || second.Notice == first.Notice {
		t.Fatalf("stopped task identity was reused: %+v", second)
	}
	repeat, err := route.LaunchTask(ctx, cp, q)
	if err != nil || repeat.Execution.ID != second.Execution.ID || repeat.Notice != second.Notice {
		t.Fatalf("retry changed new attempt: %+v %v", repeat, err)
	}
}

// A task whose terminal has no address in the record goes on with that terminal
// when it is started again.
func TestCoreTaskGoesOnWithATerminalWithoutItsAddress(t *testing.T) {
	r := newCoreRig(t)
	r.w.OpenApp()
	cp := r.w.NewProvider(r.w.Core.Socket)
	cp.Records = &cutRecords{MemRecords: r.w.Records, cuts: []string{"error"}}
	q := route.TaskLaunch{Repo: r.repo, Path: r.repo, Task: "cut-off", Command: []string{"claude"}, StateDir: t.TempDir(), Core: r.request().Core}
	if _, err := route.LaunchTask(context.Background(), cp, q); err == nil {
		t.Fatal("the write of the address was not cut off")
	}
	if _, err := route.LaunchTask(context.Background(), cp, q); err != nil {
		t.Fatalf("the task started again: %v", err)
	}
	if n := r.w.Core.Calls("terminal.run"); n != 1 {
		t.Errorf("%d terminals were started", n)
	}
}

// taskAgain is a task whose first start left a record and, mostly, a terminal in
// which nothing registered.
type taskAgain struct {
	*coreRig
	cp *core.Provider
	q  route.TaskLaunch
}

func newTaskAgain(t *testing.T) *taskAgain {
	r := newCoreRig(t)
	r.w.OpenApp()
	a := &taskAgain{coreRig: r, cp: r.w.NewProvider(r.w.Core.Socket)}
	a.q = route.TaskLaunch{Repo: r.repo, Path: r.repo, Task: "again", Command: []string{"claude"}, Prompt: "the task", StateDir: t.TempDir(), Core: r.request().Core,
		Admit: func() error { return errors.New("not admitted") }}
	if _, err := route.LaunchTask(context.Background(), a.cp, a.q); err == nil {
		t.Fatal("the first start was admitted")
	}
	a.q.Admit = nil
	return a
}

// rows are the task's records, the first generation first.
func (a *taskAgain) rows() []runtime.Execution {
	a.t.Helper()
	rows, err := a.w.Records.List(context.Background(), a.repo, "")
	if err != nil || len(rows) == 0 {
		a.t.Fatalf("%d records: %v", len(rows), err)
	}
	return rows
}

func (a *taskAgain) change(fn func(*runtime.Execution)) {
	a.t.Helper()
	e := a.rows()[0]
	fn(&e)
	if _, err := a.w.Records.Put(context.Background(), e); err != nil {
		a.t.Fatal(err)
	}
}

func (a *taskAgain) end() {
	for _, term := range a.w.Core.Live() {
		a.w.Core.Mutate(term["address"].(string), func(m map[string]any) { m["state"], m["reason"] = "finished", "exited" })
	}
}

// refused starts the task again and wants no new terminal and the records as they
// were. Every error is of code, when it is not empty.
func (a *taskAgain) refused(code string) {
	a.t.Helper()
	runs, before := a.w.Core.Calls("terminal.run"), a.rows()
	_, err := route.LaunchTask(context.Background(), a.cp, a.q)
	if err == nil || (code != "" && core.CodeOf(err) != code) {
		a.t.Errorf("err = %v, want %s", err, code)
	}
	if n := a.w.Core.Calls("terminal.run") - runs; n != 0 {
		a.t.Errorf("%d terminals were started", n)
	}
	if after := a.rows(); !reflect.DeepEqual(after, before) {
		a.t.Errorf("the records changed:\n%+v\n%+v", before, after)
	}
}

// A task whose setup failed starts again: the old execution is stopped, and the
// new one has a terminal and a prompt of its own.
func TestCoreTaskStartsAgainAfterItsSetupFailed(t *testing.T) {
	r := newCoreRig(t)
	r.w.OpenApp()
	ctx := context.Background()
	cp := r.w.NewProvider(r.w.Core.Socket)
	q := route.TaskLaunch{Repo: r.repo, Path: r.repo, Task: "again", Command: []string{"claude"}, Prompt: "the task", StateDir: t.TempDir(), Core: r.request().Core,
		Prelude: []launch.Step{{Command: launch.Command{Argv: []string{"/usr/bin/false"}}}}}
	if _, err := route.LaunchTask(ctx, cp, q); err == nil {
		t.Fatal("the setup did not fail")
	}
	a := &taskAgain{coreRig: r, cp: cp, q: q}
	a.end()
	a.q.Prelude = nil
	got, err := route.LaunchTask(ctx, cp, a.q)
	if err != nil {
		t.Fatal(err)
	}
	if n := r.w.Core.Calls("terminal.run"); n != 2 {
		t.Errorf("%d terminals were started, want 2", n)
	}
	rows := a.rows()
	if len(rows) != 2 || rows[1].ID != got.Execution.ID || rows[1].Desired != runtime.DesiredRunning {
		t.Fatalf("the records: %+v", rows)
	}
	old := rows[0]
	if old.Desired != runtime.DesiredStopped || old.Observation.Process != runtime.ProcessFinished ||
		old.Observation.Readiness != runtime.ReadinessIdentityUnknown || old.Observation.Orchestration != runtime.OrchestrationStopped {
		t.Errorf("the old execution is not stopped: %+v", old)
	}
	if n, ok, err := r.w.Notices.ByKey(rows[1].LaunchIntent); err != nil || !ok || n.Execution != rows[1].ID {
		t.Errorf("the prompt of the new execution: %+v %v %v", n, ok, err)
	}
	if _, ok, err := r.w.Notices.ByKey(old.LaunchIntent); err != nil || ok {
		t.Errorf("the old execution has a prompt: %v %v", ok, err)
	}
	// A further start is the same launch.
	again, err := route.LaunchTask(ctx, cp, a.q)
	if err != nil || again.Execution.ID != got.Execution.ID || r.w.Core.Calls("terminal.run") != 2 {
		t.Errorf("a further start: %+v %v", again.Execution, err)
	}
}

// The terminal lives and its program waits: the task goes on in it.
func TestCoreTaskGoesOnInATerminalThatStillWaits(t *testing.T) {
	a := newTaskAgain(t)
	got, err := route.LaunchTask(context.Background(), a.cp, a.q)
	if err != nil {
		t.Fatal(err)
	}
	if rows := a.rows(); len(rows) != 1 || rows[0].ID != got.Execution.ID || a.w.Core.Calls("terminal.run") != 1 {
		t.Errorf("%d records, %d terminals", len(rows), a.w.Core.Calls("terminal.run"))
	}
}

// Core knows nothing of the terminal. That is no proof that it ended, so the task
// gets no second execution.
func TestCoreTaskWithoutItsTerminalGetsNoNewExecution(t *testing.T) {
	a := newTaskAgain(t)
	a.end()
	for _, term := range a.rows() {
		a.w.Core.Mutate(term.TerminalAddress, func(m map[string]any) { m["labels"] = map[string]string{} })
	}
	a.refused(core.CodeOutcomeUnknown)
	a.change(func(e *runtime.Execution) { e.TerminalAddress = "" })
	got, err := route.LaunchTask(context.Background(), a.cp, a.q)
	if err != nil {
		t.Fatal(err)
	}
	if rows := a.rows(); len(rows) != 1 || rows[0].ID != got.Execution.ID {
		t.Errorf("the records: %+v", rows)
	}
}

// A launch that was reserved on another core may still run there.
func TestCoreTaskOfAnotherCoreIsRefused(t *testing.T) {
	for _, address := range []bool{true, false} {
		a := newTaskAgain(t)
		a.end()
		a.change(func(e *runtime.Execution) {
			e.EndpointID = "another-core"
			if !address {
				e.TerminalAddress = ""
			}
		})
		a.refused(core.CodeConflict)
	}
}

// A record that does not name its core is never closed.
func TestCoreTaskWithoutACoreInItsRecordIsNotClosed(t *testing.T) {
	a := newTaskAgain(t)
	a.end()
	a.change(func(e *runtime.Execution) { e.EndpointID = "" })
	a.refused(core.CodeLaunchFailed)
}

// The core is another one right after the check: nothing starts there.
func TestCoreTaskStaysOnItsCore(t *testing.T) {
	a := newTaskAgain(t)
	a.end()
	a.w.Core.Mutate(a.rows()[0].TerminalAddress, func(m map[string]any) { m["labels"] = map[string]string{} })
	a.change(func(e *runtime.Execution) { e.TerminalAddress = "" })
	a.cp.Records = &hookRecords{MemRecords: a.w.Records, read: func() { a.w.Core.Wipe("another-core") }}
	a.refused("")
}

// hookRecords runs read right before a record is read by its intent, and fails a
// write that stops an execution when stop is set.
type hookRecords struct {
	*core.MemRecords
	read func()
	stop error
}

func (h *hookRecords) ByIntent(ctx context.Context, intent string) (runtime.Execution, bool, error) {
	if h.read != nil {
		h.read()
	}
	return h.MemRecords.ByIntent(ctx, intent)
}

func (h *hookRecords) Put(ctx context.Context, e runtime.Execution) (runtime.Execution, error) {
	if h.stop != nil && e.Desired == runtime.DesiredStopped {
		return e, h.stop
	}
	return h.MemRecords.Put(ctx, e)
}

// No new attempt starts before the old execution is written as stopped.
func TestCoreTaskStartsAgainOnlyAfterTheOldRecordIsStopped(t *testing.T) {
	a := newTaskAgain(t)
	a.end()
	h := &hookRecords{MemRecords: a.w.Records, stop: errors.New("the write failed")}
	a.cp.Records = h
	a.refused("")
	h.stop = nil
	if _, err := route.LaunchTask(context.Background(), a.cp, a.q); err != nil {
		t.Fatal(err)
	}
	if rows := a.rows(); len(rows) != 2 || a.w.Core.Calls("terminal.run") != 2 {
		t.Errorf("%d records, %d terminals", len(rows), a.w.Core.Calls("terminal.run"))
	}
}

// A record that another start changed meanwhile is not closed.
func TestCoreTaskDoesNotCloseARecordThatChanged(t *testing.T) {
	for name, change := range map[string]func(*runtime.Execution){
		"registered":      func(e *runtime.Execution) { e.Evidence = runtime.ProcessEvidence{PID: 4242, Start: "then"} },
		"stopped":         func(e *runtime.Execution) { e.Desired = runtime.DesiredStopped },
		"another address": func(e *runtime.Execution) { e.TerminalAddress = "t99" },
		"another core":    func(e *runtime.Execution) { e.EndpointID = "another-core" },
	} {
		t.Run(name, func(t *testing.T) {
			a := newTaskAgain(t)
			a.end()
			// The first look finds no address, so only the second can see a new one.
			a.change(func(e *runtime.Execution) { e.TerminalAddress = "" })
			want := a.rows()[0]
			change(&want)
			first := true
			a.cp.Records = &hookRecords{MemRecords: a.w.Records, read: func() {
				if first {
					first = false
					a.change(change)
				}
			}}
			if _, err := route.LaunchTask(context.Background(), a.cp, a.q); core.CodeOf(err) != core.CodeConflict {
				t.Errorf("err = %v", err)
			}
			rows := a.rows()
			if len(rows) == 1 {
				want.Updated = rows[0].Updated
			}
			if len(rows) != 1 || !reflect.DeepEqual(rows[0], want) || a.w.Core.Calls("terminal.run") != 1 {
				t.Errorf("%d terminals, the records: %+v", a.w.Core.Calls("terminal.run"), rows)
			}
		})
	}
}

// What core says of the terminal must fit the record.
func TestCoreTaskComparesTheTerminalWithItsRecord(t *testing.T) {
	t.Run("another address", func(t *testing.T) {
		a := newTaskAgain(t)
		a.end()
		a.change(func(e *runtime.Execution) { e.TerminalAddress = "t99" })
		a.refused(core.CodeConflict)
	})
	t.Run("no address", func(t *testing.T) {
		r := newCoreRig(t)
		r.w.OpenApp()
		a := &taskAgain{coreRig: r, cp: r.w.NewProvider(r.w.Core.Socket)}
		a.q = route.TaskLaunch{Repo: r.repo, Path: r.repo, Task: "again", Command: []string{"claude"}, StateDir: t.TempDir(), Core: r.request().Core}
		a.cp.Records = &cutRecords{MemRecords: r.w.Records, cuts: []string{"error"}}
		if _, err := route.LaunchTask(context.Background(), a.cp, a.q); err == nil {
			t.Fatal("the write of the address was not cut off")
		}
		address := r.w.Core.Live()[0]["address"].(string)
		a.end()
		if _, err := route.LaunchTask(context.Background(), a.cp, a.q); err != nil {
			t.Fatal(err)
		}
		if rows := a.rows(); len(rows) != 2 || rows[0].TerminalAddress != address || rows[0].InitialCreatedMS == 0 {
			t.Errorf("the records: %+v", rows)
		}
	})
	t.Run("two terminals", func(t *testing.T) {
		a := newTaskAgain(t)
		a.end()
		a.w.Core.Add(a.w.Core.Terminal(a.rows()[0].TerminalAddress)["labels"].(map[string]string))
		a.refused(core.CodeConflict)
	})
	t.Run("no answer", func(t *testing.T) {
		a := newTaskAgain(t)
		a.end()
		a.w.Core.Fail("terminal.list", "internal")
		a.refused("")
	})
}

// The wrapper runs the prelude and the harness once the launch registers, so a
// refusal right before that starts nothing.
func TestCoreTaskAsksAgainBeforeItRegisters(t *testing.T) {
	r := newCoreRig(t)
	r.w.OpenApp()
	cp := r.w.NewProvider(r.w.Core.Socket)
	q := route.TaskLaunch{Repo: r.repo, Path: r.repo, Task: "late", Command: []string{"claude"}, StateDir: t.TempDir(), Core: r.request().Core,
		Admit: func() error { return errors.New("profile restricted") }}
	if _, err := route.LaunchTask(context.Background(), cp, q); err == nil || !strings.Contains(err.Error(), "profile restricted") {
		t.Fatalf("err = %v", err)
	}
	execs, err := r.w.Records.List(context.Background(), "", "")
	if err != nil || len(execs) != 1 {
		t.Fatalf("%d records: %v", len(execs), err)
	}
	if ran := r.w.Execed(execs[0].LaunchIntent); len(ran) != 0 {
		t.Fatalf("ran %v", ran)
	}
}
