package watch

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func flagFile(t *testing.T, dir, name, lines string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(lines), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestWaitWatchdogFlagsPassOne(t *testing.T) {
	for _, specs := range []string{"", "im-a:w9:p1:"} {
		name := "without specs"
		if specs != "" {
			name = "with specs"
		}
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			wd := filepath.Join(h.dir, "watchdog")
			flagFile(t, wd, fmt.Sprintf("web-%d.flag", os.Getpid()), "watchdog web RSS 1001B>1000B\n")
			extra := []string{"HERDSMAN_WATCHDOG_DIR", wd, "HERDSMAN_STATUS_SPECS", specs}
			out := h.wait(extra...)
			match(t, "pass 1 watchdog HEALTH", `HEALTH watchdog web RSS 1001B>1000B \d{2}:\d{2}`, out)
			st, err := openState(h.env["HERDSMAN_STATE"])
			if err != nil {
				t.Fatal(err)
			}
			if got := st.read("watchdog-flags"); got != "watchdog web RSS 1001B>1000B" {
				t.Fatalf("watchdog-flags = %q", got)
			}
			out = h.wait(extra...)
			noMatch(t, "dedup on next run", `HEALTH watchdog`, out)
			if err := os.Remove(filepath.Join(wd, fmt.Sprintf("web-%d.flag", os.Getpid()))); err != nil {
				t.Fatal(err)
			}
			out = h.wait(extra...)
			noMatch(t, "clear is silent", `HEALTH watchdog`, out)
			flagFile(t, wd, fmt.Sprintf("web-%d.flag", os.Getpid()), "watchdog web RSS 1001B>1000B\n")
			out = h.wait(extra...)
			match(t, "re-emitted after clearing", `HEALTH watchdog web RSS 1001B>1000B`, out)
		})
	}
}

func TestWaitHealthFilterAndPreserve(t *testing.T) {
	h := newHarness(t)
	st, err := openState(filepath.Join(h.dir, "state"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(st.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	st.write("health-at", "0")
	h.status = "12:00:00\nmachine: load 1.00 (5 min) on 4 cores, memory free 50%\n== im-a (w9:p1) state=working model=m\n   <-- OVER 30m\n== watchdog\n   <-- web RSS 1001B>1000B\n"
	var out bytes.Buffer
	d := Deps{
		Now:    func() time.Time { return time.Unix(100000, 0) },
		Stdout: &out,
		Stderr: &out,
		Status: func(_ context.Context, w io.Writer, _ string) { io.WriteString(w, h.status) },
	}
	events := health(context.Background(), Env(func(string) (string, bool) { return "", false }), d, st, "im-a:w9:p1:", 0, time.Minute, "12:00")
	if strings.Join(events, "\n") != "HEALTH im-a OVER 30m 12:00" {
		t.Fatalf("health events = %v", events)
	}
	if got := st.read("health-flags"); got != "im-a OVER 30m" {
		t.Fatalf("health-flags = %q", got)
	}
	if got := st.read("watchdog-flags"); got != "" {
		t.Fatalf("health wrote watchdog-flags: %q", got)
	}

	wd := filepath.Join(h.dir, "watchdog")
	flagFile(t, wd, fmt.Sprintf("web-%d.flag", os.Getpid()), "watchdog web RSS 1001B>1000B\n")
	env := Env(func(k string) (string, bool) {
		if k == "HERDSMAN_WATCHDOG_DIR" {
			return wd, true
		}
		return "", false
	})
	ev := watchdogHealth(env, st, "12:01")
	if strings.Join(ev, "\n") != "HEALTH watchdog web RSS 1001B>1000B 12:01" {
		t.Fatalf("watchdog events = %v", ev)
	}
	if got := st.read("health-flags"); got != "im-a OVER 30m" {
		t.Fatalf("watchdog changed health-flags = %q", got)
	}
	if got := st.read("watchdog-flags"); got != "watchdog web RSS 1001B>1000B" {
		t.Fatalf("watchdog-flags = %q", got)
	}
	if ev := watchdogHealth(env, st, "12:02"); len(ev) != 0 {
		t.Fatalf("dedup watchdog events = %v", ev)
	}
	_ = os.Remove(filepath.Join(wd, fmt.Sprintf("web-%d.flag", os.Getpid())))
	if ev := watchdogHealth(env, st, "12:03"); len(ev) != 0 {
		t.Fatalf("clear emitted = %v", ev)
	}
	st.write("health-at", "0")
	events = health(context.Background(), Env(func(string) (string, bool) { return "", false }), d, st, "im-a:w9:p1:", 0, time.Minute, "12:04")
	if len(events) != 0 {
		t.Fatalf("preserved status flag re-emitted: %v", events)
	}
	if got := st.read("health-flags"); got != "im-a OVER 30m" {
		t.Fatalf("health-flags changed: %q", got)
	}
}
