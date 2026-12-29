package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/sdk/config"
)

func gitOut(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@t"}, args...)...)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return string(out)
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// commitRepo is a repository whose commits need no user configuration and
// whose PATH holds git and nothing a generator could be found in.
func commitRepo(t *testing.T) string {
	t.Helper()
	repo := worktreeRepo(t)
	t.Setenv("GIT_AUTHOR_NAME", "t")
	t.Setenv("GIT_AUTHOR_EMAIL", "t@t")
	t.Setenv("GIT_COMMITTER_NAME", "t")
	t.Setenv("GIT_COMMITTER_EMAIL", "t@t")
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	if err := os.Symlink(realGit, filepath.Join(bin, "git")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+"/usr/bin"+string(os.PathListSeparator)+"/bin")
	return repo
}

func configure(t *testing.T, repo, content string) {
	t.Helper()
	write(t, filepath.Join(filepath.Dir(repo), "herdsman.config.json"), content)
}

func generator(t *testing.T, repo, body string) {
	t.Helper()
	script := filepath.Join(t.TempDir(), "gen")
	if err := os.WriteFile(script, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(script)
	configure(t, repo, `{"commit":{"generation":{"command":`+string(encoded)+`,"template_append":"Say hello."}}}`)
}

func taskTree(t *testing.T, repo string) string {
	t.Helper()
	if out, errOut, code := call(t, "new", "one", "--no-setup"); code != 0 {
		t.Fatalf("%s %s", out, errOut)
	}
	tree := filepath.Join(filepath.Dir(repo), "repo.worktrees", "one")
	t.Chdir(tree)
	return tree
}

func subject(t *testing.T, dir string) string {
	t.Helper()
	return strings.TrimSpace(gitOut(t, dir, "log", "-1", "--format=%s"))
}

func TestCommitWithNoHarnessUsesAValidFallbackAndSaysSo(t *testing.T) {
	repo := commitRepo(t)
	tree := taskTree(t, repo)
	write(t, filepath.Join(tree, "a.txt"), "a\n")
	out, errOut, code := call(t, "commit")
	if code != 0 {
		t.Fatalf("%s %s", out, errOut)
	}
	if got := subject(t, tree); got != "feat(one): update a.txt" {
		t.Fatal(got)
	}
	if !strings.Contains(errOut, "no commit message generator") {
		t.Fatal(errOut)
	}
	if !strings.Contains(out, "feat(one): update a.txt") {
		t.Fatal(out)
	}
}

func TestCommitUsesTheGeneratorsMessageAndPrompt(t *testing.T) {
	repo := commitRepo(t)
	seen := filepath.Join(t.TempDir(), "seen")
	generator(t, repo, "cat > "+seen+"\necho 'fix: repair the thing'\necho\necho 'because it broke'\n")
	tree := taskTree(t, repo)
	write(t, filepath.Join(tree, "a.txt"), "hello content\n")
	write(t, filepath.Join(tree, "bun.lock"), "LOCKFILE BODY\n")
	if out, errOut, code := call(t, "commit", "--scope", "api"); code != 0 {
		t.Fatalf("%s %s", out, errOut)
	}
	if got := gitOut(t, tree, "log", "-1", "--format=%B"); got != "fix(api): repair the thing\n\nbecause it broke\n\n" {
		t.Fatalf("%q", got)
	}
	data, _ := os.ReadFile(seen)
	prompt := string(data)
	for _, want := range []string{"hello content", "Say hello.", "feat/one", "first", "a.txt"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("no %q in\n%s", want, prompt)
		}
	}
	if strings.Contains(prompt, "LOCKFILE BODY") {
		t.Error("the lock file reached the prompt")
	}
}

func TestCommitRefusesAnAnswerThatNeverParses(t *testing.T) {
	repo := commitRepo(t)
	generator(t, repo, "cat > /dev/null\necho 'garbage'\n")
	tree := taskTree(t, repo)
	write(t, filepath.Join(tree, "a.txt"), "a\n")
	before := gitOut(t, tree, "rev-parse", "HEAD")
	_, errOut, code := call(t, "commit")
	if code != 1 || !strings.Contains(errOut, "pass -m") {
		t.Fatalf("%d %s", code, errOut)
	}
	if gitOut(t, tree, "rev-parse", "HEAD") != before {
		t.Fatal("a commit was made")
	}
}

func TestCommitFallsBackWhenTheGeneratorFails(t *testing.T) {
	repo := commitRepo(t)
	generator(t, repo, "exit 9\n")
	tree := taskTree(t, repo)
	write(t, filepath.Join(tree, "a.txt"), "a\n")
	_, errOut, code := call(t, "commit", "--type", "docs")
	if code != 0 || !strings.Contains(errOut, "the generator failed") {
		t.Fatalf("%d %s", code, errOut)
	}
	if got := subject(t, tree); got != "docs(one): update a.txt" {
		t.Fatal(got)
	}
}

func TestCommitGenerationOff(t *testing.T) {
	repo := commitRepo(t)
	configure(t, repo, `{"commit":{"generation":{"enabled":false}}}`)
	tree := taskTree(t, repo)
	write(t, filepath.Join(tree, "a.txt"), "a\n")
	_, errOut, code := call(t, "commit")
	if code != 0 || !strings.Contains(errOut, "generation is off") {
		t.Fatalf("%d %s", code, errOut)
	}
}

func TestCommitMessageFlag(t *testing.T) {
	repo := commitRepo(t)
	tree := taskTree(t, repo)
	write(t, filepath.Join(tree, "a.txt"), "a\n")
	if _, errOut, code := call(t, "commit", "-m", "Not conventional"); code != 1 || !strings.Contains(errOut, "not a conventional") {
		t.Fatalf("%d %s", code, errOut)
	}
	if _, errOut, code := call(t, "commit", "-m", "feat: x", "--type", "fix"); code != 1 || !strings.Contains(errOut, "drop --type") {
		t.Fatalf("%d %s", code, errOut)
	}
	if _, errOut, code := call(t, "commit", "--type", "nope"); code != 1 || !strings.Contains(errOut, "not one of") {
		t.Fatalf("%d %s", code, errOut)
	}
	out, errOut, code := call(t, "commit", "-m", "feat: given", "--json")
	if code != 0 {
		t.Fatalf("%s %s", out, errOut)
	}
	if !strings.Contains(out, `"source":"given"`) || subject(t, tree) != "feat: given" {
		t.Fatal(out)
	}
	if _, errOut, code := call(t, "commit", "-m", "feat: again"); code != 1 || !strings.Contains(errOut, "nothing to commit") {
		t.Fatalf("%d %s", code, errOut)
	}
}

func TestCommitStagePolicies(t *testing.T) {
	repo := commitRepo(t)
	configure(t, repo, `{"commit":{"stage":"tracked"}}`)
	tree := taskTree(t, repo)
	write(t, filepath.Join(tree, "kept.txt"), "1\n")
	gitOut(t, tree, "add", "kept.txt")
	gitOut(t, tree, "commit", "-q", "-m", "chore: seed")
	write(t, filepath.Join(tree, "kept.txt"), "2\n")
	write(t, filepath.Join(tree, "new.txt"), "n\n")
	if _, errOut, code := call(t, "commit", "-m", "fix: tracked only"); code != 0 {
		t.Fatal(errOut)
	}
	if got := strings.TrimSpace(gitOut(t, tree, "show", "--name-only", "--format=", "HEAD")); got != "kept.txt" {
		t.Fatal(got)
	}

	configure(t, repo, `{"commit":{"stage":"none"}}`)
	if _, errOut, code := call(t, "commit", "-m", "fix: none"); code != 1 || !strings.Contains(errOut, "nothing to commit") {
		t.Fatalf("%d %s", code, errOut)
	}
	configure(t, repo, `{"commit":{"stage":"sometimes"}}`)
	if _, errOut, code := call(t, "commit", "-m", "fix: bad"); code != 1 || !strings.Contains(errOut, "commit.stage") {
		t.Fatalf("%d %s", code, errOut)
	}
}

// The section is read like every other one: from the user's file, and from a
// project file beside the repository or in it.
func TestCommitReadsItsSectionFromEveryConfigurationFile(t *testing.T) {
	places := map[string]func(repo string) string{
		"beside the repository": func(repo string) string { return filepath.Join(filepath.Dir(repo), "herdsman.config.toml") },
		"in the repository":     func(repo string) string { return filepath.Join(repo, "herdsman.config.toml") },
		"the user's file": func(string) string {
			return filepath.Join(config.UserDir(os.Environ()), "config.toml")
		},
	}
	for name, place := range places {
		t.Run(name, func(t *testing.T) {
			repo := commitRepo(t)
			tree := taskTree(t, repo)
			write(t, filepath.Join(tree, "kept.txt"), "1\n")
			gitOut(t, tree, "add", "kept.txt")
			gitOut(t, tree, "commit", "-q", "-m", "chore: seed")

			write(t, place(repo), "[commit]\nstage = \"tracked\"\n\n[commit.generation]\nenabled = false\n")
			write(t, filepath.Join(tree, "kept.txt"), "2\n")
			write(t, filepath.Join(tree, "new.txt"), "n\n")
			_, errOut, code := call(t, "commit")
			if code != 0 || !strings.Contains(errOut, "generation is off") {
				t.Fatalf("%d %s", code, errOut)
			}
			if got := strings.TrimSpace(gitOut(t, tree, "show", "--name-only", "--format=", "HEAD")); got != "kept.txt" {
				t.Fatalf("stage = tracked committed %q", got)
			}

			write(t, place(repo), "[commit]\nstage = \"index\"\n")
			if _, errOut, code := call(t, "commit", "-m", "fix: index"); code != 1 || !strings.Contains(errOut, "nothing to commit") {
				t.Fatalf("stage = index: %d %s", code, errOut)
			}
		})
	}
}

// A file that came with the repository may shape the message but may not name
// the program that writes it.
func TestCommitDoesNotRunAProgramTheRepositoryNames(t *testing.T) {
	repo := commitRepo(t)
	ran := filepath.Join(t.TempDir(), "ran")
	settings := "[commit.generation]\ncommand = \"touch '" + ran + "'; echo 'feat: generated'\"\n"
	tree := taskTree(t, repo)
	write(t, filepath.Join(repo, "herdsman.config.toml"), settings)
	write(t, filepath.Join(tree, "a"), "a\n")
	_, errOut, code := call(t, "commit")
	if code != 0 || !strings.Contains(errOut, "commit.generation.command") {
		t.Fatalf("%d %s", code, errOut)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Fatal("the program ran")
	}

	if err := os.Rename(filepath.Join(repo, "herdsman.config.toml"), filepath.Join(filepath.Dir(repo), "herdsman.config.toml")); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(tree, "b"), "b\n")
	if _, errOut, code := call(t, "commit"); code != 0 {
		t.Fatal(errOut)
	}
	if got := subject(t, tree); got != "feat: generated" {
		t.Fatalf("beside the repository: %q", got)
	}
}

