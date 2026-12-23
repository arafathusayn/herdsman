package daemon

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/arafathusayn/herdsman/internal/commitmsg"
	"github.com/arafathusayn/herdsman/internal/gitrun"
	"github.com/arafathusayn/herdsman/internal/wtree"
	"github.com/arafathusayn/herdsman/sdk/config"
	configv1 "github.com/arafathusayn/herdsman/sdk/config/v1"
)

// Where a commit's message came from.
const (
	MessageGiven     = "given"
	MessageGenerated = "generated"
	MessageFallback  = "fallback"
)

// The parts of a change that Diff can show alone; empty means all of them.
const (
	DiffWorking   = "working"
	DiffCommitted = "committed"
	DiffRemote    = "remote"
)

const subjectsForStyle = "-20"

// restoreTimeout bounds putting a branch back after a refused squash.
const restoreTimeout = 30 * time.Second

// WorktreeCommitRequest asks for one commit in the worktree around Dir.
type WorktreeCommitRequest struct {
	Dir     string `json:"dir"`
	Squash  string `json:"squash,omitempty"` // Folds the commits since this ref's merge base into this one.
	DryRun  bool   `json:"dry_run,omitempty"`
	Message string `json:"message,omitempty"`
	Type    string `json:"type,omitempty"`
	Scope   string `json:"scope,omitempty"`
}

// WorktreeCommitResponse says what was, or on a dry run would be, committed.
type WorktreeCommitResponse struct {
	versioned
	Task    string   `json:"task"`
	Branch  string   `json:"branch"`
	Commit  string   `json:"commit,omitempty"`
	Message string   `json:"message"`
	Source  string   `json:"source"`
	Notice  string   `json:"notice,omitempty"`
	Files   []string `json:"files"`
	DryRun  bool     `json:"dry_run,omitempty"`
	Prompt  string   `json:"prompt,omitempty"`
	Command string   `json:"command,omitempty"`
}

// WorktreeDiffRequest asks for the diff of one worktree.
type WorktreeDiffRequest struct {
	Dir      string   `json:"dir"`
	Selector string   `json:"selector,omitempty"` // Empty means the worktree around Dir.
	Mode     string   `json:"mode,omitempty"`
	Args     []string `json:"args,omitempty"` // Passed on to git diff.
}

// WorktreeDiffResponse carries git's output unchanged.
type WorktreeDiffResponse struct {
	versioned
	Task   string `json:"task"`
	Branch string `json:"branch"`
	Path   string `json:"path"`
	Base   string `json:"base,omitempty"` // The commit the diff starts from.
	Output []byte `json:"output"`
	Exit   int    `json:"exit"` // 1 when the arguments asked git to report differences.
}

// commitConfig is the [commit] section.
type commitConfig struct {
	Stage      string `json:"stage"`
	Generation struct {
		Enabled        *bool  `json:"enabled"`
		Command        string `json:"command"`
		TemplateAppend string `json:"template_append"`
	} `json:"generation"`
	// refused says why the generator that was named may not run.
	refused string
}

// commitSettings reads the section from the layered configuration. A JSON file
// beside the repository that the loader cannot read is taken alone, as its
// hooks are.
func (r *repository) commitSettings() (commitConfig, error) {
	if r.settings == nil {
		return loadCommitConfig(filepath.Dir(r.main))
	}
	var cfg commitConfig
	section := r.settings.Config.GetCommit()
	switch section.GetStage() {
	case configv1.StagePolicy_STAGE_POLICY_TRACKED:
		cfg.Stage = "tracked"
	case configv1.StagePolicy_STAGE_POLICY_INDEX:
		cfg.Stage = "none"
	default:
		cfg.Stage = "all"
	}
	generation := section.GetGeneration()
	if generation != nil {
		cfg.Generation.Enabled = generation.Enabled
	}
	cfg.Generation.Command, cfg.Generation.TemplateAppend = generation.GetCommand(), generation.GetTemplateAppend()
	if r.settings.Sources[generatorKey] == config.SourceProject && !r.settingsNamed {
		cfg.refuseFrom(r.settings.ProjectPath)
	}
	return cfg, nil
}

