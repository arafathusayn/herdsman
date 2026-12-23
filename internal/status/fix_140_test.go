package status

import (
	"strings"
	"testing"
)

func TestG16FlagsAgentNamedWatchdog(t *testing.T) {
	snap := "12:00\n== watchdog (w9:p1) state=working model=m\n   <-- OVER 30m\n\n== watchdog\n   <-- web RSS 2B>1B\n"
	got := Flags(snap)
	if strings.Join(got, "\n") != "watchdog OVER 30m" {
		t.Fatalf("Flags = %v, want only the agent's flag", got)
	}
}
