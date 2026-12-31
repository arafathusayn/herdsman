//go:build acceptance

package recovery

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/secrets"
	"github.com/arafathusayn/herdsman/internal/wtree"
)

// TestUndoVerbRestoresWhatCleanTook drives the real binary and its daemon: a
// clean that keeps the worktree is undone beside it, and one that frees the
// worktree is undone in place.
func TestUndoVerbRestoresWhatCleanTook(t *testing.T) {
	root, err := os.MkdirTemp("", "uv") // Short: a socket path has a small limit on macOS.
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	if root, err = filepath.EvalSymlinks(root); err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(root, "herdsman")
	if out, err := exec.Command("go", "build", "-o", binary, "github.com/arafathusayn/herdsman/cmd/herdsman").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	private, home := filepath.Join(root, "p"), filepath.Join(root, "h")
	repo, tree := filepath.Join(root, "repo"), filepath.Join(root, "tree")
	for _, dir := range []string{private, home, repo} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	git(t, repo, "init", "-q", "-b", "main")
	write(t, repo, ".gitignore", ".env\n")
	git(t, repo, "add", ".")
	git(t, repo, "commit", "-q", "-m", "start")
	git(t, repo, "worktree", "add", "-q", "-b", "task", tree)
	write(t, tree, "new.txt", "untracked\n")
	write(t, tree, ".env", "TOKEN=only-copy\n")
	state, err := wtree.OpenState(filepath.Join(repo, ".git"))
	if err != nil {
		t.Fatal(err)
	}
	if err := state.PutWorktree(context.Background(), wtree.Worktree{Task: "task", Branch: "task", Path: tree}); err != nil {
		t.Fatal(err)
	}
	state.Close()

	env := append(os.Environ(), "HERDSMAN_PRIVATE_HOME="+private, "HOME="+home)
	startDaemon(t, binary, private, env)
	run := func(into any, args ...string) {
		t.Helper()
		cmd := exec.Command(binary, args...)
		cmd.Dir, cmd.Env = repo, env
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("herdsman %v: %v\n%s%s", args, err, out, stderr.String())
		}
		if err := json.Unmarshal(out, into); err != nil {
			t.Fatalf("herdsman %v: %v\n%s", args, err, out)
		}
	}
	type undone struct {
		Target   string `json:"target"`
		Original bool   `json:"original"`
	}
	check := func(at string) {
		t.Helper()
		for name, want := range map[string]string{"new.txt": "untracked\n", ".env": "TOKEN=only-copy\n"} {
			if got, err := os.ReadFile(filepath.Join(at, name)); err != nil || string(got) != want {
				t.Errorf("%s: %q %v", name, got, err)
			}
		}
	}

	var kept, freed struct {
		Reports []struct {
			Snapshot string `json:"snapshot"`
			Error    string `json:"error"`
		} `json:"reports"`
	}
	run(&kept, "clean", "task", "--force", "--archive-only", "-y", "--json")
	var beside undone
	run(&beside, "undo", kept.Reports[0].Snapshot, "--json")
	if beside.Original || beside.Target == tree {
		t.Fatalf("restored over the worktree: %+v", beside)
	}
	check(beside.Target)
	check(tree)
	var list struct {
		Rows []struct {
			Task string `json:"task"`
			Path string `json:"path"`
		} `json:"rows"`
	}
	run(&list, "ls", "--json")
	recorded := false
	for _, row := range list.Rows {
		recorded = recorded || row.Task == "task" && row.Path == tree
	}
	if !recorded {
		t.Fatalf("the worktree that stayed lost its task: %+v", list.Rows)
	}

	git(t, tree, "add", "new.txt")
	git(t, tree, "commit", "-q", "-m", "work")
	git(t, repo, "merge", "-q", "--ff-only", "task")
	run(&freed, "clean", "task", "-y", "--json")
	if _, err := os.Stat(tree); !os.IsNotExist(err) {
		t.Fatalf("clean left %s: %v", tree, err)
	}
	var back undone
	run(&back, "undo", freed.Reports[0].Snapshot, "--json")
	if !back.Original || back.Target != tree {
		t.Fatalf("restored to %+v, want %s", back, tree)
	}
	check(tree)
	if got := git(t, tree, "symbolic-ref", "--short", "HEAD"); got != "task" {
		t.Errorf("the restored tree is on %s", got)
	}
}

func startDaemon(t *testing.T, binary, private string, env []string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, binary, "daemon", "run")
	cmd.Env = env
	var log bytes.Buffer
	cmd.Stdout, cmd.Stderr = &log, &log
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		_ = cmd.Wait()
		if t.Failed() {
			t.Logf("daemon log:\n%s", log.String())
		}
	})
	socket := filepath.Join(private, "run", "daemon.sock")
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if conn, err := net.Dial("unix", socket); err == nil {
			conn.Close()
			return
		}
	}
	t.Fatal("the daemon did not come up")
}

// The herdsman that these tests start would ask the real keychain for the secrets that the
// variable of the caller lists, so the suite takes it out before the first test.
func TestTheSuiteStartsNothingWithSecretReferences(t *testing.T) {
	const child = "HERDSMAN_TEST_REFERENCES_CHILD"
	if os.Getenv(child) == "" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestTheSuiteStartsNothingWithSecretReferences$", "-test.count=1")
		cmd.Env = append(os.Environ(), child+"=1", secrets.RefsVariable+"=TOKEN=made-up/item")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		return
	}
	out, err := exec.Command("/bin/sh", "-c", `echo "${`+secrets.RefsVariable+`-none}"`).Output()
	if err != nil || string(out) != "none\n" {
		t.Errorf("a program of this suite gets %q, %v", out, err)
	}
}