const generatorKey = "commit.generation.command"

// refuseFrom keeps a generator from running when the file at path names it and
// was only found. A file in a repository comes with whatever was cloned or
// pulled, and nothing a project names runs without a person's approval.
func (cfg *commitConfig) refuseFrom(path string) {
	if command := cfg.Generation.Command; command != "" && command != "auto" && inCheckout(path) {
		cfg.refused = fmt.Sprintf("%s in %s was not run, because the file is part of a repository; set it in your own configuration file, or name this file with HERDSMAN_CONFIG", generatorKey, path)
	}
}

// inCheckout reports whether the file, or what a link there leads to, lies in
// any checkout: the folder beside one can be part of another, as it is for a
// submodule. What cannot be looked at counts as inside.
func inCheckout(path string) bool {
	target, err := filepath.EvalSymlinks(path)
	if err != nil {
		return true
	}
	for _, at := range []string{filepath.Clean(path), target} {
		for dir := filepath.Dir(at); ; dir = filepath.Dir(dir) {
			if _, err := os.Lstat(filepath.Join(dir, ".git")); !errors.Is(err, fs.ErrNotExist) {
				return true
			}
			if dir == filepath.Dir(dir) {
				break
			}
		}
	}
	return false
}

func loadCommitConfig(folder string) (commitConfig, error) {
	var file struct {
		Commit commitConfig `json:"commit"`
	}
	path := filepath.Join(folder, "herdsman.config.json")
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		file.Commit.Stage = "all"
		return file.Commit, nil
	}
	if err != nil {
		return file.Commit, err
	}
	if err := json.Unmarshal(data, &file); err != nil {
		return file.Commit, fmt.Errorf("%s: %w", path, err)
	}
	switch file.Commit.Stage {
	case "":
		file.Commit.Stage = "all"
	case "all", "tracked", "none":
	default:
		return file.Commit, fmt.Errorf("%s: commit.stage is all, tracked or none, not %q", path, file.Commit.Stage)
	}
	file.Commit.refuseFrom(path)
	return file.Commit, nil
}

// scratchIndex returns a runner on a copy of the worktree's index, so a change
// can be staged for reading without touching what the user has staged.
func scratchIndex(ctx context.Context, git *gitrun.Runner, path string) (*gitrun.Runner, func(), error) {
	out, err := git.Run(ctx, path, "rev-parse", "--path-format=absolute", "--git-path", "index")
	if err != nil {
		return nil, nil, err
	}
	folder, err := os.MkdirTemp("", "herdsman-index-")
	if err != nil {
		return nil, nil, err
	}
	cleanup := func() { os.RemoveAll(folder) }
	copyPath := filepath.Join(folder, "index")
	data, err := os.ReadFile(strings.TrimSpace(string(out.Stdout)))
	if err == nil {
		err = os.WriteFile(copyPath, data, 0o600)
	} else if errors.Is(err, fs.ErrNotExist) {
		err = nil // A repository with nothing staged yet has no index file.
	}
	if err != nil {
		cleanup()
		return nil, nil, err
	}
	return &gitrun.Runner{Tracer: git.Tracer, Git: git.Git, Index: copyPath}, cleanup, nil
}

func stage(ctx context.Context, git *gitrun.Runner, path, policy string) error {
	var err error
	switch policy {
	case "all":
		_, err = git.Run(ctx, path, "add", "-A")
	case "tracked":
		_, err = git.Run(ctx, path, "add", "-u")
	}
	return err
}

// headCommit returns the worktree's commit, or "" before the first one.
func headCommit(ctx context.Context, git *gitrun.Runner, path string) string {
	out, err := git.Run(ctx, path, "rev-parse", "-q", "--verify", "HEAD^{commit}")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out.Stdout))
}

// indexTree is the tree a commit of the index would hold.
func indexTree(ctx context.Context, git *gitrun.Runner, path string) (string, error) {
	out, err := git.Run(ctx, path, "write-tree")
	return strings.TrimSpace(string(out.Stdout)), err
}

