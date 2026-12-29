package watchdog

import (
	"errors"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/limits"
	"github.com/arafathusayn/herdsman/internal/sys"
)

const testWait = 10 * time.Second

func mapGetenv(kv map[string]string) func(string) string {
	return func(k string) string { return kv[k] }
}

func within[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(testWait):
		t.Fatalf("not in time: %s", what)
		panic("unreachable")
	}
}

type record struct {
	mu sync.Mutex
	b  strings.Builder
}

func (r *record) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.b.Write(p)
}

func (r *record) String() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.b.String()
}

// blocked is a stderr whose reader takes nothing until free is closed.
type blocked struct {
	entered chan struct{}
	free    chan struct{}
	once    sync.Once
}

func newBlocked(t *testing.T) *blocked {
	b := &blocked{entered: make(chan struct{}), free: make(chan struct{})}
	t.Cleanup(func() { close(b.free) })
	return b
}

func (b *blocked) Write(p []byte) (int, error) {
	b.once.Do(func() { close(b.entered) })
	<-b.free
	return len(p), nil
}

// fakeClock steps the watcher's interval and the hard limit by hand. Other
// waits are real.
type fakeClock struct {
	step, limit chan time.Time
}

func (c *fakeClock) Now() time.Time { return time.Now() }

func (c *fakeClock) After(d time.Duration) <-chan time.Time {
	switch d {
	case sampleInterval:
		return c.step
	case defaultLimit:
		return c.limit
	}
	return time.After(d)
}

type fakeSampler struct {
	values []sample
	errs   map[int]error
	calls  int
}

func (f *fakeSampler) Sample() (sample, error) {
	i := f.calls
	f.calls++
	if err := f.errs[i]; err != nil {
		return sample{}, err
	}
	return f.values[min(i, len(f.values)-1)], nil
}

func rss(values ...int64) []sample {
	var out []sample
	for _, v := range values {
		out = append(out, sample{Trigger: v})
	}
	return out
}

func table(command, scenario string, b limits.WatchdogBudget) *limits.File {
	return &limits.File{Schema: 1, Entries: []limits.Entry{{OS: "linux", Arch: "amd64", Command: command, Scenario: scenario, Watchdog: b}}}
}

type rig struct {
	h     *Handle
	clk   *fakeClock
	smp   *fakeSampler
	out   *record
	dir   string
	after chan int
	at    time.Time
	stops chan struct{}
	exits chan int
	kills chan int
}

func newRig(t *testing.T, o Options, smp *fakeSampler) *rig {
	t.Helper()
	r := &rig{clk: &fakeClock{step: make(chan time.Time), limit: make(chan time.Time, 1)}, smp: smp, out: &record{}, at: time.Unix(0, 0),
		after: make(chan int, 64), stops: make(chan struct{}, 4), exits: make(chan int, 4), kills: make(chan int, 4)}
	if o.Command == "" {
		o.Command = "web"
	}
	if o.Budgets == nil {
		o.Budgets = table(o.Command, "idle", limits.WatchdogBudget{PeakRSSBytes: 1000})
	}
	if o.Mode == "" {
		o.Mode = ModeWarn
	}
	if o.Dir == "" {
		o.Dir = filepath.Join(t.TempDir(), "flags")
	}
	r.dir = o.Dir
	if o.Stderr == nil {
		o.Stderr = r.out
	}
	o.goos, o.goarch = "linux", "amd64"
	o.afterSample = func(n int) { r.after <- n }
	if o.Stop == nil {
		o.Stop = func() { r.stops <- struct{}{} }
	}
	if o.Exit == nil {
		o.Exit = func(code int) { r.exits <- code }
	}
	o.Kill = func(code int) { r.kills <- code }
	r.h = start(o, smp, r.clk)
	t.Cleanup(r.h.Settle)
	return r
}

// tick is one interval without waiting for a good sample.
func (r *rig) tick(t *testing.T) {
	t.Helper()
	r.at = r.at.Add(sampleInterval)
	select {
	case r.clk.step <- r.at:
	case <-time.After(testWait):
		t.Fatal("the watcher takes no step")
	}
}

