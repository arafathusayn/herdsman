//go:build limits

package limits_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/agenttest"
	"github.com/arafathusayn/herdsman/internal/limits"
	"github.com/arafathusayn/herdsman/internal/sys"
)

const (
	orphanEnv       = "HERDSMAN_LIMITS_ORPHAN"
	pidfileEnv      = "HERDSMAN_LIMITS_PIDFILE"
	fdListEnv       = "HERDSMAN_LIMITS_FD_LIST"
	fdPathEnv       = "HERDSMAN_LIMITS_FD_PATH"
	fdProbeEnv      = "HERDSMAN_LIMITS_FD_PROBE"
	hupHelperEnv    = "HERDSMAN_LIMITS_HUP_HELPER"
	signalHelperEnv = "HERDSMAN_LIMITS_SIGNAL_HELPER"
	signalPidEnv    = "HERDSMAN_LIMITS_SIGNAL_PID"
	readinessCap    = 10 * time.Second
	settleDuration  = 5 * time.Second
	startupDuration = 15 * time.Second
	defaultParallel = 7
	defaultRuns     = 3
	defaultWindow   = 20 * time.Second
)

var (
	repoRoot      string
	limitsBin     string
	limitsBinSHA  string
	limitsBinSize int64
)

func TestMain(m *testing.M) {
	closeInheritedFDs()
	if os.Getenv(fdProbeEnv) == "1" {
		helperProbeFD3()
		return
	}
	if os.Getenv(fdListEnv) == "1" {
		helperListChildFDs()
		return
	}
	if os.Getenv(hupHelperEnv) == "1" {
		helperIgnoredHUP()
		return
	}
	if os.Getenv(signalHelperEnv) != "" {
		helperSignalProcessGroup()
		return
	}
	if os.Getenv(orphanEnv) == "1" {
		runOrphanMain()
		return
	}
	installSignalCleanup()
	root, err := findRepoRoot()
	if err != nil {
		fmt.Fprintln(os.Stderr, "limits harness:", err)
		os.Exit(1)
	}
	repoRoot = root
	binDir, err := os.MkdirTemp("", "hl-bin-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "limits harness:", err)
		os.Exit(1)
	}
	resolved, err := filepath.EvalSymlinks(binDir)
	if err != nil {
		_ = os.RemoveAll(binDir)
		fmt.Fprintln(os.Stderr, "limits harness: resolve bin dir:", err)
		os.Exit(1)
	}
	binDir = resolved
	limitsBin = filepath.Join(binDir, "herdsman")
	build := exec.Command("go", "build", "-trimpath", "-o", limitsBin, "./cmd/herdsman")
	build.Dir = repoRoot
	build.Env = append(os.Environ(), "CGO_ENABLED=1", "GOFLAGS=-mod=vendor", "GOPROXY=off")
	if out, err := build.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "limits harness: build: %v\n%s", err, out)
		_ = os.RemoveAll(binDir)
		os.Exit(1)
	}
	data, err := os.ReadFile(limitsBin)
	if err != nil {
		fmt.Fprintln(os.Stderr, "limits harness:", err)
		os.Exit(1)
	}
	sum := sha256.Sum256(data)
	limitsBinSHA = hex.EncodeToString(sum[:])
	limitsBinSize = int64(len(data))
	installTimeoutCleanup(testTimeout())
	code := agenttest.Main(m)
	_ = os.RemoveAll(binDir)
	os.Exit(code)
}

func findRepoRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("go.mod not found above working directory")
		}
		dir = parent
	}
}

func closeInheritedFDs() {
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		entries, err = os.ReadDir("/dev/fd")
	}
	if err != nil {
		return
	}
	for _, e := range entries {
		fd, err := strconv.Atoi(e.Name())
		if err != nil || fd <= 2 {
			continue
		}
		syscall.CloseOnExec(fd)
	}
}

var (
	groupsMu sync.Mutex
	groups   = map[int]bool{}
)

func trackGroup(pid int) {
	if pid <= 1 {
		return
	}
	groupsMu.Lock()
	groups[pid] = true
	groupsMu.Unlock()
}

func untrackGroup(pid int) {
	groupsMu.Lock()
	delete(groups, pid)
	groupsMu.Unlock()
}

func killTrackedGroups() {
	groupsMu.Lock()
	ids := make([]int, 0, len(groups))
	for id := range groups {
		ids = append(ids, id)
	}
	groupsMu.Unlock()
	for _, id := range ids {
		_ = syscall.Kill(-id, syscall.SIGKILL)
	}
}

func installSignalCleanup() {
	sigs := make(chan os.Signal, 1)
	var catch []os.Signal
	for _, s := range []os.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP} {
		if !signal.Ignored(s) {
			catch = append(catch, s)
		}
	}
	if len(catch) == 0 {
		return
	}
	signal.Notify(sigs, catch...)
	go func() {
		sig := <-sigs
		killTrackedGroups()
		if s, ok := sig.(syscall.Signal); ok {
			os.Exit(128 + int(s))
		}
		os.Exit(1)
	}()
}

func testTimeout() time.Duration {
	flag.Parse()
	return flag.Lookup("test.timeout").Value.(flag.Getter).Get().(time.Duration)
}

// installTimeoutCleanup ends the run a little before -timeout does, because its
// panic would leave the started commands running.
func installTimeoutCleanup(timeout time.Duration) {
	if timeout <= 0 {
		return
	}
	time.AfterFunc(timeout-min(timeout/10, 10*time.Second), func() {
		fmt.Fprintf(os.Stderr, "limits harness: out of time, -timeout is %s\n", timeout)
		killTrackedGroups()
		os.Exit(1)
	})
}

func helperIgnoredHUP() {
	installSignalCleanup()
	if err := syscall.Kill(os.Getpid(), syscall.SIGHUP); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	time.Sleep(300 * time.Millisecond)
	fmt.Println("ignored HUP survived")
	os.Exit(0)
}

func helperProbeFD3() {
	path := os.Getenv(fdPathEnv)
	if path == "" {
		fmt.Fprintln(os.Stderr, "missing inherited file path")
		os.Exit(1)
	}
	want, err := os.Stat(path)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	f := os.NewFile(3, "fd3")
	if f == nil {
		fmt.Fprintln(os.Stderr, "fd3: invalid descriptor")
		os.Exit(1)
	}
	got, err := f.Stat()
	if err != nil {
		if errors.Is(err, syscall.EBADF) || errors.Is(err, os.ErrClosed) {
			fmt.Println("fd3=closed")
			os.Exit(0)
		}
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if os.SameFile(got, want) {
		fmt.Println("fd3=open")
	} else {
		fmt.Println("fd3=closed")
	}
	os.Exit(0)
}

func helperListChildFDs() {
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), fdProbeEnv+"=1")
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

func helperSignalProcessGroup() {
	installSignalCleanup()
	pidPath := os.Getenv(signalPidEnv)
	if pidPath == "" {
		fmt.Fprintln(os.Stderr, "missing signal pid path")
		os.Exit(1)
	}
	cmd := exec.Command("/bin/sh", "-c", `echo $$ > "$`+signalPidEnv+`"; exec sleep 30`)
	cmd.Env = os.Environ()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	trackGroup(cmd.Process.Pid)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(pidPath); err == nil {
			if n, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && n > 0 {
				break
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	if os.Getenv(signalHelperEnv) == "timeout" {
		installTimeoutCleanup(testTimeout())
	} else {
		_ = syscall.Kill(os.Getpid(), syscall.SIGTERM)
	}
	time.Sleep(5 * time.Second)
	os.Exit(9)
}

func runOrphanMain() {
	if len(os.Args) < 2 {
		os.Exit(1)
	}
	cmd := exec.Command(os.Args[1], os.Args[2:]...)
	env := make([]string, 0, len(os.Environ()))
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if k == orphanEnv || k == pidfileEnv {
			continue
		}
		env = append(env, kv)
	}
	cmd.Env = env
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	if err := cmd.Start(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if pf := os.Getenv(pidfileEnv); pf != "" {
		if err := os.WriteFile(pf, []byte(strconv.Itoa(cmd.Process.Pid)), 0o600); err != nil {
			fmt.Fprintln(os.Stderr, err)
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			os.Exit(1)
		}
	}
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

type repeatEnv struct {
	root, home, tmp, bin, repo string
	out                        *lockedBuffer
}

func makeShortRoot() (string, error) {
	dir, err := os.MkdirTemp("/tmp", "hl-")
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		dir = resolved
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		_ = os.RemoveAll(dir)
		return "", err
	}
	return dir, nil
}

func newRepeatEnv(t testing.TB) *repeatEnv {
	t.Helper()
	root, err := makeShortRoot()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	r := &repeatEnv{
		root: root, home: filepath.Join(root, "h"), tmp: filepath.Join(root, "t"),
		bin: filepath.Join(root, "b"), repo: filepath.Join(root, "repo"),
		out: &lockedBuffer{},
	}
	for _, d := range []string{r.home, r.tmp, r.bin, r.repo,
		filepath.Join(r.home, ".config"), filepath.Join(r.home, ".local", "state"),
		filepath.Join(r.home, ".codex")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(r.home, "run"), 0o700); err != nil {
		t.Fatal(err)
	}
	if git, err := exec.LookPath("git"); err == nil {
		_ = os.Symlink(git, filepath.Join(r.bin, "git"))
		_ = exec.Command("git", "-C", r.repo, "init", "-q").Run()
	}
	return r
}

func baseEnvMap(home, tmp, fakeBin string) map[string]string {
	return map[string]string{
		"HOME":            home,
		"TMPDIR":          tmp,
		"XDG_CONFIG_HOME": filepath.Join(home, ".config"),
		"XDG_STATE_HOME":  filepath.Join(home, ".local", "state"),
		"XDG_RUNTIME_DIR": filepath.Join(home, "run"),
		"PATH":            fakeBin + ":/usr/bin:/bin:/usr/sbin:/sbin",
	}
}

func envSlice(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+m[k])
	}
	return out
}

