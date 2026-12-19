package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunCheckStripsOneLeadingDoubleDash(t *testing.T) {
	t.Setenv("HERDSMAN_LOCK", filepath.Join(t.TempDir(), "lock"))
	t.Setenv("HERDSMAN_PROBES", "off")
	route := t.TempDir()
	t.Setenv("HERDSMAN_ROUTE_FOLDER", route)

	_, errOut, code := call(t, "run-check", "--", "true")
	if code != 0 {
		t.Fatalf("run-check -- true: exit %d, stderr %q", code, errOut)
	}
	traceCode, out, traceErr := runTraceArgs(route, "--json")
	if traceCode != 0 {
		t.Fatalf("trace: exit %d: %s", traceCode, traceErr)
	}
	if !strings.Contains(out, `"name": "true"`) || strings.Contains(out, `"name": "check"`) {
		t.Fatalf("check span does not name the program: %s", out)
	}
}

func TestRunCheckBareDoubleDashIsUsageError(t *testing.T) {
	t.Setenv("HERDSMAN_LOCK", filepath.Join(t.TempDir(), "lock"))
	t.Setenv("HERDSMAN_PROBES", "off")
	t.Setenv("HERDSMAN_ROUTE_FOLDER", "")

	_, bareErr, bareCode := call(t, "run-check", "--")
	_, noArgErr, noArgCode := call(t, "run-check")
	if bareCode != noArgCode || bareCode != 64 {
		t.Fatalf("run-check --: exit %d, no args: exit %d", bareCode, noArgCode)
	}
	if bareErr != noArgErr || !strings.Contains(bareErr, "usage: herdsman run-check [--] <command> [args]") {
		t.Fatalf("run-check -- stderr %q, want %q", bareErr, noArgErr)
	}
}

func TestRunCheckDoubleDashEscapesPublishFlag(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "--publish")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("HERDSMAN_LOCK", filepath.Join(t.TempDir(), "lock"))
	t.Setenv("HERDSMAN_PROBES", "off")
	t.Setenv("HERDSMAN_ROUTE_FOLDER", "")

	_, errOut, code := call(t, "run-check", "--", "--publish")
	if code != 0 {
		t.Fatalf("run-check -- --publish: exit %d, stderr %q", code, errOut)
	}
}

func TestRunCheckWithoutDoubleDashStillRuns(t *testing.T) {
	t.Setenv("HERDSMAN_LOCK", filepath.Join(t.TempDir(), "lock"))
	t.Setenv("HERDSMAN_PROBES", "off")
	t.Setenv("HERDSMAN_ROUTE_FOLDER", "")

	if _, errOut, code := call(t, "run-check", "true"); code != 0 {
		t.Fatalf("run-check true: exit %d, stderr %q", code, errOut)
	}
}