func (r *rig) step(t *testing.T, n int) {
	t.Helper()
	for range n {
		r.tick(t)
		within(t, r.after, "a sample")
	}
}

func (r *rig) flag() string { return filepath.Join(r.dir, flagFileName("web", os.Getpid())) }

const warned = "herdsman watchdog: web RSS=2000B budget=1000B sustained=15s (warning only)\n"

func TestBreachRecoveryAndNextBreach(t *testing.T) {
	r := newRig(t, Options{}, &fakeSampler{values: rss(1, 1, 2000, 2000, 2000, 1, 1, 2000, 2000, 2000)})
	r.step(t, 4)
	if r.h.Breached() || len(ReadFlags(r.dir)) != 0 {
		t.Fatal("a flag before three samples over the budget")
	}
	r.step(t, 1)
	if got := ReadFlags(r.dir); !slices.Equal(got, []string{"watchdog web RSS 2000B>1000B"}) || !r.h.Breached() {
		t.Fatalf("flags = %q", got)
	}
	if fi, err := os.Stat(r.flag()); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("flag file: %v, %v", fi, err)
	}
	r.step(t, 1)
	if !r.h.Breached() {
		t.Fatal("recovered after one good sample")
	}
	r.step(t, 1)
	if _, err := os.Lstat(r.flag()); !os.IsNotExist(err) || r.h.Breached() {
		t.Fatalf("flag after the recovery: %v", err)
	}
	r.step(t, 3)
	if len(ReadFlags(r.dir)) != 1 {
		t.Fatal("no flag for the second breach")
	}
	r.h.Finish()
	if entries, _ := os.ReadDir(r.dir); len(entries) != 0 {
		t.Fatalf("files after the end: %v", entries)
	}
	if got, want := r.out.String(), Notice+"\n"+warned+"herdsman watchdog: web RSS=recovered\n"+warned; got != want {
		t.Fatalf("stderr = %q, want %q", got, want)
	}
	if len(r.stops)+len(r.exits)+len(r.kills) != 0 {
		t.Fatal("warn ended the command")
	}
}

func TestShortSpikeChangesNothing(t *testing.T) {
	r := newRig(t, Options{Mode: ModeExit}, &fakeSampler{values: rss(1, 1, 2000, 2000, 1)})
	r.step(t, 10)
	r.h.Finish()
	if got := r.out.String(); got != Notice+"\n" {
		t.Fatalf("stderr = %q", got)
	}
	if entries, _ := os.ReadDir(r.dir); len(entries)+len(r.stops)+len(r.exits) != 0 {
		t.Fatalf("a spike left %v", entries)
	}
}

func TestSeveralMetricsShareOneFile(t *testing.T) {
	v := []sample{{FDs: 10}, {FDs: 10}}
	for range 3 {
		v = append(v, sample{FDs: 20, Trigger: 2000})
	}
	v = append(v, sample{FDs: 20}, sample{FDs: 20})
	r := newRig(t, Options{Budgets: table("web", "idle", limits.WatchdogBudget{PeakRSSBytes: 1000, FDelta: 4})}, &fakeSampler{values: v})
	r.step(t, 5)
	if got := ReadFlags(r.dir); !slices.Equal(got, []string{"watchdog web FDS 20>14", "watchdog web RSS 2000B>1000B"}) {
		t.Fatalf("flags = %q", got)
	}
	r.step(t, 2)
	if got := ReadFlags(r.dir); !slices.Equal(got, []string{"watchdog web FDS 20>14"}) || !r.h.Breached() {
		t.Fatalf("flags after one recovery = %q", got)
	}
}