func mergeMaps(base, over map[string]string) map[string]string {
	out := make(map[string]string, len(base)+len(over))
	for k, v := range base {
		out[k] = v
	}
	for k, v := range over {
		out[k] = v
	}
	return out
}

func shortPrivateHome(t testing.TB, root string) string {
	t.Helper()
	ph := filepath.Join(root, "p")
	if err := os.MkdirAll(filepath.Join(ph, "run"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(ph, 0o700); err != nil {
		t.Fatal(err)
	}
	return ph
}

type options struct {
	parallel  int
	runs      int
	window    time.Duration
	timeout   time.Duration
	enforce   string
	out       string
	runID     string
	runDir    string
	attempt   int
	scenarios []string
}

func loadOptions() (options, error) {
	o := options{parallel: defaultParallel, runs: defaultRuns, window: defaultWindow, enforce: "warn"}
	if v := os.Getenv("LIMITS_PARALLEL"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			return o, fmt.Errorf("LIMITS_PARALLEL: %q", v)
		}
		o.parallel = n
	}
	if v := os.Getenv("LIMITS_RUNS"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			return o, fmt.Errorf("LIMITS_RUNS: %q", v)
		}
		o.runs = n
	}
	if v := os.Getenv("LIMITS_WINDOW"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d < time.Second {
			return o, fmt.Errorf("LIMITS_WINDOW: %q", v)
		}
		o.window = d
	}
	if v := os.Getenv("LIMITS_ENFORCE"); v != "" {
		if v != "warn" && v != "fail" {
			return o, fmt.Errorf("LIMITS_ENFORCE: %q", v)
		}
		o.enforce = v
	}
	if v := os.Getenv("LIMITS_SCENARIOS"); v != "" {
		for _, part := range strings.Split(v, ",") {
			if name := strings.TrimSpace(part); name != "" {
				o.scenarios = append(o.scenarios, name)
			}
		}
		if len(o.scenarios) == 0 {
			return o, fmt.Errorf("LIMITS_SCENARIOS: %q has no scenario names", v)
		}
		if _, err := filterSpecs(scenarioSpecs(), o.scenarios); err != nil {
			return o, fmt.Errorf("LIMITS_SCENARIOS: %w", err)
		}
	}
	o.out = os.Getenv("LIMITS_OUT")
	if o.out == "" {
		o.out = ".tools/limits"
	}
	if !filepath.IsAbs(o.out) {
		o.out = filepath.Join(repoRoot, o.out)
	}
	o.runID = os.Getenv("LIMITS_RUN_ID")
	if o.runID == "" {
		o.runID = fmt.Sprintf("run-%d-%d", time.Now().UnixNano(), os.Getpid())
	} else if strings.ContainsAny(o.runID, "/\\") || o.runID == "." || o.runID == ".." || filepath.Base(o.runID) != o.runID {
		return o, fmt.Errorf("LIMITS_RUN_ID: %q", o.runID)
	}
	o.runDir = filepath.Join(o.out, o.runID)
	if err := os.MkdirAll(o.out, 0o755); err != nil {
		return o, err
	}
	// A run never writes over another one: the budgets need five.
	if err := os.Mkdir(o.runDir, 0o755); err != nil {
		return o, fmt.Errorf("LIMITS_RUN_ID: %w", err)
	}
	return o, nil
}

func (o options) repeatTimeout() time.Duration {
	if o.timeout > 0 {
		return o.timeout
	}
	return readinessCap + settleDuration + o.window + 10*time.Second
}

func sleepContext(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func batches(total, parallel int) [][]int {
	if parallel < 1 {
		parallel = 1
	}
	var out [][]int
	for start := 0; start < total; start += parallel {
		end := min(start+parallel, total)
		b := make([]int, 0, end-start)
		for i := start; i < end; i++ {
			b = append(b, i)
		}
		out = append(out, b)
	}
	return out
}

var errReadinessTimeout = errors.New("readiness timeout")

func waitReady(ctx context.Context, cap time.Duration, check func(context.Context) (bool, error)) error {
	timer := time.NewTimer(cap)
	defer timer.Stop()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		done, err := check(ctx)
		if err != nil {
			return err
		}
		if done {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			if err := ctx.Err(); err != nil {
				return err
			}
			return errReadinessTimeout
		case <-ticker.C:
		}
	}
}

var ansiEscapeRE = regexp.MustCompile(`\x1b\[[0-9;]*m`)
var pairCodeRE = regexp.MustCompile(`Code:\s*(\d{3})\s+(\d{3})`)

func stripANSI(s string) string { return ansiEscapeRE.ReplaceAllString(s, "") }

func parsePairCode(s string) (string, bool) {
	m := pairCodeRE.FindStringSubmatch(stripANSI(s))
	if m == nil {
		return "", false
	}
	return m[1] + m[2], true
}

func enforceMode(mode string, failures, budgetViolations []string, warn io.Writer) error {
	if mode != "warn" && mode != "fail" {
		return fmt.Errorf("invalid LIMITS_ENFORCE %q", mode)
	}
	if mode == "warn" {
		for _, v := range budgetViolations {
			fmt.Fprintf(warn, "WARN limits: %s\n", v)
		}
	}
	var parts []string
	if len(failures) > 0 {
		parts = append(parts, "limits failures:\n"+strings.Join(failures, "\n"))
	}
	if mode == "fail" && len(budgetViolations) > 0 {
		parts = append(parts, "limits violations:\n"+strings.Join(budgetViolations, "\n"))
	}
	if len(parts) > 0 {
		return errors.New(strings.Join(parts, "\n"))
	}
	return nil
}

func medianSamplePrivate(samples []sys.Sample, start, end int) int64 {
	if start >= end {
		return 0
	}
	vals := make([]int64, 0, end-start)
	for _, s := range samples[start:end] {
		vals = append(vals, s.PrivateBytes)
	}
	return limits.MedianInt64(vals)
}

func medianSampleFDs(samples []sys.Sample, start, end int) int64 {
	if start >= end {
		return 0
	}
	vals := make([]int64, 0, end-start)
	for _, s := range samples[start:end] {
		vals = append(vals, int64(s.FDs))
	}
	return limits.MedianInt64(vals)
}

func deriveMetrics(samples []sys.Sample, window time.Duration, startup bool) (limits.Derived, []limits.SampleJSON) {
	if len(samples) == 0 {
		return limits.Derived{}, []limits.SampleJSON{}
	}
	firstAt := samples[0].At
	js := make([]limits.SampleJSON, len(samples))
	peak := int64(0)
	for i, s := range samples {
		tms := int64(0)
		if !firstAt.IsZero() && !s.At.IsZero() {
			tms = s.At.Sub(firstAt).Milliseconds()
		}
		js[i] = limits.SampleJSON{TMS: tms, CPUS: s.CPU.Seconds(), RSSBytes: s.RSSBytes, PeakRSSBytes: s.PeakRSSBytes,
			PrivateBytes: s.PrivateBytes, FDs: s.FDs, Children: s.Children}
		p := s.PeakRSSBytes
		if s.RSSBytes > p {
			p = s.RSSBytes
		}
		if p > peak {
			peak = p
		}
	}
	secs := window.Seconds()
	if secs <= 0 {
		secs = 0.001
	}
	var cpuMS, rate float64
	if startup {
		total := samples[len(samples)-1].CPU
		if total < 0 {
			total = 0
		}
		cpuMS = float64(total) / float64(time.Millisecond)
		rate = total.Seconds() / secs
	} else {
		delta := samples[len(samples)-1].CPU - samples[0].CPU
		if delta < 0 {
			delta = 0
		}
		cpuMS = float64(delta) / float64(time.Millisecond)
		rate = delta.Seconds() / secs
	}
	mid := len(samples) / 2
	if mid == 0 {
		mid = len(samples)
	}
	early := medianSamplePrivate(samples, 0, max(mid, 1))
	lateStart := mid
	if lateStart >= len(samples) {
		lateStart = len(samples) - 1
	}
	late := medianSamplePrivate(samples, lateStart, len(samples))
	earlyFD := medianSampleFDs(samples, 0, max(mid, 1))
	lateFD := medianSampleFDs(samples, lateStart, len(samples))
	fdDelta := lateFD - earlyFD
	if fdDelta < 0 {
		fdDelta = 0
	}
	return limits.Derived{CPUMS: cpuMS, CPURate: rate, PeakRSSBytes: peak, GrowthBytes: late - early,
		FDelta: fdDelta, MedianEarlyPrivate: early, MedianLatePrivate: late}, js
}

type fixture struct {
	dir      string
	args     []string
	env      map[string]string
	ready    func(context.Context) (bool, error)
	startup  bool
	barrier  func(string) bool
	pty      bool
	pidfile  string
	interact func(io.WriteCloser) error
	step     func(*os.File, string) error
	started  func(int)
	pinned   map[string]string
}

type targetProc struct {
	pid    int
	cmd    *exec.Cmd
	exitCh chan error
	orphan bool
	master *os.File
	stdin  io.WriteCloser
	exited bool
	err    error
}

