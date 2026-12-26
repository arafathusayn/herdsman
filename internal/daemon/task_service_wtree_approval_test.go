package daemon

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/approvals"
)

// chosenRepo is a repository whose own file holds body, and a service with an
// approvals store and a user folder of its own.
func chosenRepo(t *testing.T, body string) (*WorktreeService, string, string) {
	t.Helper()
	t.Setenv("HERDSMAN_CONFIG", "")
	s, repo := shareRepo(t, ".env\ncache/\ntarget/\n")
	s.Approvals, s.ConfigDir = filepath.Join(t.TempDir(), approvals.FileName), t.TempDir()
	writeShareFile(t, filepath.Join(repo, ".env"), "SECRET=1\n")
	writeShareFile(t, filepath.Join(repo, "cache", "blob"), "data")
	writeShareFile(t, filepath.Join(repo, "target", "blob"), "built")
	file := filepath.Join(repo, "herdsman.config.toml")
	writeShareFile(t, file, body)
	return s, repo, file
}

func TestARepositorysOwnValuesNeedAnApproval(t *testing.T) {
	for key, c := range map[string]struct{ first, value, second, came string }{
		"worktree.path": {"[worktree]\npath = \"{{ repo_path }}/../mine/{{ task }}\"\n", `"{{ repo_path }}/../mine/{{ task }}"`, "[worktree]\npath = \"{{ repo_path }}/../other/{{ task }}\"\n", "."},
		"setup.env":     {"[setup]\nenv = [\".env\"]\n", `[".env"]`, "[setup]\nenv = [\".env\", \"cache\"]\n", ".env"},
		"setup.share":   {"[setup]\nshare = [\"cache\"]\n", `["cache"]`, "[setup]\nshare = [\"cache\", \".env\"]\n", "cache/blob"},
	} {
		t.Run(key, func(t *testing.T) {
			s, repo, file := chosenRepo(t, c.first)
			ctx := t.Context()
			refused := func(task, value string) {
				t.Helper()
				_, err := s.New(ctx, WorktreeNewRequest{Dir: repo, Task: task, Base: "main"})
				if err == nil {
					t.Fatal("made a worktree without an approval")
				}
				for _, want := range []string{file, key + " = " + value, "`herdsman hook setup --approve`", "nothing was created"} {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("%q is not in: %v", want, err)
					}
				}
				for _, args := range [][]string{{"worktree", "list", "--porcelain"}, {"branch", "--list"}} {
					cmd := exec.Command("git", args...)
					cmd.Dir = repo
					if out, err := cmd.Output(); err != nil || strings.Contains(string(out), "/"+task+"\n") {
						t.Errorf("something was created: %s %v", out, err)
					}
				}
			}
			refused("one", c.value)
			shown, err := s.Hook(ctx, WorktreeHookRequest{Dir: repo, Type: "setup", DryRun: true})
			if err != nil || len(shown.Settings) != 1 || shown.Settings[0].Key != key || shown.Settings[0].Value != c.value || shown.Settings[0].Approved {
				t.Fatalf("shown: %+v %v", shown, err)
			}
			// What the person did not see is not approved.
			if _, err := s.Hook(ctx, WorktreeHookRequest{Dir: repo, Type: "setup", Approve: true, Accepted: []string{"another"}}); err == nil {
				t.Fatal("approved what was not shown")
			}
			refused("one", c.value)
			if _, err := s.Hook(ctx, WorktreeHookRequest{Dir: repo, Type: "setup", Approve: true, Accepted: []string{shown.Settings[0].Template}}); err != nil {
				t.Fatal(err)
			}
			resp := newShareTask(t, s, repo, false)
			if _, err := os.Stat(filepath.Join(resp.Path, c.came)); err != nil || (key == "worktree.path") != (filepath.Base(filepath.Dir(resp.Path)) == "mine") {
				t.Errorf("the value was not used: %+v %v", resp, err)
			}

			// Another value asks again, and what exists is not held up by it.
			writeShareFile(t, file, c.second)
			if _, err := s.New(ctx, WorktreeNewRequest{Dir: repo, Task: "two", Base: "main"}); err == nil {
				t.Error("the approval held for another value")
			}
			if got, err := s.Go(ctx, WorktreeGoRequest{Dir: repo, Selector: "one"}); err != nil || got.Path != resp.Path {
				t.Errorf("go to an existing worktree: %+v %v", got, err)
			}
			if _, err := s.List(ctx, WorktreeListRequest{Dir: resp.Path}); err != nil {
				t.Errorf("list: %v", err)
			}
			if _, err := s.CleanPlan(ctx, WorktreeCleanPlanRequest{Dir: repo, Selector: "one"}); err != nil {
				t.Errorf("clean: %v", err)
			}

			// Taken back, the first value needs its approval again.
			if removed, err := approvals.Open(s.Approvals).Clear(repo); err != nil || removed != 1 {
				t.Fatalf("clear: %d %v", removed, err)
			}
			writeShareFile(t, file, c.first)
			refused("three", c.value)
		})
	}
}

