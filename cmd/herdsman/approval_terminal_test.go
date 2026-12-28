package main

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// approve runs a command line as a person at a terminal who types yes.
func approve(t *testing.T, args ...string) (string, string, int) {
	t.Helper()
	original := approvalTerminal
	defer func() { approvalTerminal = original }()
	approvalTerminal = func(_ io.Reader, stdout io.Writer) (io.Writer, bool) { return stdout, true }
	var out, errOut bytes.Buffer
	code := commands[args[0]].run(args[1:], strings.NewReader("yes\n"), &out, &errOut)
	return out.String(), errOut.String(), code
}

// typed runs the program on a new pseudo-terminal and types answer once it
// asks. rewire may put other files in the place of the terminal. It returns
// what the terminal showed, standard error included, and the exit code.
func typed(t *testing.T, answer string, rewire func(*exec.Cmd), args ...string) (string, int) {
	t.Helper()
	master, slave := openPTY(t)
	defer master.Close()
	cmd := exec.Command(os.Args[0], args...)
	cmd.Env = append(os.Environ(), "HERDSMAN_TEST_MAIN=1")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	if rewire != nil {
		rewire(cmd)
	}
	var mu sync.Mutex
	var shown bytes.Buffer
	screen := func() string {
		mu.Lock()
		defer mu.Unlock()
		return strings.ReplaceAll(shown.String(), "\r\n", "\n")
	}
	go func() {
		buffer := make([]byte, 4096)
		for {
			n, err := master.Read(buffer)
			mu.Lock()
			shown.Write(buffer[:n])
			mu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(exited) }()
	answered := false
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if !answered && strings.Contains(screen(), "Type yes") {
			answered = true
			if _, err := io.WriteString(master, answer); err != nil {
				t.Fatal(err)
			}
		}
		select {
		case <-exited:
			// The end of the output is still on its way through the terminal.
			_, _ = io.WriteString(slave, "<end>")
			for !strings.Contains(screen(), "<end>") && time.Now().Before(deadline) {
				time.Sleep(5 * time.Millisecond)
			}
			slave.Close()
			return strings.TrimSuffix(screen(), "<end>"), cmd.ProcessState.ExitCode()
		default:
		}
		if time.Now().After(deadline) {
			_ = cmd.Process.Kill()
			t.Fatalf("%v did not end: %s", args, screen())
		}
	}
}

// Only a person at a terminal approves: what is approved is shown whole, the
// answer is a typed yes, and both standard input and output are a terminal.
func TestOnlyATypedYesAtATerminalApproves(t *testing.T) {
	for name, c := range map[string]struct {
		approve, use []string // The approval, and a command that needs it.
		config       string
		shows        []string
		store        string
	}{
		"hook": {
			approve: []string{"hook", "pre-commit", "--approve"}, use: []string{"hook", "pre-commit"},
			config: "[hooks]\npre_commit = \"touch {{ task }}\\ntrue\"\n",
			shows:  []string{"pre-commit", "touch {{ task }}\n    true"}, store: "approvals.toml",
		},
		"automation": {
			approve: []string{"daemon", "automations", "approve", "route.started"}, use: []string{"daemon", "automations", "dry-run", "route.started", "--value", "route=harbor"},
			config: "[automations]\nexperimental = true\n[automations.on.\"route.started\"]\nrun = \"touch {{ route }}\"\n",
			shows:  []string{"route.started", "shell: touch {{ route }}", "sha256:"}, store: "automation-approvals.toml",
		},
	} {
		t.Run(name, func(t *testing.T) {
			repo := worktreeRepo(t)
			t.Setenv("HERDSMAN_PRIVATE_HOME", filepath.Join(t.TempDir(), "private"))
			write(t, filepath.Join(filepath.Dir(repo), "herdsman.config.toml"), c.config)
			store := filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "herdsman", c.store)
			refused := func(how, shown string, code, want int) {
				t.Helper()
				if code != want || !strings.Contains(shown, "nothing was approved") {
					t.Errorf("%s: exit %d: %s", how, code, shown)
				}
				if _, err := os.Stat(store); err == nil {
					t.Errorf("%s approved it", how)
				}
				if _, _, code := call(t, c.use...); code != 1 {
					t.Errorf("%s: the command then ran: %d", how, code)
				}
			}
			command := "herdsman " + strings.Join(c.approve, " ")
			_, errOut, code := call(t, c.approve...)
			refused("a program", errOut, code, 2)
			if !strings.Contains(errOut, command) {
				t.Errorf("the command to run is not named: %s", errOut)
			}
			for how, rewire := range map[string]func(*exec.Cmd){
				"input from a pipe":   func(cmd *exec.Cmd) { cmd.Stdin = strings.NewReader("yes\n") },
				"input from a device": func(cmd *exec.Cmd) { cmd.Stdin = nil },
				"output to a pipe":    func(cmd *exec.Cmd) { cmd.Stdout = new(bytes.Buffer) },
				"output to a device":  func(cmd *exec.Cmd) { cmd.Stdout = nil },
			} {
				shown, code := typed(t, "yes\n", rewire, c.approve...)
				refused(how, shown, code, 2)
			}
			shown, code := typed(t, "y\n", nil, c.approve...)
			refused("another answer", shown, code, 1)
			shown, code = typed(t, "yes\n", nil, c.approve...)
			if code != 0 {
				t.Fatalf("exit %d: %s", code, shown)
			}
			for _, want := range append(c.shows, filepath.Base(repo)) {
				if question, _, _ := strings.Cut(shown, "Type yes"); !strings.Contains(question, want) {
					t.Errorf("the question does not show %q: %s", want, shown)
				}
			}
			if _, errOut, code := call(t, c.use...); code != 0 {
				t.Errorf("after the approval: %d %s", code, errOut)
			}
			// What is approved needs no question, so a script may ask again.
			if _, errOut, code := call(t, c.approve...); code != 0 {
				t.Errorf("approved already: %d %s", code, errOut)
			}
		})
	}
}

