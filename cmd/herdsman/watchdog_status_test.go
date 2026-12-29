package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/limits"
	"github.com/arafathusayn/herdsman/internal/watchdog"
)

const otherFlag = "watchdog web RSS 2000B>1000B"

// flagOf writes the flag of another process of this user.
func flagOf(t *testing.T, dir string, pid int, line string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	command := strings.Fields(line)[1]
	if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("%s-%d.flag", command, pid)), []byte(watchdog.Version+"\n"+line+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// statusOutputs are what status, status --json and one pass of wait give.
func statusOutputs(t *testing.T) string {
	t.Helper()
	if err := os.RemoveAll(os.Getenv("HERDSMAN_STATE")); err != nil {
		t.Fatal(err)
	}
	var all strings.Builder
	for _, args := range [][]string{{"status"}, {"status", "--json"}, {"wait"}, {"wait", "--json"}} {
		out, errOut, code := call(t, args...)
		fmt.Fprintf(&all, "%v: %d\n%s\n%s\n", args, code, machineLine(out), errOut)
	}
	_ = filepath.WalkDir(os.Getenv("HERDSMAN_STATE"), func(p string, _ os.DirEntry, _ error) error {
		fmt.Fprintln(&all, p)
		return nil
	})
	return all.String()
}

// machineLine takes out the load and the memory of this machine, which change.
func machineLine(out string) string {
	lines := strings.Split(out, "\n")
	for i, l := range lines {
		if strings.HasPrefix(l, "machine: ") {
			lines[i] = "machine"
		}
	}
	var s map[string]any
	if json.Unmarshal([]byte(out), &s) == nil && s["machine"] != nil {
		delete(s, "machine")
		b, _ := json.Marshal(s)
		return string(b)
	}
	return strings.Join(lines, "\n")
}

// With the watchdog off or unset, a flag of another process changes nothing
// at all, not even a state file.
func TestFlagsChangeNothingWhenOff(t *testing.T) {
	waitSettings(t)
	dir := watchdog.ResolveDir(os.Getenv, "")
	unsetenv(t, "HERDSMAN_WATCHDOG")
	want := statusOutputs(t)
	if strings.Contains(want, "watchdog") {
		t.Fatalf("without a flag: %q", want)
	}
	flagOf(t, dir, os.Getpid(), otherFlag)
	for _, mode := range []string{"unset", "", "off"} {
		t.Run("mode "+mode, func(t *testing.T) {
			if mode != "unset" {
				t.Setenv("HERDSMAN_WATCHDOG", mode)
			}
			if got := statusOutputs(t); got != want {
				t.Fatalf("got\n%s\nwant\n%s", got, want)
			}
		})
	}
}

// With no flag there, warn adds nothing to stdout.
func TestWarnWithoutFlagsKeepsTheOutput(t *testing.T) {
	waitSettings(t)
	unsetenv(t, "HERDSMAN_WATCHDOG")
	useBudgets(t, limits.WatchdogBudget{PeakRSSBytes: 1 << 50})
	run := func() string {
		var all strings.Builder
		for _, args := range [][]string{{"status"}, {"status", "--json"}, {"wait"}} {
			out, _, code := call(t, args...)
			fmt.Fprintf(&all, "%v: %d\n%s\n", args, code, machineLine(out))
		}
		return all.String()
	}
	run() // the first pass of wait has more to report
	want := run()
	t.Setenv("HERDSMAN_WATCHDOG", "warn")
	if got := run(); got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
}

// With the watchdog on, status and wait show the flags of all commands, also
// for an hour after the process ended.
func TestStatusAndWaitShowFlags(t *testing.T) {
	for name, pid := range map[string]int{"running": os.Getpid(), "exited": 1 << 30} {
		t.Run(name, func(t *testing.T) {
			waitSettings(t)
			useBudgets(t, limits.WatchdogBudget{PeakRSSBytes: 1 << 50})
			t.Setenv("HERDSMAN_WATCHDOG", "warn")
			flagOf(t, watchdog.ResolveDir(os.Getenv, ""), pid, otherFlag)
			want := otherFlag
			if name == "exited" {
				want += " (exited)"
			}
			out, errOut, code := call(t, "status")
			if code != 0 || errOut != watchdog.Notice+"\n" || !strings.HasSuffix(out, "\n== watchdog\n   <-- "+strings.TrimPrefix(want, "watchdog ")+"\n") {
				t.Fatalf("status: %d %q %q", code, out, errOut)
			}
			out, errOut, code = call(t, "status", "--json")
			var s StatusJSON
			if err := json.Unmarshal([]byte(out), &s); err != nil {
				t.Fatal(err)
			}
			if code != 0 || errOut != watchdog.Notice+"\n" || s.Watchdog == nil || s.Watchdog.Experimental != watchdog.Version || strings.Join(s.Watchdog.Flags, "\n") != want {
				t.Fatalf("status --json: %d %q %q", code, out, errOut)
			}
			for _, a := range s.Agents {
				if strings.Contains(strings.Join(a.Flags, "\n"), "RSS") {
					t.Fatalf("the flag is on an agent: %+v", a)
				}
			}
			if out, _, code = call(t, "wait"); code != 0 || strings.Count(out, "HEALTH "+want+" ") != 1 {
				t.Fatalf("wait: %d %q", code, out)
			}
			if out, _, code = call(t, "wait"); code != 0 || strings.Contains(out, "HEALTH watchdog") {
				t.Fatalf("a second wait: %d %q", code, out)
			}
		})
	}
}

func TestStatusRefusesABadWatchdogSetting(t *testing.T) {
	waitSettings(t)
	t.Setenv("HERDSMAN_WATCHDOG", "bogus")
	if _, errOut, code := call(t, "status"); code != 2 || !strings.Contains(errOut, "HERDSMAN_WATCHDOG") {
		t.Fatalf("%d %q", code, errOut)
	}
}

// The state of a route has no flags of the watchdog.
func TestRouteStatusHasNoWatchdogFlags(t *testing.T) {
	waitSettings(t)
	t.Setenv("HERDSMAN_WATCHDOG", "warn")
	flagOf(t, watchdog.ResolveDir(os.Getenv, ""), os.Getpid(), otherFlag)
	s := start("harbor", "/r/.herdsman/harbor-2026-12-21")
	s.Control, s.State = "running", "running"
	var text bytes.Buffer
	routeStatusText(&text, s)
	if err := routeStatusJSONWith(&text, s, nil, nil); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(text.String(), "watchdog") {
		t.Fatalf("route status = %q", text.String())
	}
}
