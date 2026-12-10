package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/route"
)

// Concurrent polls of one route's diff share one run of git, and a repeat
// within the short TTL is served from it; past the TTL the next asks again.
func TestRouteDiffCoalescesAndCaches(t *testing.T) {
	f := newFixture(t)
	id := routeID(f.routeDir, "t-2026-10-24")
	s := f.srv
	prev := diffCompute
	var mu sync.Mutex
	var runs int
	diffCompute = func(ctx context.Context, rv *RouteView, snap func() State) ([]byte, error) {
		mu.Lock()
		runs++
		mu.Unlock()
		time.Sleep(30 * time.Millisecond)
		return prev(ctx, rv, snap)
	}
	t.Cleanup(func() { diffCompute = prev })
	count := func() int { mu.Lock(); defer mu.Unlock(); return runs }

	var wg sync.WaitGroup
	begin := make(chan struct{})
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-begin
			if res := f.request(t, http.MethodGet, "/api/route/diff?route="+id, "", f.authed); res.StatusCode != 200 {
				t.Errorf("status %d", res.StatusCode)
			}
		}()
	}
	close(begin)
	wg.Wait()
	if n := count(); n != 1 {
		t.Fatalf("%d git runs for 4 concurrent polls, want 1", n)
	}
	// Within the TTL: no new run.
	if res := f.request(t, http.MethodGet, "/api/route/diff?route="+id, "", f.authed); res.StatusCode != 200 {
		t.Fatalf("status %d", res.StatusCode)
	}
	if n := count(); n != 1 {
		t.Fatalf("%d git runs inside the TTL, want still 1", n)
	}
	// Past the TTL: one new run, and its answer is served.
	s.diffTTL = time.Millisecond
	time.Sleep(5 * time.Millisecond)
	if res := f.request(t, http.MethodGet, "/api/route/diff?route="+id, "", f.authed); res.StatusCode != 200 {
		t.Fatalf("status %d", res.StatusCode)
	}
	if n := count(); n != 2 {
		t.Fatalf("%d git runs after the TTL, want 2", n)
	}
}

// A changed tree is not hidden by the TTL: it bounds how stale an answer
// may be, not whether git ever runs again.
func TestRouteDiffETagFollowsTheBranch(t *testing.T) {
	f := newFixture(t)
	id := routeID(f.routeDir, "t-2026-10-24")
	res := f.request(t, http.MethodGet, "/api/route/diff?route="+id, "", f.authed)
	first := res.Header.Get("ETag")
	if first == "" {
		t.Fatal("no ETag")
	}
	f.srv.diffTTL = 0
	// The fixture's project is not a repository, so write it as one: the
	// branch name in the source changes the ETag.
	proj := filepath.Dir(filepath.Dir(f.routeDir))
	gitIn(t, proj, "init", "-q", "-b", "main")
	writeFile(t, filepath.Join(proj, "a.txt"), "a\n")
	gitIn(t, proj, "add", ".")
	gitIn(t, proj, "commit", "-q", "-m", "base")
	res = f.request(t, http.MethodGet, "/api/route/diff?route="+id, "", f.authed)
	if got := res.Header.Get("ETag"); got == first {
		t.Fatal("the ETag did not follow the tree's change")
	}
}

