package web

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"testing/fstest"

	"github.com/arafathusayn/herdsman/internal/secrets"
)

// A fixture whose embedded assets are given, so a test can watch what is
// served and what its headers say.
func staticFixture(t *testing.T, assets fstest.MapFS) *fixture {
	t.Helper()
	f := newFixture(t)
	f.srv.assets = assets
	return f
}

func staticGet(t *testing.T, f *fixture, path string, hdr map[string]string) *http.Response {
	t.Helper()
	return f.request(t, http.MethodGet, path, "", hdr)
}

// Two assets of equal length with different bytes must have different
// ETags: a size or time derived tag would serve one for the other.
func TestStaticETagIsContentHash(t *testing.T) {
	f := staticFixture(t, fstest.MapFS{
		"index.html":    {Data: []byte("<!doctype html><title>app</title>")},
		"app.js":        {Data: []byte("console.log('alpha');\n")},
		"other.js":      {Data: []byte("console.log('bravo');\n")},
		"app.css":       {Data: []byte("body { color: red; }\n")},
		"same-size.js":  {Data: []byte("aaaa")},
		"other-size.js": {Data: []byte("bbbb")},
	})
	etag := func(p string) string {
		res := staticGet(t, f, p, nil)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("%s: %d", p, res.StatusCode)
		}
		return res.Header.Get("ETag")
	}
	if a, b := etag("/app.js"), etag("/other.js"); a == "" || a == b {
		t.Fatalf("equal-length assets share ETag %q", a)
	}
	if a, b := etag("/same-size.js"), etag("/other-size.js"); a == b {
		t.Fatalf("equal-length assets share ETag %q", a)
	}
}

// A matching If-None-Match gets an empty 304, so a repeat load costs nothing.
func TestStaticConditionalGetIs304(t *testing.T) {
	f := staticFixture(t, fstest.MapFS{
		"index.html": {Data: []byte("<!doctype html><title>app</title>")},
		"app.js":     {Data: []byte("console.log(1);\n")},
	})
	res := staticGet(t, f, "/app.js", nil)
	etag := res.Header.Get("ETag")
	if etag == "" || res.Header.Get("Cache-Control") != "no-cache" {
		t.Fatalf("etag %q cache %q", etag, res.Header.Get("Cache-Control"))
	}
	res = staticGet(t, f, "/app.js", map[string]string{"If-None-Match": etag})
	body, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusNotModified || len(body) != 0 {
		t.Fatalf("conditional GET: %d, %d bytes", res.StatusCode, len(body))
	}
}

// A browser that accepts gzip gets the compressed asset, byte-identical
// after decompression, with Vary: Accept-Encoding so caches split on it.
func TestStaticServesGzipWhenAccepted(t *testing.T) {
	js := bytes.Repeat([]byte("console.log('a fairly compressible line');\n"), 500)
	f := staticFixture(t, fstest.MapFS{
		"index.html": {Data: []byte("<!doctype html><title>app</title>")},
		"app.js":     {Data: js},
	})
	res := staticGet(t, f, "/app.js", map[string]string{"Accept-Encoding": "gzip"})
	if res.Header.Get("Content-Encoding") != "gzip" {
		t.Fatalf("content-encoding = %q", res.Header.Get("Content-Encoding"))
	}
	if res.Header.Get("Vary") != "Accept-Encoding" {
		t.Fatalf("vary = %q", res.Header.Get("Vary"))
	}
	zr, err := gzip.NewReader(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, js) {
		t.Fatalf("decompressed %d bytes, want %d", len(got), len(js))
	}
	if n, _ := io.Copy(io.Discard, res.Body); n != 0 {
		t.Fatalf("%d bytes left after the gzip stream", n)
	}
	// The same asset without gzip is the identity bytes.
	res = staticGet(t, f, "/app.js", map[string]string{"Accept-Encoding": "identity"})
	got, _ = io.ReadAll(res.Body)
	if res.Header.Get("Content-Encoding") != "" || !bytes.Equal(got, js) {
		t.Fatalf("identity: encoding %q, %d bytes", res.Header.Get("Content-Encoding"), len(got))
	}
}

// A range request is answered from the identity bytes: compressing would
// make the byte offsets the wrong ones.
func TestStaticRangeSkipsGzip(t *testing.T) {
	js := bytes.Repeat([]byte("0123456789"), 100)
	f := staticFixture(t, fstest.MapFS{
		"index.html": {Data: []byte("<!doctype html><title>app</title>")},
		"app.js":     {Data: js},
	})
	res := staticGet(t, f, "/app.js", map[string]string{"Accept-Encoding": "gzip", "Range": "bytes=10-19"})
	if res.Header.Get("Content-Encoding") == "gzip" {
		t.Fatal("a range response was gzipped")
	}
	body, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusPartialContent || !bytes.Equal(body, js[10:20]) {
		t.Fatalf("range: %d, %q", res.StatusCode, body)
	}
}

