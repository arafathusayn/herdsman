package main

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/limits"
	"github.com/arafathusayn/herdsman/internal/watchdog"
)

func scrubWatchdogTestEnv(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("TMPDIR", t.TempDir())
	t.Setenv("HERDSMAN_PRIVATE_HOME", filepath.Join(home, ".herdsman-private"))
	t.Setenv("HERDSMAN_STATE_DIR", "")
	t.Setenv("HERDSMAN_STATE", filepath.Join(t.TempDir(), "state"))
	t.Setenv("HERDSMAN_REPORTS", t.TempDir())
	t.Setenv("HERDSMAN_LOCK", filepath.Join(t.TempDir(), "checks.lock"))
	t.Setenv("LOCK", filepath.Join(t.TempDir(), "input.lock"))
	t.Setenv("LOG", filepath.Join(t.TempDir(), "checkpointer.log"))
	t.Setenv("HERDR_SOCKET_PATH", filepath.Join(t.TempDir(), "absent.sock"))
	t.Setenv("HERDSMAN_WATCHDOG_DIR", "")
}

func TestWatchdogHelpIgnoresBadEnv(t *testing.T) {
	dir := t.TempDir()
	cases := [][]string{
		{"web", "--help"},
		{"wait", "--help"},
		{"watch", "--help"},
		{"watch", "implementers", "--help"},
		{"run-check", "--help"},
		{"checkpointer", "--help"},
		{"message", "wait", "--help"},
		{"message", "courier", "--help"},
		{"message", "card-watch", "--help"},
		{"notice", "wait", "--help"},
		{"daemon", "--help"},
		{"daemon", "run", "--help"},
		{"mcp", "--help"},
		{"launch", "--help"},
	}
	for _, args := range cases {
		t.Run(strings.Join(args, "_"), func(t *testing.T) {
			scrubWatchdogTestEnv(t)
			t.Setenv("HERDSMAN_WATCHDOG", "bogus")
			t.Setenv("HERDSMAN_WATCHDOG_DIR", dir)
			out, errOut, code := call(t, args...)
			if code != 0 {
				t.Fatalf("%v --help exit %d, stderr %q", args, code, errOut)
			}
			if out == "" {
				t.Fatalf("%v --help printed nothing", args)
			}
			if strings.Contains(out, "HERDSMAN_WATCHDOG must be") || strings.Contains(errOut, "HERDSMAN_WATCHDOG") {
				t.Fatalf("%v --help failed on bad env: out %q err %q", args, out, errOut)
			}
			if entries, _ := os.ReadDir(dir); len(entries) != 0 {
				t.Fatalf("%v --help wrote flag files: %v", args, entries)
			}
		})
	}
}

func TestWatchdogEntryPointsInvalidEnv(t *testing.T) {
	cases := []struct {
		name string
		args []string
		env  map[string]string
	}{
		{"web", []string{"web"}, nil},
		{"wait", []string{"wait"}, nil},
		{"watch", []string{"watch", "implementers"}, nil},
		{"run-check-publish", []string{"run-check", "--publish", "1"}, nil},
		{"checkpointer", []string{"checkpointer"}, map[string]string{"TARGET": "w1:p1"}},
		{"message-wait", []string{"message", "wait"}, nil},
		{"message-courier", []string{"message", "courier"}, nil},
		{"message-card-watch", []string{"message", "card-watch"}, nil},
		{"notice-wait", []string{"notice", "wait"}, nil},
		{"daemon-run", []string{"daemon", "--json", "run"}, map[string]string{"HERDSMAN_PRIVATE_HOME": ""}},
		{"mcp", []string{"mcp"}, nil},
		{"launch-view", []string{"launch", "--view", "descriptor"}, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			scrubWatchdogTestEnv(t)
			dir := t.TempDir()
			t.Setenv("HERDSMAN_WATCHDOG", "bogus")
			t.Setenv("HERDSMAN_WATCHDOG_DIR", dir)
			for k, v := range c.env {
				if v == "" && k == "HERDSMAN_PRIVATE_HOME" {
					v = t.TempDir()
				}
				t.Setenv(k, v)
			}
			_, errOut, code := call(t, c.args...)
			if code != 2 || !strings.Contains(errOut, "HERDSMAN_WATCHDOG") {
				t.Fatalf("%v: exit %d, stderr %q; want exit 2 with HERDSMAN_WATCHDOG", c.args, code, errOut)
			}
			if entries, _ := os.ReadDir(dir); len(entries) != 0 {
				t.Fatalf("%v invalid env wrote flag files: %v", c.args, entries)
			}
		})
	}
	t.Run("non-monitored untouched", func(t *testing.T) {
		scrubWatchdogTestEnv(t)
		dir := t.TempDir()
		t.Setenv("HERDSMAN_WATCHDOG", "bogus")
		t.Setenv("HERDSMAN_WATCHDOG_DIR", dir)
		t.Setenv("TARGET", "w1:p1")
		for _, args := range [][]string{
			{"message", "status"},
			{"checkpointer", "--probe"},
			{"daemon", "status", "--private-home", t.TempDir()},
		} {
			_, errOut, _ := call(t, args...)
			if strings.Contains(errOut, "HERDSMAN_WATCHDOG") {
				t.Fatalf("%v validated non-monitored watchdog env: %q", args, errOut)
			}
			if entries, _ := os.ReadDir(dir); len(entries) != 0 {
				t.Fatalf("%v wrote flag files: %v", args, entries)
			}
		}
	})
}

