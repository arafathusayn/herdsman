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
// opts.RepoRoot applied. Git runs only when the user's file has settings for
// some repository. If git then cannot name this one, Load fails, because a
// limit written for it could otherwise be missed without a word.
func Load(opts config.Options) (*config.Result, error) {
	result, err := config.Load(opts)
	if err != nil || opts.RepoRoot == "" || opts.ProjectKey != "" || result.UserPath == "" {
		return result, err
	}
	user, err := config.ReadFile(result.UserPath)
	if err != nil {
		return nil, err
	}
	if len(user.Config.GetProjects()) == 0 {
		return result, nil
	}
	if opts.ProjectKey, err = Key(opts.RepoRoot); err != nil {
		return nil, err
	}
	if opts.ProjectKey == "" {
		return result, nil
	}
	return config.Load(opts)
}

// Key is the name of the repository at root in the user's file, from its origin
// remote. It is empty for a folder that is no repository and for a repository
// with no origin; git failing for another reason is an error.
func Key(root string) (string, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	out, err := git(root, "remote", "get-url", "origin")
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
	if _, err := git(root, "remote"); err == nil {
		return "", nil
	}
	if _, err := os.Lstat(filepath.Join(root, ".git")); errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	return "", failed
}

// git runs in root, whatever repository the caller's environment names.
func git(root string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), identityTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", root}, args...)...)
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
