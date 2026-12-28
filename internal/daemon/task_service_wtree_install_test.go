package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/approvals"
)

// installRepo is a repository with a lock file and pull request 7, whose head
// is in the repository head. What npm and a hook run leaves a file ran-*.
func installRepo(t *testing.T, head, config string) *cleanFixture {
	t.Helper()
	t.Setenv("HERDSMAN_CONFIG", "")
	f := newCleanFixture(t, "[]")
	f.svc.Approvals, f.svc.ConfigDir = filepath.Join(t.TempDir(), approvals.FileName), t.TempDir()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "npm"), []byte("#!/bin/sh\ntouch \"ran-npm-$1\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	mustWrite(t, filepath.Join(f.main, "package-lock.json"), "{}\n")
	mustWrite(t, filepath.Join(f.main, ".gitignore"), ".env\n")
	mustWrite(t, filepath.Join(f.main, ".env"), "SECRET=1\n")
	if config != "" {
		mustWrite(t, filepath.Join(f.main, "herdsman.config.toml"), config)
	}
	fixtureGit(t, f.main, "add", "-A")
	fixtureGit(t, f.main, "commit", "-q", "-m", "lock file")
	origin := filepath.Join(f.root, "install-origin")
	fixtureGit(t, f.main, "clone", "-q", f.main, origin)
	fixtureGit(t, f.main, "remote", "set-url", "origin", origin)
	fixtureGit(t, origin, "commit", "-q", "--allow-empty", "-m", "request")
	sha := strings.TrimSpace(fixtureGit(t, origin, "rev-parse", "HEAD"))
	fixtureGit(t, origin, "update-ref", "refs/pull/7/head", sha)
	fixtureGit(t, origin, "reset", "-q", "--hard", "HEAD~1")
	f.svc.Repo = "acme/web"
	f.svc.GH = filepath.Join(bin, "gh")
	answer := fmt.Sprintf(`{"head":{"ref":"topic","sha":%q,"repo":{"full_name":%q,"clone_url":"https://github.com/%s.git","owner":{"login":%q}}},"base":{"ref":"main"}}`,
		sha, head, head, strings.Split(head, "/")[0])
	if err := os.WriteFile(f.svc.GH, []byte("#!/bin/sh\ncat <<'JSON'\n"+answer+"\nJSON\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return f
}

func whatRan(t *testing.T, tree string) []string {
	t.Helper()
	found, err := filepath.Glob(filepath.Join(tree, "ran-*"))
	if err != nil {
		t.Fatal(err)
	}
	for i := range found {
		found[i] = filepath.Base(found[i])
	}
	return found
}

func approveAll(t *testing.T, f *cleanFixture, dir string) []string {
	t.Helper()
	shown, err := f.svc.Hook(t.Context(), WorktreeHookRequest{Dir: dir, DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	var texts []string
	for _, c := range shown.Commands {
		if !c.Approved {
			texts = append(texts, c.Template)
		}
	}
	for _, c := range shown.Settings {
		texts = append(texts, c.Template)
	}
	if _, err := f.svc.Hook(t.Context(), WorktreeHookRequest{Dir: dir, Approve: true, Accepted: texts}); err != nil {
		t.Fatal(err)
	}
	return texts
}

// The install that the project's files suggest can run the project's scripts,
// so it waits for an approval. The worktree does not.
func TestADetectedInstallNeedsAnApproval(t *testing.T) {
	f := installRepo(t, "acme/web", "")
	resp, err := f.svc.New(t.Context(), WorktreeNewRequest{Dir: f.main, Task: "one", Base: "main"})
	if err != nil {
		t.Fatal(err)
	}
	warned := strings.Join(resp.Warnings, "\n")
	if ran := whatRan(t, resp.Path); len(ran) != 0 || len(resp.Setup) != 0 || !strings.Contains(warned, "`npm ci`") || !strings.Contains(warned, "herdsman hook setup --approve") {
		t.Fatalf("ran %v, setup %v, warned %q", ran, resp.Setup, warned)
	}
	if _, err := f.svc.Hook(t.Context(), WorktreeHookRequest{Dir: resp.Path, Type: "setup"}); err == nil || len(whatRan(t, resp.Path)) != 0 {
		t.Fatalf("the hook ran without an approval: %v", err)
	}
	if texts := approveAll(t, f, resp.Path); !slices.Equal(texts, []string{"npm ci"}) {
		t.Fatalf("approved %q", texts)
	}
	if _, err := f.svc.Hook(t.Context(), WorktreeHookRequest{Dir: resp.Path, Type: "setup"}); err != nil || !slices.Equal(whatRan(t, resp.Path), []string{"ran-npm-ci"}) {
		t.Fatalf("the approved install did not run: %v %v", err, whatRan(t, resp.Path))
	}
	next, err := f.svc.New(t.Context(), WorktreeNewRequest{Dir: f.main, Task: "two", Base: "main"})
	if err != nil || len(next.Warnings) != 0 || !slices.Equal(next.Setup, []string{"npm ci"}) || !slices.Equal(whatRan(t, next.Path), []string{"ran-npm-ci"}) {
		t.Fatalf("the next worktree: %+v %v", next, err)
	}
}

// An approval is for a text. In a pull request's tree the same text runs what
// its author wrote, whatever repository the branch is in.
func TestAPullRequestsWorktreeRunsNothing(t *testing.T) {
	const hooked = "[hooks]\npre-start = \"touch ran-pre\"\npost-start = \"touch ran-post\"\n"
	for name, c := range map[string]struct {
		head, config string
		approve      bool
		noSetup      bool
		want, wantNo []string
	}{
		"a fork, detected":          {head: "stranger/web", approve: true, want: []string{"pull request 7", "`npm ci`", "herdsman hook setup"}},
		"the repository, detected":  {head: "acme/web", approve: true, want: []string{"`npm ci`"}},
		"a fork, hooks and install": {head: "stranger/web", config: hooked + "[setup]\ninstall = \"touch ran-own\"\nenv = [\".env\"]\n", approve: true, want: []string{"pre-start", "post-start", "`touch ran-own`", ".env"}},
		"nothing approved":          {head: "stranger/web", config: hooked + "[setup]\nenv = [\".env\"]\n", want: []string{"pre-start", "`npm ci`"}},
		"no setup asked for":        {head: "stranger/web", config: hooked, approve: true, noSetup: true, want: []string{"pre-start"}, wantNo: []string{"npm"}},
	} {
		t.Run(name, func(t *testing.T) {
			f := installRepo(t, c.head, c.config)
			if c.approve {
				approveAll(t, f, f.main)
			}
			resp, err := f.svc.New(t.Context(), WorktreeNewRequest{Dir: f.main, Task: "review", From: "pr:7", NoSetup: c.noSetup})
			if err != nil {
				t.Fatal(err)
			}
			if ran := whatRan(t, resp.Path); len(ran) != 0 || len(resp.Setup) != 0 || len(resp.Logs) != 0 {
				t.Fatalf("ran %v, setup %v, logs %v", ran, resp.Setup, resp.Logs)
			}
			if _, err := os.Lstat(filepath.Join(resp.Path, ".env")); err == nil {
				t.Error("a private file came to the pull request's tree")
			}
			warned := strings.Join(resp.Warnings, "\n")
			for _, want := range c.want {
				if !strings.Contains(warned, want) {
					t.Errorf("%q is not in %q", want, warned)
				}
			}
			for _, not := range c.wantNo {
				if strings.Contains(warned, not) {
					t.Errorf("%q is in %q", not, warned)
				}
			}
		})
	}
}
