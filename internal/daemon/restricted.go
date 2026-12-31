package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/arafathusayn/herdsman/internal/launch"
	"github.com/arafathusayn/herdsman/internal/policy"
	"github.com/arafathusayn/herdsman/internal/profile"
	"github.com/arafathusayn/herdsman/internal/repoconfig"
	"github.com/arafathusayn/herdsman/sdk/config"
)

// repoPolicy reads what governs a route from the repository's configuration.
// The daemon reads it itself, so a caller cannot claim a looser profile. It
// also names the files a sandbox root must never hold.
func repoPolicy(ctx context.Context, repo string) (policy.Policy, []string, error) {
	return loadPolicyNamed(config.Options{RepoRoot: repo}, func(root string) (string, error) { return repoconfig.KeyContext(ctx, root) })
}

func loadPolicy(opts config.Options) (policy.Policy, []string, error) {
	return loadPolicyNamed(opts, repoconfig.Key)
}

func loadPolicyNamed(opts config.Options, name func(root string) (string, error)) (policy.Policy, []string, error) {
	result, err := repoconfig.LoadNamed(opts, name)
	if err != nil {
		return policy.Policy{}, nil, err
	}
	section := result.Config.GetPolicy()
	roots := section.GetRoots()
	if len(roots) == 0 && result.Sources["policy.roots"] != "" {
		// Files that grant nothing in common leave an empty list, which the
		// message alone cannot tell from no list.
		roots = []string{}
	}
	parsed, err := policy.Parse(policy.Section{Profile: section.GetProfile(), Roots: roots, Deny: section.GetDeny()})
	if err != nil {
		return policy.Policy{}, nil, err
	}
	protected := []string{}
	for _, path := range []string{result.ProjectPath, result.UserPath, config.UserDir(os.Environ())} {
		if path != "" {
			protected = append(protected, path)
		}
	}
	return parsed, protected, nil
}

// limitsOf is p as what a caller states is compared with.
func limitsOf(p policy.Policy) repoconfig.Limits {
	return repoconfig.Limits{Profile: string(p.Profile), Deny: p.Deny, Roots: p.Roots, NamesRoots: p.NoRoots || len(p.Roots) > 0}
}

// taskShape is how the repository's profile governs a new task.
type taskShape struct {
	policy    policy.Policy
	protected []string
	ownClone  bool
}

// shapeOf reads the profile. An unreadable configuration stops the task, since
// a task that ran looser than its configuration asks could not be undone.
func (s *WorktreeService) shapeOf(r *repository) (taskShape, error) {
	governing, protected, err := loadPolicy(config.Options{RepoRoot: r.main, UserDir: s.ConfigDir})
	if err != nil {
		var legacy bool
		if governing, protected, legacy = legacyPolicy(r.main, s.ConfigDir); !legacy {
			return taskShape{}, err
		}
	}
	if s.caller != nil {
		asked := config.Options{RepoRoot: r.main, UserDir: s.ConfigDir, Environ: s.caller}
		if err := repoconfig.AdmitEnvironment(asked, func() (repoconfig.Limits, error) { return limitsOf(governing), nil }); err != nil {
			return taskShape{}, err
		}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return taskShape{}, err
	}
	protected = slices.Concat(protected, []string{r.common}, policyFiles(home))
	return taskShape{policy: governing, protected: protected, ownClone: profile.ShapeFor(governing) == profile.ShapeOwnClone}, nil
}

// startShape reads the profile again right before a task's agent starts. The
// hooks and the setup in between can take minutes, so what was admitted before
// the tree was made is admitted again, and the tree must be a clone of its own.
func (s *WorktreeService) startShape(r *repository, agent, path string) (taskShape, error) {
	shape, err := s.shapeOf(r)
	if err != nil || !shape.ownClone {
		return shape, err
	}
	if _, err := shape.admit(agent); err != nil {
		return shape, err
	}
	if err := profile.CheckOwn(path); err != nil {
		return shape, fmt.Errorf("profile restricted: %w", err)
	}
	return shape, nil
}

// legacyPolicy governs a repository whose herdsman.config.json predates the
// shared schema and so stops the layered load. That file still works alone, but
// it and the user's file can each ask for the restricted profile, and the
// stricter of the two holds. It reports false when the policy cannot be read.
func legacyPolicy(repo, userDir string) (policy.Policy, []string, bool) {
	path := filepath.Join(filepath.Dir(repo), "herdsman.config.json")
	data, err := os.ReadFile(path)
	if err != nil {
		return policy.Policy{}, nil, false
	}
	var file struct {
		Policy policy.Section `json:"policy"`
	}
	if err := json.Unmarshal(data, &file); err != nil {
		return policy.Policy{}, nil, false
	}
	written, err := policy.Parse(file.Policy)
	if err != nil {
		return policy.Policy{}, nil, false
	}
	key, err := repoconfig.Key(repo)
	if err != nil {
		return policy.Policy{}, nil, false
	}
	user, protected, err := loadPolicy(config.Options{UserDir: userDir, ProjectKey: key})
	if err != nil {
		return policy.Policy{}, nil, false
	}
	return policy.Compose(user, written), append(protected, path), true
}

// admit parses an agent command under the profile before anything is made. It
// works on the parsed words, because the launch line is shell text: a second
// command, a prelude or an environment could each undo the sandbox.
func (t taskShape) admit(line string) ([]string, error) {
	if !t.ownClone || line == "" {
		return nil, nil
	}
	spec, err := launch.Compile(line, launch.Options{})
	if err != nil {
		return nil, err
	}
	if len(spec.Prelude) > 0 || len(spec.Env) > 0 {
		return nil, errors.New("profile restricted: the agent command may hold no prelude and no environment")
	}
	if err := profile.Admit(t.policy, filepath.Base(spec.Command[0])); err != nil {
		return nil, err
	}
	if err := profile.CheckHarnessArgs(t.policy, spec.Command[1:]); err != nil {
		return nil, err
	}
	return spec.Command, nil
}

// launchLine starts the admitted command inside the task's own clone. Roots are
// resolved here because the clone they name did not exist before.
func (t taskShape) launchLine(command []string, path string, integrator bool) (string, error) {
	role := profile.RoleImplementer
	if integrator {
		role = profile.RoleIntegrator
	}
	roots, err := profile.ResolveRoots(profile.RootRequest{Policy: t.policy, Role: role, TaskRoot: path, Protected: t.protected})
	if err != nil {
		return "", err
	}
	sandbox, err := profile.SandboxArgs(filepath.Base(command[0]), roots)
	if err != nil {
		return "", err
	}
	words := make([]string, 0, len(command)+len(sandbox))
	for _, word := range slices.Concat(command[:1], sandbox, command[1:]) {
		words = append(words, launchQuote(word))
	}
	return "cd " + launchQuote(path) + " && " + strings.Join(words, " "), nil
}

func launchQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// cloneTask makes the task's own repository from the commit start names, or
// from the branch itself when the branch already exists.
func (r *repository) cloneTask(ctx context.Context, branch, path, start string) error {
	if start == "" {
		start = branch
	}
	return profile.Clone(ctx, profile.CloneOptions{Source: r.main, Dest: path, Base: start, Branch: branch})
}