// The shared run serves every caller, so it may not carry one caller's
// cancellation: a tab that closes must not hand every other tab an empty
// diff, nor cache one as a good read.
func TestRouteDiffSurvivesLeaderCancellation(t *testing.T) {
	f := newFixture(t)
	id := routeID(f.routeDir, "t-2026-10-24")
	prev := diffCompute
	entered := make(chan struct{}, 8)
	release := newRelease()
	var cancelled atomic.Bool
	diffCompute = func(ctx context.Context, rv *RouteView, snap func() State) ([]byte, error) {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-release.ch
		if ctx.Err() != nil {
			cancelled.Store(true)
			return nil, ctx.Err()
		}
		return []byte(`{"sources":[]}`), nil
	}
	t.Cleanup(func() { diffCompute = prev; release.close() })

	// The leader: a browser whose tab is closed mid-run.
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, f.http.URL+"/api/route/diff?route="+id, nil)
	req.Header.Set("Authorization", f.authed["Authorization"])
	go func() {
		if res, err := http.DefaultClient.Do(req); err == nil {
			_, _ = io.Copy(io.Discard, res.Body)
			_ = res.Body.Close()
		}
	}()
	<-entered
	cancel()

	// A healthy waiter joins the run the leader started.
	type answer struct {
		code int
		body []byte
	}
	got := make(chan answer, 1)
	go func() {
		res, err := http.DefaultClient.Do(mustRequest(t, f, "/api/route/diff?route="+id))
		if err != nil {
			got <- answer{code: -1}
			return
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		got <- answer{code: res.StatusCode, body: b}
	}()
	time.Sleep(100 * time.Millisecond) // the waiter is on the run
	release.close()
	a := <-got
	if a.code != http.StatusOK {
		t.Fatalf("waiter got %d, want 200", a.code)
	}
	var body struct {
		Sources []DiffSource `json:"sources"`
	}
	if err := json.Unmarshal(a.body, &body); err != nil || body.Sources == nil {
		t.Fatalf("waiter body = %s, %v", a.body, err)
	}
	if cancelled.Load() {
		t.Fatal("the shared run carried the leader's cancellation")
	}
	// The answer is cached as a good read, so the next poll is served too.
	if res := f.request(t, http.MethodGet, "/api/route/diff?route="+id, "", f.authed); res.StatusCode != http.StatusOK {
		t.Fatalf("next poll = %d", res.StatusCode)
	}
}

// mustRequest builds an authenticated request at the fixture's server.
func mustRequest(t *testing.T, f *fixture, path string) *http.Request {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, f.http.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range f.authed {
		req.Header.Set(k, v)
	}
	return req
}

// A failed run is the caller's answer, not the next one's: the next poll
// runs git again instead of serving the error for the TTL.
func TestRouteDiffFailureIsNotCached(t *testing.T) {
	f := newFixture(t)
	id := routeID(f.routeDir, "t-2026-10-24")
	prev := diffCompute
	var calls atomic.Int32
	diffCompute = func(ctx context.Context, rv *RouteView, snap func() State) ([]byte, error) {
		if calls.Add(1) == 1 {
			return nil, errors.New("git is unavailable")
		}
		return []byte(`{"sources":[]}`), nil
	}
	t.Cleanup(func() { diffCompute = prev })
	if res := f.request(t, http.MethodGet, "/api/route/diff?route="+id, "", f.authed); res.StatusCode != http.StatusInternalServerError {
		t.Fatalf("failed run = %d, want 500", res.StatusCode)
	}
	if res := f.request(t, http.MethodGet, "/api/route/diff?route="+id, "", f.authed); res.StatusCode != http.StatusOK {
		t.Fatalf("next poll = %d, want a new run", res.StatusCode)
	}
}