func resolveCommit(ctx context.Context, git *gitrun.Runner, path, ref string) (string, error) {
	out, err := git.Run(ctx, path, "rev-parse", "-q", "--verify", "--end-of-options", ref+"^{commit}")
	if err != nil {
		return "", fmt.Errorf("%q is not a commit here", ref)
	}
	return strings.TrimSpace(string(out.Stdout)), nil
}

func mergeBase(ctx context.Context, git *gitrun.Runner, path, commit, other string) (string, error) {
	out, err := git.Run(ctx, path, "merge-base", commit, other)
	if err != nil {
		return "", fmt.Errorf("%s has no history in common with its base %s: %w", commit, other, err)
	}
	return strings.TrimSpace(string(out.Stdout)), nil
}

// cachedArgs is a diff of the index against base; "" means the empty tree.
func cachedArgs(base string, rest ...string) []string {
	args := []string{"diff", "--cached"}
	if base != "" {
		args = append(args, base)
	}
	return append(args, rest...)
}

// composeInput gathers what the generator reads about the staged change.
func composeInput(ctx context.Context, git *gitrun.Runner, path, base string, files []string) (commitmsg.Input, error) {
	spec := []string{"--", "."}
	for _, file := range files {
		if commitmsg.IsLockFile(file) {
			spec = append(spec, ":(top,literal,exclude)"+file)
		}
	}
	diff, err := git.Run(ctx, path, cachedArgs(base, spec...)...)
	if err != nil {
		return commitmsg.Input{}, err
	}
	stat, err := git.Run(ctx, path, cachedArgs(base, "--stat")...)
	if err != nil {
		return commitmsg.Input{}, err
	}
	input := commitmsg.Input{Diff: string(diff.Stdout), Stat: string(stat.Stdout)}
	if log, err := git.Run(ctx, path, "log", subjectsForStyle, "--format=%s"); err == nil {
		if text := strings.TrimSpace(string(log.Stdout)); text != "" {
			input.Subjects = strings.Split(text, "\n")
		}
	}
	return input, nil
}

// writeMessage picks the message: the caller's, the generator's, or, when the
// generator cannot answer, the fallback. An answer that is not a valid message
// after the retry stops the commit.
func writeMessage(ctx context.Context, git *gitrun.Runner, req WorktreeCommitRequest, cfg commitConfig, branch, path, base string, files []string, resp *WorktreeCommitResponse) error {
	pin := commitmsg.Pin{Type: req.Type, Scope: req.Scope}
	if req.Message != "" {
		message, err := commitmsg.Parse(req.Message)
		if err != nil {
			return err
		}
		resp.Message, resp.Source = message.String(), MessageGiven
		return nil
	}
	useFallback := func(notice string) {
		resp.Message, resp.Source, resp.Notice = commitmsg.Fallback(branch, files, pin).String(), MessageFallback, notice
	}
	if cfg.Generation.Enabled != nil && !*cfg.Generation.Enabled {
		useFallback("generation is off; wrote the deterministic message")
		return nil
	}
	if cfg.refused != "" {
		useFallback(cfg.refused + "; wrote the deterministic message")
		return nil
	}
	input, err := composeInput(ctx, git, path, base, files)
	if err != nil {
		return err
	}
	input.Branch, input.Target, input.Append, input.Pin = branch, req.Squash, cfg.Generation.TemplateAppend, pin
	resp.Prompt = commitmsg.Prompt(input)
	generator := &commitmsg.Generator{Command: cfg.Generation.Command, Dir: path}
	resp.Command, _ = generator.Resolve()
	message, err := generator.Generate(ctx, resp.Prompt, pin)
	var refused *commitmsg.UnparsableError
	switch {
	case errors.As(err, &refused):
		return fmt.Errorf("%w; nothing was committed, pass -m to write the message yourself", err)
	case err != nil:
		useFallback(err.Error() + "; wrote the deterministic message")
	default:
		resp.Message, resp.Source = message.String(), MessageGenerated
	}
	return nil
}

