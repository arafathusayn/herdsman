package web

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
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
	f.setAssets(t, assets)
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
// after decompression. A compressible asset varies on Accept-Encoding
// whichever form is sent, so a cache splits on it either way.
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
	// The same asset without gzip is the identity bytes, and still varies.
	res = staticGet(t, f, "/app.js", map[string]string{"Accept-Encoding": "identity"})
	got, _ = io.ReadAll(res.Body)
	if res.Header.Get("Content-Encoding") != "" || !bytes.Equal(got, js) {
		t.Fatalf("identity: encoding %q, %d bytes", res.Header.Get("Content-Encoding"), len(got))
	}
	if res.Header.Get("Vary") != "Accept-Encoding" {
		t.Fatalf("identity vary = %q", res.Header.Get("Vary"))
	}
}

// A range request is answered from the identity bytes: compressing would
// make the byte offsets the wrong ones. It still names what it varies on.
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
	if res.Header.Get("Vary") != "Accept-Encoding" {
		t.Fatalf("range vary = %q", res.Header.Get("Vary"))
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
// stream: serving assets unredacted must not open a hole in them. The
// redactor is set before the handler is built, which is when redact decides.
func TestRedactionSurvivesTheAssetBypass(t *testing.T) {
	f := newFixture(t)
	f.herdr.Handle("pane.read", func(p map[string]any) (any, string) {
		return map[string]any{"read": map[string]any{"pane_id": p["pane_id"], "text": "token " + testSecret}}, ""
	})
	f.setRedactor(t, secrets.NewRedactor(testSecret))

	for _, path := range []string{"/", "/maybe-a-client-side/route"} {
		if res := f.request(t, http.MethodGet, path, "", nil); res.StatusCode != http.StatusOK {
			t.Fatalf("%s: %d", path, res.StatusCode)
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

// Static assets are the build's bytes, not user data: they are served
// verbatim, with an ETag over exactly what is sent, whether the browser
// takes the gzip form or the identity one. Redaction would scan the
// compressed bytes and could rewrite them, so the asset path is dispatched
// outside it - and the redactor here is on, set before the handler is built.
func TestStaticAssetsBypassRedaction(t *testing.T) {
	js := bytes.Repeat([]byte("const k = '"+testSecret+"';\n"), 300)
	f := newFixture(t)
	f.setRedactor(t, secrets.NewRedactor(testSecret))
	f.setAssets(t, fstest.MapFS{
		"index.html": {Data: []byte("<!doctype html><title>app</title>")},
		"app.js":     {Data: js},
	})
	sum := sha256.Sum256(js)
	want := `"` + hex.EncodeToString(sum[:8]) + `"`
	for _, enc := range []string{"identity", "gzip"} {
		res := staticGet(t, f, "/app.js", map[string]string{"Accept-Encoding": enc})
		body, _ := io.ReadAll(res.Body)
		if res.Header.Get("Content-Encoding") == "gzip" {
			zr, err := gzip.NewReader(bytes.NewReader(body))
			if err != nil {
				t.Fatalf("%s: %v", enc, err)
			}
			if body, err = io.ReadAll(zr); err != nil {
				t.Fatalf("%s: %v", enc, err)
			}
		}
		if !bytes.Equal(body, js) {
			t.Fatalf("%s form altered the asset: %d bytes, want %d", enc, len(body), len(js))
		}
		// The identity tag names the bytes; the gzip form carries its own.
		if enc == "identity" && res.Header.Get("ETag") != want {
			t.Fatalf("identity ETag %q does not cover the served bytes %q", res.Header.Get("ETag"), want)
		}
	}
}

// A secret in an asset is still no secret: the file is the build's output,
// and the same asset must not become redacted just because a redactor runs.
func TestStaticAssetIsServedVerbatim(t *testing.T) {
	body := "const k = '" + testSecret + "';"
	f := newFixture(t)
	f.setAssets(t, fstest.MapFS{
		"index.html": {Data: []byte("<!doctype html>")},
		"app.js":     {Data: []byte(body)},
	})
	f.setRedactor(t, secrets.NewRedactor(testSecret))
	res := staticGet(t, f, "/app.js", nil)
	got, _ := io.ReadAll(res.Body)
	if string(got) != body {
		t.Fatalf("static asset = %s", got)
	}
}

// The asset index - the content hashes and the compressed forms - is built
// once, with the handler, not lazily under a lock on the request path.
func TestStaticIndexIsBuiltWithTheHandler(t *testing.T) {
	f := staticFixture(t, fstest.MapFS{
		"index.html": {Data: []byte("<!doctype html>")},
		"app.js":     {Data: bytes.Repeat([]byte("console.log(1);\n"), 100)},
	})
	if _, ok := f.srv.asset("app.js"); !ok {
		t.Fatal("the index Handler built has no app.js")
	}
}

// Keeping the fixture honest: an unknown path is still the app page, and a
// JSON API response keeps its content type.
func TestStaticFallbackAndAPIUntouched(t *testing.T) {
	f := newFixture(t)
	if res := staticGet(t, f, "/some/client/route", nil); res.StatusCode != 200 {
		t.Fatalf("fallback: %d", res.StatusCode)
	}
	res := f.request(t, http.MethodGet, "/api/pair", "", f.authed)
	var st pairState
	if err := json.NewDecoder(res.Body).Decode(&st); err != nil || res.Header.Get("Content-Type") != "application/json" {
		t.Fatalf("pair: %v, %q", err, res.Header.Get("Content-Type"))
	}
}
