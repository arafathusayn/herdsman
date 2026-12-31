package gitrefs

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ListedPath is where the worktree is that `git worktree list` shows at a path.
// A newer git prints an absolute one. An older git prints a relative gitdir as
// it is written: that counts from the folder of its entry under worktrees, which
// the list does not name, so the entries that hold the same text have to agree
// on one place. The worktree itself can be gone. When no entry or more than one
// place fits, it is an error, so that nobody acts on a guess. commonDir is the
// absolute git directory that the worktrees share.
func ListedPath(commonDir, listed string) (string, error) {
	if filepath.IsAbs(listed) {
		return listed, nil
	}
	root := filepath.Join(commonDir, "worktrees")
	entries, err := os.ReadDir(root)
	if err != nil {
		return "", fmt.Errorf("gitrefs: git lists a worktree at the relative path %q: %w", listed, err)
	}
	found := ""
	for _, entry := range entries {
		gitDir := filepath.Join(root, entry.Name())
		data, err := os.ReadFile(filepath.Join(gitDir, "gitdir"))
		if err != nil || gitdirTree(data) != listed {
			continue
		}
		path := filepath.Join(gitDir, listed)
		if found != "" && found != path {
			return "", fmt.Errorf("gitrefs: git lists a worktree at the relative path %q, which can be %s or %s", listed, found, path)
		}
		found = path
	}
	if found == "" {
		return "", fmt.Errorf("gitrefs: git lists a worktree at the relative path %q, and no entry in %s has it", listed, root)
	}
	return found, nil
}

// gitdirTree is the worktree that the text of a gitdir file names, as git reads
// it: trim the right end only, and take /.git off the text as written.
func gitdirTree(data []byte) string {
	return strings.TrimSuffix(strings.TrimRight(string(data), gitSpace), "/.git")
}
