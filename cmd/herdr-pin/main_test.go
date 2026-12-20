package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/herdr/herdrpin"
)

const testSchema = `{"protocol":22,"schema_version":1,"schemas":{"request":{"type":"object"},"success_response":{"type":"object"},"error_response":{"type":"object"},"event":{"type":"object"},"subscription_event":{"type":"object"}}}` + "\n"

func shaHex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func testServer(t *testing.T, version, script string, bad map[string]bool) (*httptest.Server, map[string][]byte) {
	t.Helper()
	files := map[string][]byte{}
	host, ok := herdrpin.AssetName(runtime.GOOS, runtime.GOARCH)
	if !ok {
		t.Fatalf("unsupported test host %s/%s", runtime.GOOS, runtime.GOARCH)
	}
	for _, asset := range herdrpin.AssetNames() {
		if asset == host {
			files[asset] = []byte(script)
		} else {
			files[asset] = []byte("payload-" + asset)
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		prefix := "/v" + version + "/"
		if !strings.HasPrefix(r.URL.Path, prefix) {
			http.NotFound(w, r)
			return
		}
		name := strings.TrimPrefix(r.URL.Path, prefix)
		b, ok := files[name]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if bad[name] {
			b = []byte("corrupted-" + name)
		}
		_, _ = w.Write(b)
	}))
	t.Cleanup(srv.Close)
	return srv, files
}

func TestRefreshAndFetch(t *testing.T) {
	script := "#!/bin/sh\nif [ \"$1\" = \"--version\" ]; then echo \"herdr 1.2.3\"; exit 0; fi\ncat <<'EOF'\n" + testSchema + "EOF\n"
	srv, files := testServer(t, "1.2.3", script, nil)
	dir := t.TempDir()
	pinPath := filepath.Join(dir, "pin.json")
	goldenPath := filepath.Join(dir, "schema.golden.json")
	opts := refreshOptions{Version: "1.2.3", Base: srv.URL, PinPath: pinPath, GoldenPath: goldenPath}
	if err := runRefresh(t.Context(), opts); err != nil {
		t.Fatalf("runRefresh: %v", err)
	}
	pinBytes, err := os.ReadFile(pinPath)
	if err != nil {
		t.Fatal(err)
	}
	pin, err := herdrpin.Parse(pinBytes)
	if err != nil {
		t.Fatalf("written pin: %v", err)
	}
	if pin.Version != "1.2.3" || pin.Protocol != 22 {
		t.Fatalf("pin = %+v", pin)
	}
	for asset, b := range files {
		if got, want := pin.Assets[asset], shaHex(b); got != want {
			t.Errorf("%s sha256 = %s, want %s", asset, got, want)
		}
	}
	golden, err := os.ReadFile(goldenPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(golden) != testSchema {
		t.Fatalf("golden = %q, want %q", golden, testSchema)
	}

	out := filepath.Join(dir, "bin", "herdr")
	fetchOpts := fetchOptions{OutPath: out, PinPath: pinPath, Base: srv.URL, GOOS: runtime.GOOS, GOARCH: runtime.GOARCH}
	if err := runFetch(t.Context(), fetchOpts); err != nil {
		t.Fatalf("runFetch: %v", err)
	}
	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != script {
		t.Fatalf("fetched content differs")
	}
	info, err := os.Stat(out)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0o111 == 0 {
		t.Fatalf("fetched file mode %v is not executable", info.Mode().Perm())
	}
}

func TestRefreshRejectsWrongVersion(t *testing.T) {
	script := "#!/bin/sh\nif [ \"$1\" = \"--version\" ]; then echo \"herdr 9.9.9\"; exit 0; fi\ncat <<'EOF'\n" + testSchema + "EOF\n"
	srv, _ := testServer(t, "1.2.3", script, nil)
	dir := t.TempDir()
	pinPath, goldenPath := filepath.Join(dir, "pin.json"), filepath.Join(dir, "schema.golden.json")
	err := runRefresh(t.Context(), refreshOptions{Version: "1.2.3", Base: srv.URL, PinPath: pinPath, GoldenPath: goldenPath})
	if err == nil || !strings.Contains(err.Error(), "version") {
		t.Fatalf("runRefresh error = %v, want version mismatch", err)
	}
	for _, p := range []string{pinPath, goldenPath} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("%s exists after failed refresh", p)
		}
	}
}

func TestRefreshRejectsUnsupportedSchema(t *testing.T) {
	script := "#!/bin/sh\nif [ \"$1\" = \"--version\" ]; then echo \"herdr 1.2.3\"; exit 0; fi\necho '{\"protocol\":22,\"schema_version\":1,\"schemas\":{\"request\":{\"type\":\"string\",\"minLength\":1}}}'\n"
	srv, _ := testServer(t, "1.2.3", script, nil)
	dir := t.TempDir()
	pinPath, goldenPath := filepath.Join(dir, "pin.json"), filepath.Join(dir, "schema.golden.json")
	err := runRefresh(t.Context(), refreshOptions{Version: "1.2.3", Base: srv.URL, PinPath: pinPath, GoldenPath: goldenPath})
	if err == nil || !strings.Contains(err.Error(), "minLength") {
		t.Fatalf("runRefresh error = %v, want unsupported keyword", err)
	}
	if _, err := os.Stat(goldenPath); !os.IsNotExist(err) {
		t.Error("golden written after failed refresh")
	}
}

func TestRefreshRequiresVersion(t *testing.T) {
	if err := runRefresh(t.Context(), refreshOptions{Version: "", Base: "http://127.0.0.1:1"}); err == nil {
		t.Fatal("runRefresh accepted an empty version")
	}
	if err := runRefresh(t.Context(), refreshOptions{Version: "v1.2.3", Base: "http://127.0.0.1:1"}); err == nil {
		t.Fatal("runRefresh accepted a v-prefixed version")
	}
}

func TestFetchRejectsHashMismatch(t *testing.T) {
	script := "#!/bin/sh\necho herdr 1.2.3\n"
	host, ok := herdrpin.AssetName(runtime.GOOS, runtime.GOARCH)
	if !ok {
		t.Skipf("unsupported host %s/%s", runtime.GOOS, runtime.GOARCH)
	}
	srv, files := testServer(t, "1.2.3", script, map[string]bool{host: true})
	assets := map[string]string{}
	for _, asset := range herdrpin.AssetNames() {
		assets[asset] = shaHex(files[asset])
	}
	pin := herdrpin.Pin{Version: "1.2.3", Protocol: 22, Assets: assets}
	pinBytes, err := json.MarshalIndent(pin, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	pinPath := filepath.Join(dir, "pin.json")
	if err := os.WriteFile(pinPath, append(pinBytes, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "herdr")
	err = runFetch(t.Context(), fetchOptions{OutPath: out, PinPath: pinPath, Base: srv.URL, GOOS: runtime.GOOS, GOARCH: runtime.GOARCH})
	if err == nil || !strings.Contains(err.Error(), "sha256") {
		t.Fatalf("runFetch error = %v, want sha256 mismatch", err)
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Error("out file exists after hash mismatch")
	}
}