// checkCommitRequest refuses what no repository state could make valid.
func checkCommitRequest(req WorktreeCommitRequest) error {
	if req.Message != "" && (req.Type != "" || req.Scope != "") {
		return errors.New("-m already names the type and scope; drop --type and --scope")
	}
	return commitmsg.Pin{Type: req.Type, Scope: req.Scope}.Validate()
}

// Commit stages by policy, writes the message and commits in the worktree
// around Dir. A dry run stages into a scratch index and changes nothing.
func (s *WorktreeService) Commit(ctx context.Context, req WorktreeCommitRequest) (WorktreeCommitResponse, error) {
	resp := WorktreeCommitResponse{DryRun: req.DryRun}
	if err := checkCommitRequest(req); err != nil {
		return resp, err
	}
	r, err := s.open(ctx, req.Dir)
	if err != nil {
		return resp, err
	}
	defer r.close()
	target, err := wtree.ResolveSelector(wtree.Selector{Kind: wtree.SelectCurrent}, r.selectContext(""))
	if err != nil {
		return resp, err
	}
	resp.Task, resp.Branch = target.Task, target.Branch
	// A squash belongs to the branch it starts on, whatever HEAD names later.
	var ref string
	if req.Squash != "" {
		if ref, err = headRef(ctx, r.git, target.Path); err != nil {
			return resp, err
		}
		if target.IsDefault || r.dflt != "" && ref == "refs/heads/"+r.dflt {
			return resp, fmt.Errorf("--squash would rewrite the default branch %s", r.dflt)
		}
	}
	cfg, err := r.commitSettings()
	if err != nil {
		return resp, err
	}
	kind, _ := commitmsg.BranchParts(target.Branch)
	vars := r.vars(target.Task, target.Branch, target.Path, kind, req.Squash, target.Head)
	git := r.git
	if req.DryRun {
		scratch, cleanup, err := scratchIndex(ctx, r.git, target.Path)
		if err != nil {
			return resp, err
		}
		defer cleanup()
		git = scratch
	} else {
		before, err := s.plan(r, "pre-commit", vars)
		if err != nil {
			return resp, err
		}
		// The hook sees the new commit, and before the first one there is none
		// to stand in for it.
		pending := target.Head
		if pending == "" {
			pending = strings.Repeat("0", 40)
		}
		if _, err := s.plan(r, "post-commit", r.vars(target.Task, target.Branch, target.Path, kind, req.Squash, pending)); err != nil {
			return resp, err // Refused now, not after the commit exists.
		}
		if _, err := r.runner(vars, target.Path).Run(ctx, "pre-commit", before); err != nil {
			return resp, err
		}
	}
	if err := stage(ctx, git, target.Path, cfg.Stage); err != nil {
		return resp, err
	}
	head := headCommit(ctx, git, target.Path)
	var staged string
	if req.Squash != "" && !req.DryRun {
		if now, err := headRef(ctx, git, target.Path); err != nil {
			return resp, err
		} else if now != ref {
			return resp, fmt.Errorf("the worktree went from %s to %s meanwhile; nothing was committed, run the command again", ref, now)
		}
		if staged, err = indexTree(ctx, git, target.Path); err != nil {
			return resp, err
		}
	}
	base, err := squashBase(ctx, git, target.Path, head, req.Squash)
	if err != nil {
		return resp, err
	}
	names, err := git.Run(ctx, target.Path, cachedArgs(base, "--name-only", "-z")...)
	if err != nil {
		return resp, err
	}
	if len(names.Stdout) == 0 {
		return resp, errors.New("nothing to commit")
	}
	resp.Files = strings.Split(strings.TrimRight(string(names.Stdout), "\x00"), "\x00")
	if err := writeMessage(ctx, git, req, cfg, target.Branch, target.Path, base, resp.Files, &resp); err != nil {
		return resp, err
	}
	if req.DryRun {
		return resp, nil
	}
	// Writing the message can take minutes, and a squash moves the branch. What
	// arrived meanwhile is in neither the message nor head.
	var squash *squashMove
	if req.Squash != "" {
		now, err := indexTree(ctx, git, target.Path)
		if err != nil {
			return resp, err
		}
		at, err := headRef(ctx, git, target.Path)
		if err != nil {
			return resp, err
		}
		if now != staged || at != ref || headCommit(ctx, git, target.Path) != head {
			return resp, errors.New("the worktree changed while the message was written; nothing was committed, run the command again")
		}
		squash = newSquashMove(r.git, target.Path, ref, head, base)
	}
	if resp.Commit, err = record(ctx, r.git, target.Path, squash, resp.Message); err != nil {
		return resp, err
	}
	vars = r.vars(target.Task, target.Branch, target.Path, kind, req.Squash, resp.Commit)
	after, err := s.plan(r, "post-commit", vars)
	if err != nil {
		return resp, err
	}
	_, err = r.runner(vars, target.Path).Start("post-commit", after)
	return resp, err
}

