package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeToolSummary(t *testing.T, path string, i int) {
	t.Helper()
	sum := map[string]any{
		"schema": 1, "run_id": "run-" + string(rune('a'+i)), "os": "linux", "arch": "amd64",
		"runner_image": "ubuntu/24.04", "go_version": "go1.27.5",
		"scenarios": []any{map[string]any{
			"command": "wait", "scenario": "idle", "window_ms": 20000, "repeats": 3, "status": "ok",
			"median": map[string]any{"cpu_ms_median": 10 + i, "peak_rss_bytes_median": 100 << 20,
				"growth_bytes_median": 1 << 20, "fds_median": 4},
		}},
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	data, err := json.MarshalIndent(sum, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func makeToolArtifacts(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for i := 0; i < 5; i++ {
		writeToolSummary(t, filepath.Join(root, "job-"+string(rune('a'+i)), "job-summary.json"), i)
	}
	return root
}

func TestRunWritesAtomicallyAndReplaces(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "budgets.json")
	if err := os.WriteFile(out, []byte("old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	rc := run([]string{"-in", makeToolArtifacts(t), "-out", out}, &stderr)
	if rc != 0 {
		t.Fatalf("run rc=%d stderr=%s", rc, stderr.String())
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(data, []byte(`"command": "wait"`)) || strings.Contains(string(data), "old") {
		t.Errorf("output = %s", data)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".budgets-") {
			t.Errorf("leftover temp file %s", e.Name())
		}
	}
}

func TestRunFailureLeavesOutputAndNoTemp(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "budgets.json")
	if err := os.WriteFile(out, []byte("keep\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	if rc := run([]string{"-in", filepath.Join(dir, "missing"), "-out", out}, &stderr); rc != 1 {
		t.Errorf("missing input rc = %d; want 1", rc)
	}
	if !strings.Contains(stderr.String(), "missing") {
		t.Errorf("stderr = %q", stderr.String())
	}
	kept, err := os.ReadFile(out)
	if err != nil || string(kept) != "keep\n" {
		t.Errorf("output after failed run = %q, %v; want keep", kept, err)
	}
	outDir := filepath.Join(dir, "outdir")
	if err := os.Mkdir(outDir, 0o755); err != nil {
		t.Fatal(err)
	}
	stderr.Reset()
	if rc := run([]string{"-in", makeToolArtifacts(t), "-out", outDir}, &stderr); rc != 1 {
		t.Errorf("directory output rc = %d; want 1", rc)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".budgets-") {
			t.Errorf("leftover temp file %s after rename failure", e.Name())
		}
	}
	if rc := run([]string{"-badflag"}, &stderr); rc != 2 {
		t.Errorf("bad flag rc = %d; want 2", rc)
	}
	stderr.Reset()
	outExtra := filepath.Join(dir, "extra-out.json")
	if rc := run([]string{"-in", makeToolArtifacts(t), "-out", outExtra, "extra.json"}, &stderr); rc != 2 {
		t.Errorf("extra positional arg rc = %d; want 2", rc)
	}
	if !strings.Contains(stderr.String(), "unexpected arguments") {
		t.Errorf("extra positional arg stderr = %q; want unexpected arguments", stderr.String())
	}
}

func TestRunMarshalAndCreateErrors(t *testing.T) {
	dir := t.TempDir()
	root := makeToolArtifacts(t)
	// Make every CPU median huge so the computed budget is +Inf and JSON
	// marshalling fails.
	paths, err := filepath.Glob(filepath.Join(root, "job-*", "job-summary.json"))
	if err != nil || len(paths) != 5 {
		t.Fatalf("paths = %v, %v", paths, err)
	}
	for _, big := range paths {
		data, err := os.ReadFile(big)
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := json.Unmarshal(data, &m); err != nil {
			t.Fatal(err)
		}
		sc := m["scenarios"].([]any)[0].(map[string]any)
		sc["median"].(map[string]any)["cpu_ms_median"] = 1e308
		data, _ = json.Marshal(m)
		if err := os.WriteFile(big, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var stderr bytes.Buffer
	if rc := run([]string{"-in", root, "-out", filepath.Join(dir, "out.json")}, &stderr); rc != 1 {
		t.Errorf("infinite budget rc = %d; want 1", rc)
	}
	if !strings.Contains(stderr.String(), "overflows") {
		t.Errorf("stderr = %q; want overflow error", stderr.String())
	}
	origMarshal := marshalIndent
	marshalIndent = func(any, string, string) ([]byte, error) {
		return nil, errors.New("injected marshal error")
	}
	stderr.Reset()
	rc := run([]string{"-in", makeToolArtifacts(t), "-out", filepath.Join(dir, "out.json")}, &stderr)
	marshalIndent = origMarshal
	if rc != 1 {
		t.Errorf("marshal failure rc = %d; want 1", rc)
	}
	if !strings.Contains(stderr.String(), "injected marshal error") {
		t.Errorf("stderr = %q; want injected marshal error", stderr.String())
	}
	stderr.Reset()
	if rc := run([]string{"-in", makeToolArtifacts(t), "-out", filepath.Join(dir, "no", "out.json")}, &stderr); rc != 1 {
		t.Errorf("missing output dir rc = %d; want 1", rc)
	}
}

func TestWriteAtomicFailuresCleanUpTemp(t *testing.T) {
	cases := []struct {
		name    string
		breakFn func()
		restore func()
	}{
		{"write", func() { writeTemp = func(*os.File, []byte) (int, error) { return 0, errors.New("write") } }, func() { writeTemp = func(f *os.File, p []byte) (int, error) { return f.Write(p) } }},
		{"chmod", func() { chmodTemp = func(*os.File, os.FileMode) error { return errors.New("chmod") } }, func() { chmodTemp = func(f *os.File, mode os.FileMode) error { return f.Chmod(mode) } }},
		{"sync", func() { syncTemp = func(*os.File) error { return errors.New("sync") } }, func() { syncTemp = func(f *os.File) error { return f.Sync() } }},
		{"close", func() {
			closeTemp = func(f *os.File) error { _ = f.Close(); return errors.New("close") }
		}, func() { closeTemp = func(f *os.File) error { return f.Close() } }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			out := filepath.Join(dir, "out.json")
			tc.breakFn()
			err := writeAtomic(out, []byte("data\n"))
			tc.restore()
			if err == nil {
				t.Fatal("writeAtomic succeeded")
			}
			entries, err := os.ReadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range entries {
				if strings.HasPrefix(e.Name(), ".budgets-") {
					t.Errorf("leftover temp file %s", e.Name())
				}
			}
		})
	}
}

func TestRunRefusedTableLeavesOutput(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "budgets.json")
	if err := os.WriteFile(out, []byte("keep\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	orig := marshalIndent
	marshalIndent = func(v any, prefix, indent string) ([]byte, error) {
		return []byte(`{"schema":1}`), nil
	}
	defer func() { marshalIndent = orig }()
	var stderr bytes.Buffer
	if rc := run([]string{"-in", makeToolArtifacts(t), "-out", out}, &stderr); rc != 1 {
		t.Fatalf("refused table rc = %d; want 1; stderr=%s", rc, stderr.String())
	}
	got, err := os.ReadFile(out)
	if err != nil || string(got) != "keep\n" {
		t.Errorf("output after refused table = %q, %v; want keep", got, err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".budgets-") {
			t.Errorf("leftover temp file %s", e.Name())
		}
	}
}

func TestWriteAtomicRenameDirectory(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "out.json")
	if err := os.Mkdir(out, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeAtomic(out, []byte("data\n")); err == nil {
		t.Fatal("writeAtomic over a directory succeeded")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".budgets-") {
			t.Errorf("leftover temp file %s", e.Name())
		}
	}
}
