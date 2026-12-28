package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/watchdog"
)

func waitWatchdogTestEnv(t *testing.T) {
	t.Helper()
	scrubWatchdogTestEnv(t)
	t.Setenv("HERDSMAN_IMPLEMENTERS", "im-a")
	t.Setenv("HERDSMAN_PANE_im_a", "w9:p1")
	t.Setenv("HERDSMAN_REVIEWER_NAME", "rv-1")
	t.Setenv("HERDSMAN_REVIEWER_PANE", "w9:p2")
	t.Setenv("HERDSMAN_STATUS_SPECS", "")
	t.Setenv("LIMIT_MIN", "")
	t.Setenv("DEADLINE", "0")
	t.Setenv("POLL", "1")
	t.Setenv("HERDSMAN_WATCHDOG", "off")
}

func writeFlag(t *testing.T, dir, name, lines string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(lines), 0o644); err != nil {
		t.Fatal(err)
	}
}

func flagDirFromPrivateHome(t *testing.T) string {
	t.Helper()
	return filepath.Join(os.Getenv("HERDSMAN_PRIVATE_HOME"), "watchdog")
}

func TestWriterWithoutStateWaitWithStateSameDir(t *testing.T) {
	for _, specs := range []string{"", "im-a:w9:p1:"} {
		name := "without specs"
		if specs != "" {
			name = "with specs"
		}
		t.Run(name, func(t *testing.T) {
			waitWatchdogTestEnv(t)
			home := os.Getenv("HOME")
			private := os.Getenv("HERDSMAN_PRIVATE_HOME")
			writerGetenv := func(k string) string {
				switch k {
				case "HOME":
					return home
				case "HERDSMAN_PRIVATE_HOME":
					return private
				}
				return ""
			}
			stateDir := filepath.Join(home, "wait-state")
			readerGetenv := func(k string) string {
				if k == "HERDSMAN_STATE" {
					return stateDir
				}
				return writerGetenv(k)
			}
			if w, r := watchdog.ResolveDir(writerGetenv), watchdog.ResolveDir(readerGetenv); w != r {
				t.Fatalf("writer dir %q != reader dir %q", w, r)
			}
			canonical := "watchdog web RSS 1001B>1000B"
			writeFlag(t, watchdog.ResolveDir(writerGetenv), fmt.Sprintf("web-%d.flag", os.Getpid()), canonical+"\n")
			t.Setenv("HERDSMAN_STATE", stateDir)
			t.Setenv("HERDSMAN_STATUS_SPECS", specs)
			out, errOut, code := call(t, "wait")
			if code != 0 || errOut != "" {
				t.Fatalf("wait exit %d stderr %q", code, errOut)
			}
			if !strings.Contains(out, "HEALTH "+canonical+" ") {
				t.Fatalf("wait output = %q", out)
			}
			b, err := os.ReadFile(filepath.Join(stateDir, "watchdog-flags"))
			if err != nil || strings.TrimSpace(string(b)) != canonical {
				t.Fatalf("watchdog-flags = %q, %v", b, err)
			}
			out, _, code = call(t, "wait")
			if code != 0 || strings.Contains(out, "HEALTH watchdog") {
				t.Fatalf("second wait repeated flag: %q", out)
			}
		})
	}
}

func TestStatusShowsWaitOwnFlag(t *testing.T) {
	waitWatchdogTestEnv(t)
	canonical := "watchdog wait RSS 2000B>1000B"
	writeFlag(t, flagDirFromPrivateHome(t), fmt.Sprintf("wait-%d.flag", os.Getpid()), canonical+"\n")
	t.Setenv("HERDSMAN_STATUS_SPECS", "im-a:w9:p1:")
	out, errOut, code := call(t, "status")
	if code != 0 || errOut != "" {
		t.Fatalf("status exit %d stderr %q", code, errOut)
	}
	if !strings.Contains(out, "\n== watchdog\n   <-- wait RSS 2000B>1000B\n") {
		t.Fatalf("status snapshot = %q", out)
	}
	if !strings.Contains(out, "\n   <-- "+strings.TrimPrefix(canonical, "watchdog ")+"\n") {
		t.Fatalf("status did not show %q: %q", canonical, out)
	}
	jout, jerr, jcode := call(t, "status", "--json")
	if jcode != 0 || jerr != "" {
		t.Fatalf("status --json exit %d stderr %q", jcode, jerr)
	}
	var s StatusJSON
	if err := json.Unmarshal([]byte(jout), &s); err != nil {
		t.Fatal(err)
	}
	if len(s.Watchdog) != 1 || s.Watchdog[0] != canonical {
		t.Fatalf("JSON watchdog = %v in %q", s.Watchdog, jout)
	}
	for _, a := range s.Agents {
		if strings.Contains(strings.Join(a.Flags, "\n"), "watchdog") {
			t.Fatalf("watchdog flag attached to agent: %+v", a)
		}
	}
}

func TestDaemonPrivateHomeSeenByReaders(t *testing.T) {
	waitWatchdogTestEnv(t)
	ph := t.TempDir()
	t.Setenv("HERDSMAN_PRIVATE_HOME", ph)
	canonical := "watchdog daemon run RSS 3000B>2000B"
	writeFlag(t, filepath.Join(ph, "watchdog"), fmt.Sprintf("daemon-run-%d.flag", os.Getpid()), canonical+"\n")
	t.Setenv("HERDSMAN_STATUS_SPECS", "im-a:w9:p1:")
	out, errOut, code := call(t, "status")
	if code != 0 || errOut != "" || !strings.Contains(out, "\n   <-- "+strings.TrimPrefix(canonical, "watchdog ")+"\n") {
		t.Fatalf("status exit %d stderr %q out %q", code, errOut, out)
	}
	out, errOut, code = call(t, "wait")
	if code != 0 || errOut != "" || !strings.Contains(out, "HEALTH "+canonical+" ") {
		t.Fatalf("wait exit %d stderr %q out %q", code, errOut, out)
	}
}

