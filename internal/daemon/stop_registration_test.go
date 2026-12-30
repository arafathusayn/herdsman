package daemon

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/ops"
	"github.com/arafathusayn/herdsman/internal/route"
)

// atStop starts h again with fn called by Stop once it has its list of routes,
// before it stops them.
func atStop(h *harness, fn func()) {
	h.t.Helper()
	h.stop()
	h.cfg.Crash = func(p string) {
		if p == "stop.routes" {
			fn()
		}
	}
	h.start()
	h.cfg.Crash = nil // the next start of h stops as usual
}

func endsSoon(t *testing.T, what string, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(testWait):
		t.Fatalf("%s did not end", what)
	}
}

// blockActor keeps a route's actor busy until release is called.
func blockActor(t *testing.T, rt *Route) (release func()) {
	t.Helper()
	held, free := make(chan struct{}), make(chan struct{})
	rt.ops <- func() { close(held); <-free }
	<-held
	var once atomic.Bool
	release = func() {
		if once.CompareAndSwap(false, true) {
			close(free)
		}
	}
	t.Cleanup(release)
	return release
}

// A route's teardown happens once, and whoever asks for it a second time waits
// until it is over.
func TestARouteIsTornDownOnce(t *testing.T) {
	h := newHarness(t)
	h.route("r")
	rt := h.d.routes["r"]
	release := blockActor(t, rt)
	var ended atomic.Int32
	done := make(chan struct{}, 2)
	for range 2 {
		go func() { rt.stop(); ended.Add(1); done <- struct{}{} }()
	}
	time.Sleep(50 * time.Millisecond)
	if ended.Load() != 0 {
		t.Fatal("a stop returned while the actor was still working")
	}
	release()
	for range 2 {
		<-done
		if rt.j != nil || rt.lock != nil {
			t.Fatal("a stop returned before the files were closed")
		}
	}
}

// A delete that is under way while the daemon stops still forgets its route: the
// stop waits for it, and the two tear the route down once.
func TestARouteForgottenWhileTheDaemonStopsIsTornDownOnce(t *testing.T) {
	h := newHarness(t)
	_, _, dir := h.route("r")
	h.route("other")
	var rt *Route
	forgotten := make(chan struct{})
	atStop(h, func() {
		release := blockActor(t, rt)
		_, done, e := h.d.recoveryContext()
		if e == nil {
			t.Error("a new operation was admitted")
		}
		if done != nil {
			done()
		}
		h.d.bg.Add(1) // the operation of the delete began before the stop
		go func() {
			defer close(forgotten)
			defer h.d.bg.Done()
			if err := (routeChannels{h.d}).Forget(context.Background(), "r", dir); err != nil {
				t.Errorf("forget: %v", err)
			}
		}()
		eventually(t, func() bool { _, ok := h.d.routeEntry("r"); return !ok })
		time.AfterFunc(50*time.Millisecond, release)
	})
	rt = h.d.routes["r"]
	h.stop()
	endsSoon(t, "the delete", forgotten)
	h.start()
	if _, e := h.d.route("r"); e == nil || e.Code != "unknown_route" {
		t.Fatalf("the forgotten route: %v", e)
	}
	if _, e := h.d.route("other"); e != nil {
		t.Fatalf("the other route: %v", e)
	}
}