// A run that panics still ends its flight: the panic becomes the run's
// answer and publishes from a defer, so a waiter is answered instead of
// waiting out its whole deadline, the next poll runs git again, and the
// route's entry can be pruned. net/http recovers the panic on the leader's
// own connection, which is why the leader never reaches its return.
func TestRouteDiffPanicEndsTheFlight(t *testing.T) {
	f := newFixture(t)
	id := routeID(f.routeDir, "t-2026-10-24")
	prev := diffCompute
	entered := make(chan struct{}, 8)
	release := newRelease()
	var calls atomic.Int32
	diffCompute = func(ctx context.Context, rv *RouteView, snap func() State) ([]byte, error) {
		if calls.Add(1) == 1 {
			select {
			case entered <- struct{}{}:
			default:
			}
			<-release.ch
			panic("a git read blew up")
		}
		return []byte(`{"sources":[]}`), nil
	}
	t.Cleanup(func() { diffCompute = prev; release.close() })

	// The leader: its run panics, and net/http drops its connection.
	go func() {
		if res, err := http.DefaultClient.Do(mustRequest(t, f, "/api/route/diff?route="+id)); err == nil {
			_ = res.Body.Close()
		}
	}()
	<-entered

	// A second tab joins the run and waits for it to end. It must be told
	// what happened well before its own deadline: a flight left open by the
	// panic would hold it for the full timeout.
	got := make(chan int, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		res, err := http.DefaultClient.Do(mustRequest(t, f, "/api/route/diff?route="+id).WithContext(ctx))
		if err != nil {
			got <- -1
			return
		}
		defer res.Body.Close()
		got <- res.StatusCode
	}()
	time.Sleep(100 * time.Millisecond) // the waiter is on the run
	release.close()
	if code := <-got; code != http.StatusInternalServerError {
		t.Fatalf("waiter got %d, want the panic as the run's answer (500)", code)
	}
	// The failed run is not cached: the next poll runs git again.
	if res := f.request(t, http.MethodGet, "/api/route/diff?route="+id, "", f.authed); res.StatusCode != http.StatusOK {
		t.Fatalf("next poll = %d, want a fresh run", res.StatusCode)
	}
	// And with no flight left behind, the route's answer can be pruned.
	if err := os.Remove(filepath.Join(f.routeDir, route.RouteFile)); err != nil {
		t.Fatal(err)
	}
	f.hub.refresh(context.Background())
	if res := f.request(t, http.MethodGet, "/api/route/diff?route="+id, "", f.authed); res.StatusCode != http.StatusNotFound {
		t.Fatalf("vanished route = %d, want 404", res.StatusCode)
	}
	f.srv.diffMu.Lock()
	_, kept := f.srv.diffs[id]
	f.srv.diffMu.Unlock()
	if kept {
		t.Fatal("the panicked run left the route's entry cached")
	}
}

// A waiter reads the run it waited on, never a later one: a failed run lets
// the next caller lead at once, and the waiters must not race that write.
func TestRouteDiffWaitersReadTheirOwnRun(t *testing.T) {
	f := newFixture(t)
	id := routeID(f.routeDir, "t-2026-10-24")
	prev := diffCompute
	var calls atomic.Int32
	diffCompute = func(ctx context.Context, rv *RouteView, snap func() State) ([]byte, error) {
		if calls.Add(1)%2 == 0 {
			return nil, errors.New("boom")
		}
		time.Sleep(5 * time.Millisecond)
		return []byte(`{"sources":[]}`), nil
	}
	t.Cleanup(func() { diffCompute = prev })
	for range 20 {
		var wg sync.WaitGroup
		for range 20 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				res := f.request(t, http.MethodGet, "/api/route/diff?route="+id, "", f.authed)
				switch res.StatusCode {
				case http.StatusOK, http.StatusInternalServerError:
				default:
					t.Errorf("status %d", res.StatusCode)
				}
			}()
		}
		wg.Wait()
	}
}

