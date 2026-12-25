package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMessageWatchdogNoArgs(t *testing.T) {
	scrubWatchdogTestEnv(t)
	t.Setenv("HERDSMAN_NAME", "")
	t.Setenv("HERDSMAN_ROUTE", "")
	t.Setenv("HERDSMAN_INBOX", "")
	_, errOut, code := call(t, "message")
	if code != 2 || !strings.Contains(errOut, "HERDSMAN_NAME") {
		t.Fatalf("message with no arguments: code=%d stderr=%q", code, errOut)
	}
}

func TestMessageRouteInvalidWatchdog(t *testing.T) {
	scrubWatchdogTestEnv(t)
	inboxDir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(inboxDir, "state"), 0o700)
	if err := os.WriteFile(filepath.Join(inboxDir, "state", "owner.json"), []byte(`{"owner":"daemon"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	wdDir := t.TempDir()
	_ = os.Chmod(wdDir, 0o700)
	t.Setenv("HERDSMAN_ROUTE", "harbor")
	t.Setenv("HERDSMAN_INBOX", inboxDir)
	t.Setenv("HERDSMAN_WATCHDOG", "bogus")
	t.Setenv("HERDSMAN_WATCHDOG_DIR", wdDir)
	t.Setenv("HERDSMAN_PRIVATE_HOME", t.TempDir())
	_, errOut, code := call(t, "message", "wait")
	if code != 2 || !strings.Contains(errOut, "HERDSMAN_WATCHDOG") {
		t.Fatalf("route message invalid watchdog: code=%d stderr=%q", code, errOut)
	}
	if entries, _ := os.ReadDir(wdDir); len(entries) != 0 {
		t.Fatalf("route message wrote flag files: %v", entries)
	}
}
