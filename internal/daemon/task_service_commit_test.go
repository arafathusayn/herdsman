package daemon

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/gitrun"
)

// afterMove cancels the call's context as soon as git has moved the branch.
type afterMove struct{ cancel context.CancelFunc }

func (a afterMove) Trace(entry gitrun.Entry) {
	if entry.Args[0] == "update-ref" && slices.Contains(entry.Args, "refs/heads/main") {
		a.cancel()
	}
}

func commitFixture(t *testing.T) (dir, base, head string) {
	t.Helper()
	dir = t.TempDir()
	run := func(args ...string) string {
		cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@t"}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run("init", "-q", "-b", "main")
	run("commit", "-q", "--allow-empty", "-m", "chore: base")
	base = run("rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(dir, "a"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "a")
	run("commit", "-q", "-m", "chore: a")
	return dir, base, run("rev-parse", "HEAD")
}

func TestSquashPutsTheBranchBackWhenCancelledAfterTheMove(t *testing.T) {
	dir, base, head := commitFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	git := &gitrun.Runner{Tracer: afterMove{cancel}}
	if _, err := record(ctx, git, dir, newSquashMove(git, dir, "refs/heads/main", head, base), "feat: x"); err == nil {
		t.Fatal("the commit ran on a cancelled context")
	}
	if got := headCommit(context.Background(), &gitrun.Runner{}, dir); got != head {
		t.Fatalf("branch is at %s, want %s", got, head)
	}
}

func TestSquashNamesTheCommitsWhenItCannotPutTheBranchBack(t *testing.T) {
	dir, base, head := commitFixture(t)
	fixtureGit(t, dir, "update-ref", "refs/heads/main", base)
	script := filepath.Join(t.TempDir(), "git")
	for name, body := range map[string]string{
		"refused":       "for a in \"$@\"; do [ \"$a\" = update-ref ] && exit 1; done\n",
		"says it moved": "for a in \"$@\"; do [ \"$a\" = update-ref ] && exit 0; done\n",
	} {
		if err := os.WriteFile(script, []byte("#!/bin/sh\n"+body+"exec git \"$@\"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		err := newSquashMove(&gitrun.Runner{Git: script}, dir, "refs/heads/main", head, base).undo(context.Background(), nil)
		if err == nil || !strings.Contains(err.Error(), "git update-ref refs/heads/main "+head+" "+base) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// A first move with an unclear end is taken back only when the reflog shows
// that it was this squash's.
func TestSquashLeavesAMoveThatIsNotItsOwn(t *testing.T) {
	for name, c := range map[string]struct {
		move string
		back bool
	}{
		"its own, killed at the end": {"git \"$@\"; kill -9 $$", true},
		"another's":                  {"git -C \"$2\" update-ref -m 'reset: moving to base' refs/heads/main BASE; exit 1", false},
	} {
		t.Run(name, func(t *testing.T) {
			dir, base, head := commitFixture(t)
			first := filepath.Join(t.TempDir(), "first")
			script := filepath.Join(t.TempDir(), "git")
			body := "#!/bin/sh\ncase \"$*\" in *update-ref*refs/heads/main*)\n  if [ ! -f '" + first + "' ]; then touch '" + first + "'; " +
				strings.ReplaceAll(c.move, "BASE", base) + "; fi;;\nesac\nexec git \"$@\"\n"
			if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
				t.Fatal(err)
			}
			git := &gitrun.Runner{Git: script}
			_, err := record(context.Background(), git, dir, newSquashMove(git, dir, "refs/heads/main", head, base), "feat: x")
			got := fixtureGit(t, dir, "rev-parse", "main")
			if c.back && (err == nil || got != head) {
				t.Fatalf("at %s, want %s: %v", got, head, err)
			}
			if !c.back && (err == nil || got != base || !strings.Contains(err.Error(), head)) {
				t.Fatalf("at %s, want %s: %v", got, base, err)
			}
		})
	}
}