// Waiters on a run hold no diff slot: polls of another route are not queued
// behind tabs of the first.
func TestRouteDiffWaitersHoldNoSlot(t *testing.T) {
	f := newFixture(t)
	f.srv.diffSlots = make(chan struct{}, 2)
	other := filepath.Join(filepath.Dir(f.routeDir), "other-2026-10-25")
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(other, route.RouteFile), []byte(routeMD), 0o644); err != nil {
		t.Fatal(err)
	}
	f.hub.refresh(context.Background())
	lead, second := routeID(f.routeDir, "t-2026-10-24"), routeID(other, "other-2026-10-25")

	prev := diffCompute
	entered := make(chan struct{}, 8)
	release := newRelease()
	diffCompute = func(ctx context.Context, rv *RouteView, snap func() State) ([]byte, error) {
		if rv.ID == lead {
			select {
			case entered <- struct{}{}:
			default:
			}
			<-release.ch
		}
		return []byte(`{"sources":[]}`), nil
	}
	t.Cleanup(func() { diffCompute = prev; release.close() })

	go func() {
		if res, err := http.DefaultClient.Do(mustRequest(t, f, "/api/route/diff?route="+lead)); err == nil {
			_ = res.Body.Close()
		}
	}()
	<-entered
	// A second tab of the same route: it only waits on the leader.
	go func() {
		if res, err := http.DefaultClient.Do(mustRequest(t, f, "/api/route/diff?route="+lead)); err == nil {
			_ = res.Body.Close()
		}
	}()
	time.Sleep(100 * time.Millisecond) // the waiter is on the run

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, f.http.URL+"/api/route/diff?route="+second, nil)
	req.Header.Set("Authorization", f.authed["Authorization"])
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("another route's poll waited behind the first tab: %v", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("another route = %d, want 200", res.StatusCode)
	}
	release.close()
}

// A route that goes away takes its cached diff with it.
func TestRouteDiffPrunesVanishedRoutes(t *testing.T) {
	f := newFixture(t)
	id := routeID(f.routeDir, "t-2026-10-24")
	if res := f.request(t, http.MethodGet, "/api/route/diff?route="+id, "", f.authed); res.StatusCode != http.StatusOK {
		t.Fatalf("diff = %d", res.StatusCode)
	}
	if err := os.Remove(filepath.Join(f.routeDir, route.RouteFile)); err != nil {
		t.Fatal(err)
	}
	f.hub.refresh(context.Background())
	if res := f.request(t, http.MethodGet, "/api/route/diff?route="+id, "", f.authed); res.StatusCode != http.StatusNotFound {
		t.Fatalf("vanished route = %d, want 404", res.StatusCode)
	}
	f.srv.diffMu.Lock()
	_, kept := f.srv.diffs[id]
	f.srv.diffMu.Unlock()
	if kept {
		t.Fatal("the vanished route's diff is still cached")
	}
}

// The hub reads a route folder's file list once per refresh: the parse's
// walk is the one the view uses, not overwritten by a second walk.
func TestHubRefreshesRouteFilesOnce(t *testing.T) {
	f := newFixture(t)
	prev := listRouteFiles
	var n int
	listRouteFiles = func(dir string) []route.File { n++; return prev(dir) }
	t.Cleanup(func() { listRouteFiles = prev })
	f.hub.refresh(context.Background())
	if n != 1 {
		t.Fatalf("%d file walks for one route in one refresh, want 1", n)
	}
}

// A file added to a nested reports/ folder still shows on the next refresh,
// even though the route file did not change.
func TestHubSeesANestedFileWithoutARouteEdit(t *testing.T) {
	f := newFixture(t)
	if err := os.MkdirAll(filepath.Join(f.routeDir, "reports"), 0o755); err != nil {
		t.Fatal(err)
	}
	if routeFilePresent(f, "reports/r-1.md") {
		t.Fatal("present before it was written")
	}
	writeFile(t, filepath.Join(f.routeDir, "reports", "r-1.md"), "# r\n")
	f.hub.refresh(context.Background())
	if !routeFilePresent(f, "reports/r-1.md") {
		t.Fatal("a nested file did not show")
	}
}

