package daemon

import (
	"context"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/herdr/herdrtest"
	"github.com/arafathusayn/herdsman/internal/ops"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
)

// slowStep holds whoever drives it until free is closed.
type slowStep struct{ entered, free chan struct{} }

func (s slowStep) Apply(context.Context, ops.Step) error {
	close(s.entered)
	<-s.free
	return nil
}
func (slowStep) Probe(context.Context, ops.Step) (ops.Verdict, string, error) {
	return ops.Unknown, "", nil
}

type countedStep struct{ applied *atomic.Int32 }

func (s countedStep) Apply(context.Context, ops.Step) error { s.applied.Add(1); return nil }
func (countedStep) Probe(context.Context, ops.Step) (ops.Verdict, string, error) {
	return ops.Absent, "", nil
}

// heldDriver returns an operation that is stopped for a person while the one who
// drove it has not let go of it yet. release lets go, and waits for that.
func heldDriver(t *testing.T) (h *harness, id string, applied *atomic.Int32, release func()) {
	t.Helper()
	return heldBy(t, func(h *harness, id string) { _, _ = h.d.ops.Drive(context.Background(), id) })
}

// heldBy is heldDriver with the call that drives the operation first.
func heldBy(t *testing.T, drive func(h *harness, id string)) (h *harness, id string, applied *atomic.Int32, release func()) {
	t.Helper()
	slow := slowStep{make(chan struct{}), make(chan struct{})}
	applied = &atomic.Int32{}
	h = newHarness(t)
	h.stop()
	h.cfg.Effects = map[string]ops.Effect{"test.slow": slow, "test.counted": countedStep{applied}, "test.earlier": countedStep{&atomic.Int32{}}}
	earlier := journaled(t, h, stepOf("test.earlier"))
	h.start()
	// The daemon itself drives what it finds at its start. Once that is done, it
	// takes up nothing else, and the driver below is not the daemon's.
	eventually(t, isDone(t, h, earlier))
	op, err := h.d.ops.Submit(soon(t), ops.Spec{Kind: "test", Plan: "hold", Steps: []ops.StepSpec{
		{Name: "slow", Effect: "test.slow", Key: "slow", Spec: "{}"}, {Name: "counted", Effect: "test.counted", Key: "counted", Spec: "{}"}}})
	if err != nil {
		t.Fatal(err)
	}
	ended, free := make(chan struct{}), sync.OnceFunc(func() { close(slow.free) })
	t.Cleanup(free) // a test that fails holds nobody
	go func() { defer close(ended); drive(h, op.ID) }()
	endsSoon(t, "the way to the slow step", slow.entered)
	// Another process looks at the journal and stops it.
	other := ops.NewEngine(h.d.acctDB, ops.Options{Effects: map[string]ops.Effect{"test.slow": stuckStep{}}})
	if err := other.Reconcile(soon(t)); err != nil {
		t.Fatal(err)
	}
	if op, err = h.d.ops.Get(op.ID); err != nil || op.State != ops.OpStopped {
		t.Fatalf("%+v %v", op, err)
	}
	return h, op.ID, applied, func() { t.Helper(); free(); endsSoon(t, "the earlier driver", ended) }
}

// journaled submits an operation while no daemon runs.
func journaled(t *testing.T, h *harness, spec ops.Spec) string {
	t.Helper()
	db, err := store.Open(h.d.accountDBPath(), store.Writer, store.KindAccount)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	op, err := ops.NewEngine(db, ops.Options{Effects: h.cfg.Effects}).Submit(soon(t), spec)
	if err != nil {
		t.Fatal(err)
	}
	return op.ID
}

func isDone(t *testing.T, h *harness, id string) func() bool {
	return func() bool {
		op, err := h.d.ops.Get(id)
		if err != nil {
			t.Fatal(err)
		}
		return op.State == ops.OpDone
	}
}

// A person can resolve an operation before the one who drove it has let go.
func TestAResolvedOperationGoesOnAfterItsEarlierDriver(t *testing.T) {
	h, id, applied, release := heldDriver(t)
	if op, e := h.d.resolveOp(id, 0, ResolveRequest{Decision: "done"}); e != nil || op.State != ops.OpRunning {
		t.Fatalf("%+v %v", op, e)
	}
	time.Sleep(100 * time.Millisecond) // whoever does not wait has given up by now
	release()
	eventually(t, isDone(t, h, id))
	if n := applied.Load(); n != 1 {
		t.Fatalf("the next step ran %d times", n)
	}
}

// The wait for an earlier driver ends with the daemon, and the next daemon
// finishes the operation.
func TestAStopEndsTheWaitForAnEarlierDriver(t *testing.T) {
	h, id, applied, release := heldDriver(t)
	if _, e := h.d.resolveOp(id, 0, ResolveRequest{Decision: "done"}); e != nil {
		t.Fatal(e)
	}
	time.Sleep(50 * time.Millisecond)
	stopped := make(chan struct{})
	go func() { defer close(stopped); h.stop() }()
	select {
	case <-stopped:
	case <-time.After(testWait):
		t.Error("the stop waits for the earlier driver")
	}
	release()
	endsSoon(t, "the stop", stopped)
	if n := applied.Load(); n != 0 {
		t.Fatalf("the next step ran %d times during the stop", n)
	}
	h.start()
	eventually(t, isDone(t, h, id))
	if n := applied.Load(); n != 1 {
		t.Fatalf("the next step ran %d times", n)
	}
}

