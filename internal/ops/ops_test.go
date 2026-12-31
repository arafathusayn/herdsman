package ops_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/ops"
)

// scripted is an effect whose verdict and Apply result the test sets.
type scripted struct {
	applied int
	verdict ops.Verdict
	applyEr error
	seen    []ops.Step
}

func (s *scripted) Apply(_ context.Context, st ops.Step) error {
	s.applied++
	s.seen = append(s.seen, st)
	return s.applyEr
}

func (s *scripted) Probe(context.Context, ops.Step) (ops.Verdict, string, error) {
	return s.verdict, "probe detail", nil
}

func openEngine(t *testing.T, o ops.Options) (*ops.Engine, store.Conn) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "s")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(filepath.Join(dir, "a.db"), store.Writer, store.KindAccount)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return ops.NewEngine(db, o), db
}

func oneStep(retry ops.Retry) ops.Spec {
	return ops.Spec{Kind: "k", Plan: "p", Locks: []string{ops.TaskLock("t1")},
		Steps: []ops.StepSpec{{Name: "s", Effect: "fx", Key: "agent-a", Spec: "{}", Retry: retry}}}
}

// crashBefore stops the engine right after the step is intended, the way a kill would.
func intendedOp(t *testing.T, e *ops.Engine, s ops.Spec) *ops.Operation {
	t.Helper()
	op, err := e.Submit(context.Background(), s)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.MarkIntendedForTest(op.ID, 0); err != nil {
		t.Fatal(err)
	}
	return op
}

func TestReconcileVerdicts(t *testing.T) {
	cases := []struct {
		name     string
		verdict  ops.Verdict
		retry    ops.Retry
		wantOp   ops.OpState
		wantStep ops.StepState
		applied  int
	}{
		{"found and matching is done, no second effect", ops.Matches, ops.RetryNever, ops.OpDone, ops.StepDone, 0},
		{"absent runs again", ops.Absent, ops.RetryNever, ops.OpDone, ops.StepDone, 1},
		{"different is a conflict", ops.Different, ops.RetryIdempotent, ops.OpConflict, ops.StepConflict, 0},
		{"unknown and never stops", ops.Unknown, ops.RetryNever, ops.OpStopped, ops.StepIntended, 0},
		{"unknown and idempotent runs again", ops.Unknown, ops.RetryIdempotent, ops.OpDone, ops.StepDone, 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fx := &scripted{verdict: c.verdict}
			e, _ := openEngine(t, ops.Options{Effects: map[string]ops.Effect{"fx": fx}})
			op := intendedOp(t, e, oneStep(c.retry))
			if err := e.Recover(context.Background()); err != nil {
				t.Fatal(err)
			}
			got, err := e.Get(op.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got.State != c.wantOp || got.Steps[0].State != c.wantStep || fx.applied != c.applied {
				t.Fatalf("got op %s step %s applied %d: %+v", got.State, got.Steps[0].State, fx.applied, got)
			}
			if c.wantOp == ops.OpStopped && !strings.Contains(got.Reason, "resolve") {
				t.Fatalf("no resume line in %q", got.Reason)
			}
		})
	}
}

// Running gives the operations that go on by themselves, with their steps.
func TestRunningListsWhatGoesOnByItself(t *testing.T) {
	e, db := openEngine(t, ops.Options{Effects: map[string]ops.Effect{"fx": &scripted{}}})
	var want []string
	for _, state := range []ops.OpState{ops.OpRunning, ops.OpRunning, ops.OpStopped, ops.OpConflict, ops.OpDone, ops.OpFailed, ops.OpStale} {
		s := oneStep(ops.RetryNever)
		s.Locks = nil
		op, err := e.Submit(context.Background(), s)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec("UPDATE operations SET state = ? WHERE id = ?", string(state), op.ID); err != nil {
			t.Fatal(err)
		}
		if state == ops.OpRunning {
			want = append(want, op.ID)
		}
	}
	list, err := e.Running()
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, op := range list {
		if len(op.Steps) != 1 {
			t.Errorf("without its step: %+v", op)
		}
		got = append(got, op.ID)
	}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("%v, not %v", got, want)
	}
}