func TestNoRealHomeAccess(t *testing.T) {
	waitWatchdogTestEnv(t)
	home := os.Getenv("HOME")
	t.Setenv("HERDSMAN_PRIVATE_HOME", "")
	t.Setenv("HERDSMAN_STATE_DIR", "")
	t.Setenv("HERDSMAN_WATCHDOG_DIR", "")
	canonical := "watchdog web GROWTH 10B>5B"
	writeFlag(t, filepath.Join(home, ".herdsman-private", "watchdog"), fmt.Sprintf("web-%d.flag", os.Getpid()), canonical+"\n")
	if got, want := watchdog.ResolveDir(os.Getenv), filepath.Join(home, ".herdsman-private", "watchdog"); got != want {
		t.Fatalf("ResolveDir = %q, want %q", got, want)
	}
	t.Setenv("HERDSMAN_STATUS_SPECS", "im-a:w9:p1:")
	out, _, code := call(t, "status")
	if code != 0 || !strings.Contains(out, "\n   <-- "+strings.TrimPrefix(canonical, "watchdog ")+"\n") {
		t.Fatalf("status home fallback: %d %q", code, out)
	}
	out, _, code = call(t, "wait")
	if code != 0 || !strings.Contains(out, "HEALTH "+canonical+" ") {
		t.Fatalf("wait home fallback: %d %q", code, out)
	}
}

func TestWatchdogCanonicalMatchAcrossFileStatusFlagsWait(t *testing.T) {
	waitWatchdogTestEnv(t)
	canonical := "watchdog web CPU 10ms>5ms/30s"
	dir := flagDirFromPrivateHome(t)
	writeFlag(t, dir, fmt.Sprintf("web-%d.flag", os.Getpid()), canonical+"\n")
	t.Setenv("HERDSMAN_STATUS_SPECS", "im-a:w9:p1:")
	out, errOut, code := call(t, "status")
	if code != 0 || errOut != "" {
		t.Fatalf("status exit %d stderr %q", code, errOut)
	}
	if !strings.Contains(out, "\n   <-- web CPU 10ms>5ms/30s\n") {
		t.Fatalf("status line = %q", out)
	}
	wout, _, wcode := call(t, "wait")
	if wcode != 0 || !strings.Contains(wout, "HEALTH "+canonical+" ") {
		t.Fatalf("wait = %d %q", wcode, wout)
	}
	jout, _, _ := call(t, "status", "--json")
	var s StatusJSON
	if err := json.Unmarshal([]byte(jout), &s); err != nil || len(s.Watchdog) != 1 || s.Watchdog[0] != canonical {
		t.Fatalf("JSON = %q %v", jout, err)
	}
	b, err := os.ReadFile(filepath.Join(dir, fmt.Sprintf("web-%d.flag", os.Getpid())))
	if err != nil || strings.TrimSpace(string(b)) != canonical {
		t.Fatalf("flag file = %q, %v", b, err)
	}
}

func TestStatusRouteUnchanged(t *testing.T) {
	waitWatchdogTestEnv(t)
	writeFlag(t, flagDirFromPrivateHome(t), fmt.Sprintf("web-%d.flag", os.Getpid()), "watchdog web RSS 1001B>1000B\n")
	s := start("harbor", "/r/.herdsman/harbor-2026-12-21")
	s.Control, s.State = "running", "running"
	var text bytes.Buffer
	routeStatusText(&text, s)
	if strings.Contains(text.String(), "== watchdog") || strings.Contains(text.String(), "watchdog") {
		t.Fatalf("route status text = %q", text.String())
	}
	var js bytes.Buffer
	if err := routeStatusJSONWith(&js, s, nil, nil); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(js.String(), "watchdog") {
		t.Fatalf("route status JSON = %q", js.String())
	}
}

func TestStatusWaitShowsExitedFlag(t *testing.T) {
	waitWatchdogTestEnv(t)
	dead := 1 << 30
	name := fmt.Sprintf("web-%d.flag", dead)
	writeFlag(t, flagDirFromPrivateHome(t), name, "watchdog web RSS 2000B>1000B\n")
	t.Setenv("HERDSMAN_STATUS_SPECS", "im-a:w9:p1:")
	out, errOut, code := call(t, "status")
	if code != 0 || errOut != "" || !strings.Contains(out, "\n== watchdog\n   <-- web RSS 2000B>1000B (exited)\n") {
		t.Fatalf("status exited flag: %d %q %q", code, errOut, out)
	}
	jout, _, _ := call(t, "status", "--json")
	var s StatusJSON
	if err := json.Unmarshal([]byte(jout), &s); err != nil || len(s.Watchdog) != 1 || s.Watchdog[0] != "watchdog web RSS 2000B>1000B (exited)" {
		t.Fatalf("json exited flag: %q %v", jout, err)
	}
	wout, _, wcode := call(t, "wait")
	if wcode != 0 || !strings.Contains(wout, "HEALTH watchdog web RSS 2000B>1000B (exited) ") {
		t.Fatalf("wait exited flag: %d %q", wcode, wout)
	}
}
