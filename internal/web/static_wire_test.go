package web

import (
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestStaticWireSize measures what a browser downloads for the built app's
// index.js: the identity bytes, the gzip form when the handler has one, and
// a revalidation. It needs the app built into internal/web/dist (`make web`);
// a checkout without it has no asset to measure.
func TestStaticWireSize(t *testing.T) {
	assets, err := fs.Sub(dist, "dist")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fs.Stat(assets, "index.js"); err != nil {
		t.Skip("internal/web/dist/index.js is not built: run make web")
	}
	srv := NewServer(nil, nil, nil, Config{Token: "wire-size"})
	srv.assets = assets
	h := srv.Handler()
	get := func(hdr map[string]string) (int, *http.Response) {
		req := httptest.NewRequest(http.MethodGet, "/index.js", nil)
		req.Host = "127.0.0.1"
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		res := rec.Result()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("GET /index.js: %d", res.StatusCode)
		}
		b, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatal(err)
		}
		return len(b), res
	}
	identity, res := get(map[string]string{"Accept-Encoding": "identity"})
	compressed, gzRes := get(map[string]string{"Accept-Encoding": "gzip"})
	gzipped := 0
	if gzRes.Header.Get("Content-Encoding") == "gzip" {
		gzipped = compressed
	}
	notModified := 0
	if etag := res.Header.Get("ETag"); etag != "" {
		req := httptest.NewRequest(http.MethodGet, "/index.js", nil)
		req.Host = "127.0.0.1"
		req.Header.Set("Accept-Encoding", "identity")
		req.Header.Set("If-None-Match", etag)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotModified {
			t.Fatalf("conditional GET /index.js: %d, want 304", rec.Code)
		}
		notModified = rec.Body.Len()
	}
	t.Logf("index.js: identity %d B; gzip %d B; 304 %d B", identity, gzipped, notModified)
}
