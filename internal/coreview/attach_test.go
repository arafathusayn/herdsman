package coreview

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/arafathusayn/herdsman/internal/hc/hctest"
	"github.com/arafathusayn/herdsman/internal/herdr"
	"github.com/arafathusayn/herdsman/internal/herdr/herdrtest"
	"github.com/arafathusayn/herdsman/internal/runtime"
	"github.com/arafathusayn/herdsman/internal/runtime/core"
	"github.com/arafathusayn/herdsman/internal/secrets"
	hsys "github.com/arafathusayn/herdsman/internal/sys"
)

// ioctl runs one request on an open file without changing its blocking mode.
func ioctl(f *os.File, request uintptr, arg unsafe.Pointer) error {
	raw, err := f.SyscallConn()
	if err != nil {
		return err
	}
	var errno syscall.Errno
	if err := raw.Control(func(fd uintptr) {
		_, _, errno = syscall.Syscall(syscall.SYS_IOCTL, fd, request, uintptr(arg))
	}); err != nil {
		return err
	}
	if errno != 0 {
		return errno
	}
	return nil
}

func terminalState(f *os.File) (syscall.Termios, error) {
	var state syscall.Termios
	err := ioctl(f, getTermios, unsafe.Pointer(&state))
	return state, err
}

func terminalIsRaw(f *os.File) (bool, error) {
	state, err := terminalState(f)
	if err != nil {
		return false, err
	}
	return state.Lflag&(syscall.ICANON|syscall.ECHO|syscall.ISIG) == 0, nil
}

func appendLine(path, format string, args ...any) {
	if path == "" {
		return
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return
	}
	_, _ = fmt.Fprintf(f, format, args...)
	_ = f.Close()
}

// fakeAttach is the stand-in for `hc attach`: it puts its real terminal into
// raw mode and then behaves as the test asks.
func fakeAttach(_ string) int {
	mode, ready := os.Getenv("COREVIEW_ATTACH_MODE"), os.Getenv("COREVIEW_ATTACH_READY")
	logPath, termFile := os.Getenv("COREVIEW_ATTACH_LOG"), os.Getenv("COREVIEW_ATTACH_TERM")
	state := "normal-at-start"
	if raw, err := terminalIsRaw(os.Stdin); err != nil {
		state = "termios-error: " + err.Error()
	} else if raw {
		state = "raw-at-start"
	}
	appendLine(logPath, "pid=%d %s\n", os.Getpid(), state)
	if mode == "ignore-term" {
		sigs := make(chan os.Signal, 8)
		signal.Notify(sigs, syscall.SIGTERM)
		go func() {
			for s := range sigs {
				if termFile != "" {
					_ = os.WriteFile(termFile, []byte(s.String()), 0o644)
				}
			}
		}()
	}
	if _, err := hsys.MakeRaw(int(os.Stdin.Fd())); err != nil {
		fmt.Fprintln(os.Stderr, "fake attach:", err)
		return 2
	}
	if ready != "" {
		_ = os.WriteFile(ready, []byte(strconv.Itoa(os.Getpid())), 0o644)
	}
	if mode == "crash" {
		return 7
	}
	if mode == "flood" {
		fmt.Print(strings.Repeat("0123456789abcde\n", 16<<10))
	}
	if mode == "print-exit" {
		fmt.Print(strings.Repeat("0123456789abcde\n", 40<<6))
		return 0
	}
	if script, ok := strings.CutPrefix(mode, "leave "); ok {
		fmt.Print("bye ")
		child := exec.Command("sh", "-c", script)
		child.Stdout = os.Stdout
		if err := child.Start(); err != nil {
			fmt.Fprintln(os.Stderr, "fake attach:", err)
			return 2
		}
		return 0
	}
	// Not an empty select: with nothing else to wait for, the runtime ends the
	// program as a deadlock.
	time.Sleep(time.Hour)
	return 0
}

type viewEnv struct {
	t             *testing.T
	master, slave *os.File
	path          string
	logFile       string
	termFile      string
	under         []string // a command that becomes the view, if any
	stdout        io.Writer
	hr            *herdrtest.Server
}