// An expired answer is released when any route's diff is read, not only
// when its own route asks again: the ttl bounds how long the body is kept,
// not only how long it is reused.
func TestRouteDiffReleasesAnExpiredBody(t *testing.T) {
	f := newFixture(t)
	other := filepath.Join(filepath.Dir(f.routeDir), "other-2026-10-25")
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(other, route.RouteFile), []byte(routeMD), 0o644); err != nil {
		t.Fatal(err)
	}
	f.hub.refresh(context.Background())
	first, second := routeID(f.routeDir, "t-2026-10-24"), routeID(other, "other-2026-10-25")

	prev := diffCompute
	body := bytes.Repeat([]byte("x"), 1<<20)
	diffCompute = func(context.Context, *RouteView, func() State) ([]byte, error) { return body, nil }
	t.Cleanup(func() { diffCompute = prev })

	if res := f.request(t, http.MethodGet, "/api/route/diff?route="+first, "", f.authed); res.StatusCode != http.StatusOK {
		t.Fatalf("first = %d", res.StatusCode)
	}
	f.srv.diffMu.Lock()
	kept := len(f.srv.diffs[first].b)
	f.srv.diffMu.Unlock()
	if kept != len(body) {
		t.Fatalf("%d bytes cached, want %d", kept, len(body))
	}

	f.srv.diffTTL = time.Millisecond
	time.Sleep(5 * time.Millisecond)

	// Another route's read: the first route's answer has expired.
	if res := f.request(t, http.MethodGet, "/api/route/diff?route="+second, "", f.authed); res.StatusCode != http.StatusOK {
		t.Fatalf("second = %d", res.StatusCode)
	}
	f.srv.diffMu.Lock()
	kept = len(f.srv.diffs[first].b)
	fresh := len(f.srv.diffs[second].b)
	f.srv.diffMu.Unlock()
	if kept != 0 {
		t.Fatalf("%d bytes retained after their ttl expired, want 0", kept)
	}
	if fresh != len(body) {
		t.Fatalf("the fresh answer of another route was dropped too: %d bytes", fresh)
	}
}

// The bytes the cache keeps are bounded: one multi-worktree route can reach
// several MiB, and a route folder of them must not pin every body.
func TestRouteDiffCacheByteCap(t *testing.T) {
	const (
		cap      = 32 << 20 // what diffCacheBytes promises
		bodySize = 12 << 20
	)
	f := newFixture(t)
	for _, name := range []string{"other-2026-10-25", "third-2026-10-26"} {
		dir := filepath.Join(filepath.Dir(f.routeDir), name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, route.RouteFile), []byte(routeMD), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	f.hub.refresh(context.Background())
	var ids []string
	for _, rv := range f.hub.Current().Routes {
		ids = append(ids, rv.ID)
	}
	if len(ids) != 3 {
		t.Fatalf("%d routes, want 3", len(ids))
	}

	prev := diffCompute
	diffCompute = func(_ context.Context, rv *RouteView, _ func() State) ([]byte, error) {
		b := make([]byte, bodySize) // each route's body is its own allocation
		copy(b, rv.ID)
		return b, nil
	}
	t.Cleanup(func() { diffCompute = prev })

	// Concurrent callers, so the cap holds while bodies are being stored.
	var wg sync.WaitGroup
	for _, id := range ids {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if res := f.request(t, http.MethodGet, "/api/route/diff?route="+id, "", f.authed); res.StatusCode != http.StatusOK {
				t.Errorf("diff = %d", res.StatusCode)
			}
		}()
	}
	wg.Wait()

	total, kept := 0, 0
	f.srv.diffMu.Lock()
	for _, a := range f.srv.diffs {
		if a.b != nil {
			total += len(a.b)
			kept++
		}
	}
	f.srv.diffMu.Unlock()
	if total > cap {
		t.Fatalf("%d bytes of diff bodies retained, above the %d-byte cap", total, cap)
	}
	if kept == 0 {
		t.Fatal("every body was dropped: the cap was never exercised")
	}
}

// routeFilePresent says whether the first route's view lists p.
func routeFilePresent(f *fixture, p string) bool {
	for _, rv := range f.hub.Current().Routes {
		for _, file := range rv.Files {
			if file.Path == p {
				return true
			}
		}
	}
	return false
}
