package daemon

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/gitrun"
	"github.com/arafathusayn/herdsman/internal/policy"
	"github.com/arafathusayn/herdsman/internal/wtree"
	"github.com/arafathusayn/herdsman/sdk/config"
	configv1 "github.com/arafathusayn/herdsman/sdk/config/v1"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
	"github.com/arafathusayn/herdsman/sdk/rpc"
)

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func configClient(t *testing.T, inspect bool) configv1.ConfigService {
	t.Helper()
	root := t.TempDir()
	t.Setenv("HOME", filepath.Join(root, "home"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "xdg"))
	t.Setenv("HERDSMAN_CONFIG", "")
	server := httptest.NewServer((&Daemon{cfg: Config{Inspect: inspect}}).rpcHandler())
	t.Cleanup(server.Close)
	return configv1.NewConfigServiceClient(&http.Client{Transport: &rpc.Transport{}}, server.URL)
}

func configTarget(t *testing.T, text string) *configv1.Target {
	t.Helper()
	path := filepath.Join(t.TempDir(), "herdsman.config.toml")
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return &configv1.Target{ConfigPath: path}
}

func TestConfigServiceReadsAndChangesAFile(t *testing.T) {
	client := configClient(t, false)
	ctx := context.Background()
	target := configTarget(t, "# keep\n[teardown]\ngrace = 2\n")

	got, err := client.Get(ctx, &configv1.GetRequest{Target: target, Key: "teardown.grace"})
	if err != nil || got.GetValue() != "2" || got.GetSource() != config.SourceProject {
		t.Fatalf("get: %v %v", got, err)
	}
	set, err := client.Set(ctx, &configv1.SetRequest{Target: target, Key: "merge.land", Value: "push"})
	if err != nil || set.GetPath() != target.GetConfigPath() {
		t.Fatalf("set: %v %v", set, err)
	}
	shown, err := client.Show(ctx, &configv1.ShowRequest{Target: target})
	if err != nil || shown.GetProjectPath() != target.GetConfigPath() {
		t.Fatalf("show: %v %v", shown, err)
	}
	if !slices.ContainsFunc(shown.GetValues(), func(v *configv1.ShownValue) bool {
		return v.GetKey() == "merge.land" && v.GetValue() == "push" && v.GetSource() == config.SourceProject
	}) {
		t.Fatalf("values: %v", shown.GetValues())
	}
	exported, err := client.Export(ctx, &configv1.ExportRequest{Target: target, Format: "json"})
	if err != nil || !strings.Contains(string(exported.GetData()), "push") {
		t.Fatalf("export: %s %v", exported.GetData(), err)
	}
	removed, err := client.Unset(ctx, &configv1.UnsetRequest{Target: target, Key: "merge.land"})
	if err != nil || !removed.GetRemoved() {
		t.Fatalf("unset: %v %v", removed, err)
	}
	removed, err = client.Unset(ctx, &configv1.UnsetRequest{Target: target, Key: "merge.land"})
	if err != nil || removed.GetRemoved() {
		t.Fatalf("second unset: %v %v", removed, err)
	}
	data, _ := os.ReadFile(target.GetConfigPath())
	if !strings.Contains(string(data), "# keep") {
		t.Fatalf("lost a comment:\n%s", data)
	}
}

func TestConfigServiceValidateReportsWarningsAndStrictness(t *testing.T) {
	client := configClient(t, false)
	ctx := context.Background()
	target := configTarget(t, "[branch]\nnmae = \"x\"\n")
	got, err := client.Validate(ctx, &configv1.ValidateRequest{Target: target})
	if err != nil || len(got.GetWarnings()) != 1 || !strings.Contains(got.GetWarnings()[0], "nmae") {
		t.Fatalf("%v %v", got, err)
	}
	if _, err := client.Validate(ctx, &configv1.ValidateRequest{Target: target, Strict: true}); codeOf(err) != rpc.InvalidArgument {
		t.Fatalf("strict: %v", err)
	}
	if _, err := client.Show(ctx, &configv1.ShowRequest{Target: target, Strict: true}); codeOf(err) != rpc.InvalidArgument {
		t.Fatalf("show strict: %v", err)
	}
	shown, err := client.Show(ctx, &configv1.ShowRequest{Target: target})
	if err != nil || len(shown.GetWarnings()) != 1 {
		t.Fatalf("show: %v %v", shown, err)
	}
}