type viewRun struct {
	t        *testing.T
	env      *viewEnv
	cmd      *exec.Cmd
	exited   chan struct{}
	waitErr  error
	ready    string
	helperID atomic.Int64
}

func newViewEnv(t *testing.T) *viewEnv {
	return newViewEnvCore(t, "")
}

func newViewEnvCore(t *testing.T, coreBinary string) *viewEnv {
	t.Helper()
	master, slave := openPTY(t)
	t.Cleanup(func() {
		_ = master.Close()
		_ = slave.Close()
	})
	tmp := t.TempDir()
	e := &viewEnv{t: t, master: master, slave: slave, path: filepath.Join(tmp, "view.json"),
		logFile: filepath.Join(tmp, "attach.log"), termFile: filepath.Join(tmp, "attach.term")}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	hcCore := hctest.Start(t)
	addr := hcCore.Add(nil)
	ev, err := core.Evidence(core.SystemProcs{}, os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	hcCore.Mutate(addr, func(term map[string]any) { term["pid"] = uint32(os.Getpid()) })
	hr := herdrtest.Start(t)
	e.hr = hr
	fx := herdrtest.Serve(hr)
	world := herdrtest.ServeWorld(fx)
	pane := world.AddPane("view", "")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	snap, err := herdr.New(hr.Socket).Snapshot(ctx)
	cancel()
	if err != nil {
		t.Fatal(err)
	}
	terminalID := ""
	for _, p := range snap.Panes {
		if p.ID == pane {
			terminalID = p.TerminalID
		}
	}
	if terminalID == "" {
		t.Fatal("the fake herdr has no terminal for the view pane")
	}
	key, err := session(hr.Socket)
	if err != nil {
		t.Fatal(err)
	}
	if coreBinary == "" {
		coreBinary = self
	}
	entry := Entry{Execution: runtime.Execution{ID: runtime.NewExecutionID(), Backend: runtime.BackendCore, Agent: "view", HarnessKind: "fixture",
		EndpointID: hcCore.ID, TerminalAddress: addr, Evidence: ev, Desired: runtime.DesiredRunning, Observation: runtime.Observation{Program: runtime.ProgramWorking}},
		CoreSocket: hcCore.Socket, CoreBinary: coreBinary, Socket: hr.Socket, Session: key, Terminal: terminalID, Label: "view-test", Phase: "starting", Helper: self}
	if err := write(e.path, entry); err != nil {
		t.Fatal(err)
	}
	if err := write(e.path+".lease", heartbeat{Until: time.Now().Add(time.Hour), State: "working"}); err != nil {
		t.Fatal(err)
	}
	return e
}

func (e *viewEnv) start(mode string) *viewRun {
	e.t.Helper()
	self, err := os.Executable()
	if err != nil {
		e.t.Fatal(err)
	}
	ready := filepath.Join(e.t.TempDir(), "ready")
	args := append(slices.Clone(e.under), self, "launch", "--view", e.path)
	v := &viewRun{t: e.t, env: e, cmd: exec.Command(args[0], args[1:]...), exited: make(chan struct{}), ready: ready}
	v.cmd.Stdin, v.cmd.Stdout = e.slave, e.stdout
	v.cmd.Env = append(os.Environ(), "COREVIEW_ATTACH_MODE="+mode, "COREVIEW_ATTACH_READY="+ready,
		"COREVIEW_ATTACH_LOG="+e.logFile, "COREVIEW_ATTACH_TERM="+e.termFile)
	e.hr.Handle("pane.process_info", func(map[string]any) (any, string) {
		return map[string]any{"type": "pane_process_info", "process_info": map[string]any{
			"foreground_processes": []map[string]any{{"pid": int(v.helperID.Load())}}}}, ""
	})
	if err := v.cmd.Start(); err != nil {
		e.t.Fatal(err)
	}
	v.helperID.Store(int64(v.cmd.Process.Pid))
	go func() {
		v.waitErr = v.cmd.Wait()
		close(v.exited)
	}()
	e.t.Cleanup(v.cleanup)
	return v
}

func readPid(path string) int {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	return pid
}

func waitForFile(t *testing.T, path string, timeout time.Duration) string {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if b, err := os.ReadFile(path); err == nil && len(bytes.TrimSpace(b)) > 0 {
			return string(bytes.TrimSpace(b))
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s did not appear", filepath.Base(path))
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (v *viewRun) waitReady() int {
	v.t.Helper()
	waitForFile(v.t, v.ready, 10*time.Second)
	deadline := time.Now().Add(5 * time.Second)
	for {
		if pid := readPid(v.ready); pid > 0 {
			return pid
		}
		if time.Now().After(deadline) {
			v.t.Fatalf("the attach program wrote no pid to %s", v.ready)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (v *viewRun) signal(sig syscall.Signal) {
	v.t.Helper()
	if err := v.cmd.Process.Signal(sig); err != nil {
		v.t.Fatal(err)
	}
}

func (v *viewRun) wait(timeout time.Duration) syscall.WaitStatus {
	v.t.Helper()
	select {
	case <-v.exited:
	case <-time.After(timeout):
		_ = v.cmd.Process.Kill()
		<-v.exited
		v.t.Fatalf("the view helper did not stop: %v", v.waitErr)
	}
	ws, ok := v.cmd.ProcessState.Sys().(syscall.WaitStatus)
	if !ok {
		v.t.Fatalf("the view helper state is %v", v.cmd.ProcessState)
	}
	return ws
}

func (v *viewRun) cleanup() {
	if pid := readPid(v.ready); pid > 0 {
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}
	select {
	case <-v.exited:
	default:
		_ = v.cmd.Process.Kill()
		<-v.exited
	}
}

func TestViewRestoresTerminalOnSignal(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP} {
		t.Run(sig.String(), func(t *testing.T) {
			e := newViewEnv(t)
			before, err := terminalState(e.slave)
			if err != nil {
				t.Fatal(err)
			}
			if raw, err := terminalIsRaw(e.slave); err != nil || raw {
				t.Fatalf("the terminal began raw: raw=%v err=%v", raw, err)
			}
			v := e.start("raw")
			v.waitReady()
			if raw, err := terminalIsRaw(e.slave); err != nil || !raw {
				t.Fatalf("the fake attach did not set raw mode: raw=%v err=%v", raw, err)
			}
			v.signal(sig)
			ws := v.wait(15 * time.Second)
			after, err := terminalState(e.slave)
			if err != nil {
				t.Fatal(err)
			}
			if after != before {
				t.Fatalf("the terminal was left raw after %v:\nbefore %+v\nafter  %+v", sig, before, after)
			}
			if !ws.Signaled() || ws.Signal() != sig {
				t.Fatalf("the helper ended with %v, want signal %v", ws, sig)
			}
		})
	}
}

func TestViewRestoresTerminalWhenLeaseExpires(t *testing.T) {
	e := newViewEnv(t)
	before, err := terminalState(e.slave)
	if err != nil {
		t.Fatal(err)
	}
	v := e.start("raw")
	v.waitReady()
	if err := write(e.path+".lease", heartbeat{Until: time.Now().Add(-time.Second), State: "working"}); err != nil {
		t.Fatal(err)
	}
	v.wait(15 * time.Second)
	after, err := terminalState(e.slave)
	if err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Fatalf("the terminal was left raw after the lease expired:\nbefore %+v\nafter  %+v", before, after)
	}
}

func TestViewRestoresTerminalWhenAttachCrashes(t *testing.T) {
	e := newViewEnv(t)
	before, err := terminalState(e.slave)
	if err != nil {
		t.Fatal(err)
	}
	v := e.start("crash")
	ws := v.wait(20 * time.Second)
	after, err := terminalState(e.slave)
	if err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Fatalf("the terminal was left raw after the attach crashed:\nbefore %+v\nafter  %+v", before, after)
	}
	if ws.Signaled() {
		t.Fatalf("the helper ended by signal %v", ws.Signal())
	}
	b, err := os.ReadFile(e.logFile)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) != 3 {
		t.Fatalf("the attach ran %d times, want 3: %v", len(lines), lines)
	}
	for i, line := range lines {
		if strings.Contains(line, "raw-at-start") {
			t.Fatalf("attach attempt %d began with a raw terminal: %s", i+1, line)
		}
	}
}

func TestViewKillsAttachThatIgnoresSIGTERM(t *testing.T) {
	e := newViewEnv(t)
	before, err := terminalState(e.slave)
	if err != nil {
		t.Fatal(err)
	}
	v := e.start("ignore-term")
	pid := v.waitReady()
	if raw, err := terminalIsRaw(e.slave); err != nil || !raw {
		t.Fatalf("the fake attach did not set raw mode: raw=%v err=%v", raw, err)
	}
	started := time.Now()
	v.signal(syscall.SIGTERM)
	ws := v.wait(15 * time.Second)
	elapsed := time.Since(started)
	after, err := terminalState(e.slave)
	if err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Errorf("the terminal was left raw after the attach was killed:\nbefore %+v\nafter  %+v", before, after)
	}
	if _, err := os.Stat(e.termFile); err != nil {
		t.Errorf("the attach did not get SIGTERM first: %v", err)
	}
	if elapsed < 2*time.Second {
		t.Errorf("the attach was ended after %v, before the 2s WaitDelay", elapsed)
	}
	if !ws.Signaled() || ws.Signal() != syscall.SIGTERM {
		t.Errorf("the helper ended with %v, want signal %v", ws, syscall.SIGTERM)
	}
	if err := syscall.Kill(pid, 0); err != syscall.ESRCH {
		t.Errorf("the attach that ignored SIGTERM is still alive: %v", err)
	}
}

func TestViewRestoresTerminalWhenTerminalIsGone(t *testing.T) {
	e := newViewEnv(t)
	v := e.start("raw")
	v.waitReady()
	_ = e.master.Close()
	v.signal(syscall.SIGHUP)
	ws := v.wait(10 * time.Second)
	if !ws.Signaled() || ws.Signal() != syscall.SIGHUP {
		t.Fatalf("the helper ended with %v, want signal %v", ws, syscall.SIGHUP)
	}
}

// A signal that was ignored when the view began, as under nohup, stays ignored.
func TestViewLeavesAnIgnoredSignalIgnored(t *testing.T) {
	e := newViewEnv(t)
	e.under = []string{"/bin/sh", "-c", `trap "" HUP; exec "$@"`, "sh"}
	v := e.start("raw")
	v.waitReady()
	v.signal(syscall.SIGHUP)
	seq := func() uint64 {
		var s helperState
		_ = read(e.path+".helper", &s)
		return s.Seq
	}
	// Two more reports: the view goes on after the signal.
	for from, deadline := seq(), time.Now().Add(30*time.Second); seq() < from+2; time.Sleep(20 * time.Millisecond) {
		select {
		case <-v.exited:
			t.Fatalf("the ignored signal ended the view: %v", v.waitErr)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("the view does not report")
		}
	}
	v.signal(syscall.SIGTERM)
	if ws := v.wait(15 * time.Second); !ws.Signaled() || ws.Signal() != syscall.SIGTERM {
		t.Fatalf("the helper ended with %v, want signal %v", ws, syscall.SIGTERM)
	}
}

// What a redacting stream holds back comes out before a signal ends the view.
func TestViewKeepsItsLastWordsOnASignal(t *testing.T) {
	t.Setenv("COREVIEW_LAST_WORDS", "last words super")
	e := newViewEnv(t)
	var out bytes.Buffer
	e.stdout = &out
	v := e.start("raw")
	v.waitReady()
	v.signal(syscall.SIGTERM)
	if ws := v.wait(15 * time.Second); !ws.Signaled() || ws.Signal() != syscall.SIGTERM {
		t.Errorf("the helper ended with %v, want signal %v", ws, syscall.SIGTERM)
	}
	if got := out.String(); got != "last words "+secrets.Marker {
		t.Errorf("output %q", got)
	}
}

// A reader that takes nothing holds up neither the terminal nor the exit.
func TestViewEndsOnASignalWithABlockedReader(t *testing.T) {
	t.Setenv("COREVIEW_LAST_WORDS", "x")
	e := newViewEnv(t)
	before, err := terminalState(e.slave)
	if err != nil {
		t.Fatal(err)
	}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	e.stdout = w
	v := e.start("flood")
	v.waitReady()
	time.Sleep(200 * time.Millisecond) // the pipe is full
	v.signal(syscall.SIGTERM)
	if ws := v.wait(4 * time.Second); !ws.Signaled() || ws.Signal() != syscall.SIGTERM {
		t.Errorf("the helper ended with %v, want signal %v", ws, syscall.SIGTERM)
	}
	if after, err := terminalState(e.slave); err != nil || after != before {
		t.Errorf("the terminal was left raw: %v", err)
	}
}

// Without a signal the view waits for a slow reader, with the terminal as it was.
func TestViewLosesNoOutputToASlowReader(t *testing.T) {
	t.Setenv("COREVIEW_LAST_WORDS", "super") // held back, so it doesn't block
	t.Setenv("COREVIEW_ATTACH_END", "100ms")
	e := newViewEnv(t)
	before, err := terminalState(e.slave)
	if err != nil {
		t.Fatal(err)
	}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	full := 0 // the pipe takes nothing more
	_ = w.SetWriteDeadline(time.Now().Add(200 * time.Millisecond))
	for err == nil {
		var n int
		n, err = w.Write(make([]byte, 1024))
		full += n
	}
	e.stdout = w
	v := e.start("print-exit")
	_ = w.Close()
	v.waitReady()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if after, err := terminalState(e.slave); err == nil && after == before {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the terminal is raw while the output drains")
		}
	}
	// Longer than the view waits for more output, of which one read doesn't get
	// all.
	time.Sleep(300 * time.Millisecond)
	got, err := io.ReadAll(r)
	if err != nil || len(got) != full+len("super")+(40<<10) {
		t.Errorf("read %d bytes after the %d, %v", len(got)-full, full, err)
	}
	if ws := v.wait(5 * time.Second); ws.ExitStatus() != 0 {
		t.Errorf("the helper ended with %v", ws)
	}
}