func TestMessageWatchdogKey(t *testing.T) {
	dir := t.TempDir()
	inboxDir := filepath.Join(dir, "inbox")
	if err := os.MkdirAll(filepath.Join(inboxDir, "state"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(inboxDir, "state", "owner.json"), []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{
		"HERDSMAN_INBOX":        inboxDir,
		"HERDSMAN_PRIVATE_HOME": filepath.Join(dir, "private"),
		"HOME":                  dir,
	}
	getenv := func(k string) string { return env[k] }
	route, rest, asJSON, ok := daemonPath([]string{"--json", "--route", "r", "wait"}, getenv)
	if route != "r" || strings.Join(rest, ",") != "wait" || !asJSON || !ok {
		t.Fatalf("daemonPath(daemon wait) = %q %v %v %v", route, rest, asJSON, ok)
	}
	key, monitored := messageWatchdogKey(rest, ok)
	if !monitored || key != "message wait daemon" {
		t.Fatalf("daemon wait key = %q %v", key, monitored)
	}
	fileInbox := filepath.Join(dir, "file-inbox")
	if err := os.MkdirAll(fileInbox, 0o755); err != nil {
		t.Fatal(err)
	}
	env["HERDSMAN_INBOX"] = fileInbox
	route, rest, asJSON, ok = daemonPath([]string{"--route", "r", "--json", "wait"}, getenv)
	if route != "r" || strings.Join(rest, ",") != "wait" || !asJSON || ok {
		t.Fatalf("daemonPath(file wait) = %q %v %v %v", route, rest, asJSON, ok)
	}
	key, monitored = messageWatchdogKey(rest, ok)
	if !monitored || key != "message wait" {
		t.Fatalf("file wait key = %q %v", key, monitored)
	}
	for _, action := range []string{"courier", "card-watch"} {
		route, rest, asJSON, ok := daemonPath([]string{"--json", action}, getenv)
		if route != "" || strings.Join(rest, ",") != action || !asJSON || ok {
			t.Fatalf("daemonPath(%s) = %q %v %v %v", action, route, rest, asJSON, ok)
		}
		key, monitored := messageWatchdogKey(rest, ok)
		if !monitored || key != "message "+action {
			t.Fatalf("%s key = %q %v", action, key, monitored)
		}
	}
	if key, monitored := messageWatchdogKey([]string{"status"}, false); monitored || key != "" {
		t.Fatalf("status key = %q %v", key, monitored)
	}
}

// unsetenv takes a setting away for the test.
func unsetenv(t *testing.T, name string) {
	t.Helper()
	t.Setenv(name, "")
	if err := os.Unsetenv(name); err != nil {
		t.Fatal(err)
	}
}

func fixedNow(t *testing.T) {
	t.Helper()
	old := now
	now = func() time.Time { return time.Date(2026, 12, 21, 12, 0, 0, 0, time.Local) }
	t.Cleanup(func() { now = old })
}

// useBudgets watches this process against a table of the test.
func useBudgets(t *testing.T, b limits.WatchdogBudget) {
	t.Helper()
	oldBudgets, oldInterval, oldExit, oldKill := watchdogTestBudgets, watchdogTestInterval, watchdogExit, watchdogKill
	t.Cleanup(func() {
		watchdogTestBudgets, watchdogTestInterval, watchdogExit, watchdogKill = oldBudgets, oldInterval, oldExit, oldKill
	})
	watchdogTestBudgets, watchdogTestInterval = watchdogBudgets(b), 10*time.Millisecond
	watchdogKill = func(code int) { t.Errorf("the process was cut off with %d", code) }
}

// waitSettings is a waiter that makes one pass over an agent that is not there.
func waitSettings(t *testing.T) {
	t.Helper()
	scrubWatchdogTestEnv(t)
	fixedNow(t)
	t.Setenv("HERDSMAN_IMPLEMENTERS", "im-a")
	t.Setenv("HERDSMAN_PANE_im_a", "w9:p1")
	t.Setenv("HERDSMAN_REVIEWER_PANE", "w9:p2")
	t.Setenv("HERDSMAN_STATUS_SPECS", "im-a:w9:p1:")
	t.Setenv("DEADLINE", "0")
	t.Setenv("POLL", "1")
}

func TestWatchdogWarnsAndGoesOn(t *testing.T) {
	waitSettings(t)
	now = time.Now
	t.Setenv("DEADLINE", "3")
	t.Setenv("HERDSMAN_WATCHDOG", "warn")
	useBudgets(t, limits.WatchdogBudget{PeakRSSBytes: 1})
	watchdogExit = func(code int) { t.Errorf("warn ended the process with %d", code) }
	out, errOut, code := call(t, "wait")
	// The waiter reports flags, its own too, and ends with the report as usual.
	if code != 0 || !strings.Contains(out, "HEALTH watchdog wait RSS ") {
		t.Fatalf("wait ended with %d, %q", code, out)
	}
	for _, want := range []string{watchdog.Notice + "\n", "herdsman watchdog: wait RSS=", " budget=1B ", "(warning only)\n"} {
		if strings.Count(errOut, want) != 1 {
			t.Errorf("stderr has not one %q: %q", want, errOut)
		}
	}
	if flags := watchdog.ReadFlags(watchdog.ResolveDir(os.Getenv, "")); len(flags) != 0 {
		t.Errorf("a usual end left flags %q", flags)
	}
}

// Without a budget for this machine one line says so, and the command works.
func TestWatchdogWithoutABudgetSaysItOnce(t *testing.T) {
	waitSettings(t)
	useBudgets(t, limits.WatchdogBudget{})
	for _, mode := range []string{"warn", "exit"} {
		t.Setenv("HERDSMAN_WATCHDOG", mode)
		out, errOut, code := call(t, "wait")
		if code != 0 || !strings.Contains(out, "TICK") {
			t.Fatalf("%s: wait ended with %d, %q", mode, code, out)
		}
		want := watchdog.Notice + "; nothing is watched: there is no budget for wait on " + runtime.GOOS + "/" + runtime.GOARCH + "\n"
		if errOut != want {
			t.Errorf("%s: stderr = %q, want %q", mode, errOut, want)
		}
	}
}

func TestWatchdogHelpDocumentsSettings(t *testing.T) {
	for _, args := range [][]string{
		{"wait"}, {"watch"}, {"run-check"}, {"web"}, {"checkpointer"}, {"message", "wait"}, {"message", "courier"},
		{"message", "card-watch"}, {"notice", "wait"}, {"daemon"}, {"mcp"}, {"launch"},
	} {
		out, _, code := call(t, append(args, "--help")...)
		if code != 0 || !strings.Contains(out, strings.TrimSpace(watchdog.HelpText)) {
			t.Errorf("%v --help does not explain the watchdog: %d %q", args, code, out)
		}
		if !regexp.MustCompile(`(?m)^\s*76\s`).MatchString(out) {
			t.Errorf("%v --help does not list the exit code 76: %q", args, out)
		}
	}
	out, _, _ := call(t, "status", "--help")
	if !strings.Contains(out, "HERDSMAN_WATCHDOG") || !strings.Contains(out, "beta") {
		t.Errorf("status --help does not say how the flags are shown: %q", out)
	}
}

type spyCloser struct {
	closed bool
}

func (s *spyCloser) Close() error {
	s.closed = true
	return nil
}

func TestTrackOutputClosersOutOfOrderUntrack(t *testing.T) {
	c1, c2 := &spyCloser{}, &spyCloser{}
	u1 := trackOutputClosers(c1)
	u2 := trackOutputClosers(c2)
	defer u2()
	u1()
	closeOutputClosers()
	if c1.closed {
		t.Error("untracked c1 was closed")
	}
	if !c2.closed {
		t.Error("still-tracked c2 was not closed after out-of-order untrack of c1")
	}
	c2.closed = false
	u2()
	closeOutputClosers()
	if c2.closed {
		t.Error("c2 remained tracked after u2() following out-of-order u1()")
	}
}

func TestSignalGateClosesTwice(t *testing.T) {
	g := newSignalGate(nil, false, nil)
	g.close()
	g.close()
}
