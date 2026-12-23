package daemon

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/arafathusayn/herdsman/internal/gitrefs"
	"github.com/arafathusayn/herdsman/internal/herdr"
	"github.com/arafathusayn/herdsman/internal/ops"
	"github.com/arafathusayn/herdsman/internal/profile"
	"github.com/arafathusayn/herdsman/internal/wtree"
)

const (
	effectTree   = "wtree.tree"
	effectRecord = "wtree.record"
)

// treeSpec is what a worktree's creation needs, kept in the journal so that a
// restarted daemon can finish it with no caller present.
type treeSpec struct {
	Main     string `json:"main"`
	Task     string `json:"task"`
	Branch   string `json:"branch"`
	Path     string `json:"path"`
	Start    string `json:"start,omitempty"`    // Empty: the branch exists.
	Identity string `json:"identity,omitempty"` // The pull request it was made for.
	GitOnly  bool   `json:"git_only,omitempty"`
	Socket   string `json:"socket,omitempty"`    // Where the caller's herdr listens.
	OwnClone bool   `json:"own_clone,omitempty"` // The restricted profile: a clone of its own, not a worktree.
}

// taskMarkerName is a file in the git folder of a worktree that names the
// operation that made it.
const taskMarkerName = "made-by-herdsman"

// applyTree makes the worktree and marks it as made by the operation, if that is
// certain. One without the mark is recorded without what it is known by.
func (s *WorktreeService) applyTree(ctx context.Context, r *repository, spec treeSpec, op string, resp *WorktreeNewResponse) error {
	before, unread := linkedTrees(r.common)
	if err := s.addTree(ctx, r, spec, resp); err != nil {
		return err
	}
	if made, err := s.newTree(r.common, spec.Path, before); errors.Join(err, unread) == nil {
		_ = os.WriteFile(filepath.Join(made.GitDir, taskMarkerName), []byte(op+"\n"), 0o600)
	}
	return nil
}

// newTree is what the worktree just made at path is known by. Git's hooks have
// run by then and can have moved another one there, or made one. So it is known
// only when it was not there before, and when every other new one is that of a
// task that was made or is being made at the same time.
func (s *WorktreeService) newTree(common, path string, before []gitrefs.Identity) (gitrefs.Identity, error) {
	made, err := gitrefs.IdentityAt(common, path)
	if err != nil {
		return made, err
	}
	after, err := linkedTrees(common)
	if err != nil {
		return made, err
	}
	// By the folder alone: git was perhaps still filling one that is in before.
	known := func(tree gitrefs.Identity) bool {
		return slices.ContainsFunc(before, func(old gitrefs.Identity) bool { return old.GitDirID == tree.GitDirID })
	}
	if known(made) {
		return made, fmt.Errorf("the worktree at %s is an earlier one", path)
	}
	for _, tree := range after {
		if tree.GitDirID != made.GitDirID && !known(tree) && !s.ofATask(tree) {
			return made, fmt.Errorf("%s was made at the same time as the worktree at %s", tree.GitDir, path)
		}
	}
	return made, nil
}

// ofATask says whether a task's operation made the worktree or is about to.
func (s *WorktreeService) ofATask(tree gitrefs.Identity) bool {
	// In this order, because the mark is there before the call ends.
	if s.tasks != nil && s.tasks.making(tree.GitDir) {
		return true
	}
	_, err := os.Stat(filepath.Join(tree.GitDir, taskMarkerName))
	return err == nil
}

