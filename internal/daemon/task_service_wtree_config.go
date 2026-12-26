package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/arafathusayn/herdsman/internal/hooks"
	"github.com/arafathusayn/herdsman/internal/repoconfig"
	"github.com/arafathusayn/herdsman/internal/wtree"
	"github.com/arafathusayn/herdsman/sdk/config"
	configv1 "github.com/arafathusayn/herdsman/sdk/config/v1"
)

// setupHook names the configured install command in a hook list, which needs
// the same approval as a hook, and with it the chosen settings.
const setupHook = "setup"

// jsonHooks reads the hooks of a herdsman.config.json beside the repository.
// That file may give a command a timeout, which the shared schema cannot say,
// so a hooks table there is taken as written.
func jsonHooks(folder string) (map[string]any, bool, error) {
	path := filepath.Join(folder, "herdsman.config.json")
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	var file struct {
		Hooks map[string]any `json:"hooks"`
	}
	if err := json.Unmarshal(data, &file); err != nil {
		return nil, false, fmt.Errorf("%s: %w", path, err)
	}
	return file.Hooks, true, nil
}

func namedCommands(named *configv1.NamedCommands) map[string]any {
	commands := make(map[string]any, len(named.GetCommands()))
	for name, command := range named.GetCommands() {
		commands[name] = command
	}
	return commands
}

// hookValue turns a loaded hook into the shape hooks.Parse reads.
func hookValue(spec *configv1.HookSpec) any {
	switch form := spec.GetForm().(type) {
	case *configv1.HookSpec_Command:
		return form.Command
	case *configv1.HookSpec_Named:
		return namedCommands(form.Named)
	case *configv1.HookSpec_Pipeline:
		stages := make([]any, 0, len(form.Pipeline.GetStages()))
		for _, stage := range form.Pipeline.GetStages() {
			if named := stage.GetNamed(); named != nil {
				stages = append(stages, namedCommands(named))
			} else {
				stages = append(stages, stage.GetCommand())
			}
		}
		return stages
	}
	return nil
}

func loadedHooks(section *configv1.Hooks) map[string]any {
	specs := map[string]*configv1.HookSpec{
		"pre-switch": section.GetPreSwitch(), "post-switch": section.GetPostSwitch(),
		"pre-start": section.GetPreStart(), "post-start": section.GetPostStart(),
		"pre-commit": section.GetPreCommit(), "post-commit": section.GetPostCommit(),
		"pre-merge": section.GetPreMerge(), "post-merge": section.GetPostMerge(),
		"pre-teardown": section.GetPreTeardown(), "post-teardown": section.GetPostTeardown(),
		"pre-clean": section.GetPreClean(), "post-clean": section.GetPostClean(),
	}
	raw := map[string]any{}
	for name, spec := range specs {
		if value := hookValue(spec); value != nil {
			raw[name] = value
		}
	}
	return raw
}

// loadSettings reads what the verbs need from the layered configuration. A file
// that cannot be read stops the command: running without the hooks someone
// wrote would be worse than refusing.
func (s *WorktreeService) loadSettings(r *repository) error {
	// Two files side by side are refused here because the fallback below would
	// otherwise let the JSON one win without a word.
	if _, err := config.FileIn(filepath.Dir(r.main)); err != nil {
		return err
	}
	written, hasJSON, err := jsonHooks(filepath.Dir(r.main))
	if err != nil {
		return err
	}
	r.naming = wtree.DefaultNaming()
	r.ports = wtree.PortBlock
	loaded, err := repoconfig.Load(config.Options{RepoRoot: r.main, UserDir: s.ConfigDir, Environ: s.caller})
	if err != nil {
		var strict *config.StrictError
		if !hasJSON || errors.As(err, &strict) {
			return err
		}
		// This file predates the shared schema and may not fit it: a timeout
		// table, or values only the commit verb reads. It keeps working alone.
		r.hooks, err = hooks.Parse(written)
		return err
	}
	r.settings, r.settingsNamed = loaded, s.getenv("HERDSMAN_CONFIG") != ""
	raw := written
	if raw == nil {
		raw = loadedHooks(loaded.Config.GetHooks())
	}
	if r.hooks, err = hooks.Parse(raw); err != nil {
		return err
	}
	if path := loaded.Config.GetWorktree().GetPath(); path != "" {
		r.naming.WorktreePath = path
	}
	if name := loaded.Config.GetBranch().GetName(); name != "" {
		r.naming.BranchName = name
	}
	setup := loaded.Config.GetSetup()
	r.envFiles = setup.GetEnv()
	// Detected shares are handled from the new checkout by finishNew. Only
	// explicitly listed shares should receive configuration diagnostics.
	shareSource := loaded.Sources["setup.share"]
	r.shareSet = shareSource != "" && shareSource != config.SourceDefault
	if r.shareSet {
		r.shared = setup.GetShare()
	}
	if err := r.chosenBy(loaded, r.settingsNamed); err != nil {
		return err
	}
	if setup.Ports != nil {
		r.ports = int(setup.GetPorts())
	}
	if r.ports < 0 || r.ports > wtree.PortBlock {
		return fmt.Errorf("setup.ports is %d; a task's block holds at most %d", r.ports, wtree.PortBlock)
	}
	// A command only detected from the repository's files comes back as a
	// default. setupPlan offers it; only one a person wrote is a hook to approve.
	install := strings.TrimSpace(loaded.Config.GetSetup().GetInstall())
	installSource := loaded.Sources["setup.install"]
	r.installSet = installSource != "" && installSource != config.SourceDefault
	if install != "" && r.installSet {
		if r.hooks == nil {
			r.hooks = hooks.Config{}
		}
		r.hooks[setupHook] = []hooks.Step{{{Name: setupHook, Template: install}}}
	}
	return nil
}