// squashBase is what the commit will be compared with: HEAD, or for a squash
// the point where the branch left the target.
func squashBase(ctx context.Context, git *gitrun.Runner, path, head, squash string) (string, error) {
	if squash == "" {
		return head, nil
	}
	if head == "" {
		return "", errors.New("--squash needs at least one commit")
	}
	other, err := resolveCommit(ctx, git, path, squash)
	if err != nil {
		return "", err
	}
	return mergeBase(ctx, git, path, head, other)
}

// squashMove is a squash's hold on what it moves: the branch HEAD named when
// the squash began, or HEAD itself when no branch was checked out, and the
// commits at both ends. Every move names the value it expects to replace, so
// it never takes a commit that arrived in between, nor another branch.
type squashMove struct {
	git        *gitrun.Runner // In a group of its own: Ctrl-C must not cut a move in half.
	path       string
	ref        string // Full name, or "HEAD" when detached.
	head, base string
}

func newSquashMove(git *gitrun.Runner, path, ref, head, base string) *squashMove {
	apart := *git
	apart.OwnGroup = true
	return &squashMove{git: &apart, path: path, ref: ref, head: head, base: base}
}

func (m squashMove) detached() bool { return m.ref == "HEAD" }

// name is how messages call what is moved.
func (m squashMove) name() string {
	if m.detached() {
		return "HEAD"
	}
	return "the branch " + strings.TrimPrefix(m.ref, "refs/heads/")
}

// ends names the commits a person needs to recover by hand.
func (m squashMove) ends() string {
	return fmt.Sprintf("the commits before the squash end at %s and it starts from %s", m.head, m.base)
}

// recovery adds the command, which refuses to run once the ref has left the
// base, so it cannot drop a newer commit either.
func (m squashMove) recovery() string {
	option := ""
	if m.detached() {
		option = "--no-deref "
	}
	return fmt.Sprintf("%s; `git update-ref %s%s %s %s` puts them back", m.ends(), option, m.ref, m.head, m.base)
}

// headRef is the full name of the branch HEAD names, or "HEAD" when detached.
func headRef(ctx context.Context, git *gitrun.Runner, path string) (string, error) {
	out, err := git.Run(ctx, path, "symbolic-ref", "-q", "HEAD")
	var exit *gitrun.ExitError
	if errors.As(err, &exit) && exit.Code == 1 {
		return "HEAD", nil
	}
	return strings.TrimSpace(string(out.Stdout)), err
}

// at is the commit the ref holds. A detached HEAD that has since got a branch
// is no longer what the squash began with.
func (m squashMove) at(ctx context.Context) (string, error) {
	if m.detached() {
		now, err := headRef(ctx, m.git, m.path)
		if err != nil {
			return "", err
		}
		if now != m.ref {
			return "", fmt.Errorf("HEAD is on %s now", now)
		}
	}
	return resolveCommit(ctx, m.git, m.path, m.ref)
}

// move swaps the ref from one commit to another in one step, or changes
// nothing. The index and the files stay as they are.
func (m squashMove) move(ctx context.Context, from, to, reason string) error {
	if m.detached() {
		if _, err := m.at(ctx); err != nil { // Swapping HEAD would detach it again.
			return err
		}
	}
	args := []string{"update-ref", "-m", reason}
	if m.detached() {
		args = append(args, "--no-deref") // Never the branch that HEAD may have got.
	}
	_, err := m.git.Run(ctx, m.path, append(args, m.ref, to, from)...)
	return err
}

