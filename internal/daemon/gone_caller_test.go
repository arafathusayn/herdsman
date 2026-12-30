package daemon

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/ops"
	"github.com/arafathusayn/herdsman/internal/wtree"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
)

// heldStep runs until it is let go.
type heldStep struct{ free chan struct{} }

func (s heldStep) Apply(context.Context, ops.Step) error { <-s.free; return nil }
func (heldStep) Probe(context.Context, ops.Step) (ops.Verdict, string, error) {
	return ops.Matches, "", nil
}

// queue is a daemon in which an operation runs that has the lock of the task
// t1, with a snapshot of that task to restore.
type queue struct {
	h              *harness
	repo, tree, id string
	looks          atomic.Int64 // How often a call found its lock taken.
	free           func()
	step           atomic.Pointer[func()] // Runs once, when a step of an operation begins.
}

func newQueue(t *testing.T) *queue {
	t.Helper()
	q := &queue{h: newHarness(t)}
	q.h.stop()
	held := heldStep{make(chan struct{})}
	q.free = sync.OnceFunc(func() { close(held.free) })
	q.h.cfg.Effects = map[string]ops.Effect{"test.held": held}
	q.h.cfg.OpsFault = func(point string) {
		switch point {
		case "submit:await":
			q.looks.Add(1)
		case "step:0:intended":
			if f := q.step.Swap(nil); f != nil {
				(*f)()
			}
		}
	}
	q.h.start()
	t.Cleanup(q.free)
	q.repo, q.tree = linkedTree(t)
	op, err := q.h.d.recovery.Snapshot(soon(t), ops.SnapshotRequest{Task: "t1", Worktree: q.tree})
	if err != nil {
		t.Fatal(err)
	}
	q.id = op.ID
	git(t, q.repo, "worktree", "remove", "--force", q.tree)
	git(t, q.repo, "branch", "-D", "feat/x")
	return q
}

// hold takes the lock of the task until free is called, and returns whether the
// operation that has it is done.
func (q *queue) hold(t *testing.T) (done func() bool) {
	t.Helper()
	op, err := q.h.d.ops.Submit(soon(t), stepOf("test.held", ops.TaskLock("t1")))
	if err != nil {
		t.Fatal(err)
	}
	engine := q.h.d.ops
	go func() { _, _ = engine.DriveWaiting(context.Background(), op.ID) }()
	return func() bool {
		op, err := engine.Get(op.ID)
		return err == nil && op.State == ops.OpDone
	}
}

// calls are the two that wait for their turn and then outlive the caller. made
// is the path that each makes.
func (q *queue) calls(t *testing.T) map[string]struct {
	kind, made string
	call       func(context.Context) error
} {
	sdk, dest := dialOps(t, q.h.ph), filepath.Join(t.TempDir(), "export")
	return map[string]struct {
		kind, made string
		call       func(context.Context) error
	}{
		"undo": {ops.KindUndo, q.tree, func(ctx context.Context) error {
			_, err := sdk.Undo(ctx, &daemonv1.UndoRequest{Snapshot: q.id})
			return err
		}},
		"export": {"export", dest, func(ctx context.Context) error {
			_, err := sdk.Export(ctx, &daemonv1.ExportRequest{Dest: dest})
			return err
		}},
	}
}

func (q *queue) ofKind(t *testing.T, kind string) (list []*ops.Operation) {
	t.Helper()
	all, err := q.h.d.ops.List()
	if err != nil {
		t.Fatal(err)
	}
	for _, op := range all {
		if op.Kind == kind {
			list = append(list, op)
		}
	}
	return list
}

// A command that is killed while it waits must not have its work done later,
// when nobody expects it any more.
func TestACallThatEndsBeforeItsTurnChangesNothing(t *testing.T) {
	for _, name := range []string{"undo", "export"} {
		t.Run(name, func(t *testing.T) {
			q := newQueue(t)
			done := q.hold(t)
			c := q.calls(t)[name]
			ctx, leave := context.WithCancel(soon(t))
			ended := make(chan error, 1)
			go func() { ended <- c.call(ctx) }()
			eventually(t, func() bool { return q.looks.Load() > 0 })
			leave()
			if err := <-ended; err == nil {
				t.Fatal("the call succeeded")
			}
			eventually(t, func() bool { // Until the daemon no longer looks for its turn.
				before := q.looks.Load()
				time.Sleep(200 * time.Millisecond)
				return q.looks.Load() == before
			})
			// An export that nobody waits for holds nobody back.
			if _, err := q.h.d.ops.Submit(soon(t), stepOf("test.held", ops.TaskLock("other"))); err != nil {
				t.Errorf("another task: %v", err)
			}
			q.free()
			eventually(t, done)
			time.Sleep(300 * time.Millisecond)
			if list := q.ofKind(t, c.kind); len(list) != 0 {
				t.Errorf("it ran after its caller had gone: %+v", list)
			}
			if _, err := os.Lstat(c.made); !os.IsNotExist(err) {
				t.Errorf("%s was made: %v", c.made, err)
			}
		})
	}
}

// Once it is in the journal it goes on to its end, with what is written after it.
func TestACallThatEndsAfterItsSubmitIsFinished(t *testing.T) {
	for _, name := range []string{"undo", "export"} {
		t.Run(name, func(t *testing.T) {
			q := newQueue(t)
			c := q.calls(t)[name]
			ctx, leave := context.WithCancel(soon(t))
			ended := make(chan error, 1)
			gone := func() {
				leave()
				<-ended
				time.Sleep(200 * time.Millisecond) // The daemon sees the client leave.
			}
			q.step.Store(&gone)
			go func() { ended <- c.call(ctx) }()
			eventually(t, func() bool {
				list := q.ofKind(t, c.kind)
				return len(list) == 1 && list[0].State != ops.OpRunning
			})
			if op := q.ofKind(t, c.kind)[0]; op.State != ops.OpDone {
				t.Fatalf("%s: %s", op.State, op.Reason)
			}
			if _, err := os.Lstat(c.made); err != nil {
				t.Error(err)
			}
			if name != "undo" {
				return
			}
			state, err := wtree.OpenState(filepath.Join(q.repo, ".git"))
			if err != nil {
				t.Fatal(err)
			}
			defer state.Close()
			eventually(t, func() bool {
				trees, err := state.Worktrees(soon(t))
				return err == nil && len(trees) == 1 && trees[0].Task == "t1" && trees[0].Path == q.tree
			})
		})
	}
}

// A daemon that stops waits for the calls that change something. One that still
// waits for its turn would keep it open for as long as the other operation runs.
func TestADaemonThatStopsEndsACallThatWaitsForItsTurn(t *testing.T) {
	for _, name := range []string{"undo", "export"} {
		t.Run(name, func(t *testing.T) {
			q := newQueue(t)
			q.hold(t)
			c := q.calls(t)[name]
			go func() { _ = c.call(soon(t)) }()
			eventually(t, func() bool { return q.looks.Load() > 0 })
			go q.h.d.Stop("test")
			select {
			case <-q.h.d.Done():
			case <-time.After(20 * time.Second):
				t.Fatal("the daemon waits on")
			}
			q.free()
			q.h.stop()
			q.h.start()
			if list := q.ofKind(t, c.kind); len(list) != 0 {
				t.Errorf("it was submitted by a daemon that stops: %+v", list)
			}
			if _, err := os.Lstat(c.made); !os.IsNotExist(err) {
				t.Errorf("%s was made: %v", c.made, err)
			}
		})
	}
}
