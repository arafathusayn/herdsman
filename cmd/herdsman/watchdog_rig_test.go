package main

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/limits"
	"github.com/arafathusayn/herdsman/internal/watchdog"
)

// What a watched process that a test starts takes from its environment.
const (
	wdTestInterval  = "HERDSMAN_TEST_WATCHDOG_MS"          // the time between samples; turns the rest on
	wdTestGate      = "HERDSMAN_TEST_WATCHDOG_GATE"        // a file: once it is there, the process takes too much
	wdTestFreeGate  = "HERDSMAN_TEST_FREE_GATE"            // holds up a message command before it frees its locks
	wdTestStopGate  = "HERDSMAN_TEST_WATCHDOG_STOP_GATE"   // holds up the stop until <file>.release is there
	wdTestNoFlags   = "HERDSMAN_TEST_WATCHDOG_STUCK_FLAGS" // a flag folder that never answers
	wdTestPromptDir = "HERDSMAN_TEST_CHECKPOINTER_PROMPT_DIR"
	wdTestSecret    = "HERDSMAN_TEST_SECRET_VALUE"
)

const wdTestBytes = 256 << 20

var watchedCommands = []string{
	"web", "wait", "watch implementers", "watch reviewer", "watch prs", "run-check --publish", "checkpointer",
	"message wait", "message wait daemon", "message courier", "message card-watch", "notice wait", "daemon run", "mcp", "launch --view",
}

// watchdogBudgets is a table of this machine's kind with one budget for all
// commands. The committed table is for one kind only and never used here.
func watchdogBudgets(b limits.WatchdogBudget) *limits.File {
	f := &limits.File{Schema: 1}
	for _, command := range watchedCommands {
		f.Entries = append(f.Entries, limits.Entry{OS: runtime.GOOS, Arch: runtime.GOARCH, Command: command, Scenario: "idle", Watchdog: b})
	}
	return f
}

// stuckFlags is a flag folder on a disk that does not answer.
type stuckFlags struct{}

func (stuckFlags) Write([]string) error { select {} }