// offerDetected makes the install commands that a worktree's files suggest the
// setup hook, unless the configuration has its own or turns them off. Like any
// other command of a hook they run only once a person approved them, because an
// install can run scripts that the project brings.
func (r *repository) offerDetected(detected wtree.Plan) bool {
	if len(r.hooks[setupHook]) > 0 || r.installSet || len(detected.Install) == 0 {
		return false
	}
	if r.hooks == nil {
		r.hooks = hooks.Config{}
	}
	for _, install := range detected.Install {
		r.hooks[setupHook] = append(r.hooks[setupHook], hooks.Step{{Name: setupHook, Template: install}})
	}
	return true
}

// setupPlan is the configured install command, or what the worktree's files
// suggest when none is configured. A suggested one that no person approved is
// left out, with a warning: nobody asked for it, so its worktree is ready.
func (s *WorktreeService) setupPlan(r *repository, vars wtree.Vars, detected wtree.Plan) (plan hooks.Plan, installs []string, warning string, err error) {
	if r.offerDetected(detected) {
		plan, err := r.hooks.Plan(setupHook, vars)
		if err != nil {
			return nil, nil, "", err
		}
		store, err := s.approvals()
		if err != nil {
			return nil, nil, "", err
		}
		missing, err := store.Unapproved(r.project, plan)
		if err != nil {
			return nil, nil, "", err
		}
		if len(missing) > 0 {
			return nil, nil, fmt.Sprintf("the project's packages were not installed: `%s` can run scripts of the project and was not approved; in the worktree, approve it for this project with `herdsman hook setup --approve` in a terminal, then run it with `herdsman hook setup`",
				strings.Join(detected.Install, " && ")), nil
		}
	}
	if len(r.hooks[setupHook]) == 0 {
		return nil, nil, "", nil
	}
	if plan, err = s.plan(r, setupHook, vars); err != nil {
		return nil, nil, "", err
	}
	for _, step := range plan {
		installs = append(installs, step[0].Rendered)
	}
	return plan, installs, "", nil
}

// leftOut is the warning for hooks that herdsman does not run by itself, because
// the worktree was made for a pull request. It is empty when they do run, or when
// there are none.
func (r *repository) leftOut(ctx context.Context, branch, path string, types ...string) string {
	var found []string
	for _, hook := range types {
		if len(r.hooks[hook]) > 0 {
			found = append(found, hook)
		}
	}
	if len(found) == 0 {
		return ""
	}
	request := r.treeRequest(ctx, branch, path)
	if request == "" {
		return ""
	}
	return fmt.Sprintf("the hooks %s did not run: %s holds the pull request %s, which can change what they do; read it first, then run one there yourself, such as `herdsman hook %s`",
		strings.Join(found, ", "), path, request, found[0])
}

// leftToRead is the warning for a pull request's new worktree. An approval is
// for a command's text, and in this tree the same text runs what the pull
// request's author wrote, so herdsman runs nothing there by itself and brings
// no private file. It is empty when there was nothing to leave out.
func (r *repository) leftToRead(number int, detected wtree.Plan, setup bool) string {
	var skipped []string
	hook := ""
	for _, name := range []string{"pre-start", "post-start"} {
		if len(r.hooks[name]) > 0 {
			skipped, hook = append(skipped, "the hook "+name), name
		}
	}
	if setup {
		if files := slices.Concat(r.envFiles, r.shared); len(files) > 0 {
			skipped = append(skipped, "bringing "+strings.Join(files, ", "))
		}
		r.offerDetected(detected)
		for _, step := range r.hooks[setupHook] {
			skipped, hook = append(skipped, "the install `"+step[0].Template+"`"), setupHook
		}
	}
	if len(skipped) == 0 {
		return ""
	}
	text := fmt.Sprintf("left out in the worktree of pull request %d, whose code nobody has checked yet: %s", number, strings.Join(skipped, "; "))
	if hook != "" {
		text += fmt.Sprintf("; read the changes first, then run a hook there yourself, such as `herdsman hook %s`", hook)
	}
	return text
}
