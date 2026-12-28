package guard

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const pushHook = ".githooks/pre-push"

// A push goes out only when every check passed on what it brings.
func TestThePushHookRunsTheChecksOnce(t *testing.T) {
	hook, err := os.ReadFile(filepath.Join(repoRoot, filepath.FromSlash(pushHook)))
	if err != nil {
		t.Fatal(err)
	}
	dir, server := t.TempDir(), filepath.Join(t.TempDir(), "server.git")
	calls := filepath.Join(t.TempDir(), "calls")
	t.Setenv("CALLS", calls)
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_SYSTEM", os.DevNull)
	run := func(args ...string) (string, bool) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=a", "-c", "user.email=a@example.com"}, args...)...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		return string(out), err == nil
	}
	git := func(args ...string) {
		t.Helper()
		if out, ok := run(args...); !ok {
			t.Fatalf("git %q: %s", args, out)
		}
	}
	commit := func(file, text string) {
		t.Helper()
		writeFile(t, filepath.Join(dir, file), text)
		git("add", "-A")
		git("commit", "-q", "-m", "x")
	}
	push := func(name string, passes bool, tests int, args ...string) {
		t.Helper()
		_ = os.Remove(calls)
		out, ok := run(append([]string{"push", "-q"}, args...)...)
		ran, _ := os.ReadFile(calls)
		if ok != passes || strings.Count(string(ran), "\n") != tests {
			t.Errorf("%s: pushed %v, tested %q\n%s", name, ok, ran, out)
		}
	}
	git("init", "-q", "-b", "main")
	git("init", "-q", "--bare", server)
	git("remote", "add", "origin", server)
	writeFile(t, filepath.Join(dir, "Makefile"), "check-push:\n\t@echo \"$$GIT_DIR$$GIT_INDEX_FILE|\" >>$$CALLS; ! test -e broken.go\n")
	commit("a.go", "1")
	git("push", "-q", "origin", "main")
	if err := os.MkdirAll(filepath.Join(dir, ".git", "h"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".git", "h", "pre-push"), hook, 0o755); err != nil {
		t.Fatal(err)
	}
	git("config", "core.hooksPath", filepath.Join(dir, ".git", "h"))

	git("checkout", "-q", "-b", "b")
	commit("a.go", "2")
	push("a change", true, 1, "origin", "b")
	if ran, _ := os.ReadFile(calls); string(ran) != "|\n" {
		t.Errorf("the checks got Git's variables: %q", ran)
	}
	push("the same again", true, 0, "origin", "b:c")
	git("commit", "-q", "--amend", "-m", "y")
	push("the same files in another commit", true, 0, "-f", "origin", "b")
	commit("broken.go", "1")
	push("a failure", false, 1, "origin", "b")
	push("a failure is not remembered", false, 1, "origin", "b")
	git("rm", "-q", "broken.go")
	commit("a.go", "3")
	writeFile(t, filepath.Join(dir, "a.go"), "4")
	push("a changed folder", false, 0, "origin", "b")
	git("checkout", "-q", "a.go")
	git("checkout", "-q", "main")
	push("another branch", false, 0, "origin", "b")
	push("a deletion", true, 0, "origin", ":c")
}