// begin moves the ref to the base, as a soft reset would. When it fails, the
// ref is where it was, or the error says where it is.
func (m squashMove) begin(ctx context.Context) error {
	if _, err := m.git.Run(ctx, m.path, "rev-parse", "-q", "--verify", "MERGE_HEAD"); err == nil {
		return errors.New("a merge is in progress; finish or abort it before a squash")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	settled, cancel := settling(ctx)
	defer cancel()
	// Where a reset leaves the old tip, for a person and against pruning.
	if _, err := m.git.Run(settled, m.path, "update-ref", "ORIG_HEAD", m.head); err != nil {
		return err
	}
	mark := make([]byte, 4)
	if _, err := rand.Read(mark); err != nil {
		return err
	}
	reason := fmt.Sprintf("reset: moving to %s (squash %x)", m.base, mark)
	if err := m.move(settled, m.head, m.base, reason); err != nil {
		return errors.Join(err, m.undo(ctx, func(ctx context.Context) bool {
			out, err := m.git.Run(ctx, m.path, "log", "-g", "-1", "--no-show-signature", "--format=%gs", m.ref, "--")
			return err == nil && strings.TrimSpace(string(out.Stdout)) == reason
		}))
	}
	// A soft reset ends a cherry-pick or a revert; left alone, the commit
	// would take its author from there.
	for _, state := range []string{"CHERRY_PICK_HEAD", "REVERT_HEAD"} {
		if _, err := m.git.Run(settled, m.path, "rev-parse", "-q", "--verify", state); err == nil {
			_, _ = m.git.Run(settled, m.path, "update-ref", "-d", state)
		}
	}
	if err := ctx.Err(); err != nil {
		return errors.Join(err, m.undo(ctx, nil))
	}
	return nil
}

// undo puts the ref back after a squash that did not finish. It acts only when
// the ref is at the base and ours, which a nil test takes for granted, and
// leaves every other state alone. It outlives the caller's context: a cancelled
// squash must not strand the branch.
func (m squashMove) undo(ctx context.Context, ours func(context.Context) bool) error {
	settled, cancel := settling(ctx)
	defer cancel()
	now, err := m.at(settled)
	switch {
	case err != nil:
		return fmt.Errorf("%s was left alone: %w; %s", m.name(), err, m.recovery())
	case now == m.head:
		return nil
	case now != m.base:
		return m.movedTo(now)
	case m.head == m.base:
		return nil
	case ours != nil && !ours(settled):
		return fmt.Errorf("%s is at the base, and nothing shows that this squash moved it, so it was left there; %s", m.name(), m.recovery())
	}
	moveErr := m.move(settled, m.base, m.head, "reset: moving to "+m.head)
	switch now, err := m.at(settled); {
	case err == nil && now == m.head:
		return nil
	case err == nil && now != m.base:
		return m.movedTo(now)
	default:
		return errors.Join(moveErr, err, fmt.Errorf("%s was not put back; %s", m.name(), m.recovery()))
	}
}

func (m squashMove) movedTo(now string) error {
	return fmt.Errorf("%s moved to %s meanwhile and was left there; %s", m.name(), now, m.ends())
}

// settling is a bounded context that the caller's end does not cancel.
func settling(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), restoreTimeout)
}