func waitForFile(path string) {
	for {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// configureWatchdogTestHooks runs in each process of this test binary.
func configureWatchdogTestHooks() {
	if v := os.Getenv(wdTestSecret); v != "" {
		verbKeychain = mapKeychain{"s/a": v}
	}
	if dir := os.Getenv(wdTestPromptDir); dir != "" {
		// A prompt that goes on after it is cancelled, until it may end.
		checkpointerPrompt = func(ctx context.Context, _, _ string) error {
			_ = os.WriteFile(filepath.Join(dir, "prompting"), nil, 0o600)
			go func() {
				<-ctx.Done()
				_ = os.WriteFile(filepath.Join(dir, "cancelled"), nil, 0o600)
			}()
			waitForFile(filepath.Join(dir, "release"))
			return ctx.Err()
		}
	}
	if gate := os.Getenv(wdTestFreeGate); gate != "" {
		messageTestFree = func() {
			_ = os.WriteFile(gate+".started", nil, 0o600)
			waitForFile(gate + ".release")
		}
	}
	ms, err := strconv.Atoi(os.Getenv(wdTestInterval))
	if err != nil {
		return
	}
	watchdogTestInterval = time.Duration(ms) * time.Millisecond
	watchdogTestBudgets = watchdogBudgets(limits.WatchdogBudget{PeakRSSBytes: wdTestBytes, FDelta: 40})
	if os.Getenv(wdTestNoFlags) != "" {
		watchdogTestFlags = stuckFlags{}
	}
	if gate := os.Getenv(wdTestStopGate); gate != "" {
		watchdogTestStopGate = func() {
			_ = os.WriteFile(gate+".started", nil, 0o600)
			waitForFile(gate + ".release")
		}
	}
	if gate := os.Getenv(wdTestGate); gate != "" {
		go func() {
			waitForFile(gate)
			takeTooMuch()
		}()
	}
}

var tooMuch []any // keeps it from being collected

// takeTooMuch goes over the budgets of the rig: memory and open files.
func takeTooMuch() {
	block, err := syscall.Mmap(-1, 0, wdTestBytes, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_ANON|syscall.MAP_PRIVATE)
	if err != nil {
		panic(err)
	}
	for i := 0; i < len(block); i += 4096 {
		block[i] = 1
	}
	tooMuch = append(tooMuch, block)
	for range 60 {
		if f, err := os.Open(os.DevNull); err == nil {
			tooMuch = append(tooMuch, f)
		}
	}
}

// subprocessEnv is the environment of the test without the settings of the
// herdsman that may run it.
func subprocessEnv(extra ...string) []string {
	env := slices.DeleteFunc(os.Environ(), func(kv string) bool {
		return strings.HasPrefix(kv, "HERDR_") || strings.HasPrefix(kv, "HC_") || strings.HasPrefix(kv, "HERDSMAN_")
	})
	return append(env, extra...)
}

// watchedProc is herdsman as a process of its own, with HERDSMAN_WATCHDOG on.
type watchedProc struct {
	t        *testing.T
	cmd      *exec.Cmd
	base     string // HERDSMAN_WATCHDOG_DIR
	out, err lockedBuffer
	in       io.WriteCloser
	done     chan struct{}
}

// newWatched makes the process but does not start it. A command reads the last
// of two equal settings, so env can change what the rig sets.
func newWatched(t *testing.T, mode string, args []string, env ...string) *watchedProc {
	t.Helper()
	base := t.TempDir()
	p := &watchedProc{t: t, base: base, done: make(chan struct{})}
	p.cmd = exec.Command(os.Args[0], args...)
	p.cmd.Stdout, p.cmd.Stderr = &p.out, &p.err
	p.cmd.WaitDelay = 200 * time.Millisecond
	p.cmd.Env = subprocessEnv(append([]string{"HERDSMAN_TEST_MAIN=1", "HOME=" + t.TempDir(), "HERDSMAN_WATCHDOG=" + mode,
		"HERDSMAN_WATCHDOG_DIR=" + base, wdTestInterval + "=20", wdTestGate + "=" + filepath.Join(base, "gate")}, env...)...)
	return p
}

func (p *watchedProc) start() *watchedProc {
	p.t.Helper()
	if p.cmd.Stdin == nil { // an input that stays open
		in, err := p.cmd.StdinPipe()
		if err != nil {
			p.t.Fatal(err)
		}
		p.in = in
	}
	if err := p.cmd.Start(); err != nil {
		p.t.Fatal(err)
	}
	go func() {
		_ = p.cmd.Wait()
		close(p.done)
	}()
	p.t.Cleanup(func() {
		_ = p.cmd.Process.Kill()
		<-p.done
	})
	return p
}

func (p *watchedProc) flagDir() string { return filepath.Join(p.base, "herdsman-watchdog-flags") }

func (p *watchedProc) flags() string { return strings.Join(watchdog.ReadFlags(p.flagDir()), "\n") }

func (p *watchedProc) ended() bool {
	select {
	case <-p.done:
		return true
	default:
		return false
	}
}

func (p *watchedProc) says() string {
	return "stdout " + strconv.Quote(p.out.String()) + " stderr " + strconv.Quote(p.err.String())
}

// until waits for ok while the process runs.
func (p *watchedProc) until(what string, ok func() bool) {
	p.t.Helper()
	for deadline := time.Now().Add(20 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if p.ended() {
			p.t.Fatalf("it ended with %v before %s; %s", p.cmd.ProcessState, what, p.says())
		}
		if time.Now().After(deadline) {
			p.t.Fatalf("no %s; %s", what, p.says())
		}
	}
}

func (p *watchedProc) untilFile(path string) {
	p.t.Helper()
	p.until(filepath.Base(path), func() bool { _, err := os.Stat(path); return err == nil })
}

// touch makes a file that the process waits for.
func (p *watchedProc) touch(path string) {
	p.t.Helper()
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		p.t.Fatal(err)
	}
}

// breach makes the process go over its budget.
func (p *watchedProc) breach() { p.t.Helper(); p.touch(filepath.Join(p.base, "gate")) }

func (p *watchedProc) signal(s syscall.Signal) {
	p.t.Helper()
	if err := p.cmd.Process.Signal(s); err != nil {
		p.t.Fatal(err)
	}
}

// stays fails when the process ends within d.
func (p *watchedProc) stays(d time.Duration) {
	p.t.Helper()
	select {
	case <-p.done:
		p.t.Fatalf("it ended with %v; %s", p.cmd.ProcessState, p.says())
	case <-time.After(d):
	}
}

// ends waits for the end and returns how long it took.
func (p *watchedProc) ends(code int, within time.Duration) time.Duration {
	p.t.Helper()
	start := time.Now()
	select {
	case <-p.done:
	case <-time.After(within):
		p.t.Fatalf("it did not end within %s; %s", within, p.says())
	}
	if got := p.cmd.ProcessState.ExitCode(); got != code {
		p.t.Fatalf("exit code %d (%v), want %d; %s", got, p.cmd.ProcessState, code, p.says())
	}
	return time.Since(start)
}

// stopGate is where the stop of a process with that gate waits.
type stopGate string

func newStopGate(t *testing.T) stopGate { return stopGate(filepath.Join(t.TempDir(), "stop")) }

func (g stopGate) env() string     { return wdTestStopGate + "=" + string(g) }
func (g stopGate) started() string { return string(g) + ".started" }
func (g stopGate) release() string { return string(g) + ".release" }

// shortSocketDir is a folder whose path leaves room for a socket's name (a Mac
// allows 103 characters).
func shortSocketDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "wd")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}
