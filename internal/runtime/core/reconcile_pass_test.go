package core_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/runtime"
	"github.com/arafathusayn/herdsman/internal/runtime/core"
)

// heldRecords stops the first call of Put until it is let go, whatever its context.
type heldRecords struct {
	core.Records
	held chan struct{} // Closed when the first Put waits.
	free chan struct{}
	once chan struct{}
}

func holdRecords(r core.Records) *heldRecords {
	h := &heldRecords{Records: r, held: make(chan struct{}), free: make(chan struct{}), once: make(chan struct{}, 1)}
	h.once <- struct{}{}
	return h
}

func (h *heldRecords) Put(ctx context.Context, e runtime.Execution) (runtime.Execution, error) {
	select {
	case <-h.once:
		close(h.held)
		<-h.free
	default:
	}
	return h.Records.Put(context.WithoutCancel(ctx), e)
}

// A pass that is late has read "running". It must not write that over the end that
// a later pass has seen.
func TestALatePassWritesNothingOverAnEnd(t *testing.T) {
	w := newWorld(t)
	w.openApp()
	l, e := w.up("life", "life-o", "orchestrator", "claude")
	r := w.reconciler(&events{})
	records := holdRecords(w.records)
	r.Records = records
	first, second := make(chan error, 1), make(chan error, 1)
	go func() { first <- r.Pass(context.Background()) }()
	<-records.held
	w.core.Mutate(e.TerminalAddress, func(t map[string]any) { t["state"] = "finished" })
	go func() { second <- r.Pass(context.Background()) }()
	select {
	case err := <-second:
		t.Errorf("two passes ran at once: %v", err)
		second <- err
	case <-time.After(200 * time.Millisecond):
	}
	// One that waits holds up nobody, and ends with its caller.
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	waits := make(chan error, 1)
	go func() { waits <- r.Pass(ctx) }()
	select {
	case err := <-waits:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("a pass that waits: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Error("a pass that waits does not end with its caller")
	}
	if frozen, _ := r.Frozen(); frozen {
		t.Error("frozen")
	}
	close(records.free)
	if err := errors.Join(<-first, <-second); err != nil {
		t.Fatal(err)
	}
	if got := w.record(l.Intent); got.Desired != runtime.DesiredStopped || got.Observation.Process != runtime.ProcessFinished {
		t.Errorf("the end is lost: %s %s", got.Desired, got.Observation.Process)
	}
}

// The store closes after Run has returned, so no pass may be left then. A stop and a
// changed core end it, and the freeze is known before that.
func TestRunLeavesNoPassBehind(t *testing.T) {
	for name, end := range map[string]func(w *world, cancel func()){
		"a stop":       func(_ *world, cancel func()) { cancel() },
		"another core": func(w *world, _ func()) { w.core.Wipe("another"); w.core.Restart() },
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.openApp()
			w.up("life", "life-o", "orchestrator", "claude")
			r := w.reconciler(&events{})
			records := holdRecords(w.records)
			r.Records = records
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- r.Run(ctx) }()
			<-records.held
			end(w, cancel)
			if name == "another core" {
				for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(5 * time.Millisecond) {
					if frozen, _ := r.Frozen(); frozen {
						break
					}
					if time.Now().After(deadline) {
						t.Fatal("a pass that hangs keeps the reconciler from its freeze")
					}
				}
			}
			select {
			case err := <-done:
				t.Errorf("Run returned during a pass: %v", err)
				done <- err
			case <-time.After(200 * time.Millisecond):
			}
			close(records.free)
			<-done
		})
	}
}

// The first pass names the core. Run and a pass at the same time agree on it.
func TestAPassBesideRunLearnsTheCore(t *testing.T) {
	w := newWorld(t)
	r := &core.Reconciler{Socket: w.core.Socket, Records: w.records, Procs: w.procs}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- r.Run(ctx) }()
	for range 20 {
		if err := r.Pass(ctx); err != nil {
			t.Error(err)
		}
	}
	w.core.Wipe("another")
	if err := r.Pass(ctx); err == nil {
		t.Error("another core was accepted")
	}
	if frozen, _ := r.Frozen(); !frozen {
		t.Error("not frozen")
	}
	cancel()
	<-done
}

// The end of the daemon waits for a pass, so a pass does not go on to the next route
// then. What a lookup said that was cut off is no fault of the route.
func TestAPassEndsBetweenTwoRoutes(t *testing.T) {
	w := newWorld(t)
	w.openApp()
	w.up("life", "life-o", "orchestrator", "claude")
	w.up("other", "other-o", "orchestrator", "claude")
	ev := &events{}
	r := w.reconciler(ev)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	asked := 0
	r.Restricted = func(given context.Context, _, _ string) bool {
		asked++
		cancel()
		if given.Err() == nil {
			t.Error("the lookup does not hear of the end")
		}
		return true
	}
	if err := r.Pass(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v", err)
	}
	if asked != 1 {
		t.Errorf("%d routes were looked up", asked)
	}
	for _, route := range []string{"life", "other"} {
		if inv, ok := r.RouteInventory("/repo", route); ok {
			t.Errorf("an inventory of %s is kept: %+v", route, inv)
		}
	}
	if faults := ev.of(core.EventInventoryFault); len(faults) != 0 {
		t.Errorf("%+v", faults)
	}
}

// Who waited for a pass takes its inventory and makes no second one.
func TestAnInventoryComesFromThePassItWaitedFor(t *testing.T) {
	w := newWorld(t)
	w.openApp()
	_, e := w.up("life", "life-o", "orchestrator", "claude")
	r := w.reconciler(&events{})
	records := holdRecords(w.records)
	r.Records = records
	var passes atomic.Int32
	r.Restricted = func(context.Context, string, string) bool { passes.Add(1); return false }
	first, second := make(chan error, 1), make(chan error, 1)
	go func() { first <- r.Pass(context.Background()) }()
	<-records.held
	go func() {
		inv, ok, err := r.InventoryNow(context.Background(), e.Repo, e.Route)
		if !ok || len(inv.Entries) == 0 {
			t.Errorf("inventory %+v, %v", inv, ok)
		}
		second <- err
	}()
	time.Sleep(100 * time.Millisecond) // It waits now.
	close(records.free)
	if err := errors.Join(<-first, <-second); err != nil {
		t.Fatal(err)
	}
	if n := passes.Load(); n != 1 {
		t.Errorf("%d passes", n)
	}
}
