package daemon

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/arafathusayn/herdsman/internal/gitrun"
)

// squashGuard is a folder of hooks for the one `git commit` of a squash. git
// follows HEAD, which can leave the squash's branch at any moment, so the
// folder holds a reference-transaction hook. git runs it with the refs locked,
// names each one it is about to write with its old and new value, and gives up
// if the hook fails. The commit thus lands on the squash's ref, right on the
// base, or nowhere, and the hook notes which commit it was. The repository's
// own hooks run as they always do, through a line that starts each one.
type squashGuard struct{ dir string }

// ownHooks undoes the one setting that brought git here, so that a hook finds
// the environment an ordinary commit gives it.
const ownHooks = `#!/bin/sh
GIT_CONFIG_PARAMETERS=${GIT_CONFIG_PARAMETERS%\'core.hookspath*}
GIT_CONFIG_PARAMETERS=${GIT_CONFIG_PARAMETERS% }
[ -n "$GIT_CONFIG_PARAMETERS" ] || unset GIT_CONFIG_PARAMETERS
`

// guardHook leaves alone a git that a hook of the commit started: git gives its
// hooks GIT_INDEX_FILE and does not have it itself.
const guardHook = `[ "$1" != probe ] || exit 0
lines=$(cat)
if [ "$1" = prepared ] && [ -z "$GIT_INDEX_FILE" ]; then
	new= stray= head=
	while read -r old to ref; do
		case $ref in
		"$pinned") if [ "$old" = "$base" ]; then new=$to; else stray=1; fi ;;
		HEAD) head=1 ;;
		refs/heads/*) stray=1 ;;
		esac
	done <<EOF
$lines
EOF
	if [ -n "$stray" ] || { [ -n "$head" ] && [ -z "$new" ]; }; then
		echo "the commit would not go on $pinned at $base" >&2
		exit 1
	fi
	if [ -n "$new" ]; then
		echo "$new" > "$note" || exit 1
	fi
fi
[ -n "$own" ] || exit 0
printf '%s\n' "$lines" | "$own" "$@"
`

func (m squashMove) guard(ctx context.Context) (*squashGuard, error) {
	place, err := m.git.Run(ctx, m.path, "rev-parse", "--path-format=absolute", "--git-path", "hooks")
	if err != nil {
		return nil, err
	}
	folder, err := m.git.Run(ctx, m.path, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return nil, err
	}
	// Beside git's own files, where a hook may surely be run.
	dir, err := os.MkdirTemp(strings.TrimSuffix(string(folder.Stdout), "\n"), "herdsman-squash-")
	if err != nil {
		return nil, err
	}
	g := &squashGuard{dir: dir}
	if err := g.fill(ctx, strings.TrimSuffix(string(place.Stdout), "\n"), m); err != nil {
		g.remove()
		return nil, fmt.Errorf("nothing was committed: %w", err)
	}
	return g, nil
}

func (g *squashGuard) fill(ctx context.Context, hooks string, m squashMove) error {
	entries, err := os.ReadDir(hooks)
	if err != nil && !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) {
		return err
	}
	const transaction = "reference-transaction"
	own := ""
	for _, entry := range entries {
		path := filepath.Join(hooks, entry.Name())
		const execute = 1
		if info, err := os.Stat(path); err != nil || info.IsDir() || syscall.Access(path, execute) != nil {
			continue // git passes these over too.
		}
		if entry.Name() == transaction {
			own = path
			continue
		}
		script := ownHooks + "exec " + launchQuote(path) + ` "$@"` + "\n"
		if err := os.WriteFile(filepath.Join(g.dir, entry.Name()), []byte(script), 0o700); err != nil {
			return err
		}
	}
	guard := filepath.Join(g.dir, transaction)
	set := fmt.Sprintf("pinned=%s base=%s note=%s own=%s\n", launchQuote(m.ref), launchQuote(m.base), launchQuote(g.note()), launchQuote(own))
	if err := os.WriteFile(guard, []byte(ownHooks+set+guardHook), 0o700); err != nil {
		return err
	}
	// git would go on without a hook that the system refuses to run.
	return exec.CommandContext(ctx, guard, "probe").Run()
}

func (g *squashGuard) note() string { return filepath.Join(g.dir, "squash.commit") }

// commit is the commit that git was about to put on the ref, or empty.
func (g *squashGuard) commit() string {
	data, _ := os.ReadFile(g.note())
	return strings.TrimSpace(string(data))
}

func (g *squashGuard) remove() { _ = os.RemoveAll(g.dir) }

// commit runs git's own commit behind the guard and returns what it made.
func (m squashMove) commit(ctx context.Context, git *gitrun.Runner, guard *squashGuard, message string) (string, error) {
	guarded := *git
	guarded.Hooks = guard.dir
	_, err := guarded.Run(ctx, m.path, "commit", "-q", "-m", message)
	made := guard.commit()
	if err == nil {
		if made == "" {
			return "", fmt.Errorf("git committed, and nothing shows which commit it made, so everything was left as it is; %s", m.ends())
		}
		return made, nil
	}
	settled, cancel := settling(ctx)
	defer cancel()
	if now, atErr := m.at(settled); made != "" && atErr == nil && now == made {
		return "", errors.Join(err, fmt.Errorf("the squash was committed before that, as %s; %s", made, m.ends()))
	}
	return "", errors.Join(err, m.undo(ctx, nil))
}