func TestResolveAfterStop(t *testing.T) {
	for _, c := range []struct {
		d       ops.Decision
		applied int
	}{{ops.ResolveDone, 0}, {ops.ResolveRerun, 1}} {
		fx := &scripted{verdict: ops.Unknown}
		e, _ := openEngine(t, ops.Options{Effects: map[string]ops.Effect{"fx": fx}})
		ctx := context.Background()
		op := intendedOp(t, e, oneStep(ops.RetryNever))
		if err := e.Recover(ctx); err != nil {
			t.Fatal(err)
		}
		if err := e.Resolve(op.ID, 0, c.d); err != nil {
			t.Fatal(err)
		}
		got, err := e.Drive(ctx, op.ID)
		if err != nil || got.State != ops.OpDone || fx.applied != c.applied {
			t.Fatalf("%v: %+v applied %d err %v", c.d, got, fx.applied, err)
		}
	}
}

func TestResolveRefusesARunningOperation(t *testing.T) {
	e, _ := openEngine(t, ops.Options{Effects: map[string]ops.Effect{"fx": &scripted{}}})
	op, err := e.Submit(context.Background(), oneStep(ops.RetryNever))
	if err != nil {
		t.Fatal(err)
	}
	if err := e.Resolve(op.ID, 0, ops.ResolveDone); err == nil {
		t.Fatal("a running operation was resolved")
	}
}