func TestOffStartsNothing(t *testing.T) {
	out, smp := &record{}, &fakeSampler{values: rss(1)}
	dir := filepath.Join(t.TempDir(), "flags")
	for _, mode := range []Mode{"", ModeOff} {
		h := start(Options{Mode: mode, Command: "web", Dir: dir, Stderr: out, Budgets: table("web", "idle", limits.WatchdogBudget{PeakRSSBytes: 1}), goos: "linux", goarch: "amd64"}, smp, realClock{})
		if h != nil {
			t.Fatal("off gave a handle")
		}
		h.Settle() // a nil handle is one that is off
		h.Finish()
		if h.Ending() || h.Breached() {
			t.Fatal("a nil handle breached")
		}
	}
	if _, err := os.Lstat(dir); !os.IsNotExist(err) || out.String() != "" || smp.calls != 0 {
		t.Fatalf("off did something: %v, %q, %d samples", err, out.String(), smp.calls)
	}
}

func TestOneLineWhenNothingIsWatched(t *testing.T) {
	unsupported := func() error { return errors.New("this build cannot measure a process") }
	for name, c := range map[string]struct {
		o    Options
		want string
	}{
		"no entry":    {Options{Command: "wait"}, "there is no budget for wait on linux/amd64"},
		"empty entry": {Options{Command: "web", Budgets: table("web", "idle", limits.WatchdogBudget{})}, "there is no budget for web on linux/amd64"},
		"no sampler":  {Options{Command: "web", probe: unsupported}, "this build cannot measure a process"},
	} {
		t.Run(name, func(t *testing.T) {
			out := &record{}
			c.o.Mode, c.o.Stderr, c.o.goos, c.o.goarch = ModeExit, out, "linux", "amd64"
			if c.o.Budgets == nil {
				c.o.Budgets = table("web", "idle", limits.WatchdogBudget{PeakRSSBytes: 1})
			}
			if h := start(c.o, &fakeSampler{values: rss(1)}, realClock{}); h != nil {
				t.Fatal("something is watched")
			}
			if got, want := out.String(), Notice+"; nothing is watched: "+c.want+"\n"; got != want {
				t.Fatalf("stderr = %q, want %q", got, want)
			}
		})
	}
}

// The committed table reaches the watcher: what is watched depends on the
// table alone.
func TestCommittedTableReachesStart(t *testing.T) {
	f, err := limits.Load()
	if err != nil {
		t.Fatal(err)
	}
	_, has := chooseEntry(f, runtime.GOOS, runtime.GOARCH, "web", "idle")
	out := &record{}
	h := Start(Options{Mode: ModeWarn, Command: "web", Dir: filepath.Join(t.TempDir(), "flags"), Stderr: out})
	h.Finish()
	if (h != nil) != has {
		t.Fatalf("watched = %v, the table has an entry = %v", h != nil, has)
	}
	if !strings.HasPrefix(out.String(), Notice) || strings.Contains(out.String(), "nothing is watched") == has {
		t.Fatalf("stderr = %q", out.String())
	}
}

// An mcp takes more memory when its use begins. That is no breach under the
// ceiling of the committed table, and above it is one.
func TestWarmUpIsNoBreach(t *testing.T) {
	f, err := limits.Load()
	if err != nil {
		t.Fatal(err)
	}
	e, ok := chooseEntry(f, "darwin", "arm64", "mcp", "idle")
	if !ok || e.Watchdog.PeakRSSBytes <= 16<<20 {
		t.Fatalf("the budget of mcp = %+v, %v", e.Watchdog, ok)
	}
	v := append(flat(5, sample{Trigger: 11 << 20}), flat(12, sample{Trigger: 16 << 20})...)
	warm := len(v)
	v = append(v, flat(3, sample{Trigger: e.Watchdog.PeakRSSBytes + 1})...)
	v = append(v, sample{Trigger: 16 << 20})
	for _, mode := range []Mode{ModeWarn, ModeExit} {
		t.Run(string(mode), func(t *testing.T) {
			r := newRig(t, Options{Mode: mode, Command: "mcp", Budgets: table("mcp", "idle", e.Watchdog)}, &fakeSampler{values: v})
			r.step(t, warm+2)
			if len(ReadFlags(r.dir)) != 0 || r.h.Breached() || r.h.Ending() || len(r.stops) != 0 {
				t.Fatalf("a breach of a healthy mcp: %q", r.out.String())
			}
			r.step(t, 1)
			if got := ReadFlags(r.dir); len(got) != 1 || !strings.HasPrefix(got[0], "watchdog mcp RSS ") {
				t.Fatalf("flags over the ceiling = %q", got)
			}
			if mode == ModeWarn {
				r.step(t, 2)
				r.h.Finish()
				if len(ReadFlags(r.dir)) != 0 || !strings.HasSuffix(r.out.String(), "mcp RSS=recovered\n") || len(r.stops)+len(r.exits) != 0 {
					t.Fatalf("after the recovery: %q", r.out.String())
				}
				return
			}
			within(t, r.stops, "the stop of the command")
			r.h.Finish()
			if code := within(t, r.exits, "the exit"); code != ExitWatchdog {
				t.Fatalf("exit %d", code)
			}
		})
	}
}

