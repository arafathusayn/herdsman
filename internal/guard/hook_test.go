package guard

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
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
	writeFile(t, filepath.Join(dir, "new.go"), "1")
	git("config", "status.showUntrackedFiles", "no")
	push("a file that a setting hides", false, 0, "origin", "b")
	git("config", "--unset", "status.showUntrackedFiles")
	if err := os.Remove(filepath.Join(dir, "new.go")); err != nil {
		t.Fatal(err)
	}
	git("checkout", "-q", "main")
	push("another branch", false, 0, "origin", "b")
	push("a deletion", true, 0, "origin", ":c")
}

// The checks fail when one part fails, or is killed, whichever it is.
func TestCheckPushFailsWithEachPart(t *testing.T) {
	const script = ".github/scripts/check-push.sh"
	body := readRepoFile(t, script)
	command := func(fail, how string) (*exec.Cmd, string) {
		t.Helper()
		dir := t.TempDir()
		writeFile(t, filepath.Join(dir, filepath.FromSlash(script)), body)
		writeFile(t, filepath.Join(dir, "web/vendor/reactre/packages/core/src/index.ts"), "")
		writeFile(t, filepath.Join(dir, "internal/herdr/testdata/herdr-schema.golden.json"), "schema\n")
		bin := filepath.Join(dir, "fakes")
		// Each fake says its name and arguments, and fails as it is told to.
		fake := "#!/bin/bash\nall=\"${0##*/} $*\"\nif [ -n \"$FAIL\" ] && [[ \"$all\" == \"$FAIL\"* ]]; then echo broken here; " + how + "; fi\n" +
			"if [ \"$1\" = run ]; then printf '#!/bin/bash\\necho schema\\n' >\"$5\"; chmod +x \"$5\"; fi\n"
		for _, name := range []string{"make", "go", "bun", "jq", "curl", "git"} {
			writeFile(t, filepath.Join(bin, name), fake)
			if err := os.Chmod(filepath.Join(bin, name), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		for _, name := range []string{"bin/herdsman", ".github/scripts/sdk-docs.sh"} {
			writeFile(t, filepath.Join(dir, name), fake)
			if err := os.Chmod(filepath.Join(dir, name), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		cmd := exec.Command("bash", filepath.Join(dir, filepath.FromSlash(script)))
		cmd.Env = append(os.Environ(), "FAIL="+fail, "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
		return cmd, dir
	}
	run := func(fail, how string) (string, error) {
		t.Helper()
		cmd, _ := command(fail, how)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	if out, err := run("", ":"); err != nil || !strings.Contains(out, "everything passed") {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, part := range []string{
		"make deps-verify", "make web", "make test-slow", "make test-rest", "make lint", "make check-sdk", "make check-conformance",
		"make check-sdk-ts", "make check-web", "go run", "make docs", "git status", "make build", "herdsman version", "make web-e2e", "sdk-docs.sh",
	} {
		if out, err := run(part, "exit 1"); err == nil || strings.Contains(out, "everything passed") || !strings.Contains(out, "FAIL  ") {
			t.Errorf("%s failed: %v\n%s", part, err, out)
		}
	}
	// The shell that runs the part goes too.
	if out, err := run("make test-rest", "kill -9 $PPID"); err == nil || strings.Contains(out, "everything passed") {
		t.Errorf("a killed part: %v\n%s", err, out)
	}

	// A stop ends what the parts started, and nothing else of the process group.
	cmd, dir := command("make test-slow", `sleep 60 & echo $! >"$PWD/worker.new"; mv "$PWD/worker.new" "$PWD/worker"; wait`)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	other := exec.Command("sleep", "60")
	other.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pgid: cmd.Process.Pid}
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Process.Kill(); _ = other.Wait() }()
	worker := 0
	for deadline := time.Now().Add(20 * time.Second); worker == 0 && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if text, err := os.ReadFile(filepath.Join(dir, "worker")); err == nil {
			worker, _ = strconv.Atoi(strings.TrimSpace(string(text)))
		}
	}
	if worker == 0 {
		t.Fatal("the part did not start")
	}
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err == nil || cmd.ProcessState.ExitCode() != 130 {
		t.Errorf("a stop: %v", err)
	}
	gone := false
	for deadline := time.Now().Add(10 * time.Second); !gone && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		gone = syscall.Kill(worker, 0) != nil
	}
	if !gone {
		_ = syscall.Kill(worker, syscall.SIGKILL)
		t.Error("what a part started goes on after the stop")
	}
	if err := syscall.Kill(other.Process.Pid, 0); err != nil {
		t.Errorf("the stop ended another program: %v", err)
	}
	if state, _ := exec.Command("ps", "-o", "stat=", "-p", strconv.Itoa(other.Process.Pid)).Output(); strings.HasPrefix(string(state), "Z") {
		t.Error("the stop ended another program")
	}
}