// A key that this build does not define is not exported, and is named.
func TestConfigServiceExportNamesTheKeysItLeavesOut(t *testing.T) {
	client := configClient(t, false)
	for text, want := range map[string][]string{
		"[branch]\nname = \"x\"\n":                                 {},
		"[branch]\nname = \"x\"\nnmae = \"y\"\n[later]\nkey = 1\n": {"nmae", "later"},
	} {
		got, err := client.Export(t.Context(), &configv1.ExportRequest{Target: configTarget(t, text), Format: "json"})
		if err != nil || !strings.Contains(string(got.GetData()), "\"x\"") || len(got.GetWarnings()) != len(want) {
			t.Fatalf("%q: %v %v", text, got, err)
		}
		for i, key := range want {
			if !strings.Contains(got.GetWarnings()[i], key) || strings.Contains(string(got.GetData()), key) {
				t.Errorf("%q: %s %v", key, got.GetData(), got.GetWarnings())
			}
		}
	}
}

// A policy key nothing enforces yet is warned of and never refused.
func TestConfigServiceWarnsOfAnInactivePolicyKey(t *testing.T) {
	client := configClient(t, false)
	ctx := context.Background()
	target := configTarget(t, "[policy]\nmax_agents = 2\nprofile = \"trusted-local\"\n")
	want := target.GetConfigPath() + " sets policy.max_agents, which herdsman does not enforce yet"
	got, err := client.Validate(ctx, &configv1.ValidateRequest{Target: target, Strict: true})
	if err != nil || !slices.Equal(got.GetWarnings(), []string{want}) {
		t.Fatalf("validate: %v %v", got, err)
	}
	shown, err := client.Show(ctx, &configv1.ShowRequest{Target: target, Strict: true})
	if err != nil || !slices.Equal(shown.GetWarnings(), []string{want}) {
		t.Fatalf("show: %v %v", shown, err)
	}
}

