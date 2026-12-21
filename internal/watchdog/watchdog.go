package watchdog

import (
	"context"
	"fmt"
	"io"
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
)

type Mode string

const (
	ModeWarn Mode = "warn"
	ModeExit Mode = "exit"
	ModeOff  Mode = "off"
)

type Options struct {
	Command     string
	Scenario    string
	StateDir    string
	Stderr      io.Writer
	Exit        func(int)
	Budgets     *limits.File
	goos        string
	getenv      func(string) string
	afterSample func(int)
}

type Handle struct {
	done     chan struct{}
	cancel   context.CancelFunc
	stopOnce sync.Once
	breached atomic.Bool
	dir      string
	flagPath string
}

func (h *Handle) Done() <-chan struct{} { return h.done }
func (h *Handle) Breached() bool        { return h.breached.Load() }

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
		if h.flagPath != "" {
			_ = os.Remove(h.flagPath)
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
	entry, ok := chooseEntry(budgets, goos, opts.Command, opts.Scenario)
	if !ok {
		if getenv("HERDSMAN_WATCHDOG_DEBUG") == "1" {
			scenario := opts.Scenario
			if scenario == "" {
				scenario = "idle"
			}
			fmt.Fprintf(opts.Stderr, "herdsman watchdog: no budget entry for %s/%s/%s\n", goos, opts.Command, scenario)
		}
		return closedHandle()
	}
	dir := resolveOptionsDir(opts, getenv)
	trimStale(dir, clk.Now())
	h := &Handle{done: make(chan struct{}), dir: dir, flagPath: flagPath(dir, opts.Command, os.Getpid())}
	w := newWatcher(h, opts, mode, getenv, entry, smp, clk)
	if len(w.order) == 0 {
		close(h.done)
		return h
	}
	ctx, cancel := context.WithCancel(ctx)
	h.cancel = cancel
	go w.run(ctx)
	return h
}

func chooseEntry(f *limits.File, goos, command, scenario string) (limits.Entry, bool) {
	if e, ok := limits.Lookup(f, goos, command, "light"); ok {
		return e, true
	}
	want := scenario
	if want == "" || want == "light" {
		want = "idle"
	}
	return limits.Lookup(f, goos, command, want)
}

func flagPath(dir, command string, pid int) string {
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

type watcher struct {
	h           *Handle
	opts        Options
	mode        Mode
	getenv      func(string) string
	entry       limits.Entry
	smp         sampler
	clk         clock
	metrics     map[string]*metricState
	order       []string
	activeFlags map[string]string
	samples     []sampleRecord
	fallbackLog bool
	exitCalled  bool
	writeErrLog bool
}

func newWatcher(h *Handle, opts Options, mode Mode, getenv func(string) string, entry limits.Entry, smp sampler, clk clock) *watcher {
	w := &watcher{
		h: h, opts: opts, mode: mode, getenv: getenv, entry: entry, smp: smp, clk: clk,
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
	if entry.Watchdog.FDelta > 0 {
		w.order = append(w.order, "FDS")
	}
	for _, name := range w.order {
		w.metrics[name] = &metricState{}
	}
	return w
}

func (w *watcher) run(ctx context.Context) {
	defer close(w.h.done)
	n := 0
	for {
		select {
		case <-ctx.Done():
			return
		case at := <-w.clk.After(sampleInterval):
			s, err := w.smp.Sample()
			if err != nil {
				continue
			}
			n++
			w.samples = append(w.samples, sampleRecord{at: at, s: s})
			w.process(n)
			if w.opts.afterSample != nil {
				w.opts.afterSample(n)
			}
		}
	}
}

func (w *watcher) process(n int) {
	cur := w.samples[n-1]
	if cur.s.Fallback && !w.fallbackLog {
		w.fallbackLog = true
		fmt.Fprintf(w.opts.Stderr, "herdsman watchdog: OS RSS unavailable; using runtime/metrics fallback (goroutines=%d)\n", cur.s.Goroutines)
	}
	for _, r := range w.evaluate(n) {
		m := w.metrics[r.name]
		switch {
		case !m.active && r.breach:
			m.over++
			m.under = 0
			if m.over >= 3 {
				w.activate(r)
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
}

func (w *watcher) evaluate(n int) []metricResult {
	var out []metricResult
	cur := w.samples[n-1]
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
			baseline := w.samples[1].s.FDs
			limit := int64(baseline) + w.entry.Watchdog.FDelta
			v := int64(cur.s.FDs)
			out = append(out, metricResult{
				name: "FDS", breach: v > limit,
				reading: reading{actual: strconv.FormatInt(v, 10), budget: strconv.FormatInt(w.entry.Watchdog.FDelta, 10)},
			})
		}
	}
	if n >= 8 {
		if _, ok := w.metrics["CPU"]; ok {
			base := w.samples[n-7]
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
				reading: reading{actual: formatCPU(rate), budget: formatCPU(limit) + "/30s"},
			})
		}
		if _, ok := w.metrics["GROWTH"]; ok {
			early := []int64{w.samples[2].s.Growth, w.samples[3].s.Growth, w.samples[4].s.Growth}
			late := []int64{w.samples[n-3].s.Growth, w.samples[n-2].s.Growth, w.samples[n-1].s.Growth}
			diff := median3(late) - median3(early)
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

func (w *watcher) activate(r metricResult) {
	m := w.metrics[r.name]
	m.active = true
	m.under = 0
	flag := canonicalFlag(w.opts.Command, r.name, r.reading)
	w.activeFlags[r.name] = flag
	fmt.Fprintln(w.opts.Stderr, warningLine(w.opts.Command, r.name, r.reading, time.Duration(m.over)*sampleInterval))
	w.writeFlags()
	w.h.breached.Store(len(w.activeFlags) > 0)
	if w.mode == ModeExit && !w.exitCalled {
		w.exitCalled = true
		if w.opts.Exit != nil {
			w.opts.Exit(ExitWatchdog)
		}
	}
}

func (w *watcher) recover(name string) {
	m := w.metrics[name]
	m.active = false
	m.over = 0
	m.under = 0
	delete(w.activeFlags, name)
	fmt.Fprintln(w.opts.Stderr, recoveryLine(w.opts.Command, name))
	w.writeFlags()
	w.h.breached.Store(len(w.activeFlags) > 0)
}

func (w *watcher) writeFlags() {
	if err := writeFlagFile(w.h.dir, w.h.flagPath, w.activeFlags); err != nil && !w.writeErrLog {
		w.writeErrLog = true
		fmt.Fprintf(w.opts.Stderr, "herdsman watchdog: cannot write flag file: %v\n", err)
	}
}
