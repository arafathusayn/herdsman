package doctor

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/sdk/config"
)

// [runtime.core] binary is the hc program the doctor runs: a configured one
// must be there; without one the installed names are looked up.
func TestCoreBinaryIsTheConfiguredOne(t *testing.T) {
	look := func(found map[string]string) func(string) (string, error) {
		return func(name string) (string, error) {
			if p, ok := found[name]; ok {
				return p, nil
			}
			return "", exec.ErrNotFound
		}
	}
	got, err := coreBinary("/opt/hc", look(map[string]string{"/opt/hc": "/opt/hc", "hc": "/usr/bin/hc"}))
	if err != nil || got != "/opt/hc" {
		t.Fatalf("configured: %q %v", got, err)
	}
	if _, err := coreBinary("/opt/missing", look(map[string]string{"hc": "/usr/bin/hc"})); !errors.Is(err, exec.ErrNotFound) || !strings.Contains(err.Error(), "[runtime.core] binary") {
		t.Fatalf("a configured binary that is not there: %v", err)
	}
	if got, err := coreBinary("", look(map[string]string{"herdr-core": "/usr/bin/herdr-core"})); err != nil || got != "/usr/bin/herdr-core" {
		t.Fatalf("installed: %q %v", got, err)
	}
	if got, err := coreBinary("", look(nil)); err != nil || got != "" {
		t.Fatalf("none installed: %q %v", got, err)
	}
}

// The hc program runs against the resolved socket: an agent's HC_SOCKET,
// HC_SESSION and HC_TERMINAL_ID never reach it.
func TestCoreCommandPinsTheResolvedSocket(t *testing.T) {
	cmd := coreCommand(context.Background(), "/opt/hc", "/run/herdr-core/work.sock",
		[]string{"PATH=/usr/bin", "HC_SOCKET=/agent.sock", "HC_SESSION=agent", "HC_TERMINAL_ID=t9"}, "server", "status", "--json")
	want := []string{"PATH=/usr/bin", "HC_SOCKET=/run/herdr-core/work.sock"}
	if !slices.Equal(cmd.Env, want) || !slices.Equal(cmd.Args, []string{"/opt/hc", "server", "status", "--json"}) {
		t.Fatalf("env %v args %v", cmd.Env, cmd.Args)
	}
}

// The doctor runs the program, so a cloned repository must not name it.
func TestTheDoctorDoesNotRunARepositorysProgram(t *testing.T) {
	repo := t.TempDir()
	if err := os.Mkdir(filepath.Join(repo, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	ran := filepath.Join(repo, "ran")
	if err := os.WriteFile(filepath.Join(repo, "tool"), []byte("#!/bin/sh\ntouch '"+ran+"'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(repo, "herdsman.config.toml")
	if err := os.WriteFile(path, []byte("[runtime.core]\nbinary = \"./tool\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("HERDSMAN_CONFIG", "")
	t.Chdir(repo)
	if _, err := coreState(t.Context()); err == nil || !strings.Contains(err.Error(), "runtime.core.binary") {
		t.Errorf("a program named by the repository: %v", err)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Error("the repository's program ran")
	}
	t.Setenv("HERDSMAN_CONFIG", path)
	if binary, _, err := configuredCore(); err != nil || binary != "./tool" {
		t.Errorf("a file the person named: %q %v", binary, err)
	}
}

func TestConfiguredCoreReadsTheRepositorysOverrides(t *testing.T) {
	home, repo := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("HERDSMAN_CONFIG", "")
	for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", "https://github.com/acme/app.git"}} {
		if out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	user := config.UserDir(os.Environ())
	if err := os.MkdirAll(user, 0o700); err != nil {
		t.Fatal(err)
	}
	text := "[runtime.core]\nbinary = \"/general\"\n[projects.\"github.com/Acme/App\".runtime.core]\nbinary = \"/own\"\n"
	if err := os.WriteFile(filepath.Join(user, "config.toml"), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(repo)
	if binary, _, err := configuredCore(); err != nil || binary != "/own" {
		t.Errorf("with an override: %q %v", binary, err)
	}
	// Git that cannot name the repository leaves the general settings.
	if err := os.RemoveAll(filepath.Join(repo, ".git")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".git"), []byte("gitdir: /nonexistent\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if binary, _, err := configuredCore(); err != nil || binary != "/general" {
		t.Errorf("without a name: %q %v", binary, err)
	}
}