// A start that is asked for again while it runs is one start: the second call
// waits for the driver of the first and reports no failure.
func TestAStartAskedForAgainWaitsForItsDriver(t *testing.T) {
	h := newHarness(t)
	h.stop()
	entered, free := make(chan struct{}), make(chan struct{})
	var held atomic.Bool
	h.cfg.OpsFault = func(point string) {
		if point == "step:0:intended" && held.CompareAndSwap(false, true) {
			close(entered)
			<-free
		}
	}
	log := &logLines{}
	h.cfg.Log = log.add
	h.start()
	release := sync.OnceFunc(func() { close(free) })
	t.Cleanup(release)
	c := routeClient(t, h)
	herdrtest.ServeWorld(h.fx)
	q := upRequest(coreRepo(t, h))
	q.DryRun, q.NoAdjutant, q.AdjutantCommand = false, true, ""
	q.Caller = &daemonv1.UpCaller{Pid: int64(os.Getpid())}
	first, err := c.Route.Up(soon(t), q)
	if err != nil {
		t.Fatal(err)
	}
	endsSoon(t, "the way to the first step", entered)
	again, err := c.Route.Up(soon(t), q)
	if err != nil || again.GetStart().GetOperation() != first.GetStart().GetOperation() {
		t.Errorf("%+v %v, want the start %+v", again, err, first)
	}
	time.Sleep(100 * time.Millisecond)
	release()
	eventually(t, func() bool {
		return latestStart(t, h, q.GetRepo()).State != ops.OpRunning
	})
	h.stop()
	log.mu.Lock()
	defer log.mu.Unlock()
	if text := log.text.String(); strings.Contains(text, ops.ErrBusy.Error()) {
		t.Errorf("the log has a failure:\n%s", text)
	}
}

// laterDrives counts the goroutines that driveLater started and that still run.
func laterDrives() int {
	stacks := make([]byte, 1<<20)
	return strings.Count(string(stacks[:runtime.Stack(stacks, true)]), "created by github.com/arafathusayn/herdsman/internal/daemon.(*Daemon).driveLater")
}

// Whoever asks again and again about an operation that is held starts one wait.
func TestAnOperationHasOneWaiter(t *testing.T) {
	h, id, applied, release := heldDriver(t)
	if _, e := h.d.resolveOp(id, 0, ResolveRequest{Decision: "done"}); e != nil {
		t.Fatal(e)
	}
	for range 20 {
		h.d.driveLater(id)
	}
	time.Sleep(50 * time.Millisecond)
	if n := laterDrives(); n != 1 {
		t.Errorf("%d wait for one operation", n)
	}
	release()
	eventually(t, isDone(t, h, id))
	eventually(t, func() bool { return laterDrives() == 0 })
	if n := applied.Load(); n != 1 {
		t.Fatalf("the next step ran %d times", n)
	}
}

// The one that is asked to drive again can have read the operation before the
// person resolved it. It looks once more, so the request is not lost.
func TestARequestDuringTheLastDriveIsNotLost(t *testing.T) {
	h, id, applied, release := heldBy(t, func(h *harness, id string) { h.d.driveLater(id) })
	if _, e := h.d.resolveOp(id, 0, ResolveRequest{Decision: "done"}); e != nil {
		t.Fatal(e)
	}
	release()
	eventually(t, isDone(t, h, id))
	if n := applied.Load(); n != 1 {
		t.Fatalf("the next step ran %d times", n)
	}
}

// heldSink holds the first event that it gets. entered has room for one, so that
// nobody has to wait for it already.
type heldSink struct{ entered, free chan struct{} }

func (s heldSink) Deliver(context.Context, ops.OutboxEvent) error {
	select {
	case s.entered <- struct{}{}:
		<-s.free
	default:
	}
	return nil
}

// A drive that is over takes no more requests, although its goroutine still
// sends events: the next request drives by itself and does not wait for them.
func TestARequestAfterTheLastDriveStartsAnother(t *testing.T) {
	h := newHarness(t)
	h.stop()
	sink, applied := heldSink{make(chan struct{}, 1), make(chan struct{})}, &atomic.Int32{}
	h.cfg.Sink = sink
	h.cfg.Effects = map[string]ops.Effect{"test.counted": countedStep{applied}, "test.stuck": stuckStep{}}
	h.start()
	op, err := h.d.ops.Submit(soon(t), ops.Spec{Kind: "test", Plan: "hold", Steps: []ops.StepSpec{
		{Name: "first", Effect: "test.counted", Key: "first", Spec: "{}", Events: []ops.Event{{Topic: "test", Payload: "{}"}}},
		{Name: "stuck", Effect: "test.stuck", Key: "stuck", Spec: "{}"}, {Name: "last", Effect: "test.counted", Key: "last", Spec: "{}"}}})
	if err != nil {
		t.Fatal(err)
	}
	defer close(sink.free)
	h.d.driveLater(op.ID)
	endsSoon(t, "the way to the sink", sink.entered)
	// The operation says that it is stopped before its driver has had its last look.
	eventually(t, func() bool {
		h.d.mu.Lock()
		defer h.d.mu.Unlock()
		_, runs := h.d.later[op.ID]
		return !runs
	})
	if _, e := h.d.resolveOp(op.ID, 1, ResolveRequest{Decision: "done"}); e != nil {
		t.Fatal(e)
	}
	eventually(t, isDone(t, h, op.ID))
	if n := applied.Load(); n != 2 {
		t.Fatalf("the steps ran %d times", n)
	}
}

// Once the daemon stops, nothing is looked at again.
func TestNoLookAgainOnceTheContextHasEnded(t *testing.T) {
	d := &Daemon{later: map[string]bool{"op": true}}
	ctx, cancel := context.WithCancel(context.Background())
	if !d.askedAgain(ctx, "op") {
		t.Error("the request is lost")
	}
	d.later["op"] = true
	cancel()
	if d.askedAgain(ctx, "op") || len(d.later) != 0 {
		t.Errorf("it looks again after the end: %v", d.later)
	}
}
