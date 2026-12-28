package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/arafathusayn/herdsman/internal/limits"
	"github.com/arafathusayn/herdsman/internal/sys"
	"github.com/arafathusayn/herdsman/internal/watchdog"
)

const watchdogHelpText = watchdog.HelpText

var (
	watchdogExit         = os.Exit
	watchdogTestBudgets  *limits.File
	watchdogTestInterval time.Duration
	// watchdogTestExitGate pauses the start of the exit in tests only; nil
	// in production.
	watchdogTestExitGate func()
	// watchdogLogWaitTimedOut says this process's watchdog log wait hit its
	// one-second limit, so runCommand must bound the redacting stderr close.
	watchdogLogWaitTimedOut atomic.Bool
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
	var sigsMu sync.Mutex
	var stopSigs func()
	stop := func() <-chan struct{} {
		// When the exit starts, drop INT, TERM and HUP until the exit
		// completes; before this point signal behaviour is unchanged.
		sigs := make(chan os.Signal, 8)
		sys.Notify(sigs, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
		var once sync.Once
		cleanup := func() {
			once.Do(func() {
				signal.Stop(sigs)
				close(sigs)
			})
		}
		sigsMu.Lock()
		stopSigs = cleanup
		sigsMu.Unlock()
		go func() {
			for range sigs {
			}
		}()
		if watchdogTestExitGate != nil {
			watchdogTestExitGate()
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
			sigsMu.Lock()
			cleanup := stopSigs
			sigsMu.Unlock()
			if cleanup != nil {
				cleanup()
			}
		},
		Budgets: watchdogTestBudgets, Interval: watchdogTestInterval, StopCommand: stop, NoFDS: noFDS,
		LogWaitTimeout: func() { watchdogLogWaitTimedOut.Store(true) },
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
