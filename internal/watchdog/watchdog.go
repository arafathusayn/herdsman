// Package watchdog lets a long-running command watch its own CPU, memory and
// open files. rules decide, flagFile keeps what they found, exiter ends the
// command, and watcher joins them.
package watchdog

import (
	"context"
	"errors"
	"fmt"
	"io"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/arafathusayn/herdsman/internal/limits"
	"github.com/arafathusayn/herdsman/internal/sys"
)

const (
	sampleInterval = 5 * time.Second
	stderrQueue    = 8
	// settleWait is how long a blocked flag folder may hold up a normal end.
	settleWait = 2 * time.Second
)

// Options describe one watched command.
type Options struct {
	Mode     Mode
	Command  string
	Scenario string // "" is idle
	Dir      string // the flag folder, from ResolveDir
	Stderr   io.Writer
	Budgets  *limits.File // nil: the committed table
	Interval time.Duration
	// NoFDS turns the descriptor check off for commands whose clients open
	// connections of their own.
	NoFDS bool

	// Stop asks the command to end, in mode exit. It may block.
	Stop func()
	// Limit is the time from the decision to the hard end (0: 10 s).
	Limit time.Duration
	// Exit closes the output and ends the process. Kill ends it at once.
	Exit, Kill func(int)

	// LogStuck reports that a reader of stderr takes nothing, so that a caller
	// who closes that stream can limit its wait.
	LogStuck func()
	// Flags keeps the flags (nil: a file in Dir).
	Flags FlagStore

	goos, goarch string
	probe        func() error // why this build cannot measure
	afterSample  func(int)
}

// Handle is a running watchdog. A nil Handle is one that is off.
type Handle struct {
	exiter   *exiter
	cancel   context.CancelFunc
	done     chan struct{} // the watcher has ended
	logDone  chan struct{} // its lines are out
	quiet    atomic.Bool   // no more lines are wanted
	breached atomic.Bool
	settle   sync.Once
	logStuck func()
	clk      clock
}

// Ending says that the watchdog has decided to end the command.
func (h *Handle) Ending() bool { return h != nil && h.exiter.decided() }

// Breached says that a flag is up.
func (h *Handle) Breached() bool { return h != nil && h.breached.Load() }

// Settle ends the watching when the command has ended its work: the watcher
// stops, its lines go out, and its flag goes unless the watchdog ends the
// command. After it nothing more is written.
func (h *Handle) Settle() {
	if h == nil {
		return
	}
	h.settle.Do(func() {
		h.cancel()
		select {
		case <-h.done:
		case <-h.clk.After(settleWait):
		}
		h.waitLogs()
		h.quiet.Store(true)
		h.exiter.state.CompareAndSwap(running, settled)
	})
}

// Finish is the last step of the command. When the watchdog ends the command
// it lets that exit go on, and does not return.
func (h *Handle) Finish() {
	if h == nil {
		return
	}
	h.Settle()
	if h.exiter.decided() {
		h.exiter.finish()
	}
}

func (h *Handle) waitLogs() {
	select {
	case <-h.logDone:
	case <-h.clk.After(logWait):
		if h.logStuck != nil {
			h.logStuck()
		}
	}
}

type clock interface {
	Now() time.Time
	After(time.Duration) <-chan time.Time
}

type realClock struct{}

