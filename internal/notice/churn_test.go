package notice

import (
	"context"
	"errors"
	"fmt"
	goruntime "runtime"
	"sync"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/runtime"
)

type discardStore struct{}

func (discardStore) Tx(fn func(Tx) error) error { return fn(discardTx{}) }

type discardTx struct{}

func (discardTx) Notices(string) ([]Notice, error)              { return nil, nil }
func (discardTx) RouteNotices(string, string) ([]Notice, error) { return nil, nil }
func (discardTx) NoticeByID(string) (Notice, bool, error)       { return Notice{}, false, nil }
func (discardTx) NoticeByKey(string) (Notice, bool, error)      { return Notice{}, false, nil }
func (discardTx) PutNotice(Notice) error                        { return nil }
func (discardTx) NextSeq() (int64, error)                       { return 0, nil }
func (discardTx) Waits(string) ([]WaitRecord, error)            { return nil, nil }
func (discardTx) PutWait(WaitRecord) error                      { return nil }
func (discardTx) Route(string, string) (RouteState, bool, error) {
	return RouteState{}, false, nil
}
func (discardTx) PutRoute(RouteState) error { return nil }
func (discardTx) Approval(string) (Approval, bool, error) {
	return Approval{}, false, nil
}
func (discardTx) PutApproval(Approval) error  { return nil }
func (discardTx) DeleteApproval(string) error { return nil }

type activeExecs struct {
	mu     sync.Mutex
	execs  map[string]runtime.Execution
	hidden map[string]bool
	now    time.Time
	listed func() // runs once, after the next Running read its list
}

func newActiveExecs() *activeExecs {
	return &activeExecs{execs: map[string]runtime.Execution{}, hidden: map[string]bool{}, now: time.Unix(1794000000, 0)}
}

func (w *activeExecs) Execution(_ context.Context, id string) (runtime.Execution, bool, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	e, ok := w.execs[id]
	return e, ok, nil
}

func (w *activeExecs) Running(context.Context) ([]runtime.Execution, error) {
	w.mu.Lock()
	var out []runtime.Execution
	for id, e := range w.execs {
		if !w.hidden[id] {
			out = append(out, e)
		}
	}
	listed := w.listed
	w.listed = nil
	w.mu.Unlock()
	if listed != nil {
		listed()
	}
	return out, nil
}

func (w *activeExecs) clock() time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.now
}

func (w *activeExecs) advance(d time.Duration) {
	w.mu.Lock()
	w.now = w.now.Add(d)
	w.mu.Unlock()
}

func (w *activeExecs) add(id, kind string) runtime.Execution {
	e := runtime.Execution{ID: id, Repo: "/r", Route: "harbor", Agent: "a-" + id, Generation: 1, Backend: runtime.BackendCore, EndpointID: "core-1",
		Evidence: runtime.ProcessEvidence{PID: 100, Start: "s"}, HarnessKind: kind, PolicyDigest: "pol", Desired: runtime.DesiredRunning,
		Observation: runtime.Observation{Process: runtime.ProcessLive, Readiness: runtime.ReadinessReady, Program: runtime.ProgramDone, Visibility: runtime.VisibilityVerified}}
	w.mu.Lock()
	w.execs[id] = e
	w.mu.Unlock()
	return e
}

func (w *activeExecs) edit(id string, fn func(*runtime.Execution)) {
	w.mu.Lock()
	e := w.execs[id]
	fn(&e)
	w.execs[id] = e
	w.mu.Unlock()
}

func (w *activeExecs) hide(id string) {
	w.mu.Lock()
	w.hidden[id] = true
	w.mu.Unlock()
}

func (w *activeExecs) stop(id string) {
	w.mu.Lock()
	delete(w.execs, id)
	delete(w.hidden, id)
	w.mu.Unlock()
}

func newChurnService(t *testing.T, w *activeExecs) *Service {
	t.Helper()
	s := New(discardStore{}, w, Config{Poll: time.Minute, WaitGrace: time.Second, Now: w.clock, Emit: func(Event) {}})
	t.Cleanup(s.Close)
	return s
}

func noticeLiveHeap() uint64 {
	goruntime.GC()
	goruntime.GC()
	var m goruntime.MemStats
	goruntime.ReadMemStats(&m)
	return m.HeapAlloc
}

func canceledWait(t *testing.T, s *Service, e runtime.Execution) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.Wait(ctx, e, WaitRequest{WaitID: "A"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled wait: %v", err)
	}
}

func noticeKeys(s *Service, id string) (held, waiting bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, held = s.heldUntil[id]
	_, waiting = s.notWaiting[id]
	return held, waiting
}

