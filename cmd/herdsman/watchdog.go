package main

import (
	"context"
	"fmt"
	"io"
	"os"

	"github.com/arafathusayn/herdsman/internal/watchdog"
)

func startWatchdog(ctx context.Context, command, scenario, stateDir string, getenv func(string) string, stderr io.Writer) (func(), int) {
	if getenv == nil {
		getenv = os.Getenv
	}
	if err := watchdog.ValidateEnv(getenv); err != nil {
		if stderr != nil {
			fmt.Fprintf(stderr, "herdsman watchdog: %v\n", err)
		}
		return nil, 2
	}
	dir := stateDir
	if v := getenv("HERDSMAN_WATCHDOG_DIR"); v != "" {
		dir = v
	} else if dir == "" {
		dir = watchdog.ResolveDir(getenv)
	}
	h := watchdog.Start(ctx, watchdog.Options{
		Command: command, Scenario: scenario, StateDir: dir, Stderr: stderr, Exit: os.Exit,
	})
	return h.Stop, 0
}

func hasHelpArg(args []string) bool {
	for _, a := range args {
		switch {
		case a == "--help", a == "-h", a == "-help":
			return true
		}
	}
	return false
}