// Once a stop has its list of routes, nothing registers, removes or starts one.
func TestNothingIsRegisteredOnceTheDaemonStops(t *testing.T) {
	ctx := context.Background()
	refused := func(t *testing.T, err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), "the daemon is stopping") {
			t.Errorf("got %v, want a refusal", err)
		}
	}
	for name, c := range map[string]struct {
		prepare func(t *testing.T, h *harness)
		try     func(t *testing.T, h *harness)
	}{
		"create": {try: func(t *testing.T, h *harness) {
			refused(t, errOf(h.d.createRoute(CreateRequest{Repo: "repo", Route: "new"}, &CreateResult{})))
			_, err := (&messageService{d: h.d}).previewCreateRoute(ctx, CreateRequest{Repo: "repo", Route: "new"})
			refused(t, err)
			if exists(filepath.Join(h.ph, "repo-new")) {
				t.Error("an inbox was made")
			}
		}},
		"remove": {try: func(t *testing.T, h *harness) { refused(t, errOf(h.d.removeRoute("r"))) }},
		"core channel": {try: func(t *testing.T, h *harness) {
			box := filepath.Join(h.ph, "inboxes", "new")
			refused(t, (coreChannel{h.d}).Open(ctx, route.ChannelOpen{Route: "new", Repo: h.ph, Inbox: box, PolicyFiles: []string{h.rules}}))
			if exists(box) {
				t.Error("an inbox was made")
			}
		}},
		"undo": {try: func(t *testing.T, h *harness) {
			box := filepath.Join(h.ph, "inboxes", "new")
			if err := os.MkdirAll(filepath.Join(box, "state"), 0o700); err != nil {
				t.Error(err)
			}
			b, _ := encode(h.d.newOwner(false))
			if err := os.WriteFile(filepath.Join(box, "state", "owner.json"), b, 0o600); err != nil {
				t.Error(err)
			}
			refused(t, h.d.restoreChannel(&ops.Operation{ID: "op", Kind: route.KindDelete, State: ops.OpDone, Steps: []ops.Step{{StepSpec: ops.StepSpec{
				Effect: "route.forget-channel", Key: "forget-channel", Spec: `{"route":"new","repo":"` + h.ph + `","inbox":"` + box + `"}`}}}}))
		}},
		"adopt": {try: func(t *testing.T, h *harness) {
			dir, sum := fileInbox(t, h)
			before := len(tree(t, dir))
			refused(t, errOf(h.d.adoptRoute(ctx, "new", AdoptRequest{Inbox: dir, ConfirmPairSHA256: sum}, &AdoptResult{})))
			if len(tree(t, dir)) != before {
				t.Error("the inbox was changed")
			}
		}},
		"held route": {prepare: func(t *testing.T, h *harness) {
			// Another process has the route at the start, and no longer at the stop.
			b, _ := encode(RoutesFile{Version: 1, Routes: map[string]RouteEntry{"new": {Inbox: filepath.Join(h.ph, "repo-r2")}}})
			_ = os.WriteFile(routesPath(h), b, 0o600)
		}, try: func(t *testing.T, h *harness) {
			if err := os.Rename(filepath.Join(h.ph, "repo-r"), filepath.Join(h.ph, "repo-r2")); err != nil {
				t.Error(err)
			}
			h.d.retryHeld()
		}},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.route("r")
			if c.prepare != nil {
				h.stop()
				c.prepare(t, h)
				h.start()
			}
			atStop(h, func() {
				before, err := os.ReadFile(routesPath(h))
				if err != nil {
					t.Error(err)
				}
				c.try(t, h)
				if after, err := os.ReadFile(routesPath(h)); err != nil || string(after) != string(before) {
					t.Errorf("the registry changed: %s, %v", after, err)
				}
				h.d.mu.Lock()
				_, served := h.d.routes["new"]
				h.d.mu.Unlock()
				if served {
					t.Error("a route was started")
				}
			})
			h.stop()
		})
	}
}

// The scheduler goes on with no pending adoption once a stop has its list.
func TestAStoppingDaemonResumesNoAdoption(t *testing.T) {
	h := newHarness(t)
	dir, _, busy := busyAdoption(t, h)
	_, _, owned := h.route("r")
	atStop(h, func() {
		busy.Store(false)
		// One more had ended, and only its entry is left.
		pl := h.d.readPending()
		pl.Inboxes = append(pl.Inboxes, pendingEntry{Inbox: owned, Route: "r"})
		if err := h.d.writePending(pl); err != nil {
			t.Error(err)
		}
		h.d.resumeAdoptions()
		if len(h.d.readPending().Inboxes) != 2 {
			t.Error("the pending list changed")
		}
	})
	h.stop()
	pl := h.d.readPending()
	pl.Inboxes = slices.DeleteFunc(pl.Inboxes, func(e pendingEntry) bool { return e.Route == "r" })
	if err := h.d.writePending(pl); err != nil {
		t.Fatal(err)
	}
	stillPending(t, h, dir)
	h.start()
	if _, e := h.d.route("old"); e != nil {
		t.Fatalf("after the next start: %v", e)
	}
}

// waitingAdoption asks for an adoption whose inbox somebody uses. Its drain
// waits an hour in steps of a minute. It returns when that wait began.
func waitingAdoption(t *testing.T, h *harness) (dir string, busy *atomic.Bool, looks *atomic.Int64, answer <-chan error) {
	t.Helper()
	h.stop()
	looks = &atomic.Int64{}
	dir, sum := fileInbox(t, h)
	busy = &atomic.Bool{}
	busy.Store(true)
	h.cfg.Procs = func() ([]Proc, error) {
		looks.Add(1)
		if busy.Load() {
			return []Proc{{PID: 999999, Command: "herdsman message hold orch-1 x", Env: []string{"HERDSMAN_INBOX=" + dir}}}, nil
		}
		return nil, nil
	}
	waits, end := make(chan struct{}, 1), make(chan struct{})
	t.Cleanup(func() { close(end) })
	h.cfg.DrainWait = time.Hour
	h.cfg.Sleep = func(time.Duration) {
		select {
		case waits <- struct{}{}:
		default:
		}
		select {
		case <-end:
		case <-time.After(time.Minute):
		}
	}
	h.start()
	got := make(chan error, 1)
	go func() { got <- adoptErr(h, "old", dir, sum) }()
	<-waits
	return dir, busy, looks, got
}