// The folder beside a checkout can be part of another one, as it is for a
// submodule. Only a file that a person named is theirs wherever it lies.
func TestCommitTakesTheProgramOfAFileInAnyRepositoryOnlyWhenNamed(t *testing.T) {
	toml := func(command string) string { return "[commit.generation]\ncommand = \"" + command + "\"\n" }
	for name, c := range map[string]struct {
		file, text  string
		link, named bool
	}{
		"beside a nested checkout":           {file: "herdsman.config.toml"},
		"a link into a repository":           {file: "herdsman.config.toml", link: true},
		"JSON that only this verb can read":  {file: "herdsman.config.json", text: `{"commit":{"stage":"none","generation":{"command":"COMMAND"}}}`},
		"named by a person":                  {file: "herdsman.config.toml", named: true},
		"named by a person, and inside this": {file: "repo/herdsman.config.toml", named: true},
	} {
		t.Run(name, func(t *testing.T) {
			repo := commitRepo(t)
			outer := filepath.Dir(repo)
			ran := filepath.Join(t.TempDir(), "ran")
			command := "touch '" + ran + "'; echo 'feat: generated'"
			text := toml(command)
			if c.text != "" {
				text = strings.ReplaceAll(c.text, "COMMAND", command)
			}
			tree := taskTree(t, repo)
			path := filepath.Join(outer, c.file)
			if c.link {
				other := t.TempDir()
				gitOut(t, other, "init", "-q")
				write(t, filepath.Join(other, "sub", "settings.toml"), text)
				if err := os.Symlink(filepath.Join(other, "sub", "settings.toml"), path); err != nil {
					t.Fatal(err)
				}
			} else {
				gitOut(t, outer, "init", "-q")
				write(t, path, text)
			}
			if c.named {
				t.Setenv("HERDSMAN_CONFIG", path)
			}
			write(t, filepath.Join(tree, "a"), "a\n")
			gitOut(t, tree, "add", "a")
			_, errOut, code := call(t, "commit")
			if code != 0 || strings.Contains(errOut, "commit.generation.command") == c.named {
				t.Fatalf("%d %s", code, errOut)
			}
			if _, err := os.Stat(ran); (err == nil) != c.named {
				t.Fatalf("ran: %v, named: %v", err == nil, c.named)
			}
		})
	}
}

