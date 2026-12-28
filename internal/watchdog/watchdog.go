package watchdog

import (
	"context"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/arafathusayn/herdsman/internal/limits"
)

const (
	ExitWatchdog   = 76
	sampleInterval = 5 * time.Second
	cleanupTimeout = 10 * time.Second
	stderrQueue    = 8
)

type Mode string

const (
	ModeWarn Mode = "warn"
	ModeExit Mode = "exit"
	ModeOff  Mode = "off"
)

type Options struct {
	Command  string
	Scenario string
	StateDir string
	Stderr   io.Writer
	Exit     func(int)
	Budgets  *limits.File
	Interval time.Duration
	// StopCommand asks the command to stop through its interrupt path, off the
	// watcher goroutine. A returned channel reports when cleanup is complete.
	StopCommand func() <-chan struct{}
	// NoFDS turns the descriptor check off for commands whose clients open
	// connections of their own.
	NoFDS bool
	// LogWaitTimeout reports that Stop gave up waiting for the log writer, so
	// a caller closing a redacting stderr can bound that close in time.
	LogWaitTimeout func()
	goos           string
	goarch         string
	getenv         func(string) string
	afterSample    func(int)
}

type Handle struct {
	done           chan struct{}
	cancel         context.CancelFunc
	stopOnce       sync.Once
	finishOnce     sync.Once
	cleanupDone    chan struct{}
	cleanupOnce    sync.Once
	exitRequested  atomic.Bool
	exitOnce       sync.Once
	exitDone       chan struct{}
	warnDone       chan struct{}
	logDone        chan struct{}
	breached       atomic.Bool
	dir            string
	flagPath       string
	clk            clock
	exit           func(int)
	stopCommand    func() <-chan struct{}
	logWaitTimeout func()
}

func (h *Handle) Done() <-chan struct{} { return h.done }
func (h *Handle) Breached() bool        { return h.breached.Load() }
func (h *Handle) ExitRequested() bool   { return h.exitRequested.Load() }

func (h *Handle) signalCleanup() {
	h.cleanupOnce.Do(func() {
		if h.cleanupDone != nil {
			close(h.cleanupDone)
		}
	})
}

func (h *Handle) Finish() {
	if h == nil {
		return
	}
	h.finishOnce.Do(func() {
		if h.exitRequested.Load() {
			h.signalCleanup()
			if h.exitDone != nil {
				<-h.exitDone
			}
			return
		}
		h.Stop()
		if h.exitRequested.Load() {
			h.signalCleanup()
			if h.exitDone != nil {
				<-h.exitDone
			}
		}
	})
}

func (h *Handle) Stop() {
	if h == nil {
		return
	}
	h.stopOnce.Do(func() {
		if h.cancel != nil {
			h.cancel()
		}
		if h.done != nil {
			<-h.done
		}
		if !h.exitRequested.Load() {
			h.waitLogs()
			if h.flagPath != "" && flagDirOK(filepath.Dir(h.flagPath)) == nil {
				_ = os.Remove(h.flagPath)
			}
		}
	})
}

func (h *Handle) waitLogs() {
	if h.logDone == nil {
		return
	}
	clk := h.clk
	if clk == nil {
		clk = realClock{}
	}
	select {
	case <-h.logDone:
	case <-clk.After(time.Second):
		if h.logWaitTimeout != nil {
			h.logWaitTimeout()
		}
	}
}

func (h *Handle) requestExit() {
	if !h.exitRequested.CompareAndSwap(false, true) {
		return
	}
	go h.exitRun()
}

func (h *Handle) exitRun() {
	var done <-chan struct{}
	if h.stopCommand != nil {
		done = h.stopCommand()
	}
	if done == nil {
		done = h.cleanupDone
	}
	clk := h.clk
	if clk == nil {
		clk = realClock{}
	}
	select {
	case <-done:
	case <-clk.After(cleanupTimeout):
	}
	h.finishExit()
}

func (h *Handle) finishExit() {
	h.exitOnce.Do(func() {
		if h.cancel != nil {
			h.cancel()
		}
		if h.warnDone != nil {
			clk := h.clk
			if clk == nil {
				clk = realClock{}
			}
			select {
			case <-h.warnDone:
			case <-clk.After(time.Second):
			}
		}
		if h.exit != nil {
			h.exit(ExitWatchdog)
		}
		if h.exitDone != nil {
			close(h.exitDone)
		}
	})
}

func closedHandle() *Handle {
	ch := make(chan struct{})
	close(ch)
	return &Handle{done: ch, cancel: func() {}}
}

