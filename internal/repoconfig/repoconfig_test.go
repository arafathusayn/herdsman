package repoconfig

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/gitrun"
	"github.com/arafathusayn/herdsman/sdk/config"
)

const override = "[projects.\"github.com/acme/app\".policy]\nprofile = \"restricted\"\n"

// options describes a machine whose user file holds text.
func options(t *testing.T, root, text string) config.Options {
	t.Helper()
	home := t.TempDir()
	user := filepath.Join(home, "user")
	if err := os.MkdirAll(user, 0o700); err != nil {
		t.Fatal(err)
	}
	if text != "" {
		if err := os.WriteFile(filepath.Join(user, "config.toml"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return config.Options{RepoRoot: root, UserDir: user, Environ: []string{"HOME=" + home}}
}

func repository(t *testing.T, origin string) string {
	t.Helper()
	root := t.TempDir()
	calls := [][]string{{"init", "-q"}}
	if origin != "" {
		calls = append(calls, []string{"remote", "add", "origin", origin})
	}
	for _, args := range calls {
		if _, err := (&gitrun.Runner{}).Run(context.Background(), root, args...); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func profile(t *testing.T, opts config.Options) string {
	t.Helper()
	result, err := Load(opts)
	if err != nil {
		t.Fatal(err)
	}
	return result.Config.GetPolicy().GetProfile()
}

func TestLoadAppliesTheRepositorysOverrides(t *testing.T) {
	app := "git@github.com:acme/app.git"
	for name, tc := range map[string]struct{ root, want string }{
		"this repository":      {repository(t, app), "restricted"},
		"another repository":   {repository(t, "git@github.com:acme/other.git"), ""},
		"no origin":            {repository(t, ""), ""},
		"a local origin":       {repository(t, t.TempDir()), ""},
		"a folder without git": {t.TempDir(), ""},
		"no repository":        {"", ""},
	} {
		t.Run(name, func(t *testing.T) {
			if got := profile(t, options(t, tc.root, override)); got != tc.want {
				t.Fatalf("profile %q, want %q", got, tc.want)
			}
		})
	}
}

func TestLoadIgnoresTheCaseOfARepositorysName(t *testing.T) {
	section := func(name, profile string) string {
		return "[projects.\"" + name + "\".policy]\nprofile = \"" + profile + "\"\n"
	}
	lower, mixed := repository(t, "https://github.com/acme/web.git"), repository(t, "https://GitHub.com/Acme/Web.git")
	for name, tc := range map[string]struct{ root, text, want string }{
		"capitals in the file":   {lower, section("github.com/Acme/Web", "restricted"), "restricted"},
		"capitals in the host":   {lower, section("GitHub.com/acme/web", "restricted"), "restricted"},
		"capitals in the remote": {mixed, section("github.com/acme/web", "restricted"), "restricted"},
		"an exact name wins": {mixed, section("github.com/acme/web", "trusted-local") + section("github.com/Acme/Web", "restricted") +
			section("github.com/ACME/WEB", "trusted-local"), "restricted"},
		"another repository": {lower, section("github.com/Acme/Web2", "restricted"), ""},
	} {
		t.Run(name, func(t *testing.T) {
			if got := profile(t, options(t, tc.root, tc.text)); got != tc.want {
				t.Fatalf("profile %q, want %q", got, tc.want)
			}
		})
	}
	text := section("github.com/Acme/Web", "restricted") + section("github.com/ACME/web", "trusted-local")
	_, err := Load(options(t, lower, text))
	if err == nil || !strings.Contains(err.Error(), "github.com/Acme/Web") || !strings.Contains(err.Error(), "github.com/ACME/web") {
		t.Fatalf("two spellings, neither exact: %v", err)
	}
	// A caller that already knows the name gets the same rule, and no git.
	t.Setenv("PATH", t.TempDir())
	known := options(t, "", section("github.com/Acme/Web", "restricted"))
	known.ProjectKey = "github.com/acme/web"
	if got := profile(t, known); got != "restricted" {
		t.Fatalf("a given name: profile %q", got)
	}
}

func TestLoadFailsWhenTheRepositoryCannotBeNamed(t *testing.T) {
	broken := t.TempDir()
	if err := os.WriteFile(filepath.Join(broken, ".git"), []byte("gitdir: /nonexistent\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Load(options(t, broken, override))
	var unnamed *UnnamedError
	if !errors.As(err, &unnamed) || !strings.Contains(err.Error(), "config.toml has settings for single repositories") || !strings.Contains(err.Error(), "git -C "+broken+" remote get-url origin") {
		t.Fatalf("the overrides were skipped without a word: %v", err)
	}
	t.Setenv("PATH", t.TempDir())
	if _, err := Load(options(t, repositoryFolder(t), override)); err == nil {
		t.Fatal("the overrides were skipped with no git to run")
	}
}

// Without settings for any repository there is nothing to miss, so git is not
// asked and cannot stop the load.
func TestLoadAsksGitOnlyForOverrides(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	for _, text := range []string{"", "[policy]\nprofile = \"trusted-local\"\n"} {
		if _, err := Load(options(t, repositoryFolder(t), text)); err != nil {
			t.Fatalf("%q: %v", text, err)
		}
	}
}

// The names are enough to choose a repository's settings, so a value of a wrong
// type stops only the repository it was written for.
func TestAWrongValueStopsOnlyItsOwnRepository(t *testing.T) {
	text := override + "[projects.\"github.com/acme/other\".runtime.core]\nready_timeout = [1]\n[projects.\"github.com/acme/other\".suggest]\nsources = 5\n"
	if got := profile(t, options(t, repository(t, "https://github.com/acme/app.git"), text)); got != "restricted" {
		t.Fatalf("profile %q", got)
	}
	if got := profile(t, options(t, repository(t, ""), text)); got != "" {
		t.Fatalf("a repository with no origin: profile %q", got)
	}
	if _, err := Load(options(t, repository(t, "https://github.com/acme/other.git"), text)); err == nil || !strings.Contains(err.Error(), "ready_timeout") {
		t.Fatalf("its own repository: %v", err)
	}
}

func TestLoadSaysWhichKeysAnOverrideSet(t *testing.T) {
	root := repository(t, "https://github.com/acme/app.git")
	text := "[runtime]\nbackend = \"herdr-tui\"\n[runtime.core]\nready_timeout = \"5s\"\nconnect_timeout = \"6s\"\n" +
		"[projects.\"github.com/Acme/App\".runtime]\nbackend = \"herdr-core\"\n[projects.\"github.com/Acme/App\".runtime.core]\nready_timeout = \"7s\"\n"
	if err := os.WriteFile(filepath.Join(root, "herdsman.config.toml"), []byte("[runtime]\nbackend = \"herdr-tui\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := Load(options(t, root, text))
	if err != nil {
		t.Fatal(err)
	}
	own, err := result.Overrides()
	if err != nil || result.ProjectKey != "github.com/Acme/App" || own.GetRuntime().GetBackend() != "herdr-core" {
		t.Fatalf("%q %v %v", result.ProjectKey, own, err)
	}
	// The repository's own file replaced the backend, and nothing overrides the
	// connect timeout.
	for key, want := range map[string]bool{"runtime.core.ready_timeout": true, "runtime.core.connect_timeout": false, "runtime.backend": false} {
		if result.Overridden(key) != want {
			t.Errorf("%s: overridden %v, source %q", key, !want, result.Sources[key])
		}
	}
	if result, err = Load(options(t, repository(t, ""), text)); err != nil || result.ProjectKey != "" || result.Overridden("runtime.core.ready_timeout") {
		t.Fatalf("no origin: %v %v", result, err)
	}
	if own, err := result.Overrides(); own != nil || err != nil {
		t.Fatalf("no origin: %v %v", own, err)
	}
}

func TestKeyIgnoresTheCallersRepository(t *testing.T) {
	root := repository(t, "git@github.com:acme/app.git")
	other := repository(t, "git@github.com:acme/other.git")
	t.Setenv("GIT_DIR", filepath.Join(other, ".git"))
	if key, err := Key(root); err != nil || key != "github.com/acme/app" {
		t.Fatalf("%q %v", key, err)
	}
}

func TestLoadReportsABrokenFile(t *testing.T) {
	if _, err := Load(options(t, t.TempDir(), "[broken")); err == nil {
		t.Fatal("accepted")
	}
}

// repositoryFolder looks like a repository without needing git to make it.
func repositoryFolder(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	return root
}