func TestCommitDryRunChangesNothing(t *testing.T) {
	repo := commitRepo(t)
	generator(t, repo, "cat > /dev/null\necho 'feat: preview'\n")
	tree := taskTree(t, repo)
	write(t, filepath.Join(tree, "a.txt"), "a\n")
	before := gitOut(t, tree, "status", "--porcelain=v1") + gitOut(t, tree, "rev-parse", "HEAD")
	out, errOut, code := call(t, "commit", "--dry-run")
	if code != 0 {
		t.Fatalf("%s %s", out, errOut)
	}
	for _, want := range []string{"--- prompt", "--- command", "--- message (generated)", "feat: preview"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in %s", want, out)
		}
	}
	if after := gitOut(t, tree, "status", "--porcelain=v1") + gitOut(t, tree, "rev-parse", "HEAD"); after != before {
		t.Fatalf("%q != %q", after, before)
	}
}

func TestCommitSquashFoldsTheBranch(t *testing.T) {
	repo := commitRepo(t)
	tree := taskTree(t, repo)
	for _, name := range []string{"a", "b"} {
		write(t, filepath.Join(tree, name), name+"\n")
		gitOut(t, tree, "add", name)
		gitOut(t, tree, "commit", "-q", "-m", "chore: "+name)
	}
	write(t, filepath.Join(tree, "c"), "c\n")
	if _, errOut, code := call(t, "commit", "--squash", "main", "-m", "feat: all of it"); code != 0 {
		t.Fatal(errOut)
	}
	if got := strings.TrimSpace(gitOut(t, tree, "rev-list", "--count", "main..HEAD")); got != "1" {
		t.Fatal(got)
	}
	if got := strings.Fields(gitOut(t, tree, "show", "--name-only", "--format=", "HEAD")); strings.Join(got, " ") != "a b c" {
		t.Fatal(got)
	}
}

func TestCommitSquashRestoresTheBranchWhenGitRefuses(t *testing.T) {
	repo := commitRepo(t)
	tree := taskTree(t, repo)
	write(t, filepath.Join(tree, "a"), "a\n")
	gitOut(t, tree, "add", "a")
	gitOut(t, tree, "commit", "-q", "-m", "chore: a")
	head := gitOut(t, tree, "rev-parse", "HEAD")
	hook := filepath.Join(repo, ".git", "hooks", "pre-commit")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(tree, "b"), "b\n")
	if _, _, code := call(t, "commit", "--squash", "main", "-m", "feat: x"); code != 1 {
		t.Fatal(code)
	}
	if got := gitOut(t, tree, "rev-parse", "HEAD"); got != head {
		t.Fatalf("%s != %s", got, head)
	}
}

// squashTree is a task's worktree with one commit to fold.
func squashTree(t *testing.T, repo string) (tree, head string) {
	t.Helper()
	tree = taskTree(t, repo)
	write(t, filepath.Join(tree, "a"), "a\n")
	gitOut(t, tree, "add", "a")
	gitOut(t, tree, "commit", "-q", "-m", "chore: a")
	return tree, strings.TrimSpace(gitOut(t, tree, "rev-parse", "HEAD"))
}

func TestCommitSquashRefusesACommitMadeWhileTheMessageIsWritten(t *testing.T) {
	repo := commitRepo(t)
	generator(t, repo, "cat > /dev/null\necho z > landed\ngit add landed\ngit commit -qm 'fix: landed meanwhile' || exit 1\necho 'feat: only a'\n")
	tree, head := squashTree(t, repo)
	_, errOut, code := call(t, "commit", "--squash", "main")
	if code != 1 || !strings.Contains(errOut, "changed while") {
		t.Fatalf("%d %s", code, errOut)
	}
	if got := subject(t, tree); got != "fix: landed meanwhile" {
		t.Fatalf("the branch is at %q", got)
	}
	if got := strings.TrimSpace(gitOut(t, tree, "rev-parse", "HEAD~1")); got != head {
		t.Fatalf("%s != %s", got, head)
	}
}

func TestCommitSquashRefusesAnIndexThatChangedWhileTheMessageIsWritten(t *testing.T) {
	repo := commitRepo(t)
	generator(t, repo, "cat > /dev/null\necho z > late\ngit add late\necho 'feat: only a'\n")
	tree, head := squashTree(t, repo)
	_, errOut, code := call(t, "commit", "--squash", "main")
	if code != 1 || !strings.Contains(errOut, "changed while") {
		t.Fatalf("%d %s", code, errOut)
	}
	if got := strings.TrimSpace(gitOut(t, tree, "rev-parse", "HEAD")); got != head {
		t.Fatalf("%s != %s", got, head)
	}
}

// Putting the branch back must not drop a commit that git's own hooks, or
// anyone else, added after the branch was moved.
func TestCommitSquashKeepsACommitMadeWhileGitCommits(t *testing.T) {
	repo := commitRepo(t)
	tree, head := squashTree(t, repo)
	hook := "#!/bin/sh\ngit update-ref HEAD $(git commit-tree -p HEAD -m 'fix: landed meanwhile' 'HEAD^{tree}')\nexit 1\n"
	if err := os.WriteFile(filepath.Join(repo, ".git", "hooks", "pre-commit"), []byte(hook), 0o755); err != nil {
		t.Fatal(err)
	}
	_, errOut, code := call(t, "commit", "--squash", "main", "-m", "feat: x")
	if code != 1 || !strings.Contains(errOut, head) {
		t.Fatalf("%d %s", code, errOut)
	}
	if got := subject(t, tree); got != "fix: landed meanwhile" {
		t.Fatalf("the branch is at %q", got)
	}
}

// A squash that is interrupted while git's hooks run puts the branch back
// before the command ends.
func TestCommitSquashPutsTheBranchBackOnASignal(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP} {
		t.Run(sig.String(), func(t *testing.T) {
			repo := commitRepo(t)
			tree, head := squashTree(t, repo)
			started := filepath.Join(t.TempDir(), "started")
			hook := "#!/bin/sh\ntouch '" + started + "'\nsleep 20\n"
			if err := os.WriteFile(filepath.Join(repo, ".git", "hooks", "pre-commit"), []byte(hook), 0o755); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(os.Args[0], "commit", "--squash", "main", "-m", "feat: x")
			cmd.Env = append(os.Environ(), "HERDSMAN_TEST_MAIN=1")
			cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }()
			for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(20 * time.Millisecond) {
				if _, err := os.Stat(started); err == nil {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("git's hook never ran")
				}
			}
			// A terminal signals the whole group, git and its hook included.
			if err := syscall.Kill(-cmd.Process.Pid, sig); err != nil {
				t.Fatal(err)
			}
			_ = waitSignalled(t, cmd)
			if code := cmd.ProcessState.ExitCode(); code != 1 {
				t.Errorf("exit %d", code)
			}
			if got := strings.TrimSpace(gitOut(t, tree, "rev-parse", "HEAD")); got != head {
				t.Errorf("the branch is at %s, want %s", got, head)
			}
		})
	}
}

// gitHook installs one of git's own hooks.
func gitHook(t *testing.T, repo, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(repo, ".git", "hooks", name), []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
}

