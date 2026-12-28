package gitrefs

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// requestFile is a file in the folder git keeps about a working tree. It names
// the pull request that the tree was made for, whatever branch the tree is on
// since then. A checkout cannot write it.
const requestFile = "herdsman-pr"

// BranchRequestKey is the setting that names the pull request a branch was made
// for. Trees from before they had a mark of their own are known by it alone.
func BranchRequestKey(branch string) string { return "branch." + branch + ".herdsman-pr" }

// PullRequest is the pull request that the tree of this git folder was made
// for, or "" when it was made for none.
func PullRequest(gitDir string) (string, error) {
	raw, err := os.ReadFile(filepath.Join(gitDir, requestFile))
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	return strings.TrimSpace(string(raw)), err
}

// MarkPullRequest writes down what PullRequest reads.
func MarkPullRequest(gitDir, request string) error {
	return os.WriteFile(filepath.Join(gitDir, requestFile), []byte(request+"\n"), 0o600)
}
