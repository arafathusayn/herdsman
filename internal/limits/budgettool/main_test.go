package main

import (
	"bytes"
	"encoding/json"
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
}
