package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/arafathusayn/herdsman/internal/gitrun"
	"github.com/arafathusayn/herdsman/internal/hooks"
	"github.com/arafathusayn/herdsman/internal/ledger"
	"github.com/arafathusayn/herdsman/internal/ops"
	"github.com/arafathusayn/herdsman/internal/wtree"
)

// The steps of a teardown, in the order they run.
const (
	effectTeardownBefore = "teardown-before-hooks"
	effectTeardownStop   = "teardown-stop"
	effectTeardownAfter  = "teardown-after-hooks"
)

// teardownStep is what every step needs to run again in a new process.
type teardownStep struct {
	Dir               string      `json:"dir"`
	Plan              ledger.Plan `json:"plan"`
	GraceSeconds      int         `json:"grace_seconds,omitempty"`
	IncludeAssociated bool        `json:"include_associated,omitempty"`
}

// teardownJournal runs teardowns as operations. What it holds in memory is only
// how a step that ran here ended: a restart forgets it, and then a probe must
// answer from the world.
type teardownJournal struct {
	service *WorktreeService
	mu      sync.Mutex
	failed  map[string]bool
	stopped map[string][]ledger.Outcome
}

func newTeardownJournal(service *WorktreeService) *teardownJournal {
	return &teardownJournal{service: service, failed: map[string]bool{}, stopped: map[string][]ledger.Outcome{}}
}

// effects are the operation engine's handlers for the three steps.
func (j *teardownJournal) effects() map[string]ops.Effect {
	return map[string]ops.Effect{
		effectTeardownBefore: teardownEffect{j, runBeforeHooks},
		effectTeardownStop:   teardownEffect{j, runStop},
		effectTeardownAfter:  teardownEffect{j, runAfterHooks},
	}
}

func (j *teardownJournal) noteFailed(st ops.Step) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.failed[st.OpID+st.Key] = true
}

func (j *teardownJournal) ranAndFailed(st ops.Step) bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.failed[st.OpID+st.Key]
}

func (j *teardownJournal) keep(opID string, outcomes []ledger.Outcome) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.stopped[opID] = outcomes
}

// take hands over a finished operation's outcomes and forgets how it ran.
func (j *teardownJournal) take(op *ops.Operation) []ledger.Outcome {
	j.mu.Lock()
	defer j.mu.Unlock()
	outcomes := j.stopped[op.ID]
	delete(j.stopped, op.ID)
	for _, st := range op.Steps {
		delete(j.failed, op.ID+st.Key)
	}
	return outcomes
}

type teardownApply func(ctx context.Context, j *teardownJournal, opID string, step teardownStep) error

// teardownEffect is one step of a teardown.
type teardownEffect struct {
	journal *teardownJournal
	run     teardownApply
}

func decodeTeardownStep(st ops.Step) (teardownStep, error) {
	var step teardownStep
	if err := json.Unmarshal([]byte(st.Spec), &step); err != nil {
		return step, fmt.Errorf("teardown step %s: %w", st.Key, err)
	}
	return step, nil
}

// Apply runs the step. A failure it saw for itself is remembered, so that the
// probe can tell it from a step cut off by a crash.
func (fx teardownEffect) Apply(ctx context.Context, st ops.Step) error {
	step, err := decodeTeardownStep(st)
	if err != nil {
		return err
	}
	if err := fx.run(ctx, fx.journal, st.OpID, step); err != nil {
		fx.journal.noteFailed(st)
		return err
	}
	return nil
}

// Probe says what a step left behind. A hook's effects cannot be read back, so
// an interrupted one stays undecided and a person resolves it. A stop can be:
// it finished when nothing that was approved runs any more.
func (fx teardownEffect) Probe(ctx context.Context, st ops.Step) (ops.Verdict, string, error) {
	if fx.journal.ranAndFailed(st) {
		return ops.Absent, "the step ran here and failed", nil
	}
	if st.Effect != effectTeardownStop {
		return ops.Unknown, "whether the hook finished cannot be read back", nil
	}
	step, err := decodeTeardownStep(st)
	if err != nil {
		return ops.Unknown, "", err
	}
	r, stop, err := fx.journal.service.stopContext(ctx, step)
	if err != nil {
		return ops.Unknown, "", err
	}
	defer r.close()
	running, err := ledgerService.StillRuns(ctx, stop)
	if err != nil {
		return ops.Unknown, "", err
	}
	if running != "" {
		return ops.Unknown, running + " still runs", nil
	}
	return ops.Matches, "", nil
}

