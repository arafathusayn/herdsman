package daemon

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/notice"
	"github.com/arafathusayn/herdsman/internal/route"
	"github.com/arafathusayn/herdsman/internal/runtime"
)

// A task launch on core is admitted when the daemon runs core, starts the
// agent as a core execution in the account store, and issues the prompt as a
// task notice; nothing is typed.
func TestCoreTaskLaunchThroughTheDaemon(t *testing.T) {
	h, w := newCoreHarness(t)
	ctx := context.Background()
	w.OpenApp()
	h.setDefaultBackend(runtime.BackendCore)
	repo := filepath.Join(h.ph, "proj")
	wt := filepath.Join(h.ph, "proj-fix-login")
	for _, dir := range []string{repo, wt} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := h.d.taskBackend(ctx, repo); err != nil {
		t.Fatalf("a core task launch was refused: %v", err)
	}
	if !h.d.taskOnCore(ctx, repo) {
		t.Fatal("the task does not run on core")
	}
	got, err := h.d.coreTask(ctx, route.TaskLaunch{Repo: repo, Path: wt, Task: "fix-login", Branch: "feat/fix-login", Command: []string{"claude"}, Prompt: "fix it"})
	if err != nil {
		t.Fatal(err)
	}
	execs, err := h.d.coreRT().records.List(ctx, repo, "")
	if err != nil || len(execs) != 1 || execs[0].ID != got.Execution.ID || execs[0].Role != "task-agent" {
		t.Fatalf("the account store's records: %+v %v", execs, err)
	}
	n, ok, err := h.d.noticeSvc().ByKey("task:" + repo + ":fix-login")
	if err != nil || !ok || n.Kind != notice.KindTask || n.ID != got.Notice {
		t.Fatalf("the task notice: %+v %v %v", n, ok, err)
	}
	if c := w.Core.Calls("terminal.send") + w.Core.Calls("terminal.keys"); c != 0 {
		t.Errorf("the task launch typed %d times", c)
	}
}

func TestCoreTaskCommandPreservesQuotingAndPrelude(t *testing.T) {
	s, repo := shareRepo(t, "")
	s.OnCore = func(context.Context, string) bool { return true }
	var got route.TaskLaunch
	s.CoreTask = func(_ context.Context, q route.TaskLaunch) (route.TaskStarted, error) {
		got = q
		return route.TaskStarted{}, nil
	}
	_, err := s.New(context.Background(), WorktreeNewRequest{Dir: repo, Task: "quoted", Base: "main", NoSetup: true,
		Agent: `printf '%s' 'prepare this' && EXAMPLE='two words' codex --no-daemon -c 'model="example model"'`})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"codex", "--no-daemon", "-c", `model="example model"`}
	if !slices.Equal(got.Command, want) || got.Env["EXAMPLE"] != "two words" || len(got.Prelude) != 1 || got.Prelude[0].Command.Argv[2] != "prepare this" {
		t.Fatalf("task command lost its structure: %+v", got)
	}
}

// The hooks and the setup of a new task can take minutes, so the profile that
// governs its agent is the one the repository has when the agent starts.
func TestACoreTaskIsHeldToThePolicyOfItsStart(t *testing.T) {
	launch := func(t *testing.T, s *WorktreeService, repo string) (route.TaskLaunch, error) {
		t.Helper()
		s.OnCore = func(context.Context, string) bool { return true }
		var got route.TaskLaunch
		s.CoreTask = func(_ context.Context, q route.TaskLaunch) (route.TaskStarted, error) {
			got = q
			return route.TaskStarted{}, nil
		}
		_, err := s.New(context.Background(), WorktreeNewRequest{Dir: repo, Task: "late", Base: "main", NoSetup: true, Agent: "codex --no-daemon"})
		return got, err
	}
	t.Run("before the launch", func(t *testing.T) {
		s, repo := shareRepo(t, "")
		hook := "#!/bin/sh\ncat > '" + filepath.Join(repo, "herdsman.config.toml") + "' <<'CONFIG'\n" + restrictedConfig + "CONFIG\n"
		if err := os.WriteFile(filepath.Join(repo, ".git", "hooks", "post-checkout"), []byte(hook), 0o700); err != nil {
			t.Fatal(err)
		}
		got, err := launch(t, s, repo)
		if err == nil || !strings.Contains(err.Error(), "not a clone of its own") || got.Command != nil {
			t.Fatalf("launched %v: %v", got.Command, err)
		}
	})
	t.Run("before it registers", func(t *testing.T) {
		s, repo := shareRepo(t, "")
		got, err := launch(t, s, repo)
		if err != nil {
			t.Fatal(err)
		}
		if err := got.Admit(); err != nil {
			t.Fatalf("trusted-local: %v", err)
		}
		for _, config := range []string{restrictedConfig, unreadableConfig} {
			writeRepoConfig(t, repo, config)
			if err := got.Admit(); err == nil {
				t.Errorf("admitted under %q", config)
			}
		}
	})
	t.Run("restricted all along", func(t *testing.T) {
		s, repo := shareRepo(t, "")
		writeRepoConfig(t, repo, restrictedConfig)
		got, err := launch(t, s, repo)
		if err != nil {
			t.Fatal(err)
		}
		if err := got.Admit(); err != nil || got.RestrictedRoots == nil {
			t.Fatalf("roots %v: %v", got.RestrictedRoots, err)
		}
	})
}

// The advice after a failed setup is followed to its end, also for a pull request, whose branch
// can be in one worktree only.
func TestTheWayOnAfterAFailedSetupOfACoreTask(t *testing.T) {
	for _, from := range []string{"", "pr:7"} {
		t.Run("from "+from, func(t *testing.T) {
			h, w := newCoreHarness(t)
			w.OpenApp()
			f := installRepo(t, "stranger/web", "")
			f.svc.OnCore, f.svc.CoreTask = func(context.Context, string) bool { return true }, h.d.coreTask
			req := WorktreeNewRequest{Dir: f.main, Task: "review", From: from, Agent: "false && claude"}
			_, err := f.svc.New(t.Context(), req)
			if err == nil || !strings.Contains(err.Error(), "exited 1. If the setup failed, ") || !strings.Contains(err.Error(), "herdsman clean review. If that refuses, ") || strings.Contains(err.Error(), "herdsman up") {
				t.Fatalf("got %v", err)
			}
			for _, terminal := range w.Core.Live() {
				w.Core.Mutate(terminal["address"].(string), func(m map[string]any) { m["state"], m["reason"] = "finished", "exited" })
			}
			req.Agent = "true && claude"
			if _, err := f.svc.New(t.Context(), req); err == nil {
				t.Error("the worktree did not have to be freed first")
			}
			clean := WorktreeCleanRequest{Dir: f.main, Trees: plannedTrees(t, f.plan(WorktreeCleanPlanRequest{Selector: "review"}).Plans), PullRequestHeads: map[string]string{}}
			done, err := f.svc.Clean(t.Context(), clean)
			if from != "" && err == nil && len(done.Reports) == 1 && strings.Contains(done.Reports[0].Error, "--force goes on") {
				clean.Force = true // The commits of a fork are on no remote of this repository.
				done, err = f.svc.Clean(t.Context(), clean)
			}
			if err != nil || len(done.Reports) != 1 || done.Reports[0].Error != "" {
				t.Fatalf("clean: %+v, %v", done.Reports, err)
			}
			if got, err := f.svc.New(t.Context(), req); err != nil || got.AgentName != "review" {
				t.Errorf("the same name again: %+v, %v", got, err)
			}
		})
	}
}
