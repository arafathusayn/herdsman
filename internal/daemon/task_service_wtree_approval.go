package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/arafathusayn/herdsman/internal/approvals"
	"github.com/arafathusayn/herdsman/internal/wtree"
	"github.com/arafathusayn/herdsman/sdk/config"
)

// chosenSetting is a value that a repository's own file chose for its new
// worktrees: where they go, or what comes over from the main tree. The value is
// JSON text.
type chosenSetting struct{ key, value string }

func (c chosenSetting) String() string { return c.key + " = " + c.value }

// approval is what the store holds for the value, beside the hook templates. To
// a shell it is a comment, so it never approves a command.
func (c chosenSetting) approval() string { return "# " + c.String() }

const worktreePathKey, setupEnvKey, setupShareKey = "worktree.path", "setup.env", "setup.share"

// chosenBy finds the values that need an approval. A repository can come from
// anyone, so a file that was only found in one does not decide where herdsman
// writes and which ignored files, as one with secrets, it copies. A value that
// herdsman would use by itself needs none. The file is read on its own, because
// lists of several files are joined and only its own part is its choice.
func (r *repository) chosenBy(loaded *config.Result, named bool) error {
	if named || loaded.ProjectPath == "" || !inCheckout(loaded.ProjectPath) {
		return nil
	}
	own, err := config.ReadFile(loaded.ProjectPath)
	if err != nil {
		return err
	}
	choose := func(key string, value any) {
		var text bytes.Buffer
		encoder := json.NewEncoder(&text)
		encoder.SetEscapeHTML(false)
		_ = encoder.Encode(value) // Strings always encode.
		r.chosen = append(r.chosen, chosenSetting{key, strings.TrimSpace(text.String())})
	}
	path := own.Config.GetWorktree().GetPath()
	if path != "" && path != wtree.DefaultNaming().WorktreePath && path == loaded.Config.GetWorktree().GetPath() {
		choose(worktreePathKey, path)
	}
	if env := own.Config.GetSetup().GetEnv(); len(env) > 0 {
		choose(setupEnvKey, env)
	}
	share := own.Config.GetSetup().GetShare()
	detected, _ := config.DetectEcosystem(r.main)
	if slices.ContainsFunc(share, func(name string) bool { return !slices.Contains(detected.Share, filepath.Clean(name)) }) {
		choose(setupShareKey, share)
	}
	return nil
}

// admitSettings refuses to make a worktree with a value of the repository's own
// file that no person approved. Only a new worktree uses these values, so one
// that exists is never held up.
func (s *WorktreeService) admitSettings(r *repository, setup bool) error {
	if len(r.chosen) == 0 {
		return nil
	}
	store, err := s.approvals()
	if err != nil {
		return err
	}
	var missing []string
	for _, chosen := range r.chosen {
		if !setup && chosen.key != worktreePathKey {
			continue
		}
		ok, err := store.Approved(r.project, chosen.approval())
		if err != nil {
			return err
		}
		if !ok {
			missing = append(missing, approvals.Shown(chosen.String()))
		}
	}
	if len(missing) == 0 {
		return nil
	}
	return fmt.Errorf("nothing was created: %s is part of the repository and sets values that were not approved: %s; approve them once with `herdsman hook %s --approve` in a terminal, or take them out there and set them in your own config file, generally or for this repository under [projects]",
		r.settings.ProjectPath, strings.Join(missing, "; "), setupHook)
}