func (realClock) Now() time.Time                         { return time.Now() }
func (realClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

// Start watches this process until the Handle settles. It is nil when nothing
// is watched; in the modes warn and exit one line then says so.
func Start(o Options) *Handle {
	o.probe = func() error {
		if _, err := sys.Self(); errors.Is(err, sys.ErrUnsupported) {
			return errors.New("this build cannot measure a process")
		}
		return nil
	}
	return start(o, osSampler{self: sys.Self, goos: runtime.GOOS}, realClock{})
}

func start(o Options, smp sampler, clk clock) *Handle {
	if o.Mode != ModeWarn && o.Mode != ModeExit {
		return nil
	}
	if o.Stderr == nil {
		o.Stderr = io.Discard
	}
	if o.goos == "" {
		o.goos, o.goarch = runtime.GOOS, runtime.GOARCH
	}
	budget, err := findBudget(o)
	if err == nil && o.probe != nil {
		err = o.probe()
	}
	if err != nil {
		fmt.Fprintf(o.Stderr, "%s; nothing is watched: %v\n", Notice, err)
		return nil
	}
	trimStale(o.Dir, clk.Now())
	if o.Flags == nil {
		o.Flags = newFlagFile(o.Dir, o.Command)
	}
	if o.Interval <= 0 {
		o.Interval = sampleInterval
	}
	if o.Limit <= 0 {
		o.Limit = defaultLimit
	}
	h := &Handle{done: make(chan struct{}), logDone: make(chan struct{}), logStuck: o.LogStuck, clk: clk}
	h.exiter = &exiter{
		command: o.Command, limit: o.Limit, clk: clk, stop: o.Stop, exit: o.Exit, kill: o.Kill,
		say: func(line string) { _, _ = io.WriteString(o.Stderr, line) },
		reported: func() {
			<-h.done
			h.waitLogs()
		},
		commandDone: make(chan struct{}), exited: make(chan struct{}),
	}
	ctx, cancel := context.WithCancel(context.Background())
	h.cancel = cancel
	w := &watcher{h: h, o: o, rules: newRules(budget, o.NoFDS), smp: smp, clk: clk, flags: map[string]string{}, logs: make(chan string, stderrQueue)}
	w.log(Notice) // in the queue, so that a reader that takes nothing holds up no start
	go w.writeLogs()
	go w.run(ctx)
	return h
}

// findBudget is what the command is held against.
func findBudget(o Options) (limits.WatchdogBudget, error) {
	if o.Budgets == nil {
		var err error
		if o.Budgets, err = limits.Load(); err != nil {
			return limits.WatchdogBudget{}, err
		}
	}
	entry, ok := chooseEntry(o.Budgets, o.goos, o.goarch, o.Command, o.Scenario)
	if !ok || entry.Watchdog == (limits.WatchdogBudget{}) {
		return limits.WatchdogBudget{}, fmt.Errorf("there is no budget for %s on %s/%s", o.Command, o.goos, o.goarch)
	}
	return entry.Watchdog, nil
}

// chooseEntry takes light before idle: a command with both entries is held
// against the budget of one with active clients.
func chooseEntry(f *limits.File, goos, goarch, command, scenario string) (limits.Entry, bool) {
	if e, ok := limits.Lookup(f, goos, goarch, command, "light"); ok {
		return e, true
	}
	if scenario == "" || scenario == "light" {
		scenario = "idle"
	}
	return limits.Lookup(f, goos, goarch, command, scenario)
}

// watcher takes a sample at each interval, and acts on what the rules say.
type watcher struct {
	h     *Handle
	o     Options
	rules *rules
	smp   sampler
	clk   clock
	flags map[string]string // the active flags by metric
	logs  chan string

	samples    int
	sampleErrs int
	writeErr   bool // a failed flag was reported
}

func (w *watcher) run(ctx context.Context) {
	defer close(w.h.done)
	defer close(w.logs)
	for {
		select {
		case <-ctx.Done():
			_ = w.o.Flags.Write(nil)
			return
		case at := <-w.clk.After(w.o.Interval):
			w.look(at)
			if w.h.exiter.decided() {
				return // the flag stays as the record of the exit
			}
		}
	}
}

func (w *watcher) look(at time.Time) {
	s, err := w.smp.Sample()
	if err != nil {
		// A failed sample is left out. Three in a row are said once.
		if w.sampleErrs++; w.sampleErrs == 3 {
			w.log(fmt.Sprintf("herdsman watchdog: sampling failed 3 times: %v", err))
		}
		return
	}
	w.sampleErrs = 0
	w.samples++
	w.act(w.rules.add(at, s))
	if w.o.afterSample != nil {
		w.o.afterSample(w.samples)
	}
}

func (w *watcher) act(c change) {
	if len(c.started)+len(c.ended) == 0 {
		return
	}
	// The decision comes first: its hard limit covers all that follows.
	if len(c.started) > 0 && w.o.Mode == ModeExit {
		w.h.exiter.decide()
	}
	for _, b := range c.started {
		w.flags[b.metric] = canonicalFlag(w.o.Command, b.metric, b.reading)
	}
	for _, metric := range c.ended {
		delete(w.flags, metric)
	}
	w.h.breached.Store(len(w.flags) > 0)
	w.writeFlags()
	for _, b := range c.started {
		w.log(warningLine(w.o.Command, b.metric, b.reading, time.Duration(b.samples)*w.o.Interval, w.o.Mode))
	}
	for _, metric := range c.ended {
		w.log(recoveryLine(w.o.Command, metric))
	}
}

func (w *watcher) writeFlags() {
	var lines []string
	for _, line := range w.flags {
		lines = append(lines, line)
	}
	slices.Sort(lines)
	if err := w.o.Flags.Write(lines); err != nil && !w.writeErr {
		w.writeErr = true
		w.log(fmt.Sprintf("herdsman watchdog: no flag is kept: %v", err))
	}
}

// log never waits: a reader of stderr that takes nothing costs lines, not
// samples.
func (w *watcher) log(line string) {
	select {
	case w.logs <- line + "\n":
	default:
	}
}

func (w *watcher) writeLogs() {
	defer close(w.h.logDone)
	for line := range w.logs {
		if !w.h.quiet.Load() {
			_, _ = io.WriteString(w.o.Stderr, line)
		}
	}
}

func warningLine(command, metric string, r reading, sustained time.Duration, mode Mode) string {
	end := "(warning only)"
	if mode == ModeExit {
		end = fmt.Sprintf("(exiting with code %d)", ExitWatchdog)
	}
	return fmt.Sprintf("herdsman watchdog: %s %s=%s budget=%s sustained=%s %s",
		command, metric, r.actual, r.budget, sustained, end)
}

func recoveryLine(command, metric string) string {
	return fmt.Sprintf("herdsman watchdog: %s %s=recovered", command, metric)
}