// record makes the commit. For a squash it moves the ref back first, lets git
// commit as it always does, and puts the ref back if git then refuses. Between
// the two the ref is at the base, and only a kill that nothing can catch leaves
// it there.
func record(ctx context.Context, git *gitrun.Runner, path string, squash *squashMove, message string) (string, error) {
	if squash != nil {
		if err := squash.begin(ctx); err != nil {
			return "", err
		}
	}
	_, err := git.Run(ctx, path, "commit", "-q", "-m", message)
	// From here on the commit may exist, whatever happens to the caller.
	if squash == nil {
		if err != nil {
			return "", err
		}
		return headCommit(context.WithoutCancel(ctx), git, path), nil
	}
	if err != nil {
		return "", errors.Join(err, squash.undo(ctx, nil))
	}
	settled, cancel := settling(ctx)
	defer cancel()
	commit, err := squash.at(settled)
	if err != nil {
		return "", fmt.Errorf("git committed, but %w; %s", err, squash.ends())
	}
	if commit == squash.base || commit == squash.head {
		// HEAD went to another branch in the meantime, and git followed it.
		return "", errors.Join(fmt.Errorf("the worktree left %s while git committed; the commit is %s", squash.name(), headCommit(settled, git, path)), squash.undo(ctx, nil))
	}
	return commit, nil
}

// diffBase finds the commit a task's branch started from: the merge base with
// the default branch, preferring the remote's copy as `new` does.
func (r *repository) diffBase(ctx context.Context, path, head string) (string, error) {
	for _, candidate := range []string{"refs/remotes/origin/" + r.dflt, "refs/heads/" + r.dflt} {
		if other, err := resolveCommit(ctx, r.git, path, candidate); err == nil {
			return mergeBase(ctx, r.git, path, head, other)
		}
	}
	return "", fmt.Errorf("the default branch %q does not exist", r.dflt)
}

func upstreamBase(ctx context.Context, git *gitrun.Runner, path, head string) (string, error) {
	other, err := resolveCommit(ctx, git, path, "@{upstream}")
	if err != nil {
		return "", errors.New("this branch has no upstream to compare with")
	}
	return mergeBase(ctx, git, path, head, other)
}

// Diff runs git's own diff for one view of a worktree and returns its bytes.
func (s *WorktreeService) Diff(ctx context.Context, req WorktreeDiffRequest) (WorktreeDiffResponse, error) {
	var resp WorktreeDiffResponse
	r, err := s.open(ctx, req.Dir)
	if err != nil {
		return resp, err
	}
	defer r.close()
	selector := wtree.Selector{Kind: wtree.SelectCurrent}
	if req.Selector != "" {
		if selector, err = wtree.ParseSelector(req.Selector); err != nil {
			return resp, err
		}
	}
	previous, err := r.state.Previous(ctx)
	if err != nil {
		return resp, err
	}
	target, err := wtree.ResolveSelector(selector, r.selectContext(previous))
	if err != nil {
		return resp, err
	}
	resp.Task, resp.Branch, resp.Path = target.Task, target.Branch, target.Path
	head := headCommit(ctx, r.git, target.Path)
	git := r.git
	var args []string
	switch req.Mode {
	case DiffCommitted, DiffRemote:
		if head == "" {
			return resp, errors.New("this worktree has no commits yet")
		}
		find := r.diffBase
		if req.Mode == DiffRemote {
			find = func(ctx context.Context, path, head string) (string, error) {
				return upstreamBase(ctx, r.git, path, head)
			}
		}
		if resp.Base, err = find(ctx, target.Path, head); err != nil {
			return resp, err
		}
		args = append([]string{"diff", resp.Base, head}, req.Args...)
	case "", DiffWorking:
		resp.Base = head
		if req.Mode == "" && head != "" {
			if resp.Base, err = r.diffBase(ctx, target.Path, head); err != nil {
				return resp, err
			}
		}
		scratch, cleanup, err := scratchIndex(ctx, r.git, target.Path)
		if err != nil {
			return resp, err
		}
		defer cleanup()
		if err := stage(ctx, scratch, target.Path, "all"); err != nil {
			return resp, err
		}
		git, args = scratch, cachedArgs(resp.Base, req.Args...)
	default:
		return resp, fmt.Errorf("no diff mode %q", req.Mode)
	}
	result, err := git.Run(ctx, target.Path, args...)
	var exit *gitrun.ExitError
	if errors.As(err, &exit) && exit.Code == 1 && len(bytes.TrimSpace(result.Stderr)) == 0 {
		err = nil // --exit-code and --quiet report differences this way.
	}
	resp.Output, resp.Exit = result.Stdout, result.Exit
	return resp, err
}
