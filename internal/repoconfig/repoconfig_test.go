package repoconfig

import (
	"context"
	"os"
	"path/filepath"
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

func TestLoadFailsWhenTheRepositoryCannotBeNamed(t *testing.T) {
	broken := t.TempDir()
	if err := os.WriteFile(filepath.Join(broken, ".git"), []byte("gitdir: /nonexistent\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(options(t, broken, override)); err == nil {
		t.Fatal("the overrides were skipped without a word")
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
