package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/arafathusayn/herdsman/internal/limits"
	"github.com/arafathusayn/herdsman/internal/watchdog"
)

const watchdogHelpText = "Watchdog: HERDSMAN_WATCHDOG=warn (default), exit (exit 76 after a sustained breach) or off; any other value is an exit 2 setting error before work. HERDSMAN_WATCHDOG_DEBUG=1 logs a missing budget. Flags appear in herdsman status under == watchdog and in wait as HEALTH events. Flags live under HERDSMAN_WATCHDOG_DIR, else (daemon run) <private home>/watchdog, else $HERDSMAN_STATE_DIR, else HERDSMAN_PRIVATE_HOME, else ~/.herdsman-private, with /watchdog appended. With daemon run --private-home <dir>, give status and wait the same HERDSMAN_PRIVATE_HOME, or set HERDSMAN_WATCHDOG_DIR for all of them.\n\n"

var (
	watchdogExit         = os.Exit
	watchdogTestBudgets  *limits.File
	watchdogTestInterval time.Duration
)

func startWatchdog(ctx context.Context, command, scenario, stateDir string, getenv func(string) string, stderr io.Writer, stopCommand func() <-chan struct{}) (*watchdog.Handle, int) {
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
		Command: command, Scenario: scenario, StateDir: dir, Stderr: stderr, Exit: watchdogExit,
		Budgets: watchdogTestBudgets, Interval: watchdogTestInterval, StopCommand: stopCommand,
	})
	return h, 0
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