// A stop ends the wait of an adoption, which holds the registry. The adoption
// stays pending and the next start finishes it. A create that waited behind it
// is refused.
func TestAStopEndsAWaitingAdoption(t *testing.T) {
	h := newHarness(t)
	dir, busy, looks, answer := waitingAdoption(t, h)
	created := make(chan *APIError, 1)
	go func() { created <- h.d.createRoute(CreateRequest{Repo: "repo", Route: "queued"}, &CreateResult{}) }()
	time.Sleep(50 * time.Millisecond) // the create waits for the registry
	stopped := make(chan struct{})
	go func() { defer close(stopped); h.stop() }()
	endsSoon(t, "the stop", stopped)
	if err := <-answer; err == nil || !strings.Contains(err.Error(), "the daemon is stopping") || !strings.Contains(err.Error(), "stays pending") {
		t.Fatalf("the adoption was answered %v", err)
	}
	if e := <-created; e == nil || !strings.Contains(e.Message, "the daemon is stopping") || exists(filepath.Join(h.ph, "repo-queued")) {
		t.Fatalf("the create that waited: %v", e)
	}
	if n := looks.Load(); n > 2 {
		t.Fatalf("the adoption looked %d times for processes", n)
	}
	stillPending(t, h, dir)
	busy.Store(false)
	h.start()
	if _, e := h.d.route("old"); e != nil {
		t.Fatalf("the next start did not finish the adoption: %v", e)
	}
	if _, e := h.d.route("queued"); e == nil {
		t.Fatal("the refused route is there")
	}
}

// A registration that is under way when the daemon stops ends first, and its
// route is stopped with the others: the next start gets its locks.
func TestAStopWaitsForAnAdoptionThatIsBeingPublished(t *testing.T) {
	h := newHarness(t)
	h.stop()
	dir, sum := fileInbox(t, h)
	reached, release := make(chan struct{}), make(chan struct{})
	h.cfg.Crash = func(p string) {
		if p == "adopt.committed" {
			close(reached)
			<-release
		}
	}
	h.start()
	h.cfg.Crash = nil
	go func() { _ = adoptErr(h, "old", dir, sum) }()
	<-reached
	stopped := make(chan struct{})
	go func() { defer close(stopped); h.stop() }()
	select {
	case <-stopped:
		t.Error("the daemon stopped while an adoption was publishing its route")
	case <-time.After(4 * time.Second): // beyond the drain of the connections
	}
	if held, err := accountLockState(h.home); !held || err != nil {
		t.Errorf("the account lock is free while a writer works: %v", err)
	}
	close(release)
	endsSoon(t, "the stop", stopped)
	h.start()
	if _, e := h.d.route("old"); e != nil {
		t.Fatalf("after the next start: %v", e)
	}
}

// A create announces its route with the epoch of every other, so it waits for
// each route's actor. A stop ends that wait, and still waits for the actor
// itself, which writes, before another daemon may start.
func TestAStopEndsACreateThatWaitsForABlockedRoute(t *testing.T) {
	h := newHarness(t)
	h.route("a")
	release := blockActor(t, h.d.routes["a"])
	created := make(chan *APIError, 1)
	go func() { created <- h.d.createRoute(CreateRequest{Repo: "repo", Route: "b"}, &CreateResult{}) }()
	eventually(t, func() bool { _, e := h.d.route("b"); return e == nil })
	time.Sleep(50 * time.Millisecond) // it goes on to announce the route
	select {
	case e := <-created:
		t.Fatalf("the create did not wait: %v", e)
	default:
	}
	stopped := make(chan struct{})
	go func() { defer close(stopped); h.stop() }()
	select {
	case e := <-created:
		if e != nil {
			t.Errorf("the create that had registered its route: %v", e)
		}
	case <-time.After(testWait):
		t.Error("the create still waits for the blocked route")
	}
	if held, err := accountLockState(h.home); !held || err != nil {
		t.Errorf("the account lock is free while a route still works: %v", err)
	}
	release()
	endsSoon(t, "the stop", stopped)
	h.start()
	for _, name := range []string{"a", "b"} {
		if _, e := h.d.route(name); e != nil {
			t.Fatalf("after the next start: %v", e)
		}
	}
}
