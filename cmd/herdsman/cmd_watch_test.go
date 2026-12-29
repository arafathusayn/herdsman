package main

import (
	"strings"
	"testing"
)

func TestWatchHelpListsPollSettings(t *testing.T) {
	for _, name := range []string{"HERDSMAN_IMPLEMENTERS_POLL", "HERDSMAN_REVIEWER_POLL"} {
		if !strings.Contains(watchHelp, name) {
			t.Errorf("watchHelp does not mention %s", name)
		}
	}
}
