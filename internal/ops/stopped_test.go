package ops_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/ops"
)

// soon is a context for work that must not wait. A wait without an end then
// fails its test instead of holding it.
func soon(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// holding is an operation on the locks: a step that ends well, and one that
// ends as fx says.
func holding(locks ...string) ops.Spec {
	return ops.Spec{Kind: "k", Plan: "p", Locks: locks, Steps: []ops.StepSpec{
		{Name: "first", Effect: "ok", Key: "first", Spec: "{}"}, {Name: "second", Effect: "fx", Key: "second", Spec: "{}"}}}
}

// parking are effects whose second step needs a person: with Different the
// operation is in conflict, with Unknown it is stopped.
func parking(verdict ops.Verdict) map[string]ops.Effect {
	return map[string]ops.Effect{"ok": &scripted{}, "fx": &scripted{verdict: verdict, applyEr: errors.New("boom")}}
}

func submit(t *testing.T, e *ops.Engine, s ops.Spec) *ops.Operation {
	t.Helper()
	op, err := e.Submit(soon(t), s)
	if err != nil {
		t.Fatal(err)
	}
	return op
}

func drive(t *testing.T, e *ops.Engine, id string, want ops.OpState) {
	t.Helper()
	if op, err := e.Drive(soon(t), id); err != nil || op.State != want {
		t.Fatalf("%+v, %v, want it %s", op, err, want)
	}
}

// wantWayOut checks that a text names the commands that show the operation and
// resolve its step, each as one that a shell runs as it is.
func wantWayOut(t *testing.T, text, id, step string) {
	t.Helper()
	for _, command := range []string{
		"herdsman daemon ops show " + id,
		"herdsman daemon ops resolve " + id + " " + step + " done",
		"herdsman daemon ops resolve " + id + " " + step + " rerun",
	} {
		if !strings.Contains(text, command) {
			t.Errorf("%q does not name %q", text, command)
		}
	}
	if strings.Contains(text, "|") {
		t.Errorf("a shell would make a pipe of %q", text)
	}
}

func wantLocked(t *testing.T, err error, lock, holder string) {
	t.Helper()
	var locked *ops.LockedError
	if !errors.As(err, &locked) || locked.Lock != lock || locked.Holder != holder {
		t.Fatalf("err = %v, want the lock %s of %s", err, lock, holder)
	}
}

// --- a holder that only a person can end ---

func TestNobodyWaitsForAnOperationThatNeedsAPerson(t *testing.T) {
	for _, lock := range []string{ops.TaskLock("t1"), ops.SnapshotLock("s1"), ops.AccountLock} {
		for state, verdict := range map[ops.OpState]ops.Verdict{ops.OpStopped: ops.Unknown, ops.OpConflict: ops.Different} {
			t.Run(lock+" "+string(state), func(t *testing.T) {
				e, _ := openEngine(t, ops.Options{Effects: parking(verdict)})
				holder := submit(t, e, holding(lock))
				drive(t, e, holder.ID, state)

				_, err := e.SubmitWaiting(soon(t), holding(lock))
				wantLocked(t, err, lock, holder.ID)
				wantWayOut(t, err.Error(), holder.ID, "1")
				if !strings.Contains(err.Error(), string(state)) {
					t.Errorf("%q does not say that it is %s", err, state)
				}
				_, direct := e.Submit(soon(t), holding(lock))
				if direct == nil || direct.Error() != err.Error() {
					t.Errorf("a submit that does not wait says %v, one that does %v", direct, err)
				}
			})
		}
	}
}

func TestTheFirstStepOfAStoppedOperationIsStepZero(t *testing.T) {
	e, _ := openEngine(t, ops.Options{Effects: parking(ops.Unknown)})
	spec := holding(ops.TaskLock("t1"))
	spec.Steps = spec.Steps[1:]
	holder := submit(t, e, spec)
	drive(t, e, holder.ID, ops.OpStopped)
	_, err := e.SubmitWaiting(soon(t), spec)
	wantLocked(t, err, ops.TaskLock("t1"), holder.ID)
	wantWayOut(t, err.Error(), holder.ID, "0")
	got, err := e.Get(holder.ID)
	if err != nil {
		t.Fatal(err)
	}
	wantWayOut(t, got.Reason, holder.ID, "0")
}

// The holder runs when the wait begins, and needs a person before it ends. Once
// it is resolved the same call goes through.
func TestAWaitEndsWhenItsHolderComesToNeedAPerson(t *testing.T) {
	e, _ := openEngine(t, ops.Options{Effects: parking(ops.Different)})
	holder := submit(t, e, holding(ops.TaskLock("t1")))
	waited := make(chan error, 1)
	go func() { _, err := e.SubmitWaiting(soon(t), holding(ops.TaskLock("t1"))); waited <- err }()
	select {
	case err := <-waited:
		t.Fatalf("it did not wait for a running operation: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	drive(t, e, holder.ID, ops.OpConflict)
	err := <-waited
	wantLocked(t, err, ops.TaskLock("t1"), holder.ID)
	wantWayOut(t, err.Error(), holder.ID, "1")

	if err := e.Resolve(holder.ID, 1, ops.ResolveDone); err != nil {
		t.Fatal(err)
	}
	drive(t, e, holder.ID, ops.OpDone)
	if _, err := e.SubmitWaiting(soon(t), holding(ops.TaskLock("t1"))); err != nil {
		t.Fatalf("after the operation was resolved: %v", err)
	}
}

// An export that waits is no operation yet, so nobody can resolve it, and it
// ends by itself.
func TestAWaitGoesOnWhileAnExportWaits(t *testing.T) {
	r := newRig(t, rigOptions{extra: map[string]ops.Effect{"ok": &scripted{}, "fx": &scripted{}}})
	running := submit(t, r.eng, holding(ops.TaskLock("t1")))
	exported, waited := make(chan error, 1), make(chan error, 1)
	go func() {
		_, err := r.rec.Export(soon(t), filepath.Join(t.TempDir(), "export"))
		exported <- err
	}()
	other := holding(ops.TaskLock("t2"))
	for { // Until the export holds back an operation that no other has the lock of.
		probe := holding(ops.TaskLock("probe"))
		op, err := r.eng.Submit(soon(t), probe)
		if err != nil {
			wantWaitingExport(t, err)
			break
		}
		drive(t, r.eng, op.ID, ops.OpDone)
	}
	go func() { _, err := r.eng.SubmitWaiting(soon(t), other); waited <- err }()
	select {
	case err := <-waited:
		t.Fatalf("it did not wait for the export: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	drive(t, r.eng, running.ID, ops.OpDone)
	if err := errors.Join(<-exported, <-waited); err != nil {
		t.Fatal(err)
	}
}

func wantWaitingExport(t *testing.T, err error) {
	t.Helper()
	if !strings.Contains(err.Error(), "an export is waiting") || strings.Contains(err.Error(), "resolve") {
		t.Fatalf("err = %v, want a waiting export and nothing to resolve", err)
	}
}

// An export names a running operation that it waits for. That one never had the
// lock of the account, so when it needs a person the export goes on without it.
func TestAnExportGoesOnWhenTheOperationItWaitedForStops(t *testing.T) {
	r := newRig(t, rigOptions{extra: parking(ops.Unknown)})
	for range 25 { // The state must be the one of the look that named it.
		running := submit(t, r.eng, holding())
		waited := make(chan error, 1)
		go func() {
			op, err := r.eng.SubmitWaiting(soon(t), ops.Spec{Kind: "k", Plan: "p", Locks: []string{ops.AccountLock}, Steps: []ops.StepSpec{{Name: "s", Effect: "ok", Key: "s", Spec: "{}"}}})
			if err == nil {
				_, err = r.eng.Drive(soon(t), op.ID)
			}
			waited <- err
		}()
		time.Sleep(3 * time.Millisecond)
		drive(t, r.eng, running.ID, ops.OpStopped)
		if err := <-waited; err != nil {
			t.Fatal(err)
		}
	}
	running := submit(t, r.eng, holding())
	exported := make(chan error, 1)
	go func() {
		_, err := r.rec.Export(soon(t), filepath.Join(t.TempDir(), "export"))
		exported <- err
	}()
	time.Sleep(50 * time.Millisecond)
	drive(t, r.eng, running.ID, ops.OpStopped)
	if err := <-exported; err != nil {
		t.Fatal(err)
	}
}

// parkedExport is an export in conflict: something came to its destination.
func parkedExport(t *testing.T) (*rig, string) {
	t.Helper()
	dest, armed := filepath.Join(t.TempDir(), "export"), true
	r := newRig(t, rigOptions{extra: map[string]ops.Effect{"ok": &scripted{}, "fx": &scripted{}}, fault: func(p string) {
		if p == "export:barrier" && armed {
			armed = false
			write(t, filepath.Join(dest, "occupant.txt"), "keep")
		}
	}})
	_, err := r.rec.Export(soon(t), dest)
	var opErr *ops.OperationError
	if !errors.As(err, &opErr) || opErr.Op.State != ops.OpConflict {
		t.Fatalf("err = %v", err)
	}
	return r, opErr.Op.ID
}

func TestNobodyWaitsForAnExportInConflict(t *testing.T) {
	r, id := parkedExport(t)
	second := filepath.Join(t.TempDir(), "second")
	for name, call := range map[string]func() error{
		"an operation": func() error { _, err := r.eng.SubmitWaiting(soon(t), holding(ops.TaskLock("t1"))); return err },
		"an export":    func() error { _, err := r.rec.Export(soon(t), second); return err },
		"a call that waits for exports": func() error {
			_, err := r.eng.Submit(soon(t), holding(ops.TaskLock("t1")))
			return r.eng.AwaitExport(soon(t), err)
		},
	} {
		err := call()
		wantLocked(t, err, ops.AccountLock, id)
		wantWayOut(t, err.Error(), id, "0")
		if t.Failed() {
			t.Fatal(name)
		}
	}
	if _, err := os.Lstat(second); !os.IsNotExist(err) {
		t.Errorf("the second export wrote: %v", err)
	}
}

// The sweep waits for no operation but an export, and says who has the snapshot.
func TestASweepNamesTheWayOutOfAStoppedOperation(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	r := newRig(t, rigOptions{retention: ops.Retention{Undo: time.Hour}, now: func() time.Time { return now }, extra: parking(ops.Unknown)})
	_, tree := dirtyWorktree(t)
	id := snapshotOf(t, r, "t1", tree)
	holder := submit(t, r.eng, holding(ops.SnapshotLock(id)))
	drive(t, r.eng, holder.ID, ops.OpStopped)
	now = now.Add(3 * time.Hour)
	pruned, err := r.rec.Sweep(soon(t))
	if len(pruned) != 0 {
		t.Fatalf("pruned %v", pruned)
	}
	wantLocked(t, err, ops.SnapshotLock(id), holder.ID)
	wantWayOut(t, err.Error(), holder.ID, "1")
}

// A version before this one wrote a command that does not exist, and a pipe.
func TestAnOldReasonGetsTheRightCommands(t *testing.T) {
	e, db := openEngine(t, ops.Options{Effects: parking(ops.Unknown)})
	holder := submit(t, e, holding())
	drive(t, e, holder.ID, ops.OpStopped)
	written, err := e.Get(holder.ID)
	if err != nil {
		t.Fatal(err)
	}
	wantWayOut(t, written.Reason, holder.ID, "1")
	if n := strings.Count(written.Reason, "ops show"); n != 1 {
		t.Errorf("%q has the commands %d times", written.Reason, n)
	}
	old := "step 1 failed (boom) and its effect cannot be told; check it, then resolve with: ops resolve " + holder.ID + " 1 done|rerun"
	if _, err := db.Exec("UPDATE operations SET reason = ? WHERE id = ?", old, holder.ID); err != nil {
		t.Fatal(err)
	}
	got, err := e.Get(holder.ID)
	if err != nil {
		t.Fatal(err)
	}
	added, kept := strings.CutPrefix(got.Reason, old)
	if !kept {
		t.Fatalf("the reason became %q", got.Reason)
	}
	wantWayOut(t, added, holder.ID, "1")
}

// The number of a step is the stored one, and not its place among the steps.
func TestTheSuggestedStepResolvesInAListWithGaps(t *testing.T) {
	for name, c := range map[string]struct {
		decision ops.Decision
		want     ops.OpState
	}{"done": {ops.ResolveDone, ops.OpDone}, "rerun": {ops.ResolveRerun, ops.OpStopped}} {
		t.Run(name, func(t *testing.T) {
			e, db := openEngine(t, ops.Options{Effects: parking(ops.Unknown)})
			id := submit(t, e, holding()).ID
			for _, statement := range []string{
				"UPDATE operation_steps SET ordinal = 7 WHERE op_id = ? AND ordinal = 1",
				"UPDATE operation_steps SET ordinal = 4 WHERE op_id = ? AND ordinal = 0",
			} {
				if _, err := db.Exec(statement, id); err != nil {
					t.Fatal(err)
				}
			}
			drive(t, e, id, ops.OpStopped)
			if _, err := db.Exec("UPDATE operations SET reason = ? WHERE id = ?", "resolve with: ops resolve "+id, id); err != nil {
				t.Fatal(err)
			}
			op, err := e.Get(id)
			if err != nil {
				t.Fatal(err)
			}
			wantWayOut(t, op.Reason, id, "7")
			for step, problem := range map[int]string{-1: "has no step -1", 1: "has no step 1", 4: "step 4 of " + id + " is done", 8: "has no step 8"} {
				for name, try := range map[string]func() error{
					"check":   func() error { return e.CheckResolve(id, step) },
					"resolve": func() error { return e.Resolve(id, step, c.decision) },
				} {
					if err := try(); err == nil || !strings.Contains(err.Error(), problem) {
						t.Errorf("%s %d: %v, want %q", name, step, err, problem)
					}
				}
			}
			if err := e.CheckResolve(id, 7); err != nil {
				t.Fatal(err)
			}
			if err := e.Resolve(id, 7, c.decision); err != nil {
				t.Fatal(err)
			}
			drive(t, e, id, c.want)
		})
	}
}

// An earlier step that is open comes first, by its place in the list.
func TestAnEarlierOpenStepComesFirstInAListWithGaps(t *testing.T) {
	e, db := openEngine(t, ops.Options{Effects: parking(ops.Unknown)})
	id := submit(t, e, holding()).ID
	drive(t, e, id, ops.OpStopped)
	for _, statement := range []string{
		"UPDATE operation_steps SET ordinal = 7 WHERE op_id = ? AND ordinal = 1",
		"UPDATE operation_steps SET ordinal = 4, state = 'pending' WHERE op_id = ? AND ordinal = 0",
	} {
		if _, err := db.Exec(statement, id); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.CheckResolve(id, 7); err == nil || !strings.Contains(err.Error(), "step 4 of "+id+" comes first") {
		t.Fatalf("%v", err)
	}
	if err := e.CheckResolve(id, 4); err != nil {
		t.Fatal(err)
	}
}

// A caller can go away between the last look and the turn of the submit.
func TestACallerThatLeavesBeforeTheInsertSubmitsNothing(t *testing.T) {
	ctx, cancel := context.WithCancel(soon(t))
	e, _ := openEngine(t, ops.Options{Effects: parking(ops.Unknown), Checks: map[string]ops.Check{
		"leave": func(context.Context, string) (string, error) { cancel(); return "gone", nil }}})
	spec := holding(ops.TaskLock("t1"))
	spec.Preconditions = []ops.Precondition{{Name: "leave:x", Want: "gone"}}
	if op, err := e.Submit(ctx, spec); !errors.Is(err, context.Canceled) {
		t.Errorf("%+v, %v", op, err)
	}
	if list, err := e.List(); err != nil || len(list) != 0 {
		t.Errorf("operations: %v, %v", list, err)
	}
}