// hookContext opens the repository a step's hooks belong to. It refuses when
// the tree they would run in is not the one that was planned.
func (s *WorktreeService) hookContext(ctx context.Context, dir string, approved ledger.Plan) (*repository, wtree.Row, wtree.Vars, error) {
	r, err := s.open(ctx, dir)
	if err != nil {
		return nil, wtree.Row{}, wtree.Vars{}, err
	}
	row, _, err := r.stillPlanned(ctx, approved.Task, approved.Worktree, approved.Identity)
	if err != nil {
		r.close()
		return nil, wtree.Row{}, wtree.Vars{}, err
	}
	return r, row, r.vars(row.Task, row.Branch, row.Path, "feat", "", row.Head), nil
}

// stopContext opens the repository a stop belongs to and says what to stop.
func (s *WorktreeService) stopContext(ctx context.Context, step teardownStep) (*repository, TeardownRequest, error) {
	r, err := s.open(ctx, step.Dir)
	if err != nil {
		var around error
		if r, around = s.openAround(ctx, step); around != nil {
			return nil, TeardownRequest{}, fmt.Errorf("%w; %w", err, around)
		}
	}
	request, err := r.stopRequest(ctx, step.Plan)
	if err != nil {
		r.close()
		return nil, TeardownRequest{}, err
	}
	return r, TeardownRequest{
		LedgerRequest: request, Approved: step.Plan,
		Grace: time.Duration(step.GraceSeconds) * time.Second, IncludeAssociated: step.IncludeAssociated,
	}, nil
}

// openAround finds the repository of a stop whose folder is gone. An earlier
// version journaled the caller's folder, which can be the tree itself. It is the
// repository around what is left of that folder, if the approved execution is
// on record for the task there.
func (s *WorktreeService) openAround(ctx context.Context, step teardownStep) (*repository, error) {
	dir := step.Dir
	for !exists(dir) && dir != filepath.Dir(dir) {
		dir = filepath.Dir(dir)
	}
	unproven := fmt.Errorf("nothing shows that the repository of task %q is around %s", step.Plan.Task, dir)
	out, err := (&gitrun.Runner{}).Run(ctx, dir, "rev-parse", "--path-format=absolute", "--git-common-dir")
	// To open a repository makes its state, which another one must not be given.
	if err != nil || !exists(filepath.Join(strings.TrimSpace(string(out.Stdout)), wtree.StateFolder, "state.db")) {
		return nil, unproven
	}
	r, err := s.open(ctx, dir)
	if err != nil {
		return nil, err
	}
	executions, err := ledger.NewTable(r.state.DB()).Executions(ctx, step.Plan.Task)
	if err == nil && !slices.Contains(executions, step.Plan.Execution) {
		err = unproven
	}
	if err != nil {
		r.close()
		return nil, err
	}
	return r, nil
}

// byHand names what was approved to stop, for a person to stop when the step
// cannot.
func (step teardownStep) byHand() string {
	var left []string
	for _, line := range step.Plan.Lines {
		if line.Action == ledger.ActionStop || line.Action == ledger.ActionAsk && step.IncludeAssociated {
			left = append(left, strings.TrimSpace(line.Kind+" "+line.ID+" "+line.Identity))
		}
	}
	if len(left) == 0 {
		return "nothing was approved to stop"
	}
	return "stop by hand what still runs of it: " + strings.Join(left, ", ")
}

func runBeforeHooks(ctx context.Context, j *teardownJournal, _ string, step teardownStep) error {
	r, row, vars, err := j.service.hookContext(ctx, step.Dir, step.Plan)
	if err != nil {
		return err
	}
	defer r.close()
	plan, err := j.service.plan(r, "pre-teardown", vars)
	if err != nil {
		return err
	}
	_, err = r.plannedRunner(vars, row.Path, step.Plan.Identity).Run(ctx, "pre-teardown", plan)
	return err
}

func runStop(ctx context.Context, j *teardownJournal, opID string, step teardownStep) error {
	r, stop, err := j.service.stopContext(ctx, step)
	if err != nil {
		return fmt.Errorf("task %q was not stopped, %s: %w", step.Plan.Task, step.byHand(), err)
	}
	defer r.close()
	outcomes, err := ledgerService.Teardown(ctx, stop)
	j.keep(opID, outcomes)
	return err
}

