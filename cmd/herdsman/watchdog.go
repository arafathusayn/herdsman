package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/arafathusayn/herdsman/internal/limits"
	"github.com/arafathusayn/herdsman/internal/watchdog"
)

const watchdogHelpText = watchdog.HelpText

var (
	watchdogExit         = os.Exit
	watchdogTestBudgets  *limits.File
	watchdogTestInterval time.Duration
)

func startWatchdog(ctx context.Context, command, scenario, stateDir string, getenv func(string) string, stderr io.Writer, stopCommand func() <-chan struct{}, noFDS bool) (*watchdog.Handle, int) {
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
	stop := func() <-chan struct{} {
		// When the exit starts, drop INT, TERM and HUP until the exit
		// completes; before this point signal behaviour is unchanged.
		sigs := make(chan os.Signal, 8)
		signal.Notify(sigs, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
		go func() {
			for range sigs {
			}
		}()
		if gate := os.Getenv("HERDSMAN_TEST_WATCHDOG_EXIT_GATE"); gate != "" {
			_ = os.WriteFile(gate+".started", []byte("started\n"), 0o600)
			for {
				if _, err := os.Stat(gate + ".release"); err == nil {
					break
				}
				time.Sleep(5 * time.Millisecond)
			}
		}
		if stopCommand == nil {
			return nil
		}
		return stopCommand()
	}
	h := watchdog.Start(ctx, watchdog.Options{
		Command: command, Scenario: scenario, StateDir: dir, Stderr: stderr,
		Exit: func(code int) {
			if code == watchdog.ExitWatchdog {
				closeOutputClosers()
			}
			watchdogExit(code)
		},
		Budgets: watchdogTestBudgets, Interval: watchdogTestInterval, StopCommand: stop, NoFDS: noFDS,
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