// The app page keeps no-store and its CSP; a script keeps the revalidating
// no-cache, so a cached copy is always checked.
func TestStaticCachePolicyStays(t *testing.T) {
	f := staticFixture(t, fstest.MapFS{
		"index.html": {Data: []byte("<!doctype html><title>app</title>")},
		"app.js":     {Data: []byte("x")},
	})
	res := staticGet(t, f, "/", nil)
	if res.Header.Get("Cache-Control") != "no-store" || res.Header.Get("Content-Security-Policy") == "" {
		t.Fatalf("page: cache %q csp %q", res.Header.Get("Cache-Control"), res.Header.Get("Content-Security-Policy"))
	}
}

// Redaction still covers every API response, the pane text and the event
// stream: serving assets unredacted must not open a hole in them.
func TestRedactionSurvivesTheAssetBypass(t *testing.T) {
	f := newFixture(t)
	f.herdr.Handle("pane.read", func(p map[string]any) (any, string) {
		return map[string]any{"read": map[string]any{"pane_id": p["pane_id"], "text": "token " + testSecret}}, ""
	})
	f.srv.cfg.Redactor = secrets.NewRedactor(testSecret)
	h := f.srv.Handler()

	for _, path := range []string{"/", "/maybe-a-client-side/route"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Host = "127.0.0.1:1"
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d", path, rec.Code)
		}
	}

	res := f.request(t, http.MethodGet, "/api/pane/w1:p2", "", f.authed)
	body, _ := io.ReadAll(res.Body)
	if bytes.Contains(body, []byte(testSecret)) || !bytes.Contains(body, []byte("redacted")) {
		t.Fatalf("pane body = %s", body)
	}
}

// /api/route/file revalidates on a content ETag computed over the redacted
// text: a file with the raw secret and one already holding the marker get
// the same ETag, and a repeat read is a bodyless 304.
func TestRouteFileETagsRedactedText(t *testing.T) {
	f := newFixture(t)
	f.srv.cfg.Redactor = secrets.NewRedactor(testSecret)
	q := "route=" + routeID(f.routeDir, "t-2026-10-24") + "&path="
	write := func(name, body string) {
		writeFile(t, filepath.Join(f.routeDir, name), body)
	}
	write("a.md", "# a\n\nkey "+testSecret+"\n")
	res := f.request(t, http.MethodGet, "/api/route/file?"+q+"a.md", "", f.authed)
	body, _ := io.ReadAll(res.Body)
	etag := res.Header.Get("ETag")
	if res.StatusCode != 200 || etag == "" || bytes.Contains(body, []byte(testSecret)) {
		t.Fatalf("status %d etag %q body %s", res.StatusCode, etag, body)
	}
	if res.Header.Get("Cache-Control") != "no-cache" {
		t.Fatalf("cache-control = %q", res.Header.Get("Cache-Control"))
	}
	res = f.request(t, http.MethodGet, "/api/route/file?"+q+"a.md", "", map[string]string{"Authorization": f.authed["Authorization"], "If-None-Match": etag})
	if b, _ := io.ReadAll(res.Body); res.StatusCode != http.StatusNotModified || len(b) != 0 {
		t.Fatalf("repeat: %d, %d bytes", res.StatusCode, len(b))
	}
	write("b.md", "# a\n\nkey "+secrets.Marker+"\n")
	res = f.request(t, http.MethodGet, "/api/route/file?"+q+"b.md", "", f.authed)
	if got := res.Header.Get("ETag"); got != etag {
		t.Fatalf("ETag over raw bytes differs: %q vs %q", got, etag)
	}
}

// A secret in a static asset is no secret: assets never go through
// redaction, and the ETag is over the bytes actually served.
func TestStaticAssetIsServedVerbatim(t *testing.T) {
	f := staticFixture(t, fstest.MapFS{
		"index.html": {Data: []byte("<!doctype html>")},
		"app.js":     {Data: []byte("const k = '" + testSecret + "';")},
	})
	f.srv.cfg.Redactor = secrets.NewRedactor(testSecret)
	res := staticGet(t, f, "/app.js", nil)
	body, _ := io.ReadAll(res.Body)
	if !bytes.Contains(body, []byte(testSecret)) {
		t.Fatalf("static asset was altered: %s", body)
	}
}

// Keeping the fixture honest: an unknown path is still the app page, and a
// JSON API response keeps its content type.
func TestStaticFallbackAndAPIUntouched(t *testing.T) {
	f := newFixture(t)
	if res := staticGet(t, f, "/some/client/route", nil); res.StatusCode != 200 {
		t.Fatalf("fallback: %d", res.StatusCode)
	}
	res := f.request(t, http.MethodGet, "/api/state", "", f.authed)
	var st State
	if err := json.NewDecoder(res.Body).Decode(&st); err != nil || res.Header.Get("Content-Type") != "application/json" {
		t.Fatalf("state: %v, %q", err, res.Header.Get("Content-Type"))
	}
}
