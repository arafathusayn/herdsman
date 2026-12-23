package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRouteLogAcceptsRouteDirectory(t *testing.T) {
	now = func() time.Time { return time.Date(2026, 10, 25, 7, 5, 0, 0, time.Local) }
	t.Cleanup(func() { now = time.Now })

	dir := t.TempDir()
	p := filepath.Join(dir, "00-route.md")
	if err := os.WriteFile(p, []byte("# route\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, errOut, code := call(t, "route", "log", dir, "hello from dir"); code != 0 {
		t.Fatalf("route log dir: exit %d, stderr %q", code, errOut)
	}
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != "# route\n- 07:05 hello from dir\n" {
		t.Fatalf("file = %q", b)
	}
	if _, errOut, code := call(t, "route", "log", p, "hello from file"); code != 0 {
		t.Fatalf("route log file: exit %d, stderr %q", code, errOut)
	}
	b, _ = os.ReadFile(p)
	if string(b) != "# route\n- 07:05 hello from dir\n- 07:05 hello from file\n" {
		t.Fatalf("file = %q", b)
	}
}

func TestRouteLogExplicitFilePathPreserved(t *testing.T) {
	now = func() time.Time { return time.Date(2026, 10, 25, 7, 5, 0, 0, time.Local) }
	t.Cleanup(func() { now = time.Now })

	dir := t.TempDir()
	p := filepath.Join(dir, "other.md")
	if err := os.WriteFile(p, []byte("# other\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, errOut, code := call(t, "route", "log", p, "explicit"); code != 0 {
		t.Fatalf("route log explicit file: exit %d, stderr %q", code, errOut)
	}
	b, _ := os.ReadFile(p)
	if string(b) != "# other\n- 07:05 explicit\n" {
		t.Fatalf("file = %q", b)
	}
}

func TestRouteLogRejectsDirectoryWithoutRegularRouteFile(t *testing.T) {
	empty := t.TempDir()
	_, errOut, code := call(t, "route", "log", empty, "hello")
	if code != 2 || !strings.HasPrefix(errOut, "usage: herdsman route log") {
		t.Fatalf("empty dir: exit %d, stderr %q", code, errOut)
	}

	notFile := t.TempDir()
	if err := os.Mkdir(filepath.Join(notFile, "00-route.md"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, errOut, code = call(t, "route", "log", notFile, "hello")
	if code != 2 || !strings.HasPrefix(errOut, "usage: herdsman route log") {
		t.Fatalf("00-route.md is a dir: exit %d, stderr %q", code, errOut)
	}
}

func TestRouteLogEmptyMessageAndMissingArgsExit2(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "00-route.md"), []byte("# route\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"route", "log", dir, ""},
		{"route", "log", dir},
		{"route", "log"},
	} {
		_, errOut, code := call(t, args...)
		if code != 2 || !strings.HasPrefix(errOut, "usage: herdsman route log") {
			t.Errorf("%v: exit %d, stderr %q", args, code, errOut)
		}
	}
}