func revision(t *testing.T, tree, name string) string {
	t.Helper()
	return strings.TrimSpace(gitOut(t, tree, "rev-parse", name))
}

func TestCommitSquashRefusesAnotherBranchAtTheSameCommit(t *testing.T) {
	repo := commitRepo(t)
	generator(t, repo, "cat > /dev/null\ngit switch -q other || exit 1\necho 'feat: x'\n")
	tree, head := squashTree(t, repo)
	gitOut(t, tree, "branch", "other")
	_, errOut, code := call(t, "commit", "--squash", "main")
	if code != 1 || !strings.Contains(errOut, "changed while") {
		t.Errorf("%d %s", code, errOut)
	}
	for _, branch := range []string{"other", "feat/one"} {
		if got := revision(t, tree, branch); got != head {
			t.Errorf("%s is at %s, want %s", branch, got, head)
		}
	}
}

// once is a hook body that runs the commands the first time only, when git has
// just moved HEAD to the commit named.
func once(t *testing.T, at, commands string) string {
	t.Helper()
	done := filepath.Join(t.TempDir(), "done")
	return "cat > /dev/null\n[ \"$1\" = committed ] && [ \"$(git rev-parse HEAD)\" = " + at + " ] && [ ! -f '" + done + "' ] || exit 0\n" +
		"touch '" + done + "'\n" + commands
}

// Until git has made the commit, HEAD can leave the branch and the branch can
// get a commit of someone else's. Neither may receive the squash, and the
// command may not take another commit for it.
func TestCommitSquashLandsOnItsBranchOrNowhere(t *testing.T) {
	const leave, land = "git symbolic-ref HEAD refs/heads/other\n", "git update-ref refs/heads/feat/one LATER BASE\n"
	for name, c := range map[string]struct {
		other, hook, body string
		landed            bool
	}{
		"HEAD goes to a branch at the old tip":            {other: "HEAD", hook: "pre-commit", body: leave},
		"HEAD goes to a branch at the base":               {other: "main", hook: "pre-commit", body: leave},
		"right after the move":                            {other: "main", hook: "reference-transaction", body: "git switch -q other\n"},
		"right after the move, and another commit lands":  {other: "main", hook: "reference-transaction", body: "git switch -q other\n" + land, landed: true},
		"while the hook runs, and another commit lands":   {other: "main", hook: "commit-msg", body: leave + land, landed: true},
		"another commit lands on the branch":              {other: "main", hook: "pre-commit", body: land, landed: true},
		"another commit lands on it right after the move": {other: "main", hook: "reference-transaction", body: land, landed: true},
		"HEAD is detached":                                {other: "main", hook: "pre-commit", body: "git checkout -q --detach\n"},
	} {
		t.Run(name, func(t *testing.T) {
			repo := commitRepo(t)
			tree, head := squashTree(t, repo)
			gitOut(t, tree, "branch", "other", c.other)
			base, other := revision(t, tree, "main"), revision(t, tree, "other")
			later := strings.TrimSpace(gitOut(t, tree, "commit-tree", "-p", base, "-m", "fix: landed meanwhile", base+"^{tree}"))
			body := strings.NewReplacer("LATER", later, "BASE", base).Replace(c.body)
			if c.hook == "reference-transaction" {
				body = once(t, base, body)
			}
			gitHook(t, repo, c.hook, body)
			out, errOut, code := call(t, "commit", "--squash", "main", "-m", "feat: x")
			if code != 1 || out != "" || errOut == "" {
				t.Errorf("%d %q %s", code, out, errOut)
			}
			if got := revision(t, tree, "other"); got != other {
				t.Errorf("the other branch went from %s to %s", other, got)
			}
			want := head
			if c.landed {
				want = later
				if !strings.Contains(errOut, head) {
					t.Errorf("the old tip %s is not named: %s", head, errOut)
				}
			}
			if got := revision(t, tree, "feat/one"); got != want {
				t.Errorf("the branch is at %s, want %s", got, want)
			}
		})
	}
}

func TestCommitSquashPutsTheBranchBackOnASignalDuringItsMove(t *testing.T) {
	repo := commitRepo(t)
	tree, head := squashTree(t, repo)
	started := filepath.Join(t.TempDir(), "started")
	gitHook(t, repo, "reference-transaction", "cat > /dev/null\n[ \"$1\" = committed ] && [ \"$(git rev-parse HEAD)\" = "+revision(t, tree, "main")+
		" ] && [ ! -f '"+started+"' ] || exit 0\ntouch '"+started+"'\nsleep 2\n")
	cmd := exec.Command(os.Args[0], "commit", "--squash", "main", "-m", "feat: x")
	cmd.Env = append(os.Environ(), "HERDSMAN_TEST_MAIN=1")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }()
	for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(started); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the branch never moved")
		}
	}
	if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	_ = waitSignalled(t, cmd)
	if code := cmd.ProcessState.ExitCode(); code != 1 {
		t.Errorf("exit %d", code)
	}
	if got := revision(t, tree, "HEAD"); got != head {
		t.Errorf("the branch is at %s, want %s", got, head)
	}
}

