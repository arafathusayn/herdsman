// Package repoconfig reads the configuration in force for one repository.
//
// The user's file can hold settings for a single repository, under
// [projects."host/path"]. config.Load applies them only to a caller that names
// the repository, so code that enforces a setting loads it from here: a limit
// that `herdsman config show` prints is then a limit that holds.
package repoconfig

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/arafathusayn/herdsman/sdk/config"
)

// identityTimeout bounds each git call that names a repository.
const identityTimeout = 10 * time.Second

// Load is config.Load with the user's settings for the repository at
// opts.RepoRoot applied. opts.ProjectKey, when set, is the repository's name
// already known. Git runs only when it is not and the user's file has settings
// for some repository. If git then cannot name this one, Load fails with an
// UnnamedError, because a limit written for it could otherwise be missed
// without a word.
func Load(opts config.Options) (*config.Result, error) {
	return LoadNamed(opts, Key)
}

// Section is the table of the user's file with the overrides that apply, as a
// person finds it there, or empty when none do.
func Section(result *config.Result) string {
	if result.ProjectKey == "" {
		return ""
	}
	return fmt.Sprintf("[projects.%q]", result.ProjectKey)
}

// UnnamedError says that the user's file has settings for single repositories
// and that it is not known which of them are this one's.
type UnnamedError struct {
	UserPath string
	Err      error
}

func (e *UnnamedError) Error() string {
	return fmt.Sprintf("%s has settings for single repositories: %v", e.UserPath, e.Err)
}

func (e *UnnamedError) Unwrap() error { return e.Err }

// LoadNamed is Load with name in place of Key, for a caller that may start no
// process or that remembers names.
func LoadNamed(opts config.Options, name func(root string) (string, error)) (*config.Result, error) {
	result, err := config.Load(opts)
	if err != nil || opts.RepoRoot == "" && opts.ProjectKey == "" || result.UserPath == "" {
		return result, err
	}
	projects, err := config.ProjectKeys(result.UserPath)
	if err != nil {
		return nil, err
	}
	if len(projects) == 0 {
		return result, nil
	}
	key := opts.ProjectKey
	if key == "" {
		if key, err = name(opts.RepoRoot); err != nil {
			return nil, &UnnamedError{UserPath: result.UserPath, Err: fmt.Errorf("%w; make this work, or take those settings out: git -C %s remote get-url origin", err, opts.RepoRoot)}
		}
	}
	written, err := spelling(key, projects)
	if err != nil {
		return nil, &UnnamedError{UserPath: result.UserPath, Err: err}
	}
	if written == opts.ProjectKey {
		return result, nil
	}
	opts.ProjectKey = written
	return config.Load(opts)
}

// spelling is how the user's file writes the repository's name, or empty when
// it has no settings for it. Hosts treat a name in any letter case as the same
// repository, so a name that differs only in case applies when none is exact.
func spelling(name string, projects []string) (string, error) {
	if slices.Contains(projects, name) {
		return name, nil
	}
	var found []string
	for _, written := range projects {
		if strings.EqualFold(written, name) {
			found = append(found, written)
		}
	}
	slices.Sort(found)
	switch len(found) {
	case 0:
		return "", nil
	case 1:
		return found[0], nil
	}
	return "", fmt.Errorf("the repository %s has settings under names that differ only in case: %s; keep one", name, strings.Join(found, ", "))
}

// Key is the name of the repository at root in the user's file, from its origin
// remote. It is empty for a folder that is no repository and for a repository
// with no origin; git failing for another reason is an error.
func Key(root string) (string, error) {
	return KeyContext(context.Background(), root)
}

// KeyContext is Key for a caller that may end before git does.
func KeyContext(ctx context.Context, root string) (string, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	out, err := git(ctx, root, "remote", "get-url", "origin")
	if err == nil {
		return config.RepositoryKey(out), nil
	}
	failed := fmt.Errorf("name the repository %s: %w", root, err)
	var exited *exec.ExitError
	if !errors.As(err, &exited) {
		return "", failed
	}
	// Listing the remotes works in every readable repository, so when it does,
	// only the origin is missing.
	if _, err := git(ctx, root, "remote"); err == nil {
		return "", nil
	}
	if _, err := os.Lstat(filepath.Join(root, ".git")); errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	return "", failed
}

// git runs in root, whatever repository the caller's environment names.
func git(ctx context.Context, root string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, identityTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", root}, args...)...)
	// What git started can hold its output open after it was ended.
	cmd.WaitDelay = time.Second
	cmd.Env = slices.DeleteFunc(os.Environ(), func(pair string) bool {
		name, _, _ := strings.Cut(pair, "=")
		return name == "GIT_DIR" || name == "GIT_WORK_TREE" || name == "GIT_COMMON_DIR"
	})
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	return string(out), err
}