func TestLightBudgetComesFirst(t *testing.T) {
	f := table("web", "idle", limits.WatchdogBudget{PeakRSSBytes: 1})
	f.Entries = append(f.Entries, limits.Entry{OS: "linux", Arch: "amd64", Command: "web", Scenario: "light", Watchdog: limits.WatchdogBudget{PeakRSSBytes: 2}},
		limits.Entry{OS: "linux", Arch: "arm64", Command: "wait", Scenario: "idle", Watchdog: limits.WatchdogBudget{PeakRSSBytes: 3}})
	if e, ok := chooseEntry(f, "linux", "amd64", "web", "idle"); !ok || e.Watchdog.PeakRSSBytes != 2 {
		t.Fatalf("web = %+v, %v", e, ok)
	}
	if e, ok := chooseEntry(f, "linux", "arm64", "wait", ""); !ok || e.Watchdog.PeakRSSBytes != 3 {
		t.Fatalf("wait = %+v, %v", e, ok)
	}
	if _, ok := chooseEntry(f, "linux", "amd64", "wait", ""); ok {
		t.Fatal("the budget of another architecture was taken")
	}
}

func TestSamplingErrors(t *testing.T) {
	boom := errors.New("boom")
	r := newRig(t, Options{}, &fakeSampler{values: rss(1), errs: map[int]error{1: boom, 4: boom, 5: boom, 6: boom, 7: boom}})
	r.step(t, 1)
	r.tick(t)
	r.step(t, 2)
	for range 4 {
		r.tick(t)
	}
	r.step(t, 1)
	r.h.Finish()
	if got, want := r.out.String(), Notice+"\nherdsman watchdog: sampling failed 3 times: boom\n"; got != want {
		t.Fatalf("stderr = %q, want %q", got, want)
	}
}

func TestFlagTroubleIsSaidOnce(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	r := newRig(t, Options{Dir: filepath.Join(file, "flags")}, &fakeSampler{values: rss(1, 1, 2000, 2000, 2000, 1, 1, 2000)})
	r.step(t, 10)
	r.h.Finish()
	got := r.out.String()
	if strings.Count(got, "no flag is kept: ") != 1 || strings.Count(got, warned) != 2 {
		t.Fatalf("stderr = %q", got)
	}
}

func TestOldFlagUnderOwnNumberStays(t *testing.T) {
	dir := safeDir(t)
	path := filepath.Join(dir, flagFileName("web", os.Getpid()))
	put(t, path, body(line1), 2*time.Hour)
	r := newRig(t, Options{Dir: dir}, &fakeSampler{values: rss(1, 1, 2000, 2000, 2000, 1, 1, 2000)})
	r.step(t, 10)
	r.h.Finish()
	has(t, path, body(line1))
	if got := r.out.String(); strings.Count(got, "it stays") != 1 || strings.Count(got, warned) != 2 {
		t.Fatalf("stderr = %q", got)
	}
}

