package web

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/herdr"
)

// release is a channel closed once, so a test may release a blocked fake
// server early and t.Cleanup can release it again safely.
type release struct {
	ch   chan struct{}
	once sync.Once
}

func newRelease() *release { return &release{ch: make(chan struct{})} }

func (r *release) close() { r.once.Do(func() { close(r.ch) }) }

// blockingSnapshot makes the fake herdr's snapshot answer wait until the
// release, so a refresh stays in flight for a known span.
func blockingSnapshot(t *testing.T, f *fixture) (entered chan struct{}, rel *release) {
	t.Helper()
	entered = make(chan struct{}, 64)
	rel = newRelease()
	t.Cleanup(rel.close)
	f.herdr.Handle("session.snapshot", func(map[string]any) (any, string) {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-rel.ch
		return map[string]any{"snapshot": map[string]any{
			"version": pinnedHerdrVersion, "protocol": pinnedHerdrProtocol, "focused_tab_id": "w1:t2",
			"panes":  []map[string]any{{"pane_id": "w1:p1", "tab_id": "w1:t1", "workspace_id": "w1"}},
			"agents": []map[string]any{{"pane_id": "w1:p1", "tab_id": "w1:t1", "name": "orch", "agent_status": "idle"}},
		}}, ""
	})
	return entered, rel
}

// A current read must not wait behind an in-flight refresh: while a slow
// snapshot holds the refresh lock, Current returns the state it has.
func TestHubFreshDoesNotBlockBehindRefresh(t *testing.T) {
	f := newFixture(t)
	f.hub.every = time.Hour
	entered, rel := blockingSnapshot(t, f)
	done := make(chan struct{})
	go func() { f.hub.refresh(context.Background()); close(done) }()
	<-entered
	// The refresh is in flight and holds refreshMu.
	start := time.Now()
	_ = f.hub.Current()
	if d := time.Since(start); d > 50*time.Millisecond {
		t.Fatalf("Current waited %s behind an in-flight refresh", d)
	}
	rel.close()
	<-done
}

// N callers that all find the state stale share one refresh: the one that
// takes the refresh lock re-checks staleness first, so the others read the
// result it wrote instead of running the snapshot again.
func TestHubStaleCallersShareOneRefresh(t *testing.T) {
	f := newFixture(t)
	f.hub.every = 20 * time.Millisecond
	time.Sleep(30 * time.Millisecond) // the hub is now stale
	var snaps atomic.Int32
	f.herdr.Handle("session.snapshot", func(map[string]any) (any, string) {
		snaps.Add(1)
		time.Sleep(50 * time.Millisecond)
		return map[string]any{"snapshot": map[string]any{"version": pinnedHerdrVersion, "protocol": pinnedHerdrProtocol}}, ""
	})
	// Hold every caller at the point where it has found the state stale,
	// until all of them are there: they then race for the refresh, as
	// simultaneous requests do.
	const callers = 4
	var arrived sync.WaitGroup
	arrived.Add(callers)
	barrier := make(chan struct{})
	prev := staleBarrier
	staleBarrier = func() {
		arrived.Done()
		arrived.Wait()
		<-barrier
	}
	t.Cleanup(func() { staleBarrier = prev })

	start := countSnapshots(f)
	var wg sync.WaitGroup
	for range callers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = f.hub.Current()
		}()
	}
	arrived.Wait()
	close(barrier)
	wg.Wait()
	if n := countSnapshots(f) - start; n != 1 {
		t.Fatalf("%d refreshes for %d simultaneous stale callers, want 1", n, callers)
	}
	if n := snaps.Load(); n != 1 {
		t.Fatalf("%d snapshot answers, want 1", n)
	}
}

// An empty hub has nothing to serve: a stale read must block until the
// first snapshot completes, not return the zero State.
func TestHubEmptyStaleReadWaitsForFirstSnapshot(t *testing.T) {
	f := newFixture(t)
	h := NewHub(herdr.New(f.herdr.Socket), pinnedPong(), nil)
	h.every = time.Hour
	rel := newRelease()
	t.Cleanup(rel.close)
	entered := make(chan struct{}, 4)
	f.herdr.Handle("session.snapshot", func(map[string]any) (any, string) {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-rel.ch
		return map[string]any{"snapshot": map[string]any{"version": pinnedHerdrVersion, "protocol": pinnedHerdrProtocol, "focused_tab_id": "w1:t1"}}, ""
	})
	got := make(chan State, 1)
	go func() { got <- h.Current() }()
	<-entered
	select {
	case s := <-got:
		t.Fatalf("an empty hub served a state before its first snapshot: %+v", s)
	case <-time.After(50 * time.Millisecond):
	}
	rel.close()
	select {
	case s := <-got:
		if s.Snapshot.FocusedTabID == nil || *s.Snapshot.FocusedTabID != "w1:t1" {
			t.Fatalf("state = %+v", s)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the stale read never returned")
	}
}

// A snapshot that ended a moment ago is fresh even before the interval has
// passed only when one has been taken: loaded is what makes an empty hub
// stale however recently a failed refresh bumped the clock.
func TestHubEmptyIsAlwaysStale(t *testing.T) {
	f := newFixture(t)
	h := NewHub(herdr.New(f.herdr.Socket), pinnedPong(), nil)
	h.every = time.Hour
	if h.loaded.Load() {
		t.Fatal("a new hub reports a loaded snapshot")
	}
	h.last.Store(time.Now().UnixNano()) // as if a refresh had just ended
	if h.loaded.Load() {
		t.Fatal("the clock alone made the hub loaded")
	}
	if time.Since(time.Unix(0, h.last.Load())) >= h.every {
		t.Fatal("the clock test would call this stale anyway; the test proves nothing")
	}
}

// The entries frame a connecting browser reads is built on the connect, not
// on every logged entry: an entry drops it and the next connect rebuilds it.
func TestHubEntryFrameIsBuiltOnConnect(t *testing.T) {
	f := newFixture(t)
	f.hub.Log(Entry{At: time.Now(), Source: "web", Kind: "prompt", Text: "hello"})
	f.hub.mu.Lock()
	built := f.hub.entryEnc
	f.hub.mu.Unlock()
	if built != nil {
		t.Fatalf("Log built the connect frame: %s", built)
	}
	ch, _, entries := f.hub.subscribe()
	f.hub.unsubscribe(ch)
	if !strings.Contains(string(entries), "hello") {
		t.Fatalf("connect frame = %s", entries)
	}
}

// The debounce in the run loop coalesces a burst of refresh requests.
func TestHubRefreshDebounceCoalescesBurst(t *testing.T) {
	f := newFixture(t)
	f.hub.every = time.Hour
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { f.hub.Run(ctx); close(done) }()
	waitUntil(t, func() bool { return f.herdr.Subscribers() == 2 })
	start := countSnapshots(f)
	for range 20 {
		f.hub.Refresh()
	}
	waitUntil(t, func() bool { return countSnapshots(f) > start })
	time.Sleep(300 * time.Millisecond)
	if n := countSnapshots(f) - start; n > 2 {
		t.Fatalf("%d refreshes for a burst of 20 requests, want at most 2", n)
	}
	cancel()
	<-done
}
