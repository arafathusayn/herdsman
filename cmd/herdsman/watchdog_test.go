package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"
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
		{"run-check", "--publish", "--help"},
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

func TestMessageDaemonPathKeyAndSignalStop(t *testing.T) {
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
	var order []string
	code := messageSignalExit(syscall.SIGTERM, func() { order = append(order, "release") }, func() { order = append(order, "stop") })
	if code != 128+int(syscall.SIGTERM) || strings.Join(order, ",") != "release,stop" {
		t.Fatalf("signal exit = %d %v", code, order)
	}
}

func TestWatchdogWarnDefaultSameExitCode(t *testing.T) {
	oldNow := now
	now = func() time.Time { return time.Date(2026, 12, 21, 12, 0, 0, 0, time.Local) }
	t.Cleanup(func() { now = oldNow })
	setup := func(t *testing.T) {
		scrubWatchdogTestEnv(t)
		t.Setenv("HERDSMAN_IMPLEMENTERS", "im-a")
		t.Setenv("HERDSMAN_PANE_im_a", "w9:p1")
		t.Setenv("HERDSMAN_STATUS_SPECS", "")
		t.Setenv("DEADLINE", "0")
		t.Setenv("POLL", "1")
	}
	unset := func(t *testing.T) {
		old, ok := os.LookupEnv("HERDSMAN_WATCHDOG")
		if err := os.Unsetenv("HERDSMAN_WATCHDOG"); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if ok {
				_ = os.Setenv("HERDSMAN_WATCHDOG", old)
			} else {
				_ = os.Unsetenv("HERDSMAN_WATCHDOG")
			}
		})
	}
	var wantOut, wantErr string
	var wantCode int
	for i, mode := range []string{"unset", "warn", "off"} {
		t.Run("parity/"+mode, func(t *testing.T) {
			setup(t)
			if mode == "unset" {
				unset(t)
			} else {
				t.Setenv("HERDSMAN_WATCHDOG", mode)
			}
			out, errOut, code := call(t, "wait")
			if i == 0 {
				wantOut, wantErr, wantCode = out, errOut, code
			}
			if out != wantOut || errOut != wantErr || code != wantCode {
				t.Fatalf("%s wait = (%q, %q, %d), want (%q, %q, %d)", mode, out, errOut, code, wantOut, wantErr, wantCode)
			}
		})
	}
	t.Run("warn breaching budget does not exit", func(t *testing.T) {
		setup(t)
		subNow := now
		now = time.Now
		t.Cleanup(func() { now = subNow })
		oldBudgets, oldInterval, oldExit := watchdogTestBudgets, watchdogTestInterval, watchdogExit
		watchdogTestBudgets = testWatchdogWarnBudgets()
		watchdogTestInterval = 10 * time.Millisecond
		exits := make(chan int, 1)
		watchdogExit = func(code int) { exits <- code }
		t.Cleanup(func() {
			watchdogTestBudgets, watchdogTestInterval, watchdogExit = oldBudgets, oldInterval, oldExit
		})
		t.Setenv("HERDSMAN_WATCHDOG", "warn")
		t.Setenv("DEADLINE", "15")
		_, errOut, code := call(t, "wait")
		if code != 0 {
			t.Fatalf("warn breaching wait exit %d stderr %q", code, errOut)
		}
		if !strings.Contains(errOut, "herdsman watchdog: wait RSS=") || !strings.Contains(errOut, "budget=1B") {
			t.Fatalf("warn breaching wait warning = %q", errOut)
		}
		select {
		case c := <-exits:
			t.Fatalf("warn mode called Exit(%d) on a breaching budget", c)
		default:
		}
	})
}

func TestWatchdogHelpDocumentsSettings(t *testing.T) {
	cases := []struct {
		args  []string
		wants []string
	}{
		{[]string{"status", "--help"}, []string{"HERDSMAN_WATCHDOG_DIR", "HERDSMAN_STATE_DIR", "give status and wait the same HERDSMAN_PRIVATE_HOME"}},
	}
	for _, args := range [][]string{
		{"wait", "--help"},
		{"watch", "--help"},
		{"run-check", "--help"},
		{"web", "--help"},
		{"checkpointer", "--help"},
		{"message", "wait", "--help"},
		{"message", "courier", "--help"},
		{"message", "card-watch", "--help"},
		{"notice", "wait", "--help"},
		{"daemon", "--help"},
		{"mcp", "--help"},
		{"launch", "--help"},
	} {
		cases = append(cases, struct {
			args  []string
			wants []string
		}{args, []string{"HERDSMAN_WATCHDOG=warn", "HERDSMAN_WATCHDOG_DEBUG=1", "HERDSMAN_WATCHDOG_DIR", "give status and wait the same HERDSMAN_PRIVATE_HOME", "76"}})
	}
	for _, c := range cases {
		out, _, code := call(t, c.args...)
		if code != 0 {
			t.Fatalf("%v --help exit %d", c.args, code)
		}
		flat := strings.Join(strings.Fields(out), " ")
		for _, want := range c.wants {
			if !strings.Contains(flat, want) {
				t.Errorf("%v --help missing %q: %q", c.args, want, out)
			}
		}
		if c.args[0] != "status" && !regexp.MustCompile(`(?m)^\s*76\s`).MatchString(out) {
			t.Errorf("%v --help missing exit-code row 76: %q", c.args, out)
		}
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
	// Untrack c1 while c2 is still registered, then untrack c2? Wait: test
	// non-LIFO: untrack c2 while c1 is still active, OR untrack c1 then c2.
	u1()
	closeOutputClosers()
	if c1.closed {
		t.Error("untracked c1 was closed")
	}
	if !c2.closed {
		t.Error("still-tracked c2 was not closed after out-of-order untrack of c1")
	}
	// Now untrack c2; calling closeOutputClosers again must not touch a fresh c3 check.
	c2.closed = false
	u2()
	closeOutputClosers()
	if c2.closed {
		t.Error("c2 remained tracked after u2() following out-of-order u1()")
	}
}