func runAfterHooks(ctx context.Context, j *teardownJournal, _ string, step teardownStep) error {
	r, row, vars, err := j.service.hookContext(ctx, step.Dir, step.Plan)
	if err != nil {
		return err
	}
	defer r.close()
	plan, err := j.service.plan(r, "post-teardown", vars)
	if err != nil {
		return err
	}
	_, err = r.plannedRunner(vars, row.Path, step.Plan.Identity).Start("post-teardown", plan)
	return err
}

// teardownSteps lists one task's steps. Hooks that were not approved stop it
// here, before anything is journaled or run.
func (s *WorktreeService) teardownSteps(ctx context.Context, r *repository, req WorktreeTeardownRequest, plan ledger.Plan) ([]ops.StepSpec, error) {
	var before, after hooks.Plan
	if len(r.hooks["pre-teardown"])+len(r.hooks["post-teardown"]) > 0 {
		row, _, err := r.stillPlanned(ctx, plan.Task, plan.Worktree, plan.Identity)
		if err != nil {
			return nil, err
		}
		if r.leftOut(ctx, row.Branch, row.Path, "pre-teardown", "post-teardown") == "" {
			vars := r.vars(row.Task, row.Branch, row.Path, "feat", "", row.Head)
			if before, err = s.plan(r, "pre-teardown", vars); err != nil {
				return nil, err
			}
			if after, err = s.plan(r, "post-teardown", vars); err != nil {
				return nil, err
			}
		}
	}
	// A stop alone asks nothing of the tree, before it is journaled or after.
	stop, err := r.stopRequest(ctx, plan)
	if err != nil {
		return nil, err
	}
	plan.Worktree, plan.Recorded = stop.Worktree, stop.Recorded
	// Not the caller's folder, which can be the tree itself and be gone when a
	// step runs again.
	spec, err := json.Marshal(teardownStep{Dir: r.main, Plan: plan, GraceSeconds: req.GraceSeconds, IncludeAssociated: req.IncludeAssociated})
	if err != nil {
		return nil, err
	}
	var steps []ops.StepSpec
	if len(before) > 0 {
		steps = append(steps, ops.StepSpec{Name: "pre-teardown hooks of " + plan.Task, Effect: effectTeardownBefore, Key: "before", Spec: string(spec), Retry: ops.RetryNever})
	}
	// Repeating this step is safe: each signal is proved again on its own.
	steps = append(steps, ops.StepSpec{Name: "stop what " + plan.Task + " runs", Effect: effectTeardownStop, Key: "stop", Spec: string(spec), Retry: ops.RetryIdempotent})
	if len(after) > 0 {
		steps = append(steps, ops.StepSpec{Name: "post-teardown hooks of " + plan.Task, Effect: effectTeardownAfter, Key: "after", Spec: string(spec), Retry: ops.RetryNever})
	}
	return steps, nil
}

// teardownOne runs one task's teardown as a task-locked operation.
func (s *WorktreeService) teardownOne(ctx context.Context, r *repository, req WorktreeTeardownRequest, plan ledger.Plan) ([]ledger.Outcome, error) {
	if s.engine == nil {
		return nil, errors.New("teardown runs only in the daemon, which journals it")
	}
	steps, err := s.teardownSteps(ctx, r, req, plan)
	if err != nil {
		return nil, err
	}
	op, err := s.engine.Submit(ctx, ops.Spec{Kind: "teardown", Plan: "teardown of " + plan.Task, Locks: []string{ops.TaskLock(plan.Task)}, Steps: steps})
	var locked *ops.LockedError
	if errors.As(err, &locked) {
		return nil, fmt.Errorf("task %q is busy with operation %s; if that one stopped, resolve it first", plan.Task, locked.Holder)
	}
	if err != nil {
		return nil, err
	}
	done, err := s.engine.DriveWaiting(ctx, op.ID)
	if err != nil {
		return nil, err
	}
	outcomes := s.journal.take(done)
	if done.State != ops.OpDone {
		return outcomes, errors.New(done.Reason)
	}
	return outcomes, nil
}

// useTeardownOperations gives the service its journal and engine.
func (s *WorktreeService) useTeardownOperations(journal *teardownJournal, engine *ops.Engine) {
	s.journal, s.engine = journal, engine
}
