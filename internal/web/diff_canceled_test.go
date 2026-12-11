package web

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
)

// A run whose context ended is an error, not an answer: routeDiffs carries
// each git failure in its source, so the marshal alone would succeed and
// the caller would keep a partial body as a good read.
func TestComputeRouteDiffReportsACanceledRun(t *testing.T) {
	f := newFixture(t)
	st := f.hub.Current()
	if len(st.Routes) == 0 {
		t.Fatal("no route to read")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	b, err := computeRouteDiff(ctx, &st.Routes[0], f.hub.Current)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("a run past its context returned %d bytes and err %v", len(b), err)
	}
	if b != nil {
		t.Fatalf("returned %d bytes beside the error", len(b))
	}
}

// A computation that ended with its context is not cached: its waiters get
// the error, and the next poll runs git again instead of reading the partial
// body as a 200.
func TestRouteDiffDoesNotCacheACanceledRun(t *testing.T) {
	f := newFixture(t)
	id := routeID(f.routeDir, "t-2026-10-24")
	prev := diffCompute
	var runs atomic.Int32
	diffCompute = func(_ context.Context, rv *RouteView, snap func() State) ([]byte, error) {
		if runs.Add(1) == 1 {
			// The shape of a run that outlived the shared deadline.
			canceled, cancel := context.WithCancel(context.Background())
			cancel()
			return prev(canceled, rv, snap)
		}
		return []byte(`{"sources":[]}`), nil
	}
	t.Cleanup(func() { diffCompute = prev })

	res := f.request(t, http.MethodGet, "/api/route/diff?route="+id, "", f.authed)
	f.srv.diffMu.Lock()
	cached := 0
	if a := f.srv.diffs[id]; a != nil {
		cached = len(a.b)
	}
	f.srv.diffMu.Unlock()
	if cached != 0 {
		t.Fatalf("the canceled run's %d-byte body was cached as a good read", cached)
	}
	if res.StatusCode != http.StatusInternalServerError {
		t.Fatalf("canceled run = %d, want 500", res.StatusCode)
	}
	if res := f.request(t, http.MethodGet, "/api/route/diff?route="+id, "", f.authed); res.StatusCode != http.StatusOK {
		t.Fatalf("next poll = %d, want a run of its own", res.StatusCode)
	}
	if n := runs.Load(); n != 2 {
		t.Fatalf("%d git runs, want 2", n)
	}
}