func ModeFromEnv(getenv func(string) string) (Mode, error) {
	if getenv == nil {
		getenv = os.Getenv
	}
	switch v := getenv("HERDSMAN_WATCHDOG"); v {
	case "", "warn":
		return ModeWarn, nil
	case "exit":
		return ModeExit, nil
	case "off":
		return ModeOff, nil
	default:
		return "", fmt.Errorf("HERDSMAN_WATCHDOG must be warn, exit or off (got %q)", v)
	}
}

func ValidateEnv(getenv func(string) string) error {
	_, err := ModeFromEnv(getenv)
	return err
}

type clock interface {
	Now() time.Time
	After(time.Duration) <-chan time.Time
}

type realClock struct{}

func (realClock) Now() time.Time                         { return time.Now() }
func (realClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

func Start(ctx context.Context, opts Options) *Handle {
	getenv := opts.getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	if opts.Stderr == nil {
		opts.Stderr = io.Discard
	}
	goos := opts.goos
	if goos == "" {
		goos = runtime.GOOS
		opts.goos = goos
	}
	arch := opts.goarch
	if arch == "" {
		arch = runtime.GOARCH
		opts.goarch = arch
	}
	return start(ctx, opts, &osSampler{self: sysSelf, goos: goos, metrics: readRuntimeMetrics}, realClock{})
}

func start(ctx context.Context, opts Options, smp sampler, clk clock) *Handle {
	getenv := opts.getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	if opts.Stderr == nil {
		opts.Stderr = io.Discard
	}
	goos := opts.goos
	if goos == "" {
		goos = runtime.GOOS
		opts.goos = goos
	}
	arch := opts.goarch
	if arch == "" {
		arch = runtime.GOARCH
		opts.goarch = arch
	}
	mode, err := ModeFromEnv(getenv)
	if err != nil {
		fmt.Fprintf(opts.Stderr, "herdsman watchdog: %v\n", err)
		if opts.Exit != nil {
			opts.Exit(2)
		}
		return closedHandle()
	}
	if mode == ModeOff {
		return closedHandle()
	}
	budgets := opts.Budgets
	if budgets == nil {
		budgets, err = limits.Load()
		if err != nil {
			if getenv("HERDSMAN_WATCHDOG_DEBUG") == "1" {
				fmt.Fprintf(opts.Stderr, "herdsman watchdog: cannot load budgets: %v\n", err)
			}
			return closedHandle()
		}
	}
	entry, ok := chooseEntry(budgets, goos, arch, opts.Command, opts.Scenario)
	if !ok {
		if getenv("HERDSMAN_WATCHDOG_DEBUG") == "1" {
			scenario := opts.Scenario
			if scenario == "" {
				scenario = "idle"
			}
			fmt.Fprintf(opts.Stderr, "herdsman watchdog: no budget entry for %s/%s/%s/%s\n", goos, arch, opts.Command, scenario)
		}
		return closedHandle()
	}
	dir := resolveOptionsDir(opts, getenv)
	trimStale(dir, clk.Now())
	h := &Handle{
		done: make(chan struct{}), dir: dir, flagPath: flagPath(dir, opts.Command, os.Getpid()),
		cleanupDone: make(chan struct{}), exitDone: make(chan struct{}),
		clk: clk, exit: opts.Exit, stopCommand: opts.StopCommand, logWaitTimeout: opts.LogWaitTimeout,
	}
	w := newWatcher(h, opts, mode, getenv, entry, smp, clk)
	if len(w.order) == 0 {
		close(h.done)
		return h
	}
	w.logCh = make(chan logLine, stderrQueue)
	h.logDone = make(chan struct{})
	ctx, cancel := context.WithCancel(ctx)
	h.cancel = cancel
	go w.writeLogs()
	go w.run(ctx)
	return h
}

func chooseEntry(f *limits.File, goos, goarch, command, scenario string) (limits.Entry, bool) {
	// light is tried before idle on purpose: a command with both entries is
	// budgeted for its active clients.
	if e, ok := limits.Lookup(f, goos, goarch, command, "light"); ok {
		return e, true
	}
	want := scenario
	if want == "" || want == "light" {
		want = "idle"
	}
	return limits.Lookup(f, goos, goarch, command, want)
}

func flagPath(dir, command string, pid int) string {
	if dir == "" || !filepath.IsAbs(dir) {
		return ""
	}
	return filepath.Join(dir, flagFileName(command, pid))
}

type sampleRecord struct {
	at time.Time
	s  sample
}

type metricState struct {
	active bool
	over   int
	under  int
}

type metricResult struct {
	name    string
	breach  bool
	reading reading
}

type logLine struct {
	text string
	done chan struct{}
}

type watcher struct {
	h           *Handle
	logCh       chan logLine
	opts        Options
	mode        Mode
	getenv      func(string) string
	entry       limits.Entry
	smp         sampler
	clk         clock
	interval    time.Duration
	metrics     map[string]*metricState
	order       []string
	activeFlags map[string]string
	samples     [7]sampleRecord
	fdBaseline  int
	earlyMedian int64
	fallbackLog bool
	exitCalled  bool
	writeErrLog bool
	sampleErrs  int
}

func newWatcher(h *Handle, opts Options, mode Mode, getenv func(string) string, entry limits.Entry, smp sampler, clk clock) *watcher {
	interval := opts.Interval
	if interval <= 0 {
		interval = sampleInterval
	}
	w := &watcher{
		h: h, opts: opts, mode: mode, getenv: getenv, entry: entry, smp: smp, clk: clk, interval: interval,
		metrics: map[string]*metricState{}, activeFlags: map[string]string{},
	}
	if entry.Watchdog.CPUMSPer30S > 0 {
		w.order = append(w.order, "CPU")
	}
	if entry.Watchdog.PeakRSSBytes > 0 {
		w.order = append(w.order, "RSS")
	}
	if entry.Watchdog.GrowthBytes > 0 {
		w.order = append(w.order, "GROWTH")
	}
	if entry.Watchdog.FDelta > 0 && !opts.NoFDS {
		w.order = append(w.order, "FDS")
	}
	for _, name := range w.order {
		w.metrics[name] = &metricState{}
	}
	return w
}

func (w *watcher) writeLogs() {
	defer close(w.h.logDone)
	for item := range w.logCh {
		_, _ = io.WriteString(w.opts.Stderr, item.text)
		if item.done != nil {
			close(item.done)
		}
	}
}

func (w *watcher) enqueue(text string, done chan struct{}) {
	item := logLine{text: text, done: done}
	select {
	case w.logCh <- item:
	default:
		if done != nil {
			close(done)
		}
	}
}

func (w *watcher) run(ctx context.Context) {
	defer close(w.h.done)
	defer close(w.logCh)
	n := 0
	for {
		select {
		case <-ctx.Done():
			return
		case at := <-w.clk.After(w.interval):
			s, err := w.smp.Sample()
			if err != nil {
				// A failed sample is skipped, not counted; after three in
				// a row say so once.
				w.sampleErrs++
				if w.sampleErrs == 3 {
					w.enqueue(fmt.Sprintf("herdsman watchdog: sampling failed 3 times: %v\n", err), nil)
				}
				continue
			}
			w.sampleErrs = 0
			n++
			w.samples[n%len(w.samples)] = sampleRecord{at: at, s: s}
			if n == 2 {
				w.fdBaseline = s.FDs
			}
			if n == 5 {
				w.earlyMedian = median3([]int64{
					w.at(3).s.Growth, w.at(4).s.Growth, w.at(5).s.Growth,
				})
			}
			w.process(n)
			if w.opts.afterSample != nil {
				w.opts.afterSample(n)
			}
			if w.mode == ModeExit && w.h.ExitRequested() {
				return
			}
		}
	}
}

func (w *watcher) at(n int) sampleRecord {
	return w.samples[n%len(w.samples)]
}

func (w *watcher) process(n int) {
	cur := w.at(n)
	if cur.s.Fallback && !w.fallbackLog {
		w.fallbackLog = true
		w.enqueue(fmt.Sprintf("herdsman watchdog: OS RSS unavailable; using runtime/metrics fallback (goroutines=%d)\n", cur.s.Goroutines), nil)
		changed := false
		for _, name := range []string{"CPU", "FDS"} {
			delete(w.metrics, name)
			if _, ok := w.activeFlags[name]; ok {
				delete(w.activeFlags, name)
				changed = true
			}
		}
		if changed {
			w.writeFlags()
		}
		w.h.breached.Store(len(w.activeFlags) > 0)
	}
	var activated []metricResult
	for _, r := range w.evaluate(n) {
		m := w.metrics[r.name]
		switch {
		case !m.active && r.breach:
			m.over++
			m.under = 0
			if m.over >= 3 {
				activated = append(activated, r)
			}
		case !m.active:
			m.over = 0
			m.under = 0
		case r.breach:
			m.under = 0
		default:
			m.under++
			if m.under >= 2 {
				w.recover(r.name)
			}
		}
	}
	if len(activated) > 0 {
		w.activateBatch(activated)
	}
}

func (w *watcher) evaluate(n int) []metricResult {
	var out []metricResult
	cur := w.at(n)
	if n >= 3 {
		if _, ok := w.metrics["RSS"]; ok {
			limit := w.entry.Watchdog.PeakRSSBytes
			v := cur.s.Trigger
			out = append(out, metricResult{
				name: "RSS", breach: v > limit,
				reading: reading{actual: formatBytes(v), budget: formatBytes(limit)},
			})
		}
		if _, ok := w.metrics["FDS"]; ok {
			baseline := w.fdBaseline
			limit := int64(baseline) + w.entry.Watchdog.FDelta
			v := int64(cur.s.FDs)
			out = append(out, metricResult{
				name: "FDS", breach: v > limit,
				reading: reading{actual: strconv.FormatInt(v, 10), budget: strconv.FormatInt(limit, 10)},
			})
		}
	}
	if n >= 8 {
		if _, ok := w.metrics["CPU"]; ok {
			base := w.at(n - 6)
			window := cur.at.Sub(base.at)
			windowMS := float64(window) / float64(time.Millisecond)
			if windowMS <= 0 {
				windowMS = 30000
			}
			deltaMS := float64(cur.s.CPU-base.s.CPU) / float64(time.Millisecond)
			rate := deltaMS * 30000 / windowMS
			limit := w.entry.Watchdog.CPUMSPer30S
			out = append(out, metricResult{
				name: "CPU", breach: rate > limit,
				reading: formatCPUReading(rate, limit),
			})
		}
		if _, ok := w.metrics["GROWTH"]; ok {
			late := []int64{w.at(n - 2).s.Growth, w.at(n - 1).s.Growth, w.at(n).s.Growth}
			diff := median3(late) - w.earlyMedian
			limit := w.entry.Watchdog.GrowthBytes
			out = append(out, metricResult{
				name: "GROWTH", breach: diff > limit,
				reading: reading{actual: formatBytes(diff), budget: formatBytes(limit)},
			})
		}
	}
	return out
}

func median3(v []int64) int64 {
	cp := append([]int64(nil), v...)
	sort.Slice(cp, func(i, j int) bool { return cp[i] < cp[j] })
	return cp[len(cp)/2]
}

func formatCPUReading(rate, limit float64) reading {
	actualMS := math.Round(rate)
	limitMS := math.Round(limit)
	if rate > limit && actualMS <= limitMS {
		actualMS = limitMS + 1
	}
	return reading{actual: formatCPU(actualMS), budget: formatCPU(limitMS) + "/30s"}
}

func (w *watcher) activateBatch(batch []metricResult) {
	for _, r := range batch {
		m := w.metrics[r.name]
		m.active = true
		m.under = 0
		w.activeFlags[r.name] = canonicalFlag(w.opts.Command, r.name, r.reading)
	}
	w.writeFlags()
	w.h.breached.Store(len(w.activeFlags) > 0)
	// Ask for the exit before reporting: a blocked stderr must not stop the
	// exit; the exit waits at most one second for the warning lines.
	var warnDone chan struct{}
	if w.mode == ModeExit && !w.exitCalled {
		w.exitCalled = true
		warnDone = make(chan struct{})
		w.h.warnDone = warnDone
		w.h.requestExit()
	}
	for i, r := range batch {
		m := w.metrics[r.name]
		var done chan struct{}
		if i == len(batch)-1 {
			done = warnDone
		}
		w.enqueue(warningLine(w.opts.Command, r.name, r.reading, time.Duration(m.over)*w.interval, w.mode)+"\n", done)
	}
}

func (w *watcher) recover(name string) {
	m := w.metrics[name]
	m.active = false
	m.over = 0
	m.under = 0
	delete(w.activeFlags, name)
	w.enqueue(recoveryLine(w.opts.Command, name)+"\n", nil)
	w.writeFlags()
	w.h.breached.Store(len(w.activeFlags) > 0)
}

func (w *watcher) writeFlags() {
	if err := writeFlagFile(w.h.dir, w.h.flagPath, w.activeFlags); err != nil && !w.writeErrLog {
		w.writeErrLog = true
		w.enqueue(fmt.Sprintf("herdsman watchdog: cannot write flag file: %v\n", err), nil)
	}
}
