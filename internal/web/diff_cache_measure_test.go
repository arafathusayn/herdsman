package web

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/route"
)

// TestDiffCacheRetainedBytes reports how many body bytes the diff cache
// keeps after reading every route the hub holds at its 8 MiB size: the
// number the byte cap bounds. It names no new identifier, so the same test
// measures the build before the bound and the one after it.
func TestDiffCacheRetainedBytes(t *testing.T) {
	const bodyLen = 8 << 20
	f := newFixture(t)
	for i := 1; i < maxRoutes; i++ {
		dir := filepath.Join(filepath.Dir(f.routeDir), fmt.Sprintf("m%02d-2026-10-24", i))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, route.RouteFile), []byte(routeMD), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	f.hub.refresh(context.Background())
	views := f.hub.Current().Routes
	if len(views) != maxRoutes {
		t.Fatalf("%d routes held, want %d", len(views), maxRoutes)
	}

	prev := diffCompute
	diffCompute = func(context.Context, *RouteView, func() State) ([]byte, error) {
		b := make([]byte, bodyLen) // one body per route, as the git reads return
		for i := range b {
			b[i] = 'y'
		}
		return b, nil
	}
	t.Cleanup(func() { diffCompute = prev })

	var before runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	for i := range views {
		if _, err := f.srv.diffFor(context.Background(), &views[i]); err != nil {
			t.Fatal(err)
		}
	}
	total, kept := 0, 0
	f.srv.diffMu.Lock()
	for _, a := range f.srv.diffs {
		if a.b != nil {
			total += len(a.b)
			kept++
		}
	}
	f.srv.diffMu.Unlock()
	var after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&after)
	t.Logf("%d routes of %d bytes: %d bodies, %d bytes retained; heap %.1f MiB -> %.1f MiB",
		len(views), bodyLen, kept, total,
		float64(before.HeapAlloc)/(1<<20), float64(after.HeapAlloc)/(1<<20))
	if total == 0 {
		t.Fatal("the cache kept nothing: the measurement means nothing")
	}
}

// BenchmarkDiffCacheHit is what a reused answer costs a poll: the map read
// and the ttl check, returned before any sweep; a miss is what runs the
// sweep of the answers past their ttl.
func BenchmarkDiffCacheHit(b *testing.B) {
	s := &Server{diffs: map[string]*diffAnswer{}, diffSlots: make(chan struct{}, 1), diffTTL: time.Hour}
	prev := diffCompute
	diffCompute = func(context.Context, *RouteView, func() State) ([]byte, error) {
		return []byte(`{"sources":[]}`), nil
	}
	defer func() { diffCompute = prev }()
	rv := &RouteView{ID: "bench"}
	if _, err := s.diffFor(context.Background(), rv); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := s.diffFor(context.Background(), rv); err != nil {
			b.Fatal(err)
		}
	}
}