// interleave puts a commit on the branch right before the next command of ours
// that moves a ref, once the file at when exists.
func interleave(t *testing.T, when string) {
	t.Helper()
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	script := `#!/bin/sh
dir=$2
case " $* " in *" reset "*|*" update-ref "*)
	if [ -z "$INTERLEAVED" ] && [ -f '` + when + `' ]; then
		export INTERLEAVED=1
		rm '` + when + `'
		'` + real + `' -C "$dir" update-ref HEAD "$('` + real + `' -C "$dir" commit-tree -p HEAD -m 'fix: landed meanwhile' 'HEAD^{tree}')"
	fi;;
esac
exec '` + real + `' "$@"
`
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestCommitSquashNeverReplacesACommitThatLandsBeforeAMove(t *testing.T) {
	for _, move := range []string{"to the base", "back"} {
		t.Run(move, func(t *testing.T) {
			repo := commitRepo(t)
			tree, head := squashTree(t, repo)
			when := filepath.Join(t.TempDir(), "when")
			gitHook(t, repo, "pre-commit", "touch '"+when+"'\nexit 1\n")
			if move == "to the base" {
				write(t, when, "")
			}
			interleave(t, when)
			_, errOut, code := call(t, "commit", "--squash", "main", "-m", "feat: x")
			if code != 1 || !strings.Contains(errOut, head) || strings.Contains(errOut, "puts them back") {
				t.Errorf("%d %s", code, errOut)
			}
			if got := subject(t, tree); got != "fix: landed meanwhile" {
				t.Errorf("the branch is at %q", got)
			}
		})
	}
}

func TestCommitSquashOnADetachedHEAD(t *testing.T) {
	repo := commitRepo(t)
	tree, head := squashTree(t, repo)
	gitOut(t, tree, "checkout", "-q", "--detach")
	gitHook(t, repo, "pre-commit", "exit 1\n")
	if _, errOut, code := call(t, "commit", "--squash", "main", "-m", "feat: x"); code != 1 {
		t.Fatalf("%d %s", code, errOut)
	}
	if got := revision(t, tree, "HEAD"); got != head {
		t.Fatalf("HEAD is at %s, want %s", got, head)
	}

	// A person can give HEAD a branch while git's hook runs.
	gitHook(t, repo, "pre-commit", "git symbolic-ref HEAD refs/heads/feat/one\nexit 1\n")
	if _, errOut, code := call(t, "commit", "--squash", "main", "-m", "feat: x"); code != 1 || !strings.Contains(errOut, head) {
		t.Fatalf("%d %s", code, errOut)
	}
	if got := strings.TrimSpace(gitOut(t, tree, "symbolic-ref", "HEAD")); got != "refs/heads/feat/one" {
		t.Fatalf("HEAD is on %q", got)
	}
	gitOut(t, tree, "checkout", "-q", "--detach")

	gitHook(t, repo, "pre-commit", "git symbolic-ref HEAD refs/heads/main\n")
	base := revision(t, tree, "main")
	if out, errOut, code := call(t, "commit", "--squash", "main", "-m", "feat: x"); code != 1 || !strings.Contains(errOut, head) {
		t.Fatalf("%d %q %s", code, out, errOut)
	}
	if got := revision(t, tree, "main"); got != base {
		t.Fatalf("the branch that HEAD got went from %s to %s", base, got)
	}
	gitOut(t, tree, "checkout", "-q", "--detach", head)

	gitHook(t, repo, "pre-commit", "exit 0\n")
	if _, errOut, code := call(t, "commit", "--squash", "main", "-m", "feat: x"); code != 0 {
		t.Fatal(errOut)
	}
	if got := revision(t, tree, "HEAD~1"); got != revision(t, tree, "main") {
		t.Fatalf("the squash is on %s", got)
	}
	if got := revision(t, tree, "feat/one"); got != head {
		t.Fatalf("the branch is at %s, want %s", got, head)
	}
	if out, err := exec.Command("git", "-C", tree, "symbolic-ref", "-q", "HEAD").Output(); err == nil {
		t.Fatalf("HEAD is on %s", out)
	}
}

// A squash is an ordinary commit to git's hooks, to the settings and to the
// reflog.
func TestCommitSquashCommitsAsGitDoes(t *testing.T) {
	repo := commitRepo(t)
	tree, head := squashTree(t, repo)
	t.Setenv("GIT_AUTHOR_NAME", "Someone")
	seen := filepath.Join(t.TempDir(), "seen")
	note := func(name string) string {
		return "echo " + name + " $(git symbolic-ref --short HEAD) >> '" + seen + "'\n"
	}
	gitHook(t, repo, "pre-commit", note("pre-commit")+"git diff --cached --name-only HEAD >> '"+seen+"'\necho h > from-hook\ngit add from-hook\n")
	gitHook(t, repo, "prepare-commit-msg", note("prepare-commit-msg"))
	gitHook(t, repo, "commit-msg", note("commit-msg")+"printf '\\nRefs: #7\\n' >> \"$1\"\n")
	gitHook(t, repo, "post-commit", note("post-commit")+"[ -f '"+seen+".done' ] && exit 0\ntouch '"+seen+".done'\ngit commit -q --allow-empty -m 'chore: from a hook'\n")
	out, errOut, code := call(t, "commit", "--squash", "main", "-m", "feat: x")
	if code != 0 {
		t.Fatal(errOut)
	}
	if id := strings.TrimSpace(gitOut(t, tree, "rev-parse", "--short", "HEAD~1")); !strings.HasPrefix(out, id) {
		t.Errorf("printed %q, and the squash is %s", out, id)
	}
	raw, err := os.ReadFile(seen)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(raw); !strings.HasPrefix(got, "pre-commit feat/one\na\nprepare-commit-msg feat/one\ncommit-msg feat/one\npost-commit feat/one\n") {
		t.Errorf("the hooks saw %q", got)
	}
	if got := subject(t, tree); got != "chore: from a hook" {
		t.Errorf("the hook's commit is gone: %q", got)
	}
	if got := gitOut(t, tree, "show", "-s", "--format=%an %s %b", "HEAD~1"); !strings.HasPrefix(got, "Someone feat: x") || !strings.Contains(got, "Refs: #7") {
		t.Errorf("the squash is %q", got)
	}
	if got := strings.Fields(gitOut(t, tree, "show", "--name-only", "--format=", "HEAD~1")); strings.Join(got, " ") != "a from-hook" {
		t.Errorf("the squash holds %v", got)
	}
	if got := revision(t, tree, "HEAD~2"); got != revision(t, tree, "main") {
		t.Errorf("the squash is on %s", got)
	}
	for _, name := range []string{"HEAD", "feat/one"} {
		if log := gitOut(t, tree, "reflog", "--format=%gs", name); !strings.Contains(log, "commit: feat: x\nreset: moving to ") {
			t.Errorf("the reflog of %s: %q", name, log)
		}
	}
	if got := revision(t, tree, "ORIG_HEAD"); got != head {
		t.Errorf("ORIG_HEAD is %s, want %s", got, head)
	}
}

// The hooks of a squash run from their own place, wherever that is, and find
// nothing in their environment that an ordinary commit would not put there.
func TestCommitSquashRunsTheHooksFromTheirPlace(t *testing.T) {
	repo := commitRepo(t)
	tree, _ := squashTree(t, repo)
	gitOut(t, repo, "config", "core.hooksPath", "my hooks")
	seen := filepath.Join(t.TempDir(), "seen")
	hooks := filepath.Join(tree, "my hooks")
	if err := os.MkdirAll(hooks, 0o755); err != nil {
		t.Fatal(err)
	}
	place := func(name string, mode os.FileMode, body string) {
		if err := os.WriteFile(filepath.Join(hooks, name), []byte("#!/bin/sh\n"+body), mode); err != nil {
			t.Fatal(err)
		}
	}
	place("helper", 0o644, "say() { echo \"$1 $(git config core.hooksPath) ${GIT_CONFIG_PARAMETERS-none}\" >> '"+seen+"'; }\n")
	place("pre-commit", 0o755, ". \"$(dirname \"$0\")/helper\"\nsay pre-commit\n")
	place("commit-msg", 0o644, "exit 1\n") // Not executable, so git passes it over.
	place("reference-transaction", 0o755, "grep -q ' refs/heads/feat/one$' && [ \"$1\" = prepared ] || exit 0\n. \"$(dirname \"$0\")/helper\"\nsay moved\n")
	if _, errOut, code := call(t, "commit", "--squash", "main", "-m", "feat: x"); code != 0 {
		t.Fatal(errOut)
	}
	raw, err := os.ReadFile(seen)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(raw), "moved my hooks none\npre-commit my hooks none\nmoved my hooks none\n"; got != want {
		t.Errorf("the hooks saw %q, want %q", got, want)
	}

	// That hook can refuse the commit too.
	tip := revision(t, tree, "HEAD")
	place("reference-transaction", 0o755, "[ \"$1\" = prepared ] || exit 0\nwhile read -r old new ref; do\n"+
		"[ \"$ref\" = refs/heads/feat/one ] && [ $new != "+tip+" ] && [ $new != "+revision(t, tree, "main")+" ] && exit 1\ndone\nexit 0\n")
	write(t, filepath.Join(tree, "again"), "x\n")
	if _, errOut, code := call(t, "commit", "--squash", "main", "-m", "feat: x"); code != 1 {
		t.Errorf("%d %s", code, errOut)
	}
	if got := revision(t, tree, "HEAD"); got != tip {
		t.Errorf("the branch is at %s, want %s", got, tip)
	}
	folder := strings.TrimSpace(gitOut(t, tree, "rev-parse", "--absolute-git-dir"))
	if left, _ := filepath.Glob(filepath.Join(folder, "herdsman-*")); len(left) > 0 {
		t.Errorf("left behind: %v", left)
	}
}

func TestCommitSquashDuringAnotherOperation(t *testing.T) {
	repo := commitRepo(t)
	tree, head := squashTree(t, repo)
	gitOut(t, tree, "branch", "other", "main")
	merging := strings.TrimSpace(gitOut(t, tree, "rev-parse", "--path-format=absolute", "--git-path", "MERGE_HEAD"))
	write(t, merging, revision(t, tree, "other")+"\n")
	if _, errOut, code := call(t, "commit", "--squash", "main", "-m", "feat: x"); code != 1 || !strings.Contains(errOut, "merge") {
		t.Fatalf("%d %s", code, errOut)
	}
	if got := revision(t, tree, "HEAD"); got != head {
		t.Fatalf("the branch is at %s, want %s", got, head)
	}
	if err := os.Remove(merging); err != nil {
		t.Fatal(err)
	}

	picked := strings.TrimSpace(gitOut(t, tree, "-c", "user.name=t", "commit-tree", "-p", "main", "-m", "fix: picked", "main^{tree}"))
	gitOut(t, tree, "update-ref", "CHERRY_PICK_HEAD", picked)
	t.Setenv("GIT_AUTHOR_NAME", "Someone")
	if _, errOut, code := call(t, "commit", "--squash", "main", "-m", "feat: x"); code != 0 {
		t.Fatal(errOut)
	}
	if got := strings.TrimSpace(gitOut(t, tree, "show", "-s", "--format=%an")); got != "Someone" {
		t.Fatalf("the author is %q", got)
	}
}

func TestCommitSquashRefusals(t *testing.T) {
	repo := commitRepo(t)
	write(t, filepath.Join(repo, "a"), "a\n")
	if _, errOut, code := call(t, "commit", "--squash", "main", "-m", "feat: x"); code != 1 || !strings.Contains(errOut, "default branch") {
		t.Fatalf("%d %s", code, errOut)
	}
	tree := taskTree(t, repo)
	write(t, filepath.Join(tree, "a"), "a\n")
	if _, errOut, code := call(t, "commit", "--squash", "--bad", "-m", "feat: x"); code != 1 || !strings.Contains(errOut, "not a commit") {
		t.Fatalf("%d %s", code, errOut)
	}
}

func TestCommitHooksRunAroundTheCommit(t *testing.T) {
	repo := commitRepo(t)
	configure(t, repo, `{"hooks":{"pre-commit":"touch from-hook"}}`)
	tree := taskTree(t, repo)
	write(t, filepath.Join(tree, "a"), "a\n")
	if _, errOut, code := call(t, "commit", "-m", "feat: x"); code != 1 || !strings.Contains(errOut, "not approved") {
		t.Fatalf("%d %s", code, errOut)
	}
	if _, errOut, code := approve(t, "hook", "pre-commit", "--approve"); code != 0 {
		t.Fatal(errOut)
	}
	if _, errOut, code := call(t, "commit", "-m", "feat: x"); code != 0 {
		t.Fatal(errOut)
	}
	if got := gitOut(t, tree, "show", "--name-only", "--format=", "HEAD"); !strings.Contains(got, "from-hook") {
		t.Fatal(got)
	}
}

func TestCommitRefusesAnUnapprovedPostHookBeforeCommitting(t *testing.T) {
	repo := commitRepo(t)
	configure(t, repo, `{"hooks":{"post-commit":"true"}}`)
	tree := taskTree(t, repo)
	write(t, filepath.Join(tree, "a"), "a\n")
	before := gitOut(t, tree, "rev-parse", "HEAD")
	if _, errOut, code := call(t, "commit", "-m", "feat: x"); code != 1 || !strings.Contains(errOut, "not approved") {
		t.Fatalf("%d %s", code, errOut)
	}
	if gitOut(t, tree, "rev-parse", "HEAD") != before {
		t.Fatal("committed before refusing")
	}
}

// A hook that names the commit cannot be expanded before the first one, and
// that must not stop the first one.
func TestTheFirstCommitRunsAPostHookThatNamesIt(t *testing.T) {
	commitRepo(t)
	repo := filepath.Join(t.TempDir(), "work", "empty")
	write(t, filepath.Join(repo, "a"), "a\n")
	gitOut(t, repo, "init", "-q", "-b", "main")
	t.Chdir(repo)
	noted := filepath.Join(t.TempDir(), "noted")
	configure(t, repo, `{"hooks":{"post-commit":"echo {{ commit }} {{ short_commit }} > `+noted+`"}}`)
	out, errOut, code := approve(t, "hook", "post-commit", "--approve")
	if code != 0 {
		t.Fatalf("approve: %s %s", out, errOut)
	}
	if _, errOut, code := call(t, "commit", "-m", "feat: first"); code != 0 {
		t.Fatalf("%d %s", code, errOut)
	}
	commit := strings.TrimSpace(gitOut(t, repo, "rev-parse", "HEAD"))
	var got []byte
	for deadline := time.Now().Add(10 * time.Second); len(got) == 0 && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		got, _ = os.ReadFile(noted)
	}
	if want := commit + " " + commit[:7]; strings.TrimSpace(string(got)) != want {
		t.Fatalf("the hook wrote %q, want %q", got, want)
	}
}

