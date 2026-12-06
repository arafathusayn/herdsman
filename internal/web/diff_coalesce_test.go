package web

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"sync"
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