// firstBytes keeps the start of a stream that may have no end.
type firstBytes struct{ bytes.Buffer }

func (f *firstBytes) Write(p []byte) (int, error) {
	f.Buffer.Write(p[:min(len(p), max(0, 16-f.Len()))])
	return len(p), nil
}

// A child that the attach program left behind has its output for a while, but
// doesn't keep the view open.
func TestViewEndsWithoutALeftBehindChild(t *testing.T) {
	for name, script := range map[string]string{
		"silent":  "exec sleep 20",
		"slow":    "while sleep 0.02; do echo x || exit; done",
		"endless": "exec yes",
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("COREVIEW_LAST_WORDS", "x")
			t.Setenv("COREVIEW_ATTACH_END", "200ms")
			e := newViewEnv(t)
			var out firstBytes
			e.stdout = &out
			v := e.start("leave " + script)
			v.waitReady()
			if ws := v.wait(8 * time.Second); ws.ExitStatus() != 0 {
				t.Errorf("the helper ended with %v", ws)
			}
			if got := out.String(); !strings.HasPrefix(got, "xbye ") {
				t.Errorf("output %q", got)
			}
		})
	}
}

// A second signal does not wait for an attach program that goes on, and still
// puts the terminal back.
func TestViewSecondSignalKillsTheAttach(t *testing.T) {
	t.Setenv("COREVIEW_ATTACH_END", "1h")
	e := newViewEnv(t)
	before, err := terminalState(e.slave)
	if err != nil {
		t.Fatal(err)
	}
	v := e.start("ignore-term")
	pid := v.waitReady()
	v.signal(syscall.SIGTERM)
	waitForFile(t, e.termFile, 5*time.Second)
	v.signal(syscall.SIGTERM)
	ws := v.wait(15 * time.Second)
	if !ws.Signaled() || ws.Signal() != syscall.SIGTERM {
		t.Fatalf("the helper ended with %v, want signal %v", ws, syscall.SIGTERM)
	}
	if err := syscall.Kill(pid, 0); err != syscall.ESRCH {
		t.Errorf("the attach program is still alive: %v", err)
	}
	after, err := terminalState(e.slave)
	if err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Fatalf("the terminal was left raw after a second signal:\nbefore %+v\nafter  %+v", before, after)
	}
}