func TestAHookThatNamesTheBaseCanBeApproved(t *testing.T) {
	repo := commitRepo(t)
	configure(t, repo, `{"hooks":{"pre-start":"echo {{ base }} {{ branch }} {{ repo }} > from-hook"}}`)
	out, errOut, code := call(t, "hook", "pre-start", "--dry-run")
	if code != 0 || !strings.Contains(out, "echo {{ base }} main repo > from-hook") {
		t.Fatalf("%d %q %s", code, out, errOut)
	}
	// A detached checkout has no branch either.
	gitOut(t, repo, "checkout", "-q", "--detach")
	out, errOut, code = approve(t, "hook", "pre-start", "--approve")
	if code != 0 || !strings.Contains(out, "echo {{ base }} {{ branch }} repo > from-hook") {
		t.Fatalf("%d %q %s", code, out, errOut)
	}
	gitOut(t, repo, "checkout", "-q", "main")
	tree := taskTree(t, repo)
	branch := strings.TrimSpace(gitOut(t, tree, "branch", "--show-current"))
	if got, err := os.ReadFile(filepath.Join(tree, "from-hook")); err != nil || branch == "" || strings.TrimSpace(string(got)) != "main "+branch+" repo" {
		t.Fatalf("%q %v", got, err)
	}

	configure(t, repo, `{"hooks":{"pre-start":"echo {{ bsae }}"}}`)
	if _, errOut, code := approve(t, "hook", "pre-start", "--approve"); code != 1 || !strings.Contains(errOut, "bsae") {
		t.Fatalf("a misspelled name: %d %s", code, errOut)
	}
}