// Only what a repository's own file chooses apart from the defaults is asked.
func TestOtherValuesNeedNoApproval(t *testing.T) {
	const values = "[worktree]\npath = \"{{ repo_path }}/../mine/{{ task }}\"\n[setup]\nenv = [\".env\"]\nshare = [\"cache\"]\n"
	for name, c := range map[string]struct {
		body    string
		noSetup bool
		prepare func(t *testing.T, s *WorktreeService, repo, file string)
	}{
		"no values":                      {body: "[branch]\nname = \"x/{{ task }}\"\n"},
		"what a new file holds":          {body: "[worktree]\npath = \"{{ repo_path }}/../{{ repo }}.worktrees/{{ task }}\"\n[setup]\nenv = []\nshare = [\"target\"]\n"},
		"files that setup does not copy": {body: "[setup]\nenv = [\".env\"]\nshare = [\"cache\"]\n", noSetup: true},
		"the user's file": {body: "[branch]\nname = \"x/{{ task }}\"\n", prepare: func(t *testing.T, s *WorktreeService, _, _ string) {
			writeShareFile(t, filepath.Join(s.ConfigDir, "config.toml"), values)
		}},
		"the user's word on this repository": {body: "[branch]\nname = \"x/{{ task }}\"\n", prepare: func(t *testing.T, s *WorktreeService, repo, _ string) {
			gitIn(t, repo, "remote", "add", "origin", "https://github.com/acme/app.git")
			writeShareFile(t, filepath.Join(s.ConfigDir, "config.toml"), "[projects.\"github.com/acme/app\".worktree]\npath = \"{{ repo_path }}/../own/{{ task }}\"\n[projects.\"github.com/acme/app\".setup]\nenv = [\".env\"]\nshare = [\"cache\"]\n")
		}},
		"a file the person named": {body: values, prepare: func(t *testing.T, _ *WorktreeService, _, file string) {
			t.Setenv("HERDSMAN_CONFIG", file)
		}},
		"a file beside the repository": {body: "", prepare: func(t *testing.T, _ *WorktreeService, repo, _ string) {
			writeSetup(t, repo, values)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			s, repo, file := chosenRepo(t, c.body)
			if c.prepare != nil {
				c.prepare(t, s, repo, file)
			}
			if _, err := s.New(t.Context(), WorktreeNewRequest{Dir: repo, Task: "one", Base: "main", NoSetup: c.noSetup}); err != nil {
				t.Fatal(err)
			}
			shown, err := s.Hook(t.Context(), WorktreeHookRequest{Dir: repo, DryRun: true})
			if err != nil || len(shown.Settings) != 0 && !c.noSetup {
				t.Errorf("shown: %+v %v", shown, err)
			}
		})
	}
}

// Lists of several files are joined. The question holds only what the
// repository's own file adds, whatever joins it, so the user's own part and the
// environment change nothing about the approval and do not replace it.
func TestOnlyTheRepositorysPartOfAListIsAsked(t *testing.T) {
	s, repo, _ := chosenRepo(t, "[setup]\nenv = [\"cache\"]\n")
	writeShareFile(t, filepath.Join(s.ConfigDir, "config.toml"), "[setup]\nenv = [\".env\"]\n")
	t.Setenv("HERDSMAN_SETUP__ENV", `["target"]`)
	if _, err := s.New(t.Context(), WorktreeNewRequest{Dir: repo, Task: "one", Base: "main"}); err == nil || !strings.Contains(err.Error(), `setup.env = ["cache"];`) {
		t.Fatalf("%v", err)
	}
	if _, err := s.Hook(t.Context(), WorktreeHookRequest{Dir: repo, Type: "setup", Approve: true}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HERDSMAN_SETUP__ENV", "")
	os.Unsetenv("HERDSMAN_SETUP__ENV")
	resp := newShareTask(t, s, repo, false)
	for _, name := range []string{".env", "cache/blob"} {
		if _, err := os.Stat(filepath.Join(resp.Path, name)); err != nil {
			t.Error(err)
		}
	}
}

// An approved value is a comment to a shell, so it approves no command.
func TestAnApprovedValueIsNoCommand(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "ran")
	s, repo, _ := chosenRepo(t, "[setup]\nenv = [\"$(touch "+marker+")\"]\n")
	if _, err := s.Hook(t.Context(), WorktreeHookRequest{Dir: repo, Type: "setup", Approve: true}); err != nil {
		t.Fatal(err)
	}
	held, err := approvals.Open(s.Approvals).List()
	if err != nil || len(held[repo]) != 1 {
		t.Fatalf("%v %v", held, err)
	}
	quoted := strings.ReplaceAll(held[repo][0], `"`, `\"`)
	writeShareFile(t, filepath.Join(repo, "herdsman.config.toml"), "[hooks]\npre_start = \""+quoted+"\"\n")
	newShareTask(t, s, repo, false)
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the approval of a value ran a command")
	}
}
