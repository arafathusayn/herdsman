// Package oldgittest lets a test see a worktree list as a git before 2.48
// prints it.
package oldgittest

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/gitrun"
)

// List writes down, for each linked worktree of the repository at main, that it
// is at the relative path given, which counts from the folder that git keeps
// about it. It puts a git on PATH whose `worktree list` prints that text as it
// is. An empty text is the way to where the worktree is now.
func List(t testing.TB, main string, worktrees map[string]string) {
	t.Helper()
	program, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not installed")
	}
	script := ""
	for tree, text := range worktrees {
		gitDir := strings.TrimSpace(output(t, tree, "rev-parse", "--absolute-git-dir"))
		if text == "" {
			real, err := filepath.EvalSymlinks(tree)
			if err != nil {
				t.Fatal(err)
			}
			if text, err = filepath.Rel(gitDir, real); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(gitDir, "gitdir"), []byte(text+"/.git\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		script += fmt.Sprintf("s|^worktree %s$|worktree %s|\n", filepath.Join(gitDir, text), text)
	}
	folder := t.TempDir()
	rules := filepath.Join(folder, "rules.sed")
	if err := os.WriteFile(rules, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	old := fmt.Sprintf("#!/bin/sh\ncase \" $* \" in\n*' worktree list '*) '%s' \"$@\" >'%s/list' || exit; exec sed -f '%s' '%s/list' ;;\nesac\nexec '%s' \"$@\"\n", program, folder, rules, folder, program)
	if err := os.WriteFile(filepath.Join(folder, "git"), []byte(old), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", folder+string(os.PathListSeparator)+os.Getenv("PATH"))
	for tree, text := range worktrees {
		if list := output(t, main, "worktree", "list", "--porcelain"); text != "" && !strings.Contains(list, "worktree "+text+"\n") || strings.Contains(list, "worktree "+tree+"\n") {
			t.Fatalf("the list does not have the relative path of %s:\n%s", tree, list)
		}
	}
}

func output(t testing.TB, folder string, args ...string) string {
	t.Helper()
	result, err := (&gitrun.Runner{}).Run(t.Context(), folder, args...)
	if err != nil {
		t.Fatalf("git %v in %s: %v", args, folder, err)
	}
	return string(result.Stdout)
}