func (p *targetProc) pollExit() (bool, error) {
	if p.exited {
		return true, p.err
	}
	if p.orphan {
		if err := syscall.Kill(p.pid, 0); err != nil {
			if errors.Is(err, syscall.ESRCH) {
				p.exited = true
				return true, nil
			}
		}
		return false, nil
	}
	select {
	case err := <-p.exitCh:
		p.exited, p.err = true, err
		return true, err
	default:
		return false, nil
	}
}

// SIGKILL cannot be caught; the moment before the pidfile is read and SIGQUIT
// can still escape cleanup.
func (p *targetProc) stop() {
	if p.stdin != nil {
		_ = p.stdin.Close()
	}
	_ = syscall.Kill(-p.pid, syscall.SIGKILL)
	if !p.orphan && !p.exited {
		select {
		case err := <-p.exitCh:
			p.exited, p.err = true, err
		case <-time.After(5 * time.Second):
			_ = syscall.Kill(p.pid, syscall.SIGKILL)
			select {
			case err := <-p.exitCh:
				p.exited, p.err = true, err
			case <-time.After(time.Second):
			}
		}
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(-p.pid, 0); errors.Is(err, syscall.ESRCH) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	untrackGroup(p.pid)
	if p.master != nil {
		_ = p.master.Close()
	}
}

func startTarget(t *testing.T, fx *fixture, r *repeatEnv, env map[string]string) (*targetProc, error) {
	if fx.pty {
		master, slave := openPTY(t)
		helper := exec.Command(os.Args[0], append([]string{limitsBin}, fx.args...)...)
		envMap := mergeMaps(env, map[string]string{orphanEnv: "1", pidfileEnv: fx.pidfile})
		helper.Env = envSlice(envMap)
		helper.Dir = fx.dir
		helper.Stdin, helper.Stdout, helper.Stderr = slave, slave, slave
		if err := helper.Run(); err != nil {
			_ = master.Close()
			_ = slave.Close()
			return nil, fmt.Errorf("orphan trampoline: %w", err)
		}
		_ = slave.Close()
		out := r.out
		go func() { _, _ = io.Copy(out, master) }()
		pid, err := waitPidfile(fx.pidfile, 5*time.Second)
		if err != nil {
			_ = master.Close()
			return nil, err
		}
		trackGroup(pid)
		return &targetProc{pid: pid, orphan: true, master: master}, nil
	}
	cmd := exec.Command(limitsBin, fx.args...)
	cmd.Dir = fx.dir
	cmd.Env = envSlice(env)
	cmd.Stdout, cmd.Stderr = r.out, r.out
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var stdin io.WriteCloser
	if fx.interact != nil {
		pipe, err := cmd.StdinPipe()
		if err != nil {
			return nil, err
		}
		stdin = pipe
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	p := &targetProc{pid: cmd.Process.Pid, cmd: cmd, exitCh: make(chan error, 1), stdin: stdin}
	trackGroup(p.pid)
	go func() {
		p.exitCh <- cmd.Wait()
	}()
	if fx.interact != nil {
		if err := fx.interact(stdin); err != nil {
			p.stop()
			return nil, fmt.Errorf("interact: %w", err)
		}
	}
	return p, nil
}

func waitPidfile(path string, cap time.Duration) (int, error) {
	deadline := time.Now().Add(cap)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(path); err == nil {
			if n, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && n > 0 {
				return n, nil
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	return 0, errors.New("orphan pidfile was not written")
}

var sampleTree = func(proc *targetProc) (sys.Sample, error) { return sys.Tree(proc.pid) }

func runRepeat(t *testing.T, spec scenarioSpec, rep int, opts options, r *repeatEnv) limits.Artifact {
	fx := spec.setup(t, r)
	if fx.dir == "" {
		fx.dir = r.repo
	}
	base := baseEnvMap(r.home, r.tmp, r.bin)
	env := mergeMaps(base, fx.env)
	if fx.ready == nil {
		fx.ready = func(context.Context) (bool, error) { return true, nil }
	}
	art := limits.Artifact{
		Schema: 1, GeneratedAt: time.Now().UTC(), Command: spec.command, Scenario: spec.scenario, Repeat: rep,
		OS: runtime.GOOS, Arch: runtime.GOARCH, OSVersion: osVersion(), Kernel: kernelVersion(),
		GoVersion: runtime.Version(), GOMAXPROCS: runtime.GOMAXPROCS(0), PageSizeBytes: os.Getpagesize(),
		BinarySHA256: limitsBinSHA, BinaryBytes: limitsBinSize, CPUModel: cpuModel(),
		CPUCount: runtime.NumCPU(), MemTotalBytes: memTotalBytes(), Runner: runnerInfo(),
		WarmupS: settleDuration.Seconds(), WindowS: opts.window.Seconds(), SampleHz: 1,
		Samples: []limits.SampleJSON{}, Status: "ok",
	}
	if fx.pinned != nil {
		art.PinnedEnv = fx.pinned
	} else {
		art.PinnedEnv = map[string]string{"TMPDIR": r.tmp}
	}
	if fx.startup {
		art.WarmupS = 0
		art.SampleHz = 10
	}
	proc, err := startTarget(t, fx, r, env)
	if err != nil {
		art.Status, art.Error = "error", err.Error()
		return art
	}
	if fx.started != nil {
		fx.started(proc.pid)
	}
	stopOnce := sync.Once{}
	stop := func() { stopOnce.Do(proc.stop) }
	defer stop()
	ctx, cancel := context.WithTimeout(context.Background(), opts.repeatTimeout())
	defer cancel()
	timeout := func() {
		art.Status, art.Error = "timeout", "repeat timeout"
		stop()
	}

	if fx.startup {
		start := time.Now()
		var samples []sys.Sample
		barrierMet := false
		exited := false
		var exitErr error
		deadline := time.Now().Add(startupDuration)
		for {
			if err := ctx.Err(); err != nil {
				timeout()
				break
			}
			if fx.step != nil {
				if err := fx.step(proc.master, r.out.String()); err != nil {
					art.Status, art.Error = "error", err.Error()
					break
				}
			}
			if fx.barrier != nil && fx.barrier(r.out.String()) {
				if s, err := sampleTree(proc); err == nil {
					samples = append(samples, s)
				}
				barrierMet = true
				break
			}
			if done, err := proc.pollExit(); done {
				exited, exitErr = true, err
				break
			}
			if s, err := sampleTree(proc); err == nil {
				samples = append(samples, s)
			}
			if time.Now().After(deadline) {
				art.Status, art.Error = "readiness_timeout", "startup barrier or exit not reached"
				break
			}
			if !sleepContext(ctx, 100*time.Millisecond) {
				timeout()
				break
			}
		}
		elapsed := time.Since(start)
		if elapsed < time.Millisecond {
			elapsed = time.Millisecond
		}
		art.WindowS = elapsed.Seconds()
		if art.Status != "timeout" {
			if fx.barrier != nil {
				if barrierMet {
					art.Status, art.Error = "ok", ""
				} else if art.Status == "ok" {
					if exited {
						art.Status, art.Error = "error", "exited before barrier: "+tailOutput(r.out.String())
					} else {
						art.Status, art.Error = "error", "startup ended without barrier: "+tailOutput(r.out.String())
					}
				}
			} else if art.Status == "ok" {
				if exited && exitErr != nil {
					art.Status, art.Error = "error", "exited: "+exitErr.Error()+": "+tailOutput(r.out.String())
				} else if !exited {
					art.Status, art.Error = "readiness_timeout", "startup did not exit"
				} else {
					art.Status, art.Error = "ok", ""
				}
			}
		}
		art.Derived, art.Samples = deriveMetrics(samples, elapsed, true)
		if len(samples) == 0 && art.Status == "ok" {
			art.Status, art.Error = "error", "no samples collected"
		}
		return art
	}

	readyErr := waitReady(ctx, readinessCap, func(ctx context.Context) (bool, error) {
		if done, err := proc.pollExit(); done {
			return false, fmt.Errorf("exited before readiness: %v: %s", err, tailOutput(r.out.String()))
		}
		return fx.ready(ctx)
	})
	if readyErr != nil {
		if errors.Is(readyErr, context.DeadlineExceeded) || ctx.Err() != nil {
			timeout()
		} else if errors.Is(readyErr, errReadinessTimeout) {
			art.Status, art.Error = "readiness_timeout", readyErr.Error()
		} else {
			art.Status, art.Error = "error", readyErr.Error()
		}
		return art
	}
	settleEnd := time.Now().Add(settleDuration)
	for time.Now().Before(settleEnd) {
		if ctx.Err() != nil {
			timeout()
			return art
		}
		if done, err := proc.pollExit(); done {
			art.Status, art.Error = "error", fmt.Sprintf("exited during settle: %v: %s", err, tailOutput(r.out.String()))
			return art
		}
		if !sleepContext(ctx, 25*time.Millisecond) {
			timeout()
			return art
		}
	}
	windowStart := time.Now()
	var samples []sys.Sample
	treeFailures := 0
	for {
		if ctx.Err() != nil {
			timeout()
			break
		}
		if done, err := proc.pollExit(); done {
			art.Status, art.Error = "error", fmt.Sprintf("exited during window: %v: %s", err, tailOutput(r.out.String()))
			break
		}
		s, err := sampleTree(proc)
		if err != nil {
			treeFailures++
			if errors.Is(err, sys.ErrNoProcess) || treeFailures > 1 {
				art.Status, art.Error = "error", err.Error()
				break
			}
			remaining := opts.window - time.Since(windowStart)
			if remaining <= 0 {
				break
			}
			if !sleepContext(ctx, min(time.Second, remaining)) {
				timeout()
				break
			}
			continue
		}
		samples = append(samples, s)
		remaining := opts.window - time.Since(windowStart)
		if remaining <= 0 {
			break
		}
		if !sleepContext(ctx, min(time.Second, remaining)) {
			timeout()
			break
		}
	}
	if art.Status == "ok" {
		if done, err := proc.pollExit(); done {
			art.Status, art.Error = "error", fmt.Sprintf("exited during window: %v: %s", err, tailOutput(r.out.String()))
		}
	}
	span := opts.window
	if len(samples) >= 2 && !samples[0].At.IsZero() && !samples[len(samples)-1].At.IsZero() {
		if d := samples[len(samples)-1].At.Sub(samples[0].At); d > 0 {
			span = d
		}
	}
	art.Derived, art.Samples = deriveMetrics(samples, span, false)
	if len(samples) < 2 && art.Status == "ok" {
		art.Status, art.Error = "error", "fewer than 2 samples collected"
	}
	return art
}

var (
	webTokenRedactRE = regexp.MustCompile(`#t=(?:\x1b\[[0-9;]*m)*[^\s"']+`)
	pairCodeRedactRE = regexp.MustCompile(`(?i)Code:(?:[ \t]|\x1b\[[0-9;]*m)*[0-9](?:[0-9]|[ \t]|\x1b\[[0-9;]*m)*`)
)

func redactSecrets(s string) string {
	s = webTokenRedactRE.ReplaceAllString(s, "#t=[redacted]")
	s = pairCodeRedactRE.ReplaceAllString(s, "Code: [redacted]")
	return s
}

func tailOutput(s string) string {
	s = redactSecrets(s)
	s = strings.TrimSpace(s)
	if len(s) > 600 {
		s = s[len(s)-600:]
	}
	return strings.ReplaceAll(s, "\n", " | ")
}

func repeatBaseline(a limits.Artifact) limits.Baseline {
	fds := int64(0)
	if len(a.Samples) > 0 {
		fds = int64(a.Samples[len(a.Samples)-1].FDs)
	}
	return limits.Baseline{CPUMSMedian: a.Derived.CPUMS, PeakRSSBytesMedian: a.Derived.PeakRSSBytes,
		GrowthBytesMedian: a.Derived.GrowthBytes, FDsMedian: fds}
}

func effectiveCPUBudget(e limits.Entry, windowMS int) float64 {
	if e.Scenario == "startup" || e.WindowMS <= 0 || windowMS <= e.WindowMS {
		return e.Budgets.CPUMS
	}
	return e.Budgets.CPUMS * float64(windowMS) / float64(e.WindowMS)
}

func formatMiB(b int64) string {
	return fmt.Sprintf("%.1f MiB", float64(b)/(1<<20))
}

func formatRatio(actual, limit float64) string {
	if limit <= 0 {
		return "over"
	}
	return fmt.Sprintf("%.2fx", actual/limit)
}

func checkBudget(d limits.Derived, e limits.Entry, windowMS int) string {
	var parts []string
	cpuBudget := effectiveCPUBudget(e, windowMS)
	if d.CPUMS > cpuBudget {
		parts = append(parts, fmt.Sprintf("cpu %.2fms > %.2fms (%s, baseline %.2fms)",
			d.CPUMS, cpuBudget, formatRatio(d.CPUMS, cpuBudget), e.Baseline.CPUMSMedian))
	}
	if e.Budgets.PeakRSSBytes > 0 && d.PeakRSSBytes > e.Budgets.PeakRSSBytes {
		parts = append(parts, fmt.Sprintf("peak rss %s > %s (%s, baseline %s)",
			formatMiB(d.PeakRSSBytes), formatMiB(e.Budgets.PeakRSSBytes),
			formatRatio(float64(d.PeakRSSBytes), float64(e.Budgets.PeakRSSBytes)),
			formatMiB(e.Baseline.PeakRSSBytesMedian)))
	}
	if e.Scenario != "startup" && d.GrowthBytes > e.Budgets.GrowthBytes {
		parts = append(parts, fmt.Sprintf("growth %s > %s (%s, baseline %s)",
			formatMiB(d.GrowthBytes), formatMiB(e.Budgets.GrowthBytes),
			formatRatio(float64(d.GrowthBytes), float64(e.Budgets.GrowthBytes)),
			formatMiB(e.Baseline.GrowthBytesMedian)))
	}
	if e.Scenario != "startup" && d.FDelta > e.Budgets.FDelta {
		parts = append(parts, fmt.Sprintf("fd delta %d > %d", d.FDelta, e.Budgets.FDelta))
	}
	if len(parts) == 0 {
		return ""
	}
	return fmt.Sprintf("%s/%s %s", e.Command, e.Scenario, strings.Join(parts, "; "))
}

func formatRepeatBrief(reps []limits.Baseline) string {
	if len(reps) == 0 {
		return ""
	}
	parts := make([]string, len(reps))
	for i, r := range reps {
		parts[i] = fmt.Sprintf("%.1fms/%s", r.CPUMSMedian, formatMiB(r.PeakRSSBytesMedian))
	}
	return " [repeats: " + strings.Join(parts, ", ") + "]"
}

func medianDerived(sum limits.ScenarioSummary) limits.Derived {
	return limits.Derived{CPUMS: sum.Median.CPUMSMedian, PeakRSSBytes: sum.Median.PeakRSSBytesMedian,
		GrowthBytes: sum.Median.GrowthBytesMedian, FDelta: sum.FDDeltaMedian}
}

func evaluateScenarioBudget(f *limits.File, spec scenarioSpec, sum limits.ScenarioSummary, rerun func() (limits.ScenarioSummary, []string)) (limits.ScenarioSummary, []string, []string) {
	if f == nil {
		return sum, nil, nil
	}
	e, ok := limits.Lookup(f, runtime.GOOS, runtime.GOARCH, spec.command, spec.scenario)
	if !ok || sum.Status != "ok" {
		return sum, nil, nil
	}
	if breach := checkBudget(medianDerived(sum), e, sum.WindowMS); breach != "" {
		next, failures := rerun()
		if next.Status != "ok" {
			return next, failures, nil
		}
		if again := checkBudget(medianDerived(next), e, next.WindowMS); again != "" {
			return next, failures, []string{again + " (after rerun)" + formatRepeatBrief(next.RepeatMedians)}
		}
		return next, failures, nil
	}
	return sum, nil, nil
}

func artifactPath(runDir, name string, rep, attempt int) string {
	suffix := ""
	if attempt > 0 {
		suffix = fmt.Sprintf("-rerun%d", attempt)
	}
	return filepath.Join(runDir, fmt.Sprintf("%s-r%d%s.json", name, rep, suffix))
}

func runScenario(t *testing.T, spec scenarioSpec, opts options) (limits.ScenarioSummary, []string) {
	var arts []limits.Artifact
	var violations []string
	for rep := 0; rep < opts.runs; rep++ {
		rep := rep
		var art limits.Artifact
		ok := t.Run(fmt.Sprintf("r%d", rep), func(t *testing.T) {
			r := newRepeatEnv(t)
			art = runRepeat(t, spec, rep, opts, r)
			path := artifactPath(opts.runDir, spec.name, rep, opts.attempt)
			data, err := json.MarshalIndent(art, "", "  ")
			if err != nil {
				t.Fatalf("marshal artifact: %v", err)
			}
			if err := os.WriteFile(path, append(data, '\n'), 0o644); err != nil {
				t.Fatalf("write artifact: %v", err)
			}
			t.Logf("limits: scenario=%s command=%q repeat=%d status=%s cpu_ms=%.2f peak_rss=%d growth=%d fd_delta=%d samples=%d err=%q",
				spec.name, spec.command, rep, art.Status, art.Derived.CPUMS, art.Derived.PeakRSSBytes,
				art.Derived.GrowthBytes, art.Derived.FDelta, len(art.Samples), art.Error)
		})
		if !ok {
			art = limits.Artifact{Schema: 1, GeneratedAt: time.Now().UTC(), Command: spec.command, Scenario: spec.scenario,
				Repeat: rep, OS: runtime.GOOS, Arch: runtime.GOARCH, Status: "error", Error: "repeat subtest failed", Samples: []limits.SampleJSON{}}
		}
		arts = append(arts, art)
		if art.Status != "ok" {
			violations = append(violations, fmt.Sprintf("%s repeat %d status=%s: %s", spec.name, rep, art.Status, art.Error))
		}
	}
	repMeds := make([]limits.Baseline, 0, len(arts))
	cpu := make([]float64, 0, len(arts))
	peak := make([]int64, 0, len(arts))
	growth := make([]int64, 0, len(arts))
	fds := make([]int64, 0, len(arts))
	fdDeltas := make([]int64, 0, len(arts))
	status := "ok"
	for _, a := range arts {
		if a.Status != "ok" {
			status = "error"
		}
		b := repeatBaseline(a)
		repMeds = append(repMeds, b)
		cpu = append(cpu, b.CPUMSMedian)
		peak = append(peak, b.PeakRSSBytesMedian)
		growth = append(growth, b.GrowthBytesMedian)
		fds = append(fds, b.FDsMedian)
		fdDeltas = append(fdDeltas, a.Derived.FDelta)
	}
	windowMS := int(opts.window / time.Millisecond)
	sum := limits.ScenarioSummary{Command: spec.command, Scenario: spec.scenario, WindowMS: windowMS, Repeats: opts.runs,
		Status: status, RepeatMedians: repMeds, FDDeltaMedian: limits.MedianInt64(fdDeltas),
		Median: limits.Baseline{CPUMSMedian: limits.MedianFloat(cpu), PeakRSSBytesMedian: limits.MedianInt64(peak),
			GrowthBytesMedian: limits.MedianInt64(growth), FDsMedian: limits.MedianInt64(fds)}}
	return sum, violations
}

func filterSpecs(all []scenarioSpec, names []string) ([]scenarioSpec, error) {
	if len(names) == 0 {
		return all, nil
	}
	known := make(map[string]bool, len(all))
	for _, sp := range all {
		known[sp.name] = true
	}
	want := make(map[string]bool, len(names))
	for _, name := range names {
		if !known[name] {
			return nil, fmt.Errorf("unknown scenario %q", name)
		}
		want[name] = true
	}
	out := make([]scenarioSpec, 0, len(want))
	for _, sp := range all {
		if want[sp.name] {
			out = append(out, sp)
		}
	}
	return out, nil
}

func executedSummaries(summaries []limits.ScenarioSummary, ran []bool) []limits.ScenarioSummary {
	out := make([]limits.ScenarioSummary, 0, len(summaries))
	for i, s := range summaries {
		if i < len(ran) && ran[i] {
			out = append(out, s)
		}
	}
	return out
}

func renderSummaryMarkdown(sum limits.JobSummary, budgets *limits.File, enforce string, failures, budgetViolations []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "## Limits (%s/%s, %s, enforce=%s)\n\n", sum.OS, sum.Arch, sum.GoVersion, enforce)
	b.WriteString("| Command | Scenario | Status | CPU | Peak RSS | Growth | FD Δ | Budget |\n")
	b.WriteString("| --- | --- | --- | ---: | ---: | ---: | ---: | --- |\n")
	for _, sc := range sum.Scenarios {
		cpuCell := fmt.Sprintf("%.1f ms", sc.Median.CPUMSMedian)
		rssCell := formatMiB(sc.Median.PeakRSSBytesMedian)
		growthCell := formatMiB(sc.Median.GrowthBytesMedian)
		fdCell := strconv.FormatInt(sc.FDDeltaMedian, 10)
		if sc.Scenario == "startup" {
			growthCell = "—"
			fdCell = "—"
		}
		budgetCell := "none"
		if e, ok := limits.Lookup(budgets, sum.OS, sum.Arch, sc.Command, sc.Scenario); ok {
			cpuLim := effectiveCPUBudget(e, sc.WindowMS)
			cpuCell = fmt.Sprintf("%.1f / %.1f ms", sc.Median.CPUMSMedian, cpuLim)
			if e.Budgets.PeakRSSBytes > 0 {
				rssCell = fmt.Sprintf("%s / %s", formatMiB(sc.Median.PeakRSSBytesMedian), formatMiB(e.Budgets.PeakRSSBytes))
			}
			if sc.Status != "ok" {
				budgetCell = "—"
			} else if breach := checkBudget(medianDerived(sc), e, sc.WindowMS); breach != "" {
				budgetCell = "breach"
			} else {
				budgetCell = "ok"
			}
		}
		fmt.Fprintf(&b, "| `%s` | %s | %s | %s | %s | %s | %s | %s |\n",
			sc.Command, sc.Scenario, sc.Status, cpuCell, rssCell, growthCell, fdCell, budgetCell)
	}
	if len(failures) > 0 {
		b.WriteString("\n### Failures\n\n```text\n")
		for _, f := range failures {
			line := strings.ReplaceAll(strings.ReplaceAll(stripANSI(f), "\r", " "), "\n", " ")
			b.WriteString(line)
			b.WriteByte('\n')
		}
		b.WriteString("```\n")
	}
	if len(budgetViolations) > 0 {
		b.WriteString("\n### Budget breaches\n")
		for _, v := range budgetViolations {
			fmt.Fprintf(&b, "- %s\n", v)
		}
	}
	return b.String()
}

func validateBudgetCoverage(f *limits.File, specs []scenarioSpec) error {
	if f == nil || len(f.Entries) == 0 {
		return nil
	}
	want := make(map[[2]string]bool, len(specs))
	for _, sp := range specs {
		want[[2]string{sp.command, sp.scenario}] = true
	}
	byPlat := make(map[[2]string]map[[2]string]bool)
	for _, e := range f.Entries {
		plat := [2]string{e.OS, e.Arch}
		if byPlat[plat] == nil {
			byPlat[plat] = make(map[[2]string]bool)
		}
		byPlat[plat][[2]string{e.Command, e.Scenario}] = true
	}
	plats := make([][2]string, 0, len(byPlat))
	for p := range byPlat {
		plats = append(plats, p)
	}
	sort.Slice(plats, func(i, j int) bool {
		if plats[i][0] != plats[j][0] {
			return plats[i][0] < plats[j][0]
		}
		return plats[i][1] < plats[j][1]
	})
	for _, plat := range plats {
		have := byPlat[plat]
		for _, sp := range specs {
			if !have[[2]string{sp.command, sp.scenario}] {
				return fmt.Errorf("budgets.json (%s/%s): missing entry for %s/%s", plat[0], plat[1], sp.command, sp.scenario)
			}
		}
		for _, e := range f.Entries {
			if e.OS == plat[0] && e.Arch == plat[1] && !want[[2]string{e.Command, e.Scenario}] {
				return fmt.Errorf("budgets.json (%s/%s): stale entry for unknown scenario %s/%s", plat[0], plat[1], e.Command, e.Scenario)
			}
		}
	}
	return nil
}

const maxQuietReruns = 3

func needsBudgetRerun(f *limits.File, spec scenarioSpec, sum limits.ScenarioSummary) (string, bool) {
	if f == nil || sum.Status != "ok" {
		return "", false
	}
	e, ok := limits.Lookup(f, runtime.GOOS, runtime.GOARCH, spec.command, spec.scenario)
	if !ok {
		return "", false
	}
	breach := checkBudget(medianDerived(sum), e, sum.WindowMS)
	return breach, breach != ""
}

func rerunConcurrency(breachCount, maxQuiet, parallel int) int {
	if breachCount <= maxQuiet {
		return 1
	}
	return max(parallel, 1)
}

func TestLimitsScenarios(t *testing.T) {
	opts, err := loadOptions()
	if err != nil {
		t.Fatal(err)
	}
	budgets, err := limits.Load()
	if err != nil {
		t.Fatalf("load budgets: %v", err)
	}
	specs, err := filterSpecs(scenarioSpecs(), opts.scenarios)
	if err != nil {
		t.Fatal(err)
	}
	summaries := make([]limits.ScenarioSummary, len(specs))
	ran := make([]bool, len(specs))
	for i, spec := range specs {
		summaries[i] = limits.ScenarioSummary{Command: spec.command, Scenario: spec.scenario,
			WindowMS: int(opts.window / time.Millisecond), Repeats: opts.runs, Status: "error"}
	}
	var failures []string
	var budgetViolations []string
	var mu sync.Mutex
	for _, batch := range batches(len(specs), opts.parallel) {
		var wg sync.WaitGroup
		for _, idx := range batch {
			idx := idx
			wg.Add(1)
			go func() {
				defer wg.Done()
				spec := specs[idx]
				t.Run(spec.name, func(t *testing.T) {
					ran[idx] = true
					sum, fail := runScenario(t, spec, opts)
					mu.Lock()
					summaries[idx] = sum
					failures = append(failures, fail...)
					mu.Unlock()
				})
			}()
		}
		wg.Wait()
	}
	// Run budget-breach reruns after all concurrent waves finish so a suspect
	// scenario is re-measured in isolation (P=1) rather than under 7-wide
	// contention; fall back to wave parallelism if >maxQuietReruns breach at once.
	var rerunIdxs []int
	initialBreach := make(map[int]string)
	for idx, spec := range specs {
		if !ran[idx] {
			continue
		}
		if breach, need := needsBudgetRerun(budgets, spec, summaries[idx]); need {
			rerunIdxs = append(rerunIdxs, idx)
			initialBreach[idx] = breach
		}
	}
	if len(rerunIdxs) > 0 {
		rp := rerunConcurrency(len(rerunIdxs), maxQuietReruns, opts.parallel)
		for _, batch := range batches(len(rerunIdxs), rp) {
			var wg sync.WaitGroup
			for _, pos := range batch {
				idx := rerunIdxs[pos]
				wg.Add(1)
				go func() {
					defer wg.Done()
					spec := specs[idx]
					rerunRan := false
					t.Run(spec.name+"-rerun", func(t *testing.T) {
						rerunRan = true
						sum, rerunFail, budgetViol := evaluateScenarioBudget(budgets, spec, summaries[idx], func() (limits.ScenarioSummary, []string) {
							t.Logf("limits: rerun %s after budget breach (parallel=%d)", spec.name, rp)
							rerunOpts := opts
							rerunOpts.attempt = opts.attempt + 1
							return runScenario(t, spec, rerunOpts)
						})
						mu.Lock()
						summaries[idx] = sum
						failures = append(failures, rerunFail...)
						budgetViolations = append(budgetViolations, budgetViol...)
						mu.Unlock()
					})
					if !rerunRan {
						mu.Lock()
						budgetViolations = append(budgetViolations, initialBreach[idx]+" (rerun skipped by -run filter)")
						mu.Unlock()
					}
				}()
			}
			wg.Wait()
		}
	}
	executed := executedSummaries(summaries, ran)
	summary := limits.JobSummary{Schema: 1, RunID: opts.runID, GeneratedAt: time.Now().UTC(), OS: runtime.GOOS,
		Arch: runtime.GOARCH, RunnerImage: runnerImage(), GoVersion: runtime.Version(), Runner: runnerInfo(),
		Scenarios: executed}
	data, err := json.MarshalIndent(summary, "", "  ")
	if err != nil {
		t.Fatalf("marshal job summary: %v", err)
	}
	if err := os.WriteFile(filepath.Join(opts.runDir, "job-summary.json"), append(data, '\n'), 0o644); err != nil {
		t.Fatalf("write job-summary: %v", err)
	}
	md := renderSummaryMarkdown(summary, budgets, opts.enforce, failures, budgetViolations)
	if err := os.WriteFile(filepath.Join(opts.runDir, "summary.md"), []byte(md), 0o644); err != nil {
		t.Fatalf("write summary.md: %v", err)
	}
	t.Logf("limits: artifacts in %s (%d scenarios, %d runs each, window %s, enforce %s)", opts.runDir, len(executed), opts.runs, opts.window, opts.enforce)
	if err := enforceMode(opts.enforce, failures, budgetViolations, os.Stderr); err != nil {
		t.Error(err)
	}
}

func TestRepeatTimeoutScaling(t *testing.T) {
	cases := []struct {
		window time.Duration
		want   time.Duration
	}{
		{20 * time.Second, 45 * time.Second},
		{300 * time.Second, 325 * time.Second},
		{2 * time.Second, 27 * time.Second},
	}
	for _, tc := range cases {
		if got := (options{window: tc.window}).repeatTimeout(); got != tc.want {
			t.Errorf("repeatTimeout(window=%s) = %s; want %s", tc.window, got, tc.want)
		}
	}
}

func TestRepeatTimeoutEnforced(t *testing.T) {
	r := newRepeatEnv(t)
	var pid int
	ready := func(ctx context.Context) (bool, error) {
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(500 * time.Millisecond):
			return false, nil
		}
	}
	fx := &fixture{
		dir: r.repo, args: []string{"run-check", "--publish", "1"},
		env: map[string]string{
			"HERDSMAN_PUBLISH_SECONDS": "60", "HERDSMAN_PUBLISH_EVERY": "1",
			"HERDSMAN_READING": filepath.Join(r.tmp, "load"), "HERDSMAN_LOCK": filepath.Join(r.tmp, "checks.lock"),
		},
		ready:   ready,
		started: func(p int) { pid = p },
	}
	opts := options{window: 100 * time.Millisecond, timeout: 200 * time.Millisecond}
	spec := scenarioSpec{name: "timeout", command: "run-check --publish", scenario: "idle",
		setup: func(*testing.T, *repeatEnv) *fixture { return fx }}
	start := time.Now()
	art := runRepeat(t, spec, 0, opts, r)
	elapsed := time.Since(start)
	if art.Status != "timeout" {
		t.Fatalf("status = %q (%q); want timeout", art.Status, art.Error)
	}
	if elapsed > opts.repeatTimeout()+2*time.Second {
		t.Errorf("elapsed = %s; want within %s", elapsed, opts.repeatTimeout()+2*time.Second)
	}
	if pid <= 0 {
		t.Fatal("target pid not recorded")
	}
	deadline := time.Now().Add(2 * time.Second)
	gone := false
	for time.Now().Before(deadline) {
		if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
			gone = true
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !gone {
		t.Errorf("target pid %d still alive after timeout", pid)
	}
}

func TestBudgetEnforcementRerunAndModes(t *testing.T) {
	spec := scenarioSpec{name: "wait-idle", command: "wait", scenario: "idle"}
	entry := limits.Entry{OS: runtime.GOOS, Arch: runtime.GOARCH, Command: "wait", Scenario: "idle", WindowMS: 20000,
		Budgets: limits.Budgets{CPUMS: 50, PeakRSSBytes: 100 << 20, GrowthBytes: 2 << 20, FDelta: 2}}
	f := &limits.File{Schema: 1, Entries: []limits.Entry{entry}}
	breach := limits.ScenarioSummary{Command: "wait", Scenario: "idle", WindowMS: 20000, Repeats: 1, Status: "ok",
		Median: limits.Baseline{CPUMSMedian: 100, PeakRSSBytesMedian: 10 << 20, GrowthBytesMedian: 0, FDsMedian: 3}, FDDeltaMedian: 0}
	within := breach
	within.Median.CPUMSMedian = 10

	calls := 0
	sum, fail, viol := evaluateScenarioBudget(f, spec, breach, func() (limits.ScenarioSummary, []string) {
		calls++
		return within, nil
	})
	if calls != 1 || len(fail) != 0 || len(viol) != 0 || sum.Median.CPUMSMedian != 10 {
		t.Errorf("transient rerun: calls=%d fail=%v viol=%v cpu=%v; want 1, none, 10", calls, fail, viol, sum.Median.CPUMSMedian)
	}

	calls = 0
	_, fail, viol = evaluateScenarioBudget(f, spec, breach, func() (limits.ScenarioSummary, []string) {
		calls++
		return breach, nil
	})
	if calls != 1 || len(fail) != 0 || len(viol) == 0 || !strings.Contains(viol[0], "cpu") {
		t.Fatalf("persistent rerun: calls=%d fail=%v viol=%v; want 1 rerun and cpu violation", calls, fail, viol)
	}
	var buf bytes.Buffer
	if err := enforceMode("warn", nil, viol, &buf); err != nil || !strings.Contains(buf.String(), "WARN limits") {
		t.Errorf("warn mode = %v, %q; want nil and WARN", err, buf.String())
	}
	if err := enforceMode("fail", nil, viol, &buf); err == nil || !strings.Contains(err.Error(), "cpu") {
		t.Errorf("fail mode = %v; want error naming cpu breach", err)
	}

	calls = 0
	if _, _, viol := evaluateScenarioBudget(&limits.File{Schema: 1, Entries: []limits.Entry{}}, spec, breach, func() (limits.ScenarioSummary, []string) {
		calls++
		return within, nil
	}); calls != 0 || len(viol) != 0 {
		t.Errorf("no-entry scenario: calls=%d viol=%v; want 0, none", calls, viol)
	}

	okD := limits.Derived{CPUMS: 50, PeakRSSBytes: 100 << 20, GrowthBytes: 2 << 20, FDelta: 2}
	if got := checkBudget(okD, entry, entry.WindowMS); got != "" {
		t.Errorf("exact-budget median breached: %s", got)
	}
	for _, tc := range []struct {
		name string
		d    limits.Derived
		want string
	}{
		{"cpu", limits.Derived{CPUMS: 51, PeakRSSBytes: 1, GrowthBytes: 0, FDelta: 0}, "cpu"},
		{"peak", limits.Derived{CPUMS: 0, PeakRSSBytes: 100<<20 + 1, GrowthBytes: 0, FDelta: 0}, "peak"},
		{"growth", limits.Derived{CPUMS: 0, PeakRSSBytes: 1, GrowthBytes: 2<<20 + 1, FDelta: 0}, "growth"},
		{"fd", limits.Derived{CPUMS: 0, PeakRSSBytes: 1, GrowthBytes: 0, FDelta: 3}, "fd"},
	} {
		if got := checkBudget(tc.d, entry, entry.WindowMS); !strings.Contains(got, tc.want) {
			t.Errorf("checkBudget(%s) = %q; want %q", tc.name, got, tc.want)
		}
	}
}

func TestEnvScrub(t *testing.T) {
	for _, k := range []string{"HERDR_ENV", "HERDR_SOCKET_PATH", "HERDSMAN_INBOX", "HERDSMAN_PRIVATE_HOME", "GH_TOKEN", "GITHUB_TOKEN", "HTTP_PROXY", "HTTPS_PROXY", "HERDSMAN_STATE_DIR"} {
		t.Setenv(k, "hostile-"+k)
	}
	wantKeys := map[string]bool{
		"HOME": true, "TMPDIR": true, "XDG_CONFIG_HOME": true, "XDG_STATE_HOME": true,
		"XDG_RUNTIME_DIR": true, "PATH": true,
	}
	env := baseEnvMap("/tmp/h", "/tmp/t", "/tmp/b")
	for k := range env {
		if !wantKeys[k] {
			t.Errorf("base env has unexpected variable %q", k)
		}
	}
	for k := range wantKeys {
		if _, ok := env[k]; !ok {
			t.Errorf("base env is missing %q", k)
		}
	}
	if !strings.HasPrefix(env["PATH"], "/tmp/b:") {
		t.Errorf("PATH = %q; want fake bin first", env["PATH"])
	}
	merged := mergeMaps(env, map[string]string{"HERDR_SOCKET_PATH": "/tmp/fake.sock"})
	if merged["HERDR_SOCKET_PATH"] != "/tmp/fake.sock" {
		t.Errorf("fixture override missing: %q", merged["HERDR_SOCKET_PATH"])
	}
	sl := envSlice(merged)
	if strings.Contains(strings.Join(sl, "\n"), "HERDR_ENV=") {
		t.Error("envSlice includes hostile HERDR_ENV")
	}

	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("sh not found")
	}
	for _, usePTY := range []bool{false, true} {
		name := "pipe"
		if usePTY {
			name = "pty"
		}
		t.Run("startTarget/"+name, func(t *testing.T) {
			origBin := limitsBin
			limitsBin = sh
			t.Cleanup(func() { limitsBin = origBin })

			r := newRepeatEnv(t)
			fx := &fixture{
				dir:     r.repo,
				args:    []string{"-c", "env; echo __ENV_DONE__; sleep 30"},
				pty:     usePTY,
				pidfile: filepath.Join(r.tmp, "env.pid"),
			}
			env := baseEnvMap(r.home, r.tmp, r.bin)
			proc, err := startTarget(t, fx, r, env)
			if err != nil {
				t.Fatalf("startTarget: %v", err)
			}
			defer proc.stop()
			deadline := time.Now().Add(5 * time.Second)
			for !strings.Contains(r.out.String(), "__ENV_DONE__") {
				if time.Now().After(deadline) {
					t.Fatalf("child env output missing sentinel:\n%s", r.out.String())
				}
				time.Sleep(10 * time.Millisecond)
			}
			gotOut := r.out.String()
			if !strings.Contains(gotOut, "HOME="+r.home) {
				t.Errorf("child env output missing HOME=%s:\n%s", r.home, gotOut)
			}
			for _, forbidden := range []string{
				"HERDR_ENV=", "HERDR_SOCKET_PATH=", "HERDSMAN_INBOX=", "HERDSMAN_PRIVATE_HOME=",
				"GH_TOKEN=", "GITHUB_TOKEN=", "HTTP_PROXY=", "HTTPS_PROXY=", "HERDSMAN_STATE_DIR=",
				orphanEnv + "=", pidfileEnv + "=",
			} {
				if strings.Contains(gotOut, forbidden) {
					t.Errorf("spawned child inherited %s", forbidden)
				}
			}
		})
	}
}

func TestLoadOptionsRejectsRunIDTraversal(t *testing.T) {
	t.Setenv("LIMITS_OUT", t.TempDir())
	for _, bad := range []string{"../escape", "a/b", "..", "."} {
		t.Setenv("LIMITS_RUN_ID", bad)
		if _, err := loadOptions(); err == nil {
			t.Errorf("loadOptions accepted LIMITS_RUN_ID=%q", bad)
		}
	}
}

func TestLoadOptionsKeepsRunsApart(t *testing.T) {
	out := t.TempDir()
	t.Setenv("LIMITS_OUT", out)
	t.Setenv("LIMITS_RUN_ID", "")
	for range 5 {
		if _, err := loadOptions(); err != nil {
			t.Fatal(err)
		}
	}
	if dirs, err := os.ReadDir(out); err != nil || len(dirs) != 5 {
		t.Errorf("five runs without an id made %d folders, %v; want 5", len(dirs), err)
	}
	t.Setenv("LIMITS_RUN_ID", "mine")
	if _, err := loadOptions(); err != nil {
		t.Fatal(err)
	}
	if _, err := loadOptions(); !errors.Is(err, os.ErrExist) {
		t.Errorf("a second run with the same id = %v; want ErrExist", err)
	}
}

func TestLoadOptionsScenariosValidation(t *testing.T) {
	t.Setenv("LIMITS_OUT", t.TempDir())
	for _, bad := range []string{"does-not-exist", "web-idle,no-such-scenario", " , "} {
		t.Setenv("LIMITS_SCENARIOS", bad)
		if _, err := loadOptions(); err == nil {
			t.Errorf("loadOptions accepted LIMITS_SCENARIOS=%q", bad)
		}
	}
	t.Setenv("LIMITS_SCENARIOS", " wait-idle , web-idle , wait-idle ")
	opts, err := loadOptions()
	if err != nil {
		t.Fatalf("valid LIMITS_SCENARIOS failed: %v", err)
	}
	filtered, err := filterSpecs(scenarioSpecs(), opts.scenarios)
	if err != nil {
		t.Fatalf("filterSpecs: %v", err)
	}
	if len(filtered) != 2 || filtered[0].name != "web-idle" || filtered[1].name != "wait-idle" {
		t.Errorf("filtered = %+v; want [web-idle wait-idle]", filtered)
	}

	// Unexecuted -run scenarios must not appear as bogus error entries, while
	// executed failing scenarios stay recorded.
	summaries := []limits.ScenarioSummary{
		{Command: "web", Scenario: "idle", Status: "ok"},
		{Command: "wait", Scenario: "idle", Status: "error"},
		{Command: "mcp", Scenario: "idle", Status: "error"},
	}
	got := executedSummaries(summaries, []bool{true, false, true})
	if len(got) != 2 || got[0].Command != "web" || got[1].Command != "mcp" || got[1].Status != "error" {
		t.Errorf("executedSummaries = %+v; want [web/ok mcp/error]", got)
	}
}

func TestNewRepeatEnvCreatesXDGRuntimeDir(t *testing.T) {
	r := newRepeatEnv(t)
	xdgRun := baseEnvMap(r.home, r.tmp, r.bin)["XDG_RUNTIME_DIR"]
	info, err := os.Stat(xdgRun)
	if err != nil || !info.IsDir() {
		t.Fatalf("XDG_RUNTIME_DIR %q missing or not a dir: %v", xdgRun, err)
	}
}

func TestShortPrivateHomeAndSockets(t *testing.T) {
	root, err := makeShortRoot()
	if err != nil {
		t.Fatal(err)
	}
	clean := false
	t.Cleanup(func() {
		if !clean {
			_ = os.RemoveAll(root)
		}
	})
	st, err := os.Stat(root)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o700 {
		t.Errorf("root mode = %o; want 700", st.Mode().Perm())
	}
	ph := filepath.Join(root, "p")
	if err := os.MkdirAll(filepath.Join(ph, "run"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(ph, 0o700); err != nil {
		t.Fatal(err)
	}
	phInfo, _ := os.Stat(ph)
	if phInfo.Mode().Perm() != 0o700 {
		t.Errorf("private home mode = %o; want 700", phInfo.Mode().Perm())
	}
	sock := filepath.Join(ph, "run", "daemon.sock")
	if len(sock) > 103 {
		t.Errorf("socket path length %d > 103: %s", len(sock), sock)
	}
	if err := os.RemoveAll(root); err != nil {
		t.Fatal(err)
	}
	clean = true
	if _, err := os.Stat(root); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("root still exists after cleanup: %v", err)
	}
}

func TestProcessGroupKill(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "child.pid")
	cmd := exec.Command("/bin/sh", "-c", fmt.Sprintf("sleep 30 & echo $! > %q; wait", pidFile))
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	trackGroup(cmd.Process.Pid)
	exited := make(chan error, 1)
	go func() {
		exited <- cmd.Wait()
		untrackGroup(cmd.Process.Pid)
	}()
	var child int
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(pidFile); err == nil {
			if n, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && n > 1 {
				child = n
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if child <= 1 {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		t.Fatal("child pid not written")
	}
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	select {
	case <-exited:
	case <-time.After(3 * time.Second):
		t.Fatal("target not reaped after group kill")
	}
	deadline = time.Now().Add(2 * time.Second)
	gone := false
	for time.Now().Before(deadline) {
		if err := syscall.Kill(child, 0); errors.Is(err, syscall.ESRCH) {
			gone = true
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !gone {
		t.Errorf("grandchild %d still alive after group kill", child)
	}
}

func TestWaveScheduling(t *testing.T) {
	bs := batches(20, 7)
	if len(bs) != 3 || len(bs[0]) != 7 || len(bs[1]) != 7 || len(bs[2]) != 6 {
		t.Fatalf("batches = %v; want 7+7+6", bs)
	}
	var active, maxActive int32
	var mu sync.Mutex
	total := 0
	for _, batch := range bs {
		var wg sync.WaitGroup
		for range batch {
			wg.Add(1)
			go func() {
				defer wg.Done()
				mu.Lock()
				active++
				if active > maxActive {
					maxActive = active
				}
				mu.Unlock()
				time.Sleep(5 * time.Millisecond)
				mu.Lock()
				active--
				total++
				mu.Unlock()
			}()
		}
		wg.Wait()
	}
	if total != 20 || maxActive > 7 {
		t.Errorf("total=%d maxActive=%d; want 20 and <=7", total, maxActive)
	}
}

func TestOrphanTrampolinePidfile(t *testing.T) {
	root, err := makeShortRoot()
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(root)
	master, slave := openPTY(t)
	defer master.Close()
	pidfile := filepath.Join(root, "orphan.pid")
	env := baseEnvMap(filepath.Join(root, "h"), filepath.Join(root, "t"), filepath.Join(root, "b"))
	env[orphanEnv] = "1"
	env[pidfileEnv] = pidfile
	helper := exec.Command(os.Args[0], "/bin/sh", "-c", "echo orphan-ready; sleep 30")
	helper.Env = envSlice(env)
	helper.Stdin, helper.Stdout, helper.Stderr = slave, slave, slave
	if err := helper.Run(); err != nil {
		t.Fatalf("helper: %v", err)
	}
	_ = slave.Close()
	// On macOS a killed session leader stays until its output is read.
	go func() { _, _ = io.Copy(io.Discard, master) }()
	pid, err := waitPidfile(pidfile, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	trackGroup(pid)
	if err := syscall.Kill(pid, 0); err != nil {
		t.Fatalf("orphan pid %d not alive: %v", pid, err)
	}
	_ = syscall.Kill(-pid, syscall.SIGKILL)
	deadline := time.Now().Add(2 * time.Second)
	gone := false
	for time.Now().Before(deadline) {
		if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
			gone = true
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !gone {
		t.Errorf("orphan %d still alive after group kill", pid)
	}
	untrackGroup(pid)
}

func TestInheritedFDsAreClosedOnExec(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "inherited-*")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString("marker\n"); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), fdListEnv+"=1", fdPathEnv+"="+f.Name())
	cmd.ExtraFiles = []*os.File{f}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("fd helper: %v\n%s", err, out)
	}
	if got := strings.TrimSpace(string(out)); got != "fd3=closed" {
		t.Errorf("fd3 result = %q; want %q", got, "fd3=closed")
	}
}

func TestTargetStopKillsGroupAfterLeaderExit(t *testing.T) {
	dir := t.TempDir()
	pidPath := filepath.Join(dir, "child.pid")
	cmd := exec.Command("/bin/sh", "-c", fmt.Sprintf("sleep 30 & echo $! > %q", pidPath))
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	trackGroup(cmd.Process.Pid)
	p := &targetProc{pid: cmd.Process.Pid, cmd: cmd, exitCh: make(chan error, 1)}
	go func() { p.exitCh <- cmd.Wait() }()
	var child int
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(pidPath); err == nil {
			if n, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && n > 1 {
				child = n
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if child <= 1 {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		t.Fatal("child pid not written")
	}
	for time.Now().Before(deadline) {
		if done, _ := p.pollExit(); done {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !p.exited {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		t.Fatal("leader did not exit")
	}
	if err := syscall.Kill(child, 0); err != nil {
		t.Fatalf("child %d already gone before stop: %v", child, err)
	}
	p.stop()
	if err := syscall.Kill(child, 0); !errors.Is(err, syscall.ESRCH) {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		t.Errorf("child %d survived stop after leader exit: %v", child, err)
	}
	groupsMu.Lock()
	tracked := groups[cmd.Process.Pid]
	groupsMu.Unlock()
	if tracked {
		t.Errorf("group %d still tracked after stop", cmd.Process.Pid)
	}
}

func TestWindowSampleFailuresAndExit(t *testing.T) {
	transient := errors.New("transient tree error")
	// 1.5 s lets a run with one transient failure at t=0 still gather two
	// samples (at ~1.0 s and ~1.5 s) while staying fast.
	window := 1500 * time.Millisecond
	cases := []struct {
		name    string
		step    func(t *testing.T, call int, proc *targetProc) (sys.Sample, error)
		wantErr string
		wantOK  bool
	}{
		{name: "one transient passes", wantOK: true, step: func(_ *testing.T, call int, _ *targetProc) (sys.Sample, error) {
			if call == 1 {
				return sys.Sample{}, transient
			}
			return sys.Sample{At: time.Now()}, nil
		}},
		{name: "only one sample fails", wantErr: "fewer than 2 samples", step: func(_ *testing.T, call int, _ *targetProc) (sys.Sample, error) {
			if call == 1 {
				return sys.Sample{At: time.Now()}, nil
			}
			time.Sleep(window)
			return sys.Sample{}, transient
		}},
		{name: "two transient fail", wantErr: "transient", step: func(_ *testing.T, _ int, _ *targetProc) (sys.Sample, error) {
			return sys.Sample{}, transient
		}},
		{name: "gone at window end fails", wantErr: "no such process", step: func(_ *testing.T, call int, proc *targetProc) (sys.Sample, error) {
			if call == 1 {
				return sys.Sample{At: time.Now()}, nil
			}
			return sys.Sample{}, fmt.Errorf("pid %d: %w", proc.pid, sys.ErrNoProcess)
		}},
		{name: "process ends inside last sample", wantErr: "exited during window", step: func(t *testing.T, _ int, proc *targetProc) (sys.Sample, error) {
			// Run past the window inside this sample so whichever call this is
			// is the last one, independent of the machine's speed.
			time.Sleep(window + 50*time.Millisecond)
			if err := syscall.Kill(proc.pid, syscall.SIGKILL); err != nil {
				return sys.Sample{}, err
			}
			const deliverCap = 30 * time.Second
			deadline := time.Now().Add(deliverCap)
			for {
				if done, _ := proc.pollExit(); done {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("target exit was not delivered within %s", deliverCap)
				}
				time.Sleep(10 * time.Millisecond)
			}
			return sys.Sample{At: time.Now()}, nil
		}},
	}
	orig := sampleTree
	defer func() { sampleTree = orig }()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			sampleTree = func(proc *targetProc) (sys.Sample, error) {
				calls++
				return tc.step(t, calls, proc)
			}
			r := newRepeatEnv(t)
			spec := scenarioSpec{name: "wait-idle", command: "wait", scenario: "idle", setup: waitFixture}
			art := runRepeat(t, spec, 0, options{window: window}, r)
			if tc.wantOK {
				if art.Status != "ok" || len(art.Samples) < 2 {
					t.Errorf("status=%q samples=%d error=%q; want ok with >=2 samples", art.Status, len(art.Samples), art.Error)
				}
				return
			}
			if art.Status != "error" || !strings.Contains(art.Error, tc.wantErr) {
				t.Errorf("status=%q error=%q; want error containing %q", art.Status, art.Error, tc.wantErr)
			}
		})
	}
}

func TestIgnoredHUPIsLeftIgnored(t *testing.T) {
	cmd := exec.Command("/bin/sh", "-c", `trap '' HUP; exec "$0"`, os.Args[0])
	cmd.Env = append(os.Environ(), hupHelperEnv+"=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("ignored-HUP child exited with %v; want survival; output %s", err, out)
	}
	if strings.TrimSpace(string(out)) != "ignored HUP survived" {
		t.Errorf("ignored-HUP child output = %q; want survival", out)
	}
}

func TestSignalCleanupKillsProcessGroup(t *testing.T) {
	testCleanupKillsProcessGroup(t, "1", 128+int(syscall.SIGTERM))
}

func TestTimeoutCleanupKillsProcessGroup(t *testing.T) {
	testCleanupKillsProcessGroup(t, "timeout", 1, "-test.timeout=1s")
}

func testCleanupKillsProcessGroup(t *testing.T, helper string, wantCode int, args ...string) {
	dir := t.TempDir()
	pidPath := filepath.Join(dir, "child.pid")
	cmd := exec.Command(os.Args[0], args...)
	cmd.Env = append(os.Environ(), signalHelperEnv+"="+helper, signalPidEnv+"="+pidPath)
	out, err := cmd.CombinedOutput()
	if code := cmd.ProcessState.ExitCode(); code != wantCode {
		t.Errorf("signal helper exited %d, %v; want %d; output %s", code, err, wantCode, out)
	}
	data, readErr := os.ReadFile(pidPath)
	if readErr != nil {
		t.Fatalf("signal helper wrote no child pid: %v; output %s", readErr, out)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 1 {
		t.Fatalf("child pid = %q; %v; output %s", data, err, out)
	}
	deadline := time.Now().Add(2 * time.Second)
	gone := false
	for time.Now().Before(deadline) {
		if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
			gone = true
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !gone {
		_ = syscall.Kill(-pid, syscall.SIGKILL)
		t.Errorf("child process group %d survived signal cleanup", pid)
	}
}

func TestStartupZeroSamplesIsError(t *testing.T) {
	orig := sampleTree
	defer func() { sampleTree = orig }()
	sampleTree = func(*targetProc) (sys.Sample, error) {
		return sys.Sample{}, sys.ErrNoProcess
	}
	r := newRepeatEnv(t)
	fx := &fixture{dir: r.repo, args: []string{"version"}, startup: true,
		barrier: func(string) bool { return true }}
	spec := scenarioSpec{name: "zero", command: "up", scenario: "startup", startup: true,
		setup: func(*testing.T, *repeatEnv) *fixture { return fx }}
	art := runRepeat(t, spec, 0, options{window: time.Second}, r)
	if art.Status == "ok" || !strings.Contains(art.Error, "sample") {
		t.Errorf("zero-sample startup status=%q error=%q; want error naming samples", art.Status, art.Error)
	}
}

func TestOrphanPidfileFailureKillsChild(t *testing.T) {
	if _, err := os.Stat("/dev/full"); err != nil {
		t.Skip("/dev/full not available")
	}
	root := t.TempDir()
	marker := filepath.Join(root, "marker")
	master, slave := openPTY(t)
	defer master.Close()
	env := baseEnvMap(filepath.Join(root, "h"), filepath.Join(root, "t"), filepath.Join(root, "b"))
	env[orphanEnv] = "1"
	env[pidfileEnv] = "/dev/full"
	helper := exec.Command(os.Args[0], "/bin/sh", "-c", fmt.Sprintf("echo $$ > %q; sleep 30", marker))
	helper.Env = envSlice(env)
	helper.Stdin, helper.Stdout, helper.Stderr = slave, slave, slave
	err := helper.Run()
	_ = slave.Close()
	if err == nil {
		t.Fatal("orphan helper succeeded writing a pidfile to /dev/full")
	}
	var pid int
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if b, readErr := os.ReadFile(marker); readErr == nil {
			if n, convErr := strconv.Atoi(strings.TrimSpace(string(b))); convErr == nil && n > 1 {
				pid = n
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if pid > 1 {
		gone := false
		for time.Now().Before(deadline) {
			if kerr := syscall.Kill(pid, 0); errors.Is(kerr, syscall.ESRCH) {
				gone = true
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		if !gone {
			_ = syscall.Kill(-pid, syscall.SIGKILL)
			t.Errorf("child %d survived a failed pidfile write", pid)
		}
	}
}