func TestNoticeExecutionMapsPrunedAfterStop(t *testing.T) {
	ctx := context.Background()
	w := newActiveExecs()
	live := w.add("live", "claude")
	s := newChurnService(t, w)
	canceledWait(t, s, live)
	w.advance(2 * time.Second)
	if err := s.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	cycle := func(i int) {
		t.Helper()
		id := fmt.Sprintf("e-%04d", i)
		e := w.add(id, "claude")
		canceledWait(t, s, e)
		w.advance(2 * time.Second)
		if err := s.Tick(ctx); err != nil {
			t.Fatal(err)
		}
		w.stop(id)
		if err := s.Tick(ctx); err != nil {
			t.Fatal(err)
		}
		s.mu.Lock()
		held, waiting := len(s.heldUntil), len(s.notWaiting)
		_, heldGone := s.heldUntil[id]
		_, waitingGone := s.notWaiting[id]
		s.mu.Unlock()
		if held > 1 || waiting > 1 || heldGone || waitingGone {
			t.Fatalf("cycle %d: maps held=%d notWaiting=%d gone=%v/%v, want only the active execution", i, held, waiting, heldGone, waitingGone)
		}
		if waits := s.Waits(); waits != 0 {
			t.Fatalf("cycle %d: %d attached waits after detach", i, waits)
		}
	}
	for i := range 50 {
		cycle(i)
	}
	goroutines := goruntime.NumGoroutine()
	heap := noticeLiveHeap()
	for i := 50; i < 1050; i++ {
		cycle(i)
	}
	if grown := int64(noticeLiveHeap()) - int64(heap); grown > 1<<20 {
		t.Fatalf("live heap grew %d bytes over 1000 start/stop cycles", grown)
	}
	deadline := time.Now().Add(2 * time.Second)
	for goruntime.NumGoroutine() > goroutines && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if got := goruntime.NumGoroutine(); got > goroutines {
		t.Fatalf("goroutines grew from %d to %d", goroutines, got)
	}
}

func TestNoticePruneSkipsAttachedExecutions(t *testing.T) {
	ctx := context.Background()
	w := newActiveExecs()
	e := w.add("e-attach", "claude")
	s := newChurnService(t, w)
	canceledWait(t, s, e)
	var wg sync.WaitGroup
	wctx, cancel := context.WithCancel(ctx)
	wg.Add(1)
	go func() {
		defer wg.Done()
		if _, err := s.Wait(wctx, e, WaitRequest{WaitID: "held"}); !errors.Is(err, context.Canceled) {
			t.Errorf("attached wait returned %v", err)
		}
	}()
	deadline := time.Now().Add(2 * time.Second)
	for s.Waits() != 1 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if s.Waits() != 1 {
		t.Fatal("wait did not attach")
	}
	w.hide(e.ID)
	if err := s.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if held, waiting := noticeKeys(s, e.ID); !held || !waiting {
		t.Fatal("prune dropped the maps of an attached execution absent from Running")
	}
	cancel()
	wg.Wait()
	w.stop(e.ID)
	w.advance(time.Second)
	if err := s.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if held, waiting := noticeKeys(s, e.ID); held || waiting {
		t.Fatal("stopped execution maps were not pruned after detach")
	}
}

// An execution that starts after Tick read the running list, and whose first
// wait is answered before Tick prunes, keeps its renewal window.
func TestNoticePruneKeepsAWaitAnsweredAfterTheListWasRead(t *testing.T) {
	ctx := context.Background()
	w := newActiveExecs()
	s := New(discardStore{}, w, Config{Poll: time.Millisecond, WaitGrace: time.Second, Now: w.clock, Emit: func(Event) {}})
	t.Cleanup(s.Close)
	w.listed = func() {
		e := w.add("e-late", "claude")
		if ans, err := s.Wait(ctx, e, WaitRequest{WaitID: "A"}); err != nil || ans.Answer != AnswerNone {
			t.Errorf("first wait: %+v, %v", ans, err)
		}
	}
	if err := s.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if !s.Holding("e-late") {
		t.Fatal("the tick dropped the renewal window of a wait answered after its list was read")
	}
	w.stop("e-late")
	w.advance(time.Minute)
	if err := s.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if held, waiting := noticeKeys(s, "e-late"); held || waiting {
		t.Fatal("the stopped execution's maps were not pruned once its hold passed")
	}
}

// The same order with a wait whose caller left: the grace period counts from
// that wait, not from when the service started.
func TestNoticePruneKeepsTheGraceOfAWaitLostAfterTheListWasRead(t *testing.T) {
	ctx := context.Background()
	w := newActiveExecs()
	s := newChurnService(t, w)
	w.advance(time.Hour)
	w.listed = func() { canceledWait(t, s, w.add("e-late", "claude")) }
	for range 2 {
		if err := s.Tick(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if s.NotWaiting("e-late") {
		t.Fatal("an execution inside its grace period was reported as not waiting")
	}
}

func TestNoticePruneKeepsRunningNonCore(t *testing.T) {
	ctx := context.Background()
	w := newActiveExecs()
	tui := w.add("e-tui", "claude")
	noPID := w.add("e-nopid", "claude")
	w.edit(tui.ID, func(e *runtime.Execution) { e.Backend = runtime.BackendTUI })
	w.edit(noPID.ID, func(e *runtime.Execution) { e.Evidence.PID = 0 })
	s := newChurnService(t, w)
	canceledWait(t, s, tui)
	canceledWait(t, s, noPID)
	w.advance(2 * time.Second)
	if err := s.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{tui.ID, noPID.ID} {
		if held, waiting := noticeKeys(s, id); !held || !waiting {
			t.Fatalf("%s maps were pruned even though it is running: held=%v waiting=%v", id, held, waiting)
		}
	}
}

func TestNoticeRestSincePrunedForStoppedClaim(t *testing.T) {
	ctx := context.Background()
	w := newWorld()
	s := newService(t, w, NewMemStore())
	e := w.add("e-claim", "claude")
	approved(t, s, e)
	n := issue(t, s, e.ID, "claim")
	if _, err := s.Read(ctx, e, n.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	_, recorded := s.restSince[e.ID]
	s.mu.Unlock()
	if !recorded {
		t.Fatal("open claim resting did not record restSince")
	}
	w.edit(e.ID, func(x *runtime.Execution) { x.Desired = runtime.DesiredStopped })
	if err := s.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	_, left := s.restSince[e.ID]
	s.mu.Unlock()
	if left {
		t.Fatal("restSince stayed for a stopped execution")
	}
}