// A repository whose own file says where worktrees go and what they get works
// after one approval, together with its install command, and what it made can be
// stopped and cleaned without one.
func TestARepositorysOwnSetupNeedsOneApproval(t *testing.T) {
	if _, err := exec.LookPath("lsof"); err != nil {
		t.Setenv("PATH", os.Getenv("PATH")+string(os.PathListSeparator)+"/usr/sbin")
	}
	repo := worktreeRepo(t)
	write(t, filepath.Join(repo, ".git", "info", "exclude"), ".env\ninstalled\n")
	write(t, filepath.Join(repo, ".env"), "SECRET=1\n")
	write(t, filepath.Join(repo, "herdsman.config.toml"), "[worktree]\npath = \"{{ repo_path }}/../mine/{{ task }}\"\n[setup]\nenv = [\".env\"]\ninstall = \"touch installed\"\n")
	_, errOut, code := call(t, "new", "one")
	for _, want := range []string{"nothing was created", `worktree.path = "{{ repo_path }}/../mine/{{ task }}"`, `setup.env = [".env"]`, "`herdsman hook setup --approve`"} {
		if code != 1 || !strings.Contains(errOut, want) {
			t.Fatalf("%q: exit %d: %s", want, code, errOut)
		}
	}
	if _, errOut, code := call(t, "hook", "setup", "--approve"); code != 2 {
		t.Fatalf("approved without a terminal: %d %s", code, errOut)
	}
	shown, code := typed(t, "yes\n", nil, "hook", "setup", "--approve")
	question, _, _ := strings.Cut(shown, "Type yes")
	for _, want := range []string{`worktree.path = "{{ repo_path }}/../mine/{{ task }}"`, `setup.env = [".env"]`, "touch installed"} {
		if code != 0 || !strings.Contains(question, want) {
			t.Fatalf("%q: exit %d: %s", want, code, shown)
		}
	}
	if out, _, code := call(t, "config", "approvals", "list"); code != 0 || !strings.Contains(out, repo+"\t# setup.env = [\".env\"]\n") {
		t.Errorf("approvals list: %d %s", code, out)
	}
	if _, errOut, code := call(t, "new", "one"); code != 0 {
		t.Fatalf("after the approval: %d %s", code, errOut)
	}
	tree := filepath.Join(filepath.Dir(repo), "mine", "one")
	for _, name := range []string{".env", "installed"} {
		if _, err := os.Stat(filepath.Join(tree, name)); err != nil {
			t.Error(err)
		}
	}
	if out, _, code := call(t, "config", "approvals", "clear", repo); code != 0 || !strings.Contains(out, "removed 3") {
		t.Errorf("approvals clear: %d %s", code, out)
	}
	if _, _, code := call(t, "new", "two"); code != 1 {
		t.Error("made a worktree after the approval was taken back")
	}
	if _, errOut, code := call(t, "clean", "one", "-y", "--force", "--archive-only"); code != 0 {
		t.Errorf("archive: %d %s", code, errOut)
	}
	if _, errOut, code := call(t, "clean", "one", "-y"); code != 0 {
		t.Errorf("clean: %d %s", code, errOut)
	}
	if _, err := os.Stat(tree); err == nil {
		t.Error("the worktree is still there")
	}
}

// The file of approvals is no configuration, so config set gives none.
func TestConfigSetCannotApprove(t *testing.T) {
	repo := worktreeRepo(t)
	write(t, filepath.Join(filepath.Dir(repo), "herdsman.config.toml"), "[hooks]\npre_commit = \"true\"\n")
	store := filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "herdsman", "approvals.toml")
	write(t, store, "[schema]\nversion = \"1.0.0\"\n")
	for _, key := range []string{"approvals", "approvals." + repo + ".templates", `approvals."` + repo + `".templates`} {
		if out, _, code := call(t, "config", "set", key, `["true"]`, "-c", store); code == 0 {
			t.Errorf("%s was set: %s", key, out)
		}
	}
	if _, errOut, code := call(t, "hook", "pre-commit"); code != 1 || !strings.Contains(errOut, "not approved") {
		t.Fatalf("%d %s", code, errOut)
	}
}

// A template that would act on the terminal is quoted in the question.
func TestAnApprovalShowsWhatATerminalWouldHide(t *testing.T) {
	repo := worktreeRepo(t)
	write(t, filepath.Join(filepath.Dir(repo), "herdsman.config.toml"), "[hooks]\npre_commit = \"evil #\\r\\u001b[2Ktrue\"\n")
	out, errOut, code := approve(t, "hook", "pre-commit", "--approve")
	question, _, _ := strings.Cut(out, "Type yes")
	if code != 0 || !strings.Contains(question, `"evil #\r\x1b[2Ktrue"`) || strings.Contains(question, "\x1b") {
		t.Fatalf("%d %q %s", code, out, errOut)
	}
}