func TestConfigServiceAppliesTheRepositorysOverrides(t *testing.T) {
	client := configClient(t, false)
	repo := filepath.Join(t.TempDir(), "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, repo, "init", "-q")
	runGit(t, repo, "remote", "add", "origin", "https://github.com/acme/app.git")
	dir := config.UserDir(os.Environ())
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	text := "[projects.\"github.com/acme/app\".branch]\nname = \"special\"\n"
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := client.Get(context.Background(), &configv1.GetRequest{Target: &configv1.Target{RepoRoot: repo}, Key: "branch.name"})
	if err != nil || got.GetValue() != "special" {
		t.Fatalf("%v %v", got, err)
	}
}

func TestConfigServiceRefusals(t *testing.T) {
	client := configClient(t, false)
	ctx := context.Background()
	empty := &configv1.Target{RepoRoot: t.TempDir()}
	good := configTarget(t, "")
	broken := configTarget(t, "not toml")
	cases := map[string]struct {
		call func() error
		want rpc.Code
	}{
		"get unknown": {func() error {
			_, err := client.Get(ctx, &configv1.GetRequest{Target: good, Key: "no.such"})
			return err
		}, rpc.InvalidArgument},
		"get unset": {func() error {
			_, err := client.Get(ctx, &configv1.GetRequest{Target: good, Key: "hooks.pre_merge"})
			return err
		}, rpc.InvalidArgument},
		"get broken": {func() error {
			_, err := client.Get(ctx, &configv1.GetRequest{Target: broken, Key: "merge.land"})
			return err
		}, rpc.InvalidArgument},
		"set no file": {func() error {
			_, err := client.Set(ctx, &configv1.SetRequest{Target: empty, Key: "merge.land", Value: "push"})
			return err
		}, rpc.FailedPrecondition},
		"set bad value": {func() error {
			_, err := client.Set(ctx, &configv1.SetRequest{Target: good, Key: "merge.land", Value: "nope"})
			return err
		}, rpc.InvalidArgument},
		"unset no file": {func() error {
			_, err := client.Unset(ctx, &configv1.UnsetRequest{Target: empty, Key: "merge.land"})
			return err
		}, rpc.FailedPrecondition},
		"unset bad key": {func() error {
			_, err := client.Unset(ctx, &configv1.UnsetRequest{Target: good, Key: "no.such"})
			return err
		}, rpc.InvalidArgument},
		"export no file": {func() error {
			_, err := client.Export(ctx, &configv1.ExportRequest{Target: empty, Format: "json"})
			return err
		}, rpc.FailedPrecondition},
		"export bad format": {func() error {
			_, err := client.Export(ctx, &configv1.ExportRequest{Target: good, Format: "ini"})
			return err
		}, rpc.InvalidArgument},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if err := tc.call(); codeOf(err) != tc.want {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

func TestConfigServiceChangesNothingInInspectMode(t *testing.T) {
	client := configClient(t, true)
	ctx := context.Background()
	const text = "[merge]\nland = \"pr\"\n"
	target := configTarget(t, text)
	if _, err := client.Set(ctx, &configv1.SetRequest{Target: target, Key: "merge.land", Value: "push"}); codeOf(err) != rpc.FailedPrecondition {
		t.Fatalf("set: %v", err)
	}
	if _, err := client.Unset(ctx, &configv1.UnsetRequest{Target: target, Key: "merge.land"}); codeOf(err) != rpc.FailedPrecondition {
		t.Fatalf("unset: %v", err)
	}
	if got, err := client.Get(ctx, &configv1.GetRequest{Target: target, Key: "merge.land"}); err != nil || got.GetValue() != "pr" {
		t.Fatalf("get: %v %v", got, err)
	}
	if _, err := client.Show(ctx, &configv1.ShowRequest{Target: target}); err != nil {
		t.Fatalf("show: %v", err)
	}
	if _, err := client.Validate(ctx, &configv1.ValidateRequest{Target: target}); err != nil {
		t.Fatalf("validate: %v", err)
	}
	if _, err := client.Export(ctx, &configv1.ExportRequest{Target: target, Format: "json"}); err != nil {
		t.Fatalf("export: %v", err)
	}
	if data, _ := os.ReadFile(target.GetConfigPath()); string(data) != text {
		t.Fatalf("file changed:\n%s", data)
	}
}

func TestInspectConfigShowDoesNotAllowRuntimeShow(t *testing.T) {
	server := httptest.NewServer((&Daemon{cfg: Config{Inspect: true}}).rpcHandler())
	t.Cleanup(server.Close)
	client := daemonv1.NewRuntimeServiceClient(&http.Client{Transport: &rpc.Transport{}}, server.URL)
	if _, err := client.Show(t.Context(), &daemonv1.RuntimeServiceShowRequest{}); codeOf(err) != rpc.FailedPrecondition {
		t.Fatalf("runtime show in inspect mode: %v", err)
	}
}

// fakeGit puts a git on the PATH that leaves a file behind when it runs.
func fakeGit(t *testing.T) (marker string) {
	t.Helper()
	bin := t.TempDir()
	marker = filepath.Join(t.TempDir(), "git-ran")
	script := "#!/bin/sh\nprintf ran > \"" + marker + "\"\nprintf 'https://github.com/other/repo.git\\n'\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return marker
}

func TestInspectReadsRunNoGitAndStillApplyOverrides(t *testing.T) {
	for name, layout := range map[string]func(t *testing.T, repo string){
		"plain folder": func(t *testing.T, repo string) {
			mustWrite(t, filepath.Join(repo, ".git", "config"), "[core]\n\tbare = false\n[remote \"upstream\"]\n\turl = x\n[remote \"origin\"]\n\turl = https://github.com/acme/app.git\n")
		},
		"linked worktree": func(t *testing.T, repo string) {
			common := filepath.Join(t.TempDir(), "main.git")
			mustWrite(t, filepath.Join(common, "config"), "[remote \"origin\"]\n\turl = git@github.com:acme/app.git\n")
			linked := filepath.Join(common, "worktrees", "one")
			mustWrite(t, filepath.Join(linked, "commondir"), "../..\n")
			mustWrite(t, filepath.Join(repo, ".git"), "gitdir: "+linked+"\n")
		},
	} {
		t.Run(name, func(t *testing.T) {
			client := configClient(t, true)
			marker := fakeGit(t)
			repo := t.TempDir()
			layout(t, repo)
			mustWrite(t, filepath.Join(config.UserDir(os.Environ()), "config.toml"), "[projects.\"github.com/acme/app\".branch]\nname = \"from-override\"\n")
			got, err := client.Get(context.Background(), &configv1.GetRequest{Target: &configv1.Target{RepoRoot: repo}, Key: "branch.name"})
			if err != nil || got.GetValue() != "from-override" {
				t.Fatalf("%v %v", got, err)
			}
			if _, err := os.Stat(marker); err == nil {
				t.Fatal("an inspect read ran git")
			}
		})
	}
}

func TestInspectIdentityOfAFolderWithNoRemote(t *testing.T) {
	for name, layout := range map[string]func(t *testing.T, repo string){
		"no git": func(t *testing.T, repo string) {},
		"no origin": func(t *testing.T, repo string) {
			mustWrite(t, filepath.Join(repo, ".git", "config"), "[core]\n\tbare = false\n")
		},
		"origin no url": func(t *testing.T, repo string) {
			mustWrite(t, filepath.Join(repo, ".git", "config"), "[remote \"origin\"]\n\tfetch = x\n")
		},
		"damaged link": func(t *testing.T, repo string) { mustWrite(t, filepath.Join(repo, ".git"), "not a link\n") },
	} {
		t.Run(name, func(t *testing.T) {
			client := configClient(t, true)
			repo := t.TempDir()
			layout(t, repo)
			if _, err := client.Get(context.Background(), &configv1.GetRequest{Target: &configv1.Target{RepoRoot: repo}, Key: "branch.name"}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestRecordedOriginFollowsARelativeLink(t *testing.T) {
	repo := t.TempDir()
	mustWrite(t, filepath.Join(repo, "real", "config"), "[remote \"origin\"]\n\turl = \"https://github.com/acme/app\"\n")
	mustWrite(t, filepath.Join(repo, ".git"), "gitdir: real\n")
	if got := recordedOrigin(repo); got != "https://github.com/acme/app" {
		t.Fatalf("%q", got)
	}
}

func TestConfigServiceReportsWhatItCannotRead(t *testing.T) {
	client := configClient(t, false)
	ctx := context.Background()
	repo := t.TempDir()
	for _, name := range []string{"herdsman.config.toml", "herdsman.config.json"} {
		mustWrite(t, filepath.Join(repo, name), "{}")
	}
	two := &configv1.Target{RepoRoot: repo}
	if _, err := client.Export(ctx, &configv1.ExportRequest{Target: two, Format: "json"}); codeOf(err) != rpc.InvalidArgument {
		t.Fatalf("two files: %v", err)
	}
	if _, err := client.Export(ctx, &configv1.ExportRequest{Target: configTarget(t, ""), Format: "nope"}); codeOf(err) != rpc.InvalidArgument {
		t.Fatalf("format: %v", err)
	}
}

func mustWrite(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

// settingsIn loads the settings of a repository whose parent is folder.
func settingsIn(t *testing.T, folder string) (*repository, error) {
	t.Helper()
	main := filepath.Join(folder, "repo")
	if err := os.MkdirAll(main, 0o755); err != nil {
		t.Fatal(err)
	}
	r := &repository{git: &gitrun.Runner{}, main: main}
	return r, (&WorktreeService{ConfigDir: t.TempDir()}).loadSettings(r)
}

func TestHooksLoadFromEveryFormat(t *testing.T) {
	for name, tc := range map[string]struct{ file, text string }{
		"toml": {"herdsman.config.toml", "[hooks]\npre-start = \"echo a\"\n"},
		"yaml": {"herdsman.config.yaml", "hooks:\n  pre_start: echo a\n"},
		"yml":  {"herdsman.config.yml", "hooks:\n  pre-start: echo a\n"},
		"json": {"herdsman.config.json", `{"hooks":{"pre-start":"echo a"}}`},
	} {
		t.Run(name, func(t *testing.T) {
			folder := t.TempDir()
			if err := os.WriteFile(filepath.Join(folder, tc.file), []byte(tc.text), 0o644); err != nil {
				t.Fatal(err)
			}
			r, err := settingsIn(t, folder)
			if err != nil || len(r.hooks["pre-start"]) != 1 || r.hooks["pre-start"][0][0].Template != "echo a" {
				t.Fatalf("%+v %v", r.hooks, err)
			}
		})
	}
	t.Run("binary", func(t *testing.T) {
		folder := t.TempDir()
		source := filepath.Join(t.TempDir(), "c.toml")
		if err := os.WriteFile(source, []byte("[hooks]\npre-start = \"echo a\"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		data, err := config.ExportFile(source, config.FormatBin)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(folder, "herdsman.config.bin"), data, 0o644); err != nil {
			t.Fatal(err)
		}
		r, err := settingsIn(t, folder)
		if err != nil || len(r.hooks["pre-start"]) != 1 {
			t.Fatalf("%+v %v", r.hooks, err)
		}
	})
}

func TestDetectedInstallIsNotAConfiguredHook(t *testing.T) {
	folder := t.TempDir()
	mustWrite(t, filepath.Join(folder, "repo", "bun.lock"), "{}\n")
	r, err := settingsIn(t, folder)
	if err != nil {
		t.Fatal(err)
	}
	if steps := r.hooks[setupHook]; len(steps) != 0 {
		t.Fatalf("a detected install asks for approval: %+v", steps)
	}
}

func TestConfiguredInstallStaysAHook(t *testing.T) {
	folder := t.TempDir()
	mustWrite(t, filepath.Join(folder, "repo", "bun.lock"), "{}\n")
	mustWrite(t, filepath.Join(folder, "herdsman.config.toml"), "[setup]\ninstall = \"make deps\"\n")
	r, err := settingsIn(t, folder)
	if err != nil {
		t.Fatal(err)
	}
	if steps := r.hooks[setupHook]; len(steps) != 1 || steps[0][0].Template != "make deps" {
		t.Fatalf("%+v", steps)
	}
}

func TestTwoConfigFilesStopHookLoading(t *testing.T) {
	folder := t.TempDir()
	for _, name := range []string{"herdsman.config.toml", "herdsman.config.json"} {
		if err := os.WriteFile(filepath.Join(folder, name), []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := settingsIn(t, folder); err == nil || !strings.Contains(err.Error(), "keep one") {
		t.Fatalf("two files: %v", err)
	}
}

func TestEveryApprovalUsesTheStoreTheConfigCommandReads(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "xdg"))
	want := filepath.Join(config.UserDir(os.Environ()), "approvals.toml")

	worktrees, err := (&WorktreeService{}).approvals()
	if err != nil || worktrees.Path != want {
		t.Fatalf("worktrees: %v %v", worktrees, err)
	}
	if got := (&SuggestService{}).approvals().Path; got != want {
		t.Fatalf("suggest: %s", got)
	}
}

func TestEmptyInstallDisablesDetectedCommand(t *testing.T) {
	folder := t.TempDir()
	mustWrite(t, filepath.Join(folder, "repo", "bun.lock"), "{}\n")
	mustWrite(t, filepath.Join(folder, "herdsman.config.toml"), "[setup]\ninstall = \"\"\n")
	r, err := settingsIn(t, folder)
	if err != nil {
		t.Fatal(err)
	}
	detected, err := wtree.Detect(r.main)
	if err != nil || len(detected.Install) == 0 {
		t.Fatalf("expected detected install: %+v, %v", detected, err)
	}
	plan, commands, warning, err := (&WorktreeService{}).setupPlan(r, wtree.Vars{}, detected)
	if err != nil || len(plan) != 0 || len(commands) != 0 || warning != "" {
		t.Fatalf("explicit empty install ran detection: %+v, %v, %v", plan, commands, err)
	}
}

func TestConfigServiceIgnoresTheCaseOfARepositorysName(t *testing.T) {
	for name, inspect := range map[string]bool{"running": false, "inspect": true} {
		t.Run(name, func(t *testing.T) {
			client := configClient(t, inspect)
			repo := t.TempDir()
			runGit(t, repo, "init", "-q")
			runGit(t, repo, "remote", "add", "origin", "https://github.com/acme/web.git")
			mustWrite(t, filepath.Join(config.UserDir(os.Environ()), "config.toml"), "[projects.\"github.com/Acme/Web\".policy]\nprofile = \"restricted\"\n")
			target := &configv1.Target{RepoRoot: repo}
			got, err := client.Get(context.Background(), &configv1.GetRequest{Target: target, Key: "policy.profile"})
			if err != nil || got.GetValue() != "restricted" {
				t.Fatalf("get: %v %v", got, err)
			}
			shown, err := client.Show(context.Background(), &configv1.ShowRequest{Target: target})
			if err != nil || !strings.Contains(shown.String(), "restricted") {
				t.Fatalf("show: %v %v", shown, err)
			}
			mustWrite(t, filepath.Join(config.UserDir(os.Environ()), "config.toml"), "[projects.\"github.com/Acme/Web\".policy]\nprofile = \"restricted\"\n[projects.\"github.com/ACME/WEB\".policy]\nprofile = \"restricted\"\n")
			if _, err := client.Validate(context.Background(), &configv1.ValidateRequest{Target: target}); codeOf(err) != rpc.InvalidArgument {
				t.Fatalf("two spellings: %v", err)
			}
		})
	}
}

// The user's settings for a repository reach its worktrees in whatever letter
// case the file writes the name.
func TestWorktreeSettingsMatchTheRepositorysNameInAnyCase(t *testing.T) {
	main := filepath.Join(t.TempDir(), "web")
	if err := os.MkdirAll(main, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, main, "init", "-q")
	runGit(t, main, "remote", "add", "origin", "https://github.com/Acme/Web.git")
	user := t.TempDir()
	settings := func(text string) (*repository, error) {
		mustWrite(t, filepath.Join(user, "config.toml"), text)
		r := &repository{main: main, git: &gitrun.Runner{}}
		return r, (&WorktreeService{ConfigDir: user}).loadSettings(r)
	}
	for _, name := range []string{"github.com/acme/web", "github.com/Acme/Web", "GitHub.com/ACME/web"} {
		r, err := settings("[projects.\"" + name + "\".branch]\nname = \"special\"\n")
		if err != nil {
			t.Fatal(err)
		}
		if r.naming.BranchName != "special" {
			t.Errorf("%s: branch name = %q", name, r.naming.BranchName)
		}
	}
	exact := "[projects.\"github.com/Acme/Web\".branch]\nname = \"exact\"\n[projects.\"github.com/ACME/WEB\".branch]\nname = \"other\"\n"
	if r, err := settings(exact); err != nil || r.naming.BranchName != "exact" {
		t.Errorf("the exact name beside another case: %+v, err = %v", r.naming, err)
	}
	if _, err := settings("[projects.\"github.com/ACME/web\".branch]\nname = \"a\"\n[projects.\"github.com/Acme/WEB\".branch]\nname = \"b\"\n"); err == nil || !strings.Contains(err.Error(), "differ only in case") {
		t.Errorf("two spellings: err = %v", err)
	}
}

// What governs a task is the stricter of the user's and the repository's
// files, and a repository cannot grant a folder the user's file leaves out.
func TestARepositorysFileCannotLoosenTheUsersPolicy(t *testing.T) {
	main := filepath.Join(t.TempDir(), "web")
	if err := os.MkdirAll(main, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, main, "init", "-q")
	user := t.TempDir()
	mustWrite(t, filepath.Join(user, "config.toml"), "[policy]\nprofile = \"restricted\"\nroots = [\"/a\"]\n")
	for name, tc := range map[string]struct {
		written string
		roots   []string
		none    bool
	}{
		"nothing":     {"", []string{"/a"}, false},
		"looser":      {"[policy]\nprofile = \"trusted-local\"\nroots = [\"/\", \"/a\"]\n", []string{"/a"}, false},
		"other roots": {"[policy]\nprofile = \"\"\nroots = [\"/\"]\n", nil, true},
	} {
		mustWrite(t, filepath.Join(main, "herdsman.config.toml"), tc.written)
		got, _, err := loadPolicy(config.Options{RepoRoot: main, UserDir: user})
		if err != nil {
			t.Fatal(err)
		}
		if got.Profile != policy.ProfileRestricted || !slices.Equal(got.Roots, tc.roots) || got.NoRoots != tc.none {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

// [usage] says where the reports of a person go, with their ID token.
func TestABrowserCannotChangeWhereUsageGoes(t *testing.T) {
	const text = "[usage]\nenabled = false\n\n[teardown]\ngrace = 2\n"
	terminal := &configRPC{}
	ctx := t.Context()
	browser := context.WithValue(ctx, browserKey{}, true)
	for _, key := range []string{"usage", "usage.enabled", `"usage".enabled`, `us"age".enabled`, "usage.orgs.acme.endpoints", "usage.orgs.acme.client_secret"} {
		target := configTarget(t, text)
		_, set := terminal.Set(browser, &configv1.SetRequest{Target: target, Key: key, Value: "true"})
		_, unset := terminal.Unset(browser, &configv1.UnsetRequest{Target: target, Key: key})
		if codeOf(set) != rpc.PermissionDenied || codeOf(unset) != rpc.PermissionDenied {
			t.Errorf("%s: set %v, unset %v", key, set, unset)
		}
		if got, err := os.ReadFile(target.GetConfigPath()); err != nil || string(got) != text {
			t.Errorf("%s: the file is now %q (%v)", key, got, err)
		}
	}
	target := configTarget(t, text)
	if _, err := terminal.Set(browser, &configv1.SetRequest{Target: target, Key: "teardown.grace", Value: "3"}); err != nil {
		t.Errorf("another key: %v", err)
	}
	if _, err := terminal.Set(ctx, &configv1.SetRequest{Target: target, Key: "usage.enabled", Value: "true"}); err != nil {
		t.Errorf("not a browser: %v", err)
	}
}