func TestNoFolderWritesNoFile(t *testing.T) {
	t.Chdir(t.TempDir())
	f := newFlagFile("", "web")
	if err := f.Write([]string{"watchdog web RSS 2B>1B"}); err == nil {
		t.Fatal("a flag was written without a folder")
	}
	if err := f.Write(nil); err != nil {
		t.Fatal(err)
	}
	if entries, _ := os.ReadDir("."); len(entries) != 0 {
		t.Fatalf("files: %v", entries)
	}
}

// A reader that takes nothing, from the start on, costs lines but no samples,
// and holds up a normal end for a short time only.
func TestBlockedStderrKeepsWatching(t *testing.T) {
	stuck := make(chan struct{})
	b := newBlocked(t)
	var values []int64
	for range 2 * stderrQueue {
		values = append(values, 2000, 2000, 2000, 1, 1)
	}
	r := newRig(t, Options{Stderr: b, LogStuck: func() { close(stuck) }}, &fakeSampler{values: rss(append([]int64{1, 1}, values...)...)})
	within(t, b.entered, "the first line")
	r.step(t, 2+5*2*stderrQueue-2)
	if len(ReadFlags(r.dir)) != 1 {
		t.Fatal("no flag while stderr is blocked")
	}
	done := make(chan struct{})
	go func() { r.h.Finish(); close(done) }()
	within(t, done, "the end with a blocked stderr")
	within(t, stuck, "word of the blocked stderr")
}

func TestNothingIsWrittenAfterSettle(t *testing.T) {
	b := newBlocked(t)
	out := &record{}
	r := newRig(t, Options{Stderr: writerFunc(func(p []byte) (int, error) {
		_, _ = b.Write(p)
		return out.Write(p)
	})}, &fakeSampler{values: rss(1, 1, 2000)})
	r.step(t, 5)
	r.h.Settle()
	before := out.String()
	b.free <- struct{}{} // the write that was on its way
	within(t, r.h.logDone, "the end of the lines")
	if got := out.String(); before != "" || got != Notice+"\n" {
		t.Fatalf("written after Settle: %q", got)
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

var _ io.Writer = writerFunc(nil)

func TestTriggerPerSystem(t *testing.T) {
	raw := sys.Sample{CPU: 7, RSSBytes: 100, PrivateBytes: 300, FDs: 4}
	if got, want := osSample("linux", raw), (sample{CPU: 7, Trigger: 100, FDs: 4}); got != want {
		t.Fatalf("linux = %+v", got)
	}
	if got, want := osSample("darwin", raw), (sample{CPU: 7, Trigger: 300, FDs: 4}); got != want {
		t.Fatalf("darwin = %+v", got)
	}
	failed := osSampler{goos: "linux", self: func() (sys.Sample, error) { return raw, sys.ErrUnsupported }}
	if _, err := failed.Sample(); !errors.Is(err, sys.ErrUnsupported) {
		t.Fatalf("err = %v", err)
	}
}

func TestParseMode(t *testing.T) {
	for v, want := range map[string]Mode{"": ModeOff, "off": ModeOff, "warn": ModeWarn, "exit": ModeExit} {
		if got, err := ParseMode(v); got != want || err != nil {
			t.Errorf("ParseMode(%q) = %q, %v", v, got, err)
		}
	}
	for _, v := range []string{"on", "WARN", " warn", "1"} {
		if got, err := ParseMode(v); err == nil || got != ModeOff || !strings.Contains(err.Error(), "HERDSMAN_WATCHDOG") {
			t.Errorf("ParseMode(%q) = %q, %v", v, got, err)
		}
	}
}

func TestImports(t *testing.T) {
	names, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	const internal = "github.com/arafathusayn/herdsman/internal/"
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, imp := range f.Imports {
			p := strings.Trim(imp.Path.Value, `"`)
			own := p == internal+"sys" || p == internal+"limits" || p == internal+"watchdog/setting"
			if strings.Contains(p, ".") && !own || p == "net" || strings.HasPrefix(p, "net/") || p == "os/exec" {
				t.Errorf("%s imports %s", name, p)
			}
			if name == "rules.go" && (own && p != internal+"limits" || p == "os" || p == "syscall") {
				t.Errorf("the rules import %s", p)
			}
		}
	}
}