func TestCommitRejectsArgumentsAndBadFlags(t *testing.T) {
	commitRepo(t)
	if _, _, code := call(t, "commit", "extra"); code != 2 {
		t.Fatal(code)
	}
	if _, _, code := call(t, "commit", "--nope"); code != 2 {
		t.Fatal(code)
	}
}

// dirtyTask leaves one commit on the branch, a staged, an unstaged and an
// untracked change, and non-UTF-8 bytes so that any re-encoding would show.
func dirtyTask(t *testing.T, repo string) string {
	t.Helper()
	tree := taskTree(t, repo)
	write(t, filepath.Join(tree, "committed.txt"), "c\n")
	write(t, filepath.Join(tree, "unstaged.txt"), "u\xff\xfe\n")
	gitOut(t, tree, "add", "-A")
	gitOut(t, tree, "commit", "-q", "-m", "chore: base work")
	write(t, filepath.Join(tree, "staged.txt"), "s\n")
	gitOut(t, tree, "add", "staged.txt")
	write(t, filepath.Join(tree, "unstaged.txt"), "changed\xff\n")
	write(t, filepath.Join(tree, "untracked.txt"), "t\n")
	return tree
}

func TestDiffCommittedIsByteEqualToGit(t *testing.T) {
	repo := commitRepo(t)
	tree := dirtyTask(t, repo)
	out, errOut, code := call(t, "diff", "--committed")
	if code != 0 {
		t.Fatal(errOut)
	}
	if want := gitOut(t, tree, "diff", "main...HEAD"); out != want || want == "" {
		t.Fatalf("%q != %q", out, want)
	}
}

func TestDiffWorkingAndDefaultAreByteEqualToGit(t *testing.T) {
	repo := commitRepo(t)
	tree := dirtyTask(t, repo)
	gotWorking, errOut, code := call(t, "diff", "--working")
	if code != 0 {
		t.Fatal(errOut)
	}
	gotAll, errOut, code := call(t, "diff")
	if code != 0 {
		t.Fatal(errOut)
	}
	if strings.Contains(gitOut(t, tree, "status", "--porcelain=v1"), "A  untracked") {
		t.Fatal("reading the diff staged a file")
	}
	gitOut(t, tree, "add", "-A")
	if want := gitOut(t, tree, "diff", "--cached", "HEAD"); gotWorking != want || want == "" {
		t.Fatalf("%q != %q", gotWorking, want)
	}
	if want := gitOut(t, tree, "diff", "--cached", "main"); gotAll != want || !strings.Contains(want, "committed.txt") {
		t.Fatalf("%q != %q", gotAll, want)
	}
}

func TestDiffByTaskNameWithArgsFromAnotherWorktree(t *testing.T) {
	repo := commitRepo(t)
	tree := dirtyTask(t, repo)
	t.Chdir(repo)
	out, errOut, code := call(t, "diff", "one", "--committed", "--", "--stat", "--", "committed.txt")
	if code != 0 {
		t.Fatal(errOut)
	}
	if want := gitOut(t, tree, "diff", "main...HEAD", "--stat", "--", "committed.txt"); out != want || strings.Contains(out, "unstaged") {
		t.Fatalf("%q != %q", out, want)
	}
}

func TestDiffRemoteComparesWithTheUpstream(t *testing.T) {
	repo := commitRepo(t)
	tree := taskTree(t, repo)
	if _, errOut, code := call(t, "diff", "--remote"); code != 1 || !strings.Contains(errOut, "no upstream") {
		t.Fatalf("%d %s", code, errOut)
	}
	gitOut(t, tree, "update-ref", "refs/remotes/origin/feat/one", "HEAD")
	gitOut(t, tree, "config", "branch.feat/one.remote", "origin")
	gitOut(t, tree, "config", "branch.feat/one.merge", "refs/heads/feat/one")
	gitOut(t, tree, "config", "remote.origin.fetch", "+refs/heads/*:refs/remotes/origin/*")
	write(t, filepath.Join(tree, "ahead"), "x\n")
	gitOut(t, tree, "add", "ahead")
	gitOut(t, tree, "commit", "-q", "-m", "chore: ahead")
	out, errOut, code := call(t, "diff", "--remote")
	if code != 0 {
		t.Fatal(errOut)
	}
	if want := gitOut(t, tree, "diff", "@{upstream}...HEAD"); out != want || !strings.Contains(out, "ahead") {
		t.Fatalf("%q != %q", out, want)
	}
}

func TestDiffPrefersTheRemoteCopyOfTheDefaultBranch(t *testing.T) {
	repo := commitRepo(t)
	tree := taskTree(t, repo)
	write(t, filepath.Join(tree, "mine"), "m\n")
	gitOut(t, tree, "add", "mine")
	gitOut(t, tree, "commit", "-q", "-m", "chore: mine")
	gitOut(t, repo, "update-ref", "refs/remotes/origin/main", gitRevision(t, tree, "HEAD~1"))
	gitOut(t, repo, "update-ref", "refs/heads/main", gitRevision(t, tree, "HEAD"))
	out, errOut, code := call(t, "diff", "--committed")
	if code != 0 || !strings.Contains(out, "mine") {
		t.Fatalf("%q %s", out, errOut)
	}
}

func gitRevision(t *testing.T, dir, name string) string {
	t.Helper()
	return strings.TrimSpace(gitOut(t, dir, "rev-parse", name))
}

