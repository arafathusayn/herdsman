package status

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

func TestWatchdogSectionAndFlags(t *testing.T) {
	flags := []string{
		"watchdog web RSS 41943040B>33554432B",
		"watchdog web GROWTH 4194304B>2097152B",
	}
	var b bytes.Buffer
	Write(t.Context(), &b, Options{
		Now:           time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC),
		Machine:       Machine{Load5: "1.00", CPUs: "4", Free: "50"},
		WatchdogFlags: flags,
	})
	out := b.String()
	if !strings.Contains(out, "\n== watchdog\n   <-- web GROWTH 4194304B>2097152B\n   <-- web RSS 41943040B>33554432B\n") {
		t.Fatalf("snapshot = %q", out)
	}
	if got := Flags(out); len(got) != 0 {
		t.Fatalf("Flags mixed the watchdog section into agent flags: %v", got)
	}
	b.Reset()
	Write(t.Context(), &b, Options{Now: time.Unix(0, 0), Machine: Machine{Load5: "1", CPUs: "4", Free: "50"}})
	if strings.Contains(b.String(), "== watchdog") {
		t.Fatalf("empty flags printed a watchdog section: %q", b.String())
	}
}
