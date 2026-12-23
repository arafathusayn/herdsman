package ops_test

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/ops"
)

type heldEffect struct {
	apply func()
	probe func()
	calls atomic.Int32
}

func (f *heldEffect) Apply(context.Context, ops.Step) error {
	f.calls.Add(1)
	if f.apply != nil {
		f.apply()
	}
	return nil
}
func (f *heldEffect) Probe(context.Context, ops.Step) (ops.Verdict, string, error) {
	if f.probe != nil {
		f.probe()
	}
	return ops.Absent, "", nil
}

func TestRecoveryLeavesAnExecutingEffectAlone(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var probes atomic.Int32
	fx := &heldEffect{apply: func() { close(entered); <-release }, probe: func() { probes.Add(1) }}
	e, _ := openEngine(t, ops.Options{Effects: map[string]ops.Effect{"fx": fx}})
	op, err := e.Submit(t.Context(), oneStep(ops.RetryNever))
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := e.Drive(t.Context(), op.ID); done <- err }()
	<-entered
	recoveryErr := e.Recover(t.Context())
	close(release)
	driveErr := <-done
	if recoveryErr != nil || driveErr != nil {
		t.Fatalf("recover %v, drive %v", recoveryErr, driveErr)
	}
	if probes.Load() != 0 || fx.calls.Load() != 1 {
		t.Fatalf("probes %d, effects %d", probes.Load(), fx.calls.Load())
	}
	got, err := e.Get(op.ID)
	if err != nil || got.State != ops.OpDone {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestDriveCannotRaceARecoveryProbe(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	fx := &heldEffect{probe: func() { close(entered); <-release }}
	e, _ := openEngine(t, ops.Options{Effects: map[string]ops.Effect{"fx": fx}})
	op := intendedOp(t, e, oneStep(ops.RetryNever))
	done := make(chan error, 1)
	go func() { done <- e.Reconcile(t.Context()) }()
	<-entered
	_, driveErr := e.Drive(t.Context(), op.ID)
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !errors.Is(driveErr, ops.ErrBusy) {
		t.Fatalf("drive during probe: %v", driveErr)
	}
	got, err := e.Drive(t.Context(), op.ID)
	if err != nil || got.State != ops.OpDone || fx.calls.Load() != 1 {
		t.Fatalf("%+v %v; effects %d", got, err, fx.calls.Load())
	}
}

// overtaken starts a recovery pass right after an operation is submitted, and
// lets it hold the operation when its submitter comes to drive it.
func overtaken(t *testing.T, engine func() *ops.Engine) func(string) {
	t.Helper()
	var once sync.Once
	taken, recovered := make(chan struct{}), make(chan error, 1)
	t.Cleanup(func() {
		if err := <-recovered; err != nil {
			t.Error(err)
		}
	})
	return func(point string) {
		switch point {
		case "submit":
			once.Do(func() {
				go func() { recovered <- engine().Recover(context.Background()) }()
				<-taken
			})
		case "step:0:intended":
			close(taken)
			time.Sleep(50 * time.Millisecond)
		}
	}
}

func TestAnExportFinishesWhenRecoveryTookItUp(t *testing.T) {
	var r *rig
	r = newRig(t, rigOptions{fault: overtaken(t, func() *ops.Engine { return r.eng })})
	dest := filepath.Join(t.TempDir(), "export")
	op, err := r.rec.Export(t.Context(), dest)
	if err != nil || op.State != ops.OpDone {
		t.Fatalf("%+v %v", op, err)
	}
	if err := ops.Import(t.Context(), dest, filepath.Join(t.TempDir(), "imported")); err != nil {
		t.Error(err)
	}
}

func TestASnapshotFinishesWhenRecoveryTookItUp(t *testing.T) {
	var r *rig
	r = newRig(t, rigOptions{fault: overtaken(t, func() *ops.Engine { return r.eng })})
	_, tree := dirtyWorktree(t)
	op, err := r.rec.Snapshot(t.Context(), ops.SnapshotRequest{Task: "x", Worktree: tree})
	if err != nil || op.State != ops.OpDone {
		t.Fatalf("%+v %v", op, err)
	}
}

func TestWaitingForAnotherDriverEndsWithTheCaller(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	fx := &heldEffect{apply: func() { close(entered); <-release }}
	e, _ := openEngine(t, ops.Options{Effects: map[string]ops.Effect{"fx": fx}})
	op, err := e.Submit(t.Context(), oneStep(ops.RetryNever))
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := e.Drive(t.Context(), op.ID); done <- err }()
	<-entered
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer cancel()
	if _, err := e.DriveWaiting(ctx, op.ID); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("%v", err)
	}
	close(release)
	if err := <-done; err != nil || fx.calls.Load() != 1 {
		t.Errorf("%v, %d effects", err, fx.calls.Load())
	}
}
