package agenttest

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/secrets"
)

// The person's own Git settings, as the cases below give them to the child.
const personsHelper = "credential.helper"

const childEnv = "HERDSMAN_AGENTTEST_CHILD"

func TestMain(m *testing.M) {
	if os.Getenv(childEnv) != "" {
		os.Exit(Main(m))
	}
	os.Exit(m.Run())
}

// TestChild is the test that the cases below run in a process of its own.
func TestChild(t *testing.T) {
	switch os.Getenv(childEnv) {
	case "reaches":
		if err := exec.Command("claude", "--help").Run(); err == nil {
			t.Fatal("the stand-in succeeded")
		}
	case "reads the keychain":
		if _, err := secrets.System().Load("s", "a"); err == nil {
			t.Fatal("the stand-in succeeded")
		}
	case "reaches gh":
		_ = exec.Command("gh", "--version").Run() // A caller that ignores the failure.
	case "ordinary":
		gitStaysLocal(t)
		ghIsAStandIn(t)
	case "live":
		gitStaysLocal(t)
	case "stubbed":
		if refs, set := os.LookupEnv(secrets.RefsVariable); set {
			t.Fatalf("a program of this test would read %s from the keychain", refs)
		}
		own := t.TempDir()
		if err := os.WriteFile(filepath.Join(own, "claude"), []byte("#!/bin/sh\necho stub\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", own+string(os.PathListSeparator)+os.Getenv("PATH"))
		if out, err := exec.Command("claude", "--help").Output(); err != nil || string(out) != "stub\n" {
			t.Fatalf("%q %v", out, err)
		}
	}
}

// gitStaysLocal is what a test's own Git may do: read a local repository, and nothing
// with the network or with the person's settings.
func gitStaysLocal(t *testing.T) {
	t.Helper()
	t.Setenv("LC_ALL", "C")
	dir := t.TempDir()
	git := func(args ...string) (string, error) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	// Nothing listens at this address. A refused connection would mean that Git tried it.
	if out, err := git("ls-remote", "https://127.0.0.1:1/repo.git"); err == nil || !strings.Contains(out, "transport 'https' not allowed") {
		t.Errorf("https: %v\n%s", err, out)
	}
	for _, args := range [][]string{
		{"init", "-q", "-b", "main", "origin"},
		{"-C", "origin", "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", "first"},
	} {
		if out, err := git(args...); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	if out, err := git("ls-remote", "file://"+filepath.Join(dir, "origin"), "refs/heads/main"); err != nil || !strings.Contains(out, "refs/heads/main") {
		t.Errorf("a local repository: %v\n%s", err, out)
	}
	if out, err := git("config", "--show-origin", "--list"); err != nil || out != "" {
		t.Errorf("settings from outside the test: %v\n%s", err, out)
	}
	for name, want := range map[string]string{"GIT_TERMINAL_PROMPT": "0", "GIT_CONFIG_SYSTEM": os.DevNull} {
		if got := os.Getenv(name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
}

// ghIsAStandIn looks only: running the installed gh would ask for the person's sign-in.
func ghIsAStandIn(t *testing.T) {
	t.Helper()
	gh, err := exec.LookPath("gh")
	if err != nil || !strings.HasPrefix(filepath.Base(filepath.Dir(gh)), "agenttest") {
		t.Errorf("gh is %q (%v), not the stand-in", gh, err)
	}
}

// The caller here has settings of every kind that Git reads. Only 1 asks for the live
// tests, which need the installed programs, and no Git of the person either.
func TestGitInATestStaysLocal(t *testing.T) {
	for live, mode := range map[string]string{"": "ordinary", "0": "ordinary", "false": "ordinary", "1": "live"} {
		t.Run(mode+" with "+liveEnv+"="+live, func(t *testing.T) { childWithThePersonsSettings(t, live, mode) })
	}
}

func childWithThePersonsSettings(t *testing.T, live, mode string) {
	t.Helper()
	settings := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(settings, []byte("[credential]\n\thelper = person\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestChild$", "-test.count=1")
	cmd.Env = append(os.Environ(), childEnv+"="+mode, liveEnv+"="+live, "GIT_ALLOW_PROTOCOL=file:https", "GIT_TERMINAL_PROMPT=1",
		"GIT_CONFIG_GLOBAL="+settings, "GIT_CONFIG_SYSTEM="+settings, "GIT_CONFIG_NOSYSTEM=0",
		"GIT_CONFIG="+settings,
		"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0="+personsHelper, "GIT_CONFIG_VALUE_0=counted",
		"GIT_CONFIG_PARAMETERS='"+personsHelper+"=parameter'")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("%v\n%s", err, out)
	}
}

func TestATestThatReachesAnAgentFailsItsPackage(t *testing.T) {
	for mode, names := range map[string]string{"reaches": "claude --help", "reads the keychain": keychainTool, "reaches gh": "gh --version", "stubbed": ""} {
		cmd := exec.Command(os.Args[0], "-test.run=^TestChild$", "-test.count=1")
		cmd.Env = append(os.Environ(), childEnv+"="+mode, liveEnv+"=", secrets.RefsVariable+"=T=s/a")
		out, err := cmd.CombinedOutput()
		if (err != nil) != (names != "") {
			t.Errorf("%s: err = %v\n%s", mode, err, out)
		}
		if !strings.Contains(string(out), names) {
			t.Errorf("%s: the command is not named\n%s", mode, out)
		}
	}
}