func TestDiffExitCodeJSONAndUsage(t *testing.T) {
	repo := commitRepo(t)
	dirtyTask(t, repo)
	if _, _, code := call(t, "diff", "--committed", "--", "--exit-code"); code != 1 {
		t.Fatal(code)
	}
	if _, _, code := call(t, "diff", "--working", "--committed"); code != 2 {
		t.Fatal(code)
	}
	if _, _, code := call(t, "diff", "a", "b"); code != 2 {
		t.Fatal(code)
	}
	if _, _, code := call(t, "diff", "--nope"); code != 2 {
		t.Fatal(code)
	}
	if _, errOut, code := call(t, "diff", "missing"); code != 1 || errOut == "" {
		t.Fatalf("%d %s", code, errOut)
	}
	out, _, code := call(t, "diff", "--json")
	var result struct {
		Output []byte `json:"output"`
		Base   string `json:"base"`
	}
	if err := json.Unmarshal([]byte(out), &result); err != nil || code != 0 || len(result.Output) == 0 || result.Base == "" {
		t.Fatalf("%d %v %s", code, err, out)
	}
}

func TestDiffBeforeTheFirstCommit(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(root, "work", "empty")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	gitOut(t, repo, "init", "-q", "-b", "main")
	t.Setenv("HOME", filepath.Join(root, "home"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	t.Chdir(repo)
	write(t, filepath.Join(repo, "a"), "a\n")
	out, errOut, code := call(t, "diff")
	if code != 0 || !strings.Contains(out, "+a") {
		t.Fatalf("%d %q %s", code, out, errOut)
	}
	if _, errOut, code := call(t, "diff", "--committed"); code != 1 || !strings.Contains(errOut, "no commits") {
		t.Fatalf("%d %s", code, errOut)
	}
}

func TestEachRunsEverywhereAndContinuesPastFailures(t *testing.T) {
	repo := commitRepo(t)
	tree := taskTree(t, repo)
	script := `echo "$HERDSMAN_TASK|$HERDSMAN_BRANCH|$HERDSMAN_WORKTREE_PATH|$PWD|$GIT_DIR"; test "$HERDSMAN_BRANCH" != main`
	out, errOut, code := call(t, "each", "--", "sh", "-c", script)
	if code != 1 {
		t.Fatalf("%d %s %s", code, out, errOut)
	}
	if want := "feat/one|" + tree + "|" + tree + "|\n"; !strings.Contains(out, want) {
		t.Fatalf("no %q in %q", want, out)
	}
	if !strings.Contains(out, "main|"+repo+"|"+repo+"|\n") {
		t.Fatal(out)
	}
	if !strings.Contains(errOut, "2 worktrees: 1 ok, 1 failed") || !strings.Contains(errOut, "==> one") {
		t.Fatal(errOut)
	}
}

func TestEachClearsGitRedirection(t *testing.T) {
	repo := commitRepo(t)
	t.Setenv("GIT_DIR", "/elsewhere")
	entries := eachEnvironment(listRow{Task: "t", Branch: "b", Path: repo})
	for _, entry := range entries {
		if strings.HasPrefix(entry, "GIT_DIR=") {
			t.Fatal(entry)
		}
	}
}

func TestEachJSONAndAllGreen(t *testing.T) {
	repo := commitRepo(t)
	taskTree(t, repo)
	out, errOut, code := call(t, "each", "--json", "--", "true")
	if code != 0 {
		t.Fatalf("%s %s", out, errOut)
	}
	var result struct {
		Results []eachResult `json:"results"`
	}
	if err := json.Unmarshal([]byte(out), &result); err != nil || len(result.Results) != 2 {
		t.Fatalf("%v %s", err, out)
	}
	if !strings.Contains(errOut, "2 worktrees: 2 ok, 0 failed") {
		t.Fatal(errOut)
	}
}

func TestEachReportsACommandThatCannotStart(t *testing.T) {
	commitRepo(t)
	out, errOut, code := call(t, "each", "--json", "--", "/no/such/program")
	if code != 1 || !strings.Contains(out, `"exit":-1`) {
		t.Fatalf("%d %s %s", code, out, errOut)
	}
}

func TestEachUsage(t *testing.T) {
	commitRepo(t)
	if _, _, code := call(t, "each"); code != 2 {
		t.Fatal(code)
	}
	if _, _, code := call(t, "each", "ls"); code != 2 {
		t.Fatal(code)
	}
	if _, _, code := call(t, "each", "--nope"); code != 2 {
		t.Fatal(code)
	}
}

func TestASignalStopsTheHookThatAVerbRuns(t *testing.T) {
	for name, c := range map[string]struct {
		hook string
		args []string
	}{
		"new":   {"pre-start", []string{"new", "t2"}},
		"hook":  {"pre-start", []string{"hook", "pre-start"}},
		"clean": {"pre-clean", []string{"clean", "one", "-y"}},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := exec.LookPath("lsof"); err != nil && name == "clean" {
				t.Skip("clean needs lsof")
			}
			repo := commitRepo(t)
			taskTree(t, repo)
			t.Chdir(repo)
			started := filepath.Join(t.TempDir(), "started")
			configure(t, repo, `{"hooks":{"`+c.hook+`":"echo $$ > `+started+`.tmp && mv `+started+`.tmp `+started+` && exec sleep 60"}}`)
			if _, errOut, code := approve(t, "hook", c.hook, "--approve"); code != 0 {
				t.Fatal(errOut)
			}
			cmd := exec.Command(os.Args[0], c.args...)
			var output strings.Builder
			cmd.Stdout, cmd.Stderr = &output, &output
			// Clean looks for running processes with lsof, which macOS keeps in /usr/sbin.
			cmd.Env = append(os.Environ(), "HERDSMAN_TEST_MAIN=1", "PATH="+os.Getenv("PATH")+string(os.PathListSeparator)+"/usr/sbin")
			cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			exited := make(chan struct{})
			go func() { _ = cmd.Wait(); close(exited) }()
			defer func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }()
			var hook int
			for deadline := time.Now().Add(15 * time.Second); hook == 0; time.Sleep(20 * time.Millisecond) {
				if raw, err := os.ReadFile(started); err == nil {
					hook, _ = strconv.Atoi(strings.TrimSpace(string(raw)))
					continue
				}
				select {
				case <-exited:
					t.Fatalf("the verb ended before its hook ran: %s", output.String())
				default:
				}
				if time.Now().After(deadline) {
					t.Fatal("the hook never ran")
				}
			}
			defer func() { _ = syscall.Kill(hook, syscall.SIGKILL) }()
			// The hook has its own process group, which a terminal does not signal.
			if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGINT); err != nil {
				t.Fatal(err)
			}
			select {
			case <-exited:
			case <-time.After(15 * time.Second):
				t.Fatal("the verb did not stop")
			}
			if code := cmd.ProcessState.ExitCode(); code != 1 {
				t.Errorf("exit %d: %s", code, output.String())
			}
			for deadline := time.Now().Add(3 * time.Second); syscall.Kill(hook, 0) == nil; time.Sleep(20 * time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatal("the hook outlived the verb that ran it")
				}
			}
		})
	}
}