// linkedTrees is what the repository's linked worktrees are known by.
func linkedTrees(common string) ([]gitrefs.Identity, error) {
	entries, err := os.ReadDir(filepath.Join(common, "worktrees"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	var trees []gitrefs.Identity
	for _, entry := range entries {
		tree, unread := gitrefs.IdentityOf(filepath.Join(common, "worktrees", entry.Name()))
		trees, err = append(trees, tree), errors.Join(err, unread)
	}
	return trees, err
}

// madeBy is what the worktree at path is known by, if the marker says that the
// operation made it. Between the making and the recording, after a crash above
// all, another worktree can have been moved to the path.
func madeBy(r *repository, path, marker, op string) gitrefs.Identity {
	tree, err := gitrefs.IdentityAt(r.common, path)
	if err != nil || !marked(tree.GitDir, marker, op) {
		return gitrefs.Identity{}
	}
	return tree
}

func marked(gitDir, marker, op string) bool {
	mark, err := os.ReadFile(filepath.Join(gitDir, marker))
	return err == nil && op != "" && strings.TrimSpace(string(mark)) == op
}

// addTree makes the worktree, through herdr unless the spec says git.
func (s *WorktreeService) addTree(ctx context.Context, r *repository, spec treeSpec, resp *WorktreeNewResponse) error {
	if spec.OwnClone {
		return r.cloneTask(ctx, spec.Branch, spec.Path, spec.Start)
	}
	if !spec.GitOnly {
		return s.create(ctx, r, taskShape{}, spec.Task, spec.Branch, spec.Path, spec.Start, false, resp)
	}
	args := []string{"worktree", "add", "-q", spec.Path, spec.Branch}
	if spec.Start != "" {
		args = []string{"worktree", "add", "-q", "-b", spec.Branch, spec.Path, spec.Start}
	}
	_, err := r.git.Run(ctx, r.main, args...)
	return err
}

// applyRecord writes down what the worktree is, with what it is known by if the
// operation made it.
func applyRecord(ctx context.Context, r *repository, spec treeSpec, op string) error {
	if spec.Identity != "" {
		if _, err := r.git.Run(ctx, r.main, "config", requestMarker(spec.Branch), spec.Identity); err != nil {
			return err
		}
	}
	return r.state.PutWorktree(ctx, wtree.Worktree{Task: spec.Task, Branch: spec.Branch, Path: spec.Path, Tree: madeBy(r, spec.Path, taskMarkerName, op)})
}

// probeClone says whether the task's own clone is there and on its branch. A
// linked worktree, a link and a copy that borrows objects are not one.
func probeClone(ctx context.Context, r *repository, spec treeSpec) (ops.Verdict, string, error) {
	if _, err := os.Lstat(spec.Path); errors.Is(err, fs.ErrNotExist) {
		return ops.Absent, "no clone at " + spec.Path, nil
	} else if err != nil {
		return ops.Unknown, "", err
	}
	out, err := r.git.Run(ctx, spec.Path, "symbolic-ref", "-q", "--short", "HEAD")
	if err != nil {
		return ops.Different, spec.Path + " exists and is not a clone on " + spec.Branch, nil
	}
	if strings.TrimSpace(string(out.Stdout)) != spec.Branch {
		return ops.Different, spec.Path + " is on another branch", nil
	}
	if err := profile.CheckOwn(spec.Path); err != nil {
		return ops.Different, err.Error(), nil
	}
	return ops.Matches, "", nil
}

// probeTree says whether the worktree the spec names is there, and is that one.
func probeTree(ctx context.Context, r *repository, spec treeSpec, _ string) (ops.Verdict, string, error) {
	if spec.OwnClone {
		return probeClone(ctx, r, spec)
	}
	out, err := r.git.Run(ctx, r.main, "worktree", "list", "--porcelain")
	if err != nil {
		return ops.Unknown, "", err
	}
	for block := range strings.SplitSeq(string(out.Stdout), "\n\n") {
		if !strings.Contains(block+"\n", "worktree "+spec.Path+"\n") {
			continue
		}
		if strings.Contains(block+"\n", "branch refs/heads/"+spec.Branch+"\n") {
			return ops.Matches, "", nil
		}
		return ops.Different, spec.Path + " is a worktree of another branch", nil
	}
	if _, err := os.Lstat(spec.Path); errors.Is(err, fs.ErrNotExist) {
		return ops.Absent, "no worktree at " + spec.Path, nil
	} else if err != nil {
		return ops.Unknown, "", err
	}
	return ops.Different, spec.Path + " exists and is not a worktree", nil
}

func probeRecord(ctx context.Context, r *repository, spec treeSpec, op string) (ops.Verdict, string, error) {
	rows, err := r.state.Worktrees(ctx)
	if err != nil {
		return ops.Unknown, "", err
	}
	for _, row := range rows {
		if row.Task == spec.Task {
			if row.Path == spec.Path {
				if row.Tree.GitDirID != "" && marked(row.Tree.GitDir, taskMarkerName, op) {
					return ops.Matches, "", nil // Whatever stands at the path by now.
				}
				if now, err := gitrefs.IdentityAt(r.common, spec.Path); err == nil && !row.Tree.SameTree(now) {
					return ops.Absent, "the record of " + spec.Task + " is of an earlier worktree at " + spec.Path, nil
				}
				return ops.Matches, "", nil
			}
			return ops.Different, "task " + spec.Task + " is recorded at " + row.Path, nil
		}
	}
	return ops.Absent, "no record of " + spec.Task, nil
}

// taskJournal runs worktree creation as journaled operations.
type taskJournal struct {
	engine func() *ops.Engine
	// pending holds the response of a call in progress, by step key.
	pending sync.Map
}

// treeStep is the key of the step that makes the worktree at path.
const treeStep = "wtree-tree:"

// making says whether a call in progress makes the worktree that git keeps in
// the folder.
func (j *taskJournal) making(gitDir string) bool {
	var link []byte
	for range 100 { // Git makes the folder first, and writes the path right after.
		if link, _ = os.ReadFile(filepath.Join(gitDir, "gitdir")); len(link) > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(link) == 0 {
		return false
	}
	path, found := filepath.Dir(strings.TrimSpace(string(link))), false
	j.pending.Range(func(key, _ any) bool {
		found = gitrefs.SamePlace(strings.TrimPrefix(key.(string), treeStep), path)
		return !found
	})
	return found
}

func (d *Daemon) taskJournal() *taskJournal {
	d.tasksOnce.Do(func() { d.tasks = &taskJournal{engine: func() *ops.Engine { return d.ops }} })
	return d.tasks
}

type taskEffect struct {
	journal *taskJournal
	apply   func(context.Context, *WorktreeService, *repository, treeSpec, ops.Step, *taskJournal) error
	probe   func(context.Context, *repository, treeSpec, string) (ops.Verdict, string, error)
}

func (e taskEffect) open(ctx context.Context, st ops.Step) (*WorktreeService, *repository, treeSpec, error) {
	var spec treeSpec
	if err := json.Unmarshal([]byte(st.Spec), &spec); err != nil {
		return nil, nil, spec, err
	}
	service := &WorktreeService{HerdrSocket: spec.Socket, tasks: e.journal}
	r, err := service.open(ctx, spec.Main)
	return service, r, spec, err
}

// Apply implements ops.Effect.
func (e taskEffect) Apply(ctx context.Context, st ops.Step) error {
	service, r, spec, err := e.open(ctx, st)
	if err != nil {
		return err
	}
	defer r.close()
	return e.apply(ctx, service, r, spec, st, e.journal)
}

// Probe implements ops.Effect.
func (e taskEffect) Probe(ctx context.Context, st ops.Step) (ops.Verdict, string, error) {
	_, r, spec, err := e.open(ctx, st)
	if err != nil {
		return ops.Unknown, "", err
	}
	defer r.close()
	return e.probe(ctx, r, spec, st.OpID)
}

func (j *taskJournal) effects() map[string]ops.Effect {
	tree := func(ctx context.Context, service *WorktreeService, r *repository, spec treeSpec, st ops.Step, j *taskJournal) error {
		resp := &WorktreeNewResponse{}
		if waiting, ok := j.pending.Load(st.Key); ok {
			resp = waiting.(*WorktreeNewResponse)
		}
		return service.applyTree(ctx, r, spec, st.OpID, resp)
	}
	record := func(ctx context.Context, _ *WorktreeService, r *repository, spec treeSpec, st ops.Step, _ *taskJournal) error {
		return applyRecord(ctx, r, spec, st.OpID)
	}
	return map[string]ops.Effect{
		effectTree:   taskEffect{journal: j, apply: tree, probe: probeTree},
		effectRecord: taskEffect{journal: j, apply: record, probe: probeRecord},
	}
}

// herdrSocket is where the caller's herdr listens; a path nothing listens on
// when that cannot be told, so a recovery never reaches some other herdr.
func (s *WorktreeService) herdrSocket(r *repository) string {
	if s.HerdrSocket != "" {
		return s.HerdrSocket
	}
	socket, err := herdr.SocketPathFor(s.getenv)
	if err != nil {
		return filepath.Join(r.common, "no-herdr.sock")
	}
	return socket
}

// makeTree makes and records the worktree, under an operation when a daemon
// serves the call.
func (s *WorktreeService) makeTree(ctx context.Context, r *repository, spec treeSpec, resp *WorktreeNewResponse) error {
	if s.tasks == nil {
		op := rand.Text()
		if err := s.applyTree(ctx, r, spec, op, resp); err != nil {
			return err
		}
		if err := applyRecord(ctx, r, spec, op); err != nil {
			return fmt.Errorf("worktree %s was created, but: %w", spec.Path, err)
		}
		return nil
	}
	spec.Socket = s.herdrSocket(r)
	return s.tasks.run(ctx, r, spec, resp)
}

func (j *taskJournal) run(ctx context.Context, r *repository, spec treeSpec, resp *WorktreeNewResponse) error {
	data, err := json.Marshal(spec)
	if err != nil {
		return err
	}
	engine := j.engine()
	treeKey, recordKey := treeStep+spec.Path, "wtree-record:"+spec.Path

	// Publish an isolated result before Submit: recovery may drive the operation
	// as soon as it is durable. Never expose a response it can still mutate.
	result := &WorktreeNewResponse{}
	if _, loaded := j.pending.LoadOrStore(treeKey, result); loaded {
		return fmt.Errorf("creation of %s is already in progress", spec.Task)
	}
	defer j.pending.CompareAndDelete(treeKey, result)
	op, err := engine.Submit(ctx, ops.Spec{
		Kind: "task.new", Plan: "make the worktree of " + spec.Task,
		Locks: []string{ops.TaskLock(r.common + ":" + spec.Task)},
		Steps: []ops.StepSpec{
			{Name: "worktree", Effect: effectTree, Key: treeKey, Spec: string(data), Retry: ops.RetryIdempotent},
			{Name: "record", Effect: effectRecord, Key: recordKey, Spec: string(data), Retry: ops.RetryIdempotent},
		},
	})
	if err != nil {
		return err
	}
	op, err = engine.DriveWaiting(ctx, op.ID)
	if err != nil {
		return err
	}
	if op.State != ops.OpDone {
		return fmt.Errorf("the worktree of %s was not made (%s): %s", spec.Task, op.State, op.Reason)
	}
	resp.Herdr = result.Herdr
	resp.Warnings = append(resp.Warnings, result.Warnings...)
	return nil
}
