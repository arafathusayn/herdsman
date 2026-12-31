package route_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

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
