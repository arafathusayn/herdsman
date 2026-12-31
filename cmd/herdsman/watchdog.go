package main

import (
	"fmt"
	"io"
	"os"
	"os/signal"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/arafathusayn/herdsman/internal/limits"
	"github.com/arafathusayn/herdsman/internal/settings"
	"github.com/arafathusayn/herdsman/internal/sys"
	"github.com/arafathusayn/herdsman/internal/watchdog"
)

const watchdogHelpText = watchdog.HelpText

var (
	watchdogExit         = os.Exit
	watchdogKill         = os.Exit
	watchdogTestBudgets  *limits.File
	watchdogTestInterval time.Duration
	// watchdogTestStopGate holds up the stop of the command, in tests only.
	watchdogTestStopGate func()
	// watchdogTestFlags takes the place of the flag file, in tests only.
	watchdogTestFlags watchdog.FlagStore
	// watchdogLogStuck says that a reader of stderr takes nothing, so
	// runCommand must limit how long it closes the redacting stderr.
	watchdogLogStuck atomic.Bool
)

// watched is how one long-running command is watched and ended.
type watched struct {
	command string
	stderr  io.Writer
	// privateHome is that of daemon run --private-home.
	privateHome string
	// noFDS leaves out the open files, which the command's clients decide.
	noFDS bool
	// limit is the time for the end (0: the watchdog's own).
	limit time.Duration
	// signals are those that the command handles itself.
	signals []os.Signal
	// locks says that the command holds locks of an inbox, which outlive a
	// process that ends before it has freed them.
	locks bool
	// stop asks the command to end.
	stop func()
	// second runs before a second signal ends the process.
	second func()
}

// watchRun is the watchdog of a running command. Its zero value is one that is
// off, and a nil one is too.
type watchRun struct {
	*watchdog.Handle
	signals *signalGate
}

// Finish is the last step of the command. It does not return when the watchdog
// ends the command.
func (r *watchRun) Finish() {
	if r == nil {
		return
	}
	r.Handle.Finish()
	r.signals.close()
}

func (r *watchRun) Ending() bool { return r != nil && r.Handle.Ending() }

func (r *watchRun) Settle() {
	if r != nil {
		r.Handle.Settle()
	}
}

// watchdogMode reads the setting, and says on stderr what is wrong with it.
func watchdogMode(stderr io.Writer) (watchdog.Mode, bool) {
	mode, err := watchdog.ParseMode(os.Getenv("HERDSMAN_WATCHDOG"))
	if err != nil {
		fmt.Fprintf(stderr, "herdsman watchdog: %v\n", err)
	}
	return mode, err == nil
}

// startWatchdog starts what HERDSMAN_WATCHDOG asks for. A code that is not 0
// ends the command.
func startWatchdog(w watched) (*watchRun, int) {
	mode, ok := watchdogMode(w.stderr)
	if !ok {
		return nil, settings.ExitInvalid
	}
	if mode == watchdog.ModeOff {
		return nil, 0
	}
	run := &watchRun{}
	if mode == watchdog.ModeExit {
		run.signals = newSignalGate(w.signals, w.locks, w.second)
	}
	run.Handle = watchdog.Start(watchdog.Options{
		Mode: mode, Command: w.command, Dir: watchdog.ResolveDir(os.Getenv, w.privateHome), Stderr: w.stderr,
		Budgets: watchdogTestBudgets, Interval: watchdogTestInterval, Flags: watchdogTestFlags, NoFDS: w.noFDS, Limit: w.limit,
		Stop: func() {
			run.signals.drain()
			if watchdogTestStopGate != nil {
				watchdogTestStopGate()
			}
			w.stop()
		},
		Exit: func(code int) {
			closeOutputClosers()
			watchdogExit(code)
		},
		Kill:     func(code int) { watchdogKill(code) },
		LogStuck: func() { watchdogLogStuck.Store(true) },
	})
	if run.Handle == nil {
		run.signals.close()
		return nil, 0
	}
	return run, 0
}

// signalFreeLimit is how long a command may free its locks after a signal.
const signalFreeLimit = 3 * time.Second

func signalCode(s os.Signal) int { return 128 + int(s.(syscall.Signal)) }

// untilFreed watches over a command that frees its locks after the signal
// first. A terminal that closes sends more than one signal, so another hangup
// or TERM changes nothing; it would leave a lock behind. An interrupt, or the
// end of the time, ends the process at once with the code of the first signal.
// It returns when done or more is closed.
func untilFreed(first os.Signal, more <-chan os.Signal, done <-chan struct{}, exit func(code int)) {
	limit := time.After(signalFreeLimit)
	for {
		select {
		case s, ok := <-more:
			if !ok {
				return
			}
			if s != os.Interrupt {
				continue
			}
		case <-limit:
		case <-done:
			return
		}
		exit(signalCode(first))
		return
	}
}

// signalGate lets a second signal end the process at once, also while the
// watchdog ends the command; for a command with locks, untilFreed says which.
// The first one is left to the command, and one that comes after the
// watchdog's decision changes nothing.
type signalGate struct {
	got    chan os.Signal
	done   chan struct{}
	end    sync.Once
	locks  bool
	second func()
}

// newSignalGate counts the signals that the command handles itself. Any other
// one ends the process as before.
func newSignalGate(own []os.Signal, locks bool, second func()) *signalGate {
	g := &signalGate{got: make(chan os.Signal, 8), done: make(chan struct{}), locks: locks, second: second}
	if len(own) > 0 {
		sys.Notify(g.got, own...)
	}
	go g.count()
	return g
}

func (g *signalGate) count() {
	for n := 1; ; n++ {
		select {
		case s := <-g.got:
			if n < 2 && g.locks {
				untilFreed(s, g.got, g.done, watchdogKill)
				return
			}
			if n < 2 {
				continue
			}
			if g.second != nil {
				g.second()
			}
			watchdogKill(signalCode(s))
			return
		case <-g.done:
			return
		}
	}
}

// drain takes all the signals that end a command, from the decision on.
func (g *signalGate) drain() {
	sys.Notify(g.got, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
}

func (g *signalGate) close() {
	if g != nil {
		signal.Stop(g.got)
		g.end.Do(func() { close(g.done) })
	}
}

// closeOnce returns a channel and a function that closes it once.
func closeOnce() (<-chan struct{}, func()) {
	ch := make(chan struct{})
	return ch, sync.OnceFunc(func() { close(ch) })
}

func hasHelpArg(args []string) bool {
	for _, a := range args {
		if a == "--help" || a == "-h" || a == "-help" {
			return true
		}
	}
	return false
}