func TestLocksSerializeAndReleaseOnFinish(t *testing.T) {
	e, _ := openEngine(t, ops.Options{Effects: map[string]ops.Effect{"fx": &scripted{}}})
	ctx := context.Background()
	a, err := e.Submit(ctx, oneStep(ops.RetryNever))
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.Submit(ctx, oneStep(ops.RetryNever))
	var le *ops.LockedError
	if !errors.As(err, &le) || le.Holder != a.ID || le.Lock != ops.TaskLock("t1") {
		t.Fatalf("second submit: %v", err)
	}
	other := oneStep(ops.RetryNever)
	other.Locks = []string{ops.RefLock("repo", "refs/heads/main")}
	if _, err := e.Submit(ctx, other); err != nil {
		t.Fatalf("a different lock must not wait: %v", err)
	}
	if _, err := e.Drive(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Submit(ctx, oneStep(ops.RetryNever)); err != nil {
		t.Fatalf("after finish: %v", err)
	}
}

func TestSubmitWaitingGetsTheLockOnceFree(t *testing.T) {
	e, _ := openEngine(t, ops.Options{Effects: map[string]ops.Effect{"fx": &scripted{}}})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	a, err := e.Submit(ctx, oneStep(ops.RetryNever))
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := e.SubmitWaiting(ctx, oneStep(ops.RetryNever)); done <- err }()
	time.Sleep(30 * time.Millisecond)
	if _, err := e.Drive(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestIdempotencyKey(t *testing.T) {
	e, _ := openEngine(t, ops.Options{Effects: map[string]ops.Effect{"fx": &scripted{}}})
	ctx := context.Background()
	s := oneStep(ops.RetryNever)
	s.Key = "same"
	a, err := e.Submit(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	b, err := e.Submit(ctx, s)
	if err != nil || a.ID != b.ID {
		t.Fatalf("repeat: %v %v", b, err)
	}
	s.Plan = "another plan"
	if _, err := e.Submit(ctx, s); !errors.Is(err, ops.ErrKeyReused) {
		t.Fatalf("different work under one key: %v", err)
	}
}

func TestPreconditionChangedForcesANewPlan(t *testing.T) {
	head := "abc"
	check := func(context.Context, string) (string, error) { return head, nil }
	fx := &scripted{}
	e, _ := openEngine(t, ops.Options{Effects: map[string]ops.Effect{"fx": fx}, Checks: map[string]ops.Check{"head": check}})
	ctx := context.Background()
	s := oneStep(ops.RetryNever)
	s.Preconditions = []ops.Precondition{{Name: "head:main", Want: "abc"}}
	op, err := e.Submit(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	head = "def"
	got, err := e.Drive(ctx, op.ID)
	if !errors.Is(err, ops.ErrPrecondition) || fx.applied != 0 {
		t.Fatalf("drive: %v, applied %d", err, fx.applied)
	}
	if got.State != ops.OpStale {
		t.Fatalf("state %s", got.State)
	}
	if held, _ := e.HeldLocks(); len(held) != 0 {
		t.Fatalf("a stale plan keeps locks: %v", held)
	}
	if _, err := e.Submit(ctx, s); !errors.Is(err, ops.ErrPrecondition) {
		t.Fatalf("submit on a changed head: %v", err)
	}
}

func TestApplyFailureUsesTheProbe(t *testing.T) {
	boom := errors.New("boom")
	for _, c := range []struct {
		verdict ops.Verdict
		want    ops.OpState
	}{{ops.Matches, ops.OpDone}, {ops.Absent, ops.OpFailed}, {ops.Different, ops.OpConflict}} {
		fx := &scripted{verdict: c.verdict, applyEr: boom}
		e, _ := openEngine(t, ops.Options{Effects: map[string]ops.Effect{"fx": fx}})
		ctx := context.Background()
		op, err := e.Submit(ctx, oneStep(ops.RetryNever))
		if err != nil {
			t.Fatal(err)
		}
		got, _ := e.Drive(ctx, op.ID)
		if got == nil || got.State != c.want {
			t.Fatalf("verdict %v: %+v", c.verdict, got)
		}
		if held, _ := e.HeldLocks(); (c.want == ops.OpConflict) != (len(held) == 1) {
			t.Fatalf("verdict %v locks %v", c.verdict, held)
		}
	}
}

func TestApplyFailureWithAnUnknownOutcomeStaysRecoverable(t *testing.T) {
	fx := &scripted{verdict: ops.Unknown, applyEr: errors.New("boom")}
	e, _ := openEngine(t, ops.Options{Effects: map[string]ops.Effect{"fx": fx}})
	ctx := context.Background()
	s := oneStep(ops.RetryIdempotent)
	s.Steps[0].Events = []ops.Event{{Topic: "a", Payload: "1"}}
	op, err := e.Submit(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := e.Drive(ctx, op.ID)
	if got == nil || got.State != ops.OpStopped || got.Steps[0].State != ops.StepIntended {
		t.Fatalf("%+v", got)
	}
	if held, _ := e.HeldLocks(); len(held) != 1 {
		t.Fatalf("locks %v", held)
	}
	if err := e.Resolve(op.ID, 0, ops.ResolveDone); err != nil {
		t.Fatal(err)
	}
	if n, _ := e.Undelivered(); n != 1 {
		t.Fatalf("events queued: %d", n)
	}
}

func TestStoppedPendingStepCanBeResolved(t *testing.T) {
	for _, c := range []struct {
		d       ops.Decision
		applied int
	}{{ops.ResolveDone, 0}, {ops.ResolveRerun, 1}} {
		fx := &scripted{}
		e, _ := openEngine(t, ops.Options{Effects: map[string]ops.Effect{"fx": fx}})
		ctx := context.Background()
		s := oneStep(ops.RetryNever)
		s.Steps = append(s.Steps, ops.StepSpec{Name: "s2", Effect: "fx", Key: "agent-b", Spec: "{}"})
		op, err := e.Submit(ctx, s)
		if err != nil {
			t.Fatal(err)
		}
		lacking := ops.NewEngine(ops.EngineConnForTest(e), ops.Options{})
		if got, _ := lacking.Drive(ctx, op.ID); got == nil || got.State != ops.OpStopped || got.Steps[0].State != ops.StepPending {
			t.Fatalf("%+v", got)
		}
		if err := e.Resolve(op.ID, 1, c.d); err == nil {
			t.Fatal("a later step was resolved before the stopped one")
		}
		if err := e.Resolve(op.ID, 0, c.d); err != nil {
			t.Fatal(err)
		}
		got, err := e.Drive(ctx, op.ID)
		if err != nil || got.State != ops.OpDone || fx.applied != c.applied+1 {
			t.Fatalf("%+v applied %d err %v", got, fx.applied, err)
		}
	}
}

// blockingSink counts how many deliveries overlap.
type blockingSink struct {
	mu       sync.Mutex
	now, max int
	keys     []string
}

func (b *blockingSink) Deliver(_ context.Context, ev ops.OutboxEvent) error {
	b.mu.Lock()
	b.now++
	b.max = max(b.max, b.now)
	b.keys = append(b.keys, ev.Key)
	b.mu.Unlock()
	time.Sleep(5 * time.Millisecond)
	b.mu.Lock()
	b.now--
	b.mu.Unlock()
	return nil
}

func TestOutboxPassesDoNotOverlap(t *testing.T) {
	e, _ := openEngine(t, ops.Options{Effects: map[string]ops.Effect{"fx": &scripted{}}})
	ctx := context.Background()
	s := oneStep(ops.RetryNever)
	s.Steps[0].Events = []ops.Event{{Topic: "a", Payload: "1"}, {Topic: "b", Payload: "2"}, {Topic: "c", Payload: "3"}}
	op, err := e.Submit(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Drive(ctx, op.ID); err != nil {
		t.Fatal(err)
	}
	sink := &blockingSink{}
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := e.DeliverOutbox(ctx, sink); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if sink.max != 1 || len(sink.keys) != 3 {
		t.Fatalf("overlap %d, delivered %v", sink.max, sink.keys)
	}
}

func TestStepWithoutARegisteredEffectStops(t *testing.T) {
	e, _ := openEngine(t, ops.Options{Effects: map[string]ops.Effect{"fx": &scripted{}}})
	ctx := context.Background()
	op := intendedOp(t, e, oneStep(ops.RetryIdempotent))
	e2 := ops.NewEngine(ops.EngineConnForTest(e), ops.Options{})
	if err := e2.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	got, _ := e2.Get(op.ID)
	if got.State != ops.OpStopped {
		t.Fatalf("state %s", got.State)
	}
}

func TestOutboxOncePerStepAndKeptOnSinkFailure(t *testing.T) {
	e, _ := openEngine(t, ops.Options{Effects: map[string]ops.Effect{"fx": &scripted{}}})
	ctx := context.Background()
	s := oneStep(ops.RetryNever)
	s.Steps[0].Events = []ops.Event{{Topic: "a", Payload: "1"}, {Topic: "b", Payload: "2"}}
	op, err := e.Submit(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := e.Undelivered(); n != 0 {
		t.Fatalf("events before the effect: %d", n)
	}
	if _, err := e.Drive(ctx, op.ID); err != nil {
		t.Fatal(err)
	}
	sink := &memSink{fail: true}
	if err := e.DeliverOutbox(ctx, sink); err == nil {
		t.Fatal("sink failure hidden")
	}
	if n, _ := e.Undelivered(); n != 2 {
		t.Fatalf("undelivered %d", n)
	}
	sink.fail = false
	if err := e.DeliverOutbox(ctx, sink); err != nil {
		t.Fatal(err)
	}
	if len(sink.keys) != 2 || sink.keys[0] == sink.keys[1] {
		t.Fatalf("keys %v", sink.keys)
	}
	if err := e.DeliverOutbox(ctx, sink); err != nil || len(sink.keys) != 2 {
		t.Fatalf("redelivered: %v %v", sink.keys, err)
	}
}

type memSink struct {
	fail bool
	keys []string
}

func (m *memSink) Deliver(_ context.Context, ev ops.OutboxEvent) error {
	if m.fail {
		return errors.New("sink down")
	}
	m.keys = append(m.keys, ev.Key)
	return nil
}

func TestSubmitValidates(t *testing.T) {
	e, _ := openEngine(t, ops.Options{Effects: map[string]ops.Effect{"fx": &scripted{}}})
	ctx := context.Background()
	bad := []func(*ops.Spec){
		func(s *ops.Spec) { s.Kind = "" },
		func(s *ops.Spec) { s.Steps = nil },
		func(s *ops.Spec) { s.Steps[0].Key = "" },
		func(s *ops.Spec) { s.Steps[0].Effect = "nope" },
		func(s *ops.Spec) { s.Steps[0].Retry = "sometimes" },
		func(s *ops.Spec) { s.Steps = append(s.Steps, s.Steps[0]) },
		func(s *ops.Spec) { s.Preconditions = []ops.Precondition{{Name: "unknown:x", Want: "y"}} },
	}
	for i, f := range bad {
		s := oneStep(ops.RetryNever)
		f(&s)
		if _, err := e.Submit(ctx, s); err == nil {
			t.Fatalf("case %d accepted", i)
		}
	}
	s := oneStep("")
	op, err := e.Submit(ctx, s)
	if err != nil || op.Steps[0].Retry != ops.RetryNever {
		t.Fatalf("default retry: %+v %v", op, err)
	}
}

func TestDriveOfAFinishedOperationDoesNothing(t *testing.T) {
	fx := &scripted{}
	e, _ := openEngine(t, ops.Options{Effects: map[string]ops.Effect{"fx": fx}})
	ctx := context.Background()
	op, _ := e.Submit(ctx, oneStep(ops.RetryNever))
	if _, err := e.Drive(ctx, op.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Drive(ctx, op.ID); err != nil || fx.applied != 1 {
		t.Fatalf("applied %d err %v", fx.applied, err)
	}
	if _, err := e.Get("missing"); !errors.Is(err, ops.ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
}

func TestDriveLeavesAnIntendedStepForReconcile(t *testing.T) {
	fx := &scripted{}
	e, _ := openEngine(t, ops.Options{Effects: map[string]ops.Effect{"fx": fx}})
	op := intendedOp(t, e, oneStep(ops.RetryNever))
	if _, err := e.Drive(context.Background(), op.ID); !errors.Is(err, ops.ErrNeedsReconcile) || fx.applied != 0 {
		t.Fatalf("drive on an intended step: %v applied %d", err, fx.applied)
	}
}

func TestCancelledContextStopsBetweenSteps(t *testing.T) {
	fx := &scripted{}
	e, _ := openEngine(t, ops.Options{Effects: map[string]ops.Effect{"fx": fx}})
	ctx, cancel := context.WithCancel(context.Background())
	op, _ := e.Submit(ctx, oneStep(ops.RetryNever))
	cancel()
	if _, err := e.Drive(ctx, op.ID); !errors.Is(err, context.Canceled) || fx.applied != 0 {
		t.Fatalf("%v applied %d", err, fx.applied)
	}
}

// cutOff is an effect whose caller ends during Apply. Its probe can tell what
// was left behind only while its own context lasts.
type cutOff struct {
	end     context.CancelFunc
	verdict ops.Verdict
	applied int
}

func (c *cutOff) Apply(ctx context.Context, _ ops.Step) error {
	c.applied++
	c.end()
	return ctx.Err()
}

func (c *cutOff) Probe(ctx context.Context, _ ops.Step) (ops.Verdict, string, error) {
	return c.verdict, "", ctx.Err()
}

func TestAStepThatItsCallersEndCutsOffIsStillProbed(t *testing.T) {
	for verdict, want := range map[ops.Verdict]struct {
		op   ops.OpState
		step ops.StepState
	}{
		ops.Matches: {ops.OpRunning, ops.StepDone},
		ops.Absent:  {ops.OpFailed, ops.StepPending},
	} {
		t.Run(verdict.String(), func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			fx, next := &cutOff{end: cancel, verdict: verdict}, &scripted{}
			e, _ := openEngine(t, ops.Options{Effects: map[string]ops.Effect{"fx": fx, "next": next}})
			spec := oneStep(ops.RetryNever)
			spec.Steps = append(spec.Steps, ops.StepSpec{Name: "n", Effect: "next", Key: "agent-b", Spec: "{}", Retry: ops.RetryNever})
			op, err := e.Submit(ctx, spec)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = e.Drive(ctx, op.ID)
			got, err := e.Get(op.ID)
			if err != nil || got.State != want.op || got.Steps[0].State != want.step || next.applied != 0 {
				t.Fatalf("%v: %s, step %s, %q, next applied %d", err, got.State, got.Steps[0].State, got.Reason, next.applied)
			}
			if err := e.Recover(t.Context()); err != nil {
				t.Fatal(err)
			}
			if got, err = e.Get(op.ID); err != nil || verdict == ops.Matches && (got.State != ops.OpDone || next.applied != 1) || fx.applied != 1 {
				t.Errorf("%v: %s, applied %d and %d", err, got.State, fx.applied, next.applied)
			}
		})
	}
}

// ended is an effect that fails once, and whose context ends at a point that the
// test chooses. After that it succeeds.
type ended struct {
	inApply, inProbe func()
	failure          func(context.Context) error
	verdict          ops.Verdict
	applied          int
}

func (e *ended) Apply(ctx context.Context, _ ops.Step) error {
	if e.applied++; e.applied > 1 {
		return nil
	}
	if e.inApply != nil {
		e.inApply()
	}
	return e.failure(ctx)
}

func (e *ended) Probe(context.Context, ops.Step) (ops.Verdict, string, error) {
	if e.applied == 1 && e.inProbe != nil {
		e.inProbe()
	}
	return e.verdict, "", nil
}

// What a planned stop of the daemon leaves of the step it cuts off. Only one that
// merely waits, and whose wait has brought nothing yet, is left to the next start.
func TestAPlannedStopLeavesOnlyAWaitToTheNextStart(t *testing.T) {
	cut := func(ctx context.Context) error { return ctx.Err() }
	own := func(context.Context) error { return errors.New("no space left") }
	late := func(context.Context) error { return fmt.Errorf("the step: %w", context.DeadlineExceeded) }
	for name, c := range map[string]struct {
		waits, caller, inProbe bool
		failure                func(context.Context) error
		verdict                ops.Verdict
		op                     ops.OpState
		step                   ops.StepState
		goesOn                 bool
	}{
		"a wait":                                    {waits: true, failure: cut, verdict: ops.Absent, op: ops.OpRunning, step: ops.StepIntended, goesOn: true},
		"a wait that has its answer":                {waits: true, failure: cut, verdict: ops.Matches, op: ops.OpDone, step: ops.StepDone},
		"a wait with another answer":                {waits: true, failure: cut, verdict: ops.Different, op: ops.OpConflict, step: ops.StepConflict},
		"a wait that nobody can tell about":         {waits: true, failure: cut, verdict: ops.Unknown, op: ops.OpStopped, step: ops.StepIntended},
		"a wait whose caller leaves":                {waits: true, caller: true, failure: cut, verdict: ops.Absent, op: ops.OpFailed, step: ops.StepPending},
		"a wait that fails by itself":               {waits: true, failure: own, verdict: ops.Absent, op: ops.OpFailed, step: ops.StepPending},
		"a wait at the end of its own time":         {waits: true, failure: late, verdict: ops.Absent, op: ops.OpFailed, step: ops.StepPending},
		"a wait that failed, a stop at its probe":   {waits: true, inProbe: true, failure: own, verdict: ops.Absent, op: ops.OpFailed, step: ops.StepPending},
		"a cancelled wait, and a stop at its probe": {waits: true, inProbe: true, failure: func(context.Context) error { return context.Canceled }, verdict: ops.Absent, op: ops.OpFailed, step: ops.StepPending},
		"a step that sends":                         {failure: cut, verdict: ops.Absent, op: ops.OpFailed, step: ops.StepPending},
		"a step that may have sent":                 {failure: cut, verdict: ops.Unknown, op: ops.OpStopped, step: ops.StepIntended},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, end := context.WithCancelCause(t.Context())
			defer end(nil)
			stop := func() { end(ops.ErrShutdown) }
			if c.caller {
				stop = func() { end(nil) }
			}
			fx := &ended{failure: c.failure, verdict: c.verdict, inApply: stop}
			if c.inProbe {
				fx.inApply, fx.inProbe = nil, stop
			}
			var effect ops.Effect = fx
			if c.waits {
				effect = ops.OnlyWaits(fx)
			}
			e, _ := openEngine(t, ops.Options{Effects: map[string]ops.Effect{"fx": effect}})
			spec := oneStep(ops.RetryNever)
			spec.Steps[0].Events = []ops.Event{{Topic: "t", Payload: "{}"}}
			op, err := e.Submit(ctx, spec)
			if err != nil {
				t.Fatal(err)
			}
			_, err = e.Drive(ctx, op.ID)
			if c.goesOn && !errors.Is(err, context.Canceled) {
				t.Errorf("the driver ends as one that was cancelled: %v", err)
			}
			got, err := e.Get(op.ID)
			if err != nil || got.State != c.op || got.Steps[0].State != c.step {
				t.Fatalf("%v: %s, step %s, %q", err, got.State, got.Steps[0].State, got.Reason)
			}
			if held, err := e.HeldLocks(); err != nil || (len(held) == 0) != (c.op == ops.OpFailed || c.op == ops.OpDone) {
				t.Errorf("locks: %v %v", held, err)
			}

			// The next start.
			if err := e.Recover(t.Context()); err != nil {
				t.Fatal(err)
			}
			got, err = e.Get(op.ID)
			if applied := map[bool]int{false: 1, true: 2}[c.goesOn]; err != nil || fx.applied != applied || c.goesOn && got.State != ops.OpDone {
				t.Errorf("%v: %s, applied %d times, not %d", err, got.State, fx.applied, applied)
			}
			if n, err := e.Undelivered(); err != nil || (n == 1) != (got.State == ops.OpDone) {
				t.Errorf("%d events: %v", n, err)
			}
		})
	}
}

// A stop ends the whole pass: what comes behind the operation it cuts off is not
// begun, and a check that the stop cuts off is no answer.
func TestAPlannedStopEndsTheRecoveryPass(t *testing.T) {
	ctx, end := context.WithCancelCause(t.Context())
	defer end(nil)
	fx := &ended{failure: func(ctx context.Context) error { return ctx.Err() }, verdict: ops.Absent, inApply: func() { end(ops.ErrShutdown) }}
	checked, found := 0, "as planned"
	e, _ := openEngine(t, ops.Options{Effects: map[string]ops.Effect{"fx": ops.OnlyWaits(fx)}, Checks: map[string]ops.Check{"c": func(context.Context, string) (string, error) {
		checked++
		return found, nil
	}}})
	var ids []string
	for i := range 2 {
		spec := oneStep(ops.RetryNever)
		spec.Locks = nil
		if i == 1 {
			spec.Preconditions = []ops.Precondition{{Name: "c:x", Want: "as planned"}}
		}
		op, err := e.Submit(ctx, spec)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, op.ID)
		time.Sleep(2 * time.Millisecond) // The pass goes by the ids, and they by the time.
	}
	checked, found = 0, "changed"
	if err := e.Recover(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	for _, id := range ids {
		if op, err := e.Get(id); err != nil || op.State != ops.OpRunning {
			t.Errorf("%v %+v", err, op)
		}
	}
	if checked != 0 || fx.applied != 1 {
		t.Errorf("checked %d times, applied %d times", checked, fx.applied)
	}
}

func TestTheProbeOfACutOffStepHasADeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		own, release := ops.OutlastForTest(ctx, 5*time.Second)
		defer release()
		time.Sleep(time.Hour)
		if own.Err() != nil {
			t.Fatal("it ended before its caller")
		}
		cancel()
		time.Sleep(4 * time.Second)
		if own.Err() != nil {
			t.Error("it ended with its caller")
		}
		time.Sleep(2 * time.Second)
		if own.Err() == nil {
			t.Error("it has no end")
		}
	})
}

func TestSchemaFileMatchesTheShippedMigration(t *testing.T) {
	a, err := os.ReadFile("schema.sql")
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile("../daemon/store/schema/account/0002_operations.sql")
	if err != nil {
		t.Fatal(err)
	}
	if string(a) != string(b) {
		t.Fatal("internal/ops/schema.sql and the account migration differ")
	}
}
