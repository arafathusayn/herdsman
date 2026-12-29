package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/arafathusayn/herdsman/internal/coreview"
	"github.com/arafathusayn/herdsman/internal/hc/hctest"
	"github.com/arafathusayn/herdsman/internal/herdr/herdrtest"
	hruntime "github.com/arafathusayn/herdsman/internal/runtime"
	"github.com/arafathusayn/herdsman/internal/runtime/core"
	"github.com/arafathusayn/herdsman/internal/tui"
	"github.com/arafathusayn/herdsman/internal/watchdog"
)

// testViewDir makes this binary the attach program of launch --view: it writes
// its process number there and changes the terminal until it is interrupted.
// With testViewStuck it does not heed the interrupt.
const (
	testViewDir   = "HERDSMAN_TEST_VIEW_DIR"
	testViewStuck = "HERDSMAN_TEST_VIEW_STUCK"
)

func fakeAttach() int {
	restore, err := tui.NewTerminal(os.Stdin).MakeRaw()
	if err != nil {
		fmt.Fprintln(os.Stderr, "fake attach:", err)
		return 1
	}
	sigs := make(chan os.Signal, 4)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	dir := os.Getenv(testViewDir)
	_ = os.WriteFile(filepath.Join(dir, "pid.tmp"), []byte(strconv.Itoa(os.Getpid())), 0o600)
	_ = os.Rename(filepath.Join(dir, "pid.tmp"), filepath.Join(dir, "pid"))
	for range sigs {
		_ = os.WriteFile(filepath.Join(dir, "interrupted"), nil, 0o600)
		if os.Getenv(testViewStuck) == "" {
			_ = restore()
			return 0
		}
	}
	return 0
}

func terminalOf(t *testing.T, f *os.File) syscall.Termios {
	t.Helper()
	var state syscall.Termios
	ioctl(t, f, getTermios, unsafe.Pointer(&state))
	return state
}

// viewRig is launch --view on a terminal of its own.
type viewRig struct {
	*watchedProc
	dir    string
	tty    *os.File
	before syscall.Termios
}

func newViewRig(t *testing.T, mode string, env ...string) *viewRig {
	t.Helper()
	hc := hctest.Start(t)
	program := exec.Command("sleep", "600")
	if err := program.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = program.Process.Kill(); _ = program.Wait() })
	evidence, err := core.Evidence(core.SystemProcs{}, program.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	address := hc.AddPID(map[string]string{"role": "fixture"}, uint32(program.Process.Pid))
	srv := herdrtest.Start(t)
	var helper atomic.Int64
	srv.Handle("session.snapshot", func(map[string]any) (any, string) {
		return map[string]any{"type": "session_snapshot", "snapshot": map[string]any{
			"version": "0.9.5", "protocol": 22, "workspaces": []any{}, "tabs": []any{}, "layouts": []any{}, "agents": []any{},
			"panes": []any{map[string]any{"pane_id": "w9:pV", "terminal_id": address, "workspace_id": "w1", "tab_id": "t1", "label": "view"}},
		}}, ""
	})
	srv.Handle("pane.process_info", func(map[string]any) (any, string) {
		for helper.Load() == 0 {
			time.Sleep(time.Millisecond)
		}
		return map[string]any{"type": "pane_process_info", "process_info": map[string]any{
			"pane_id": "w9:pV", "tty": "/dev/pts/0", "foreground_processes": []any{map[string]any{"pid": int(helper.Load())}},
		}}, ""
	})
	srv.Handle("pane.report_metadata", func(map[string]any) (any, string) { return map[string]any{"type": "ok"}, "" })
	st, err := os.Stat(srv.Socket)
	if err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "view.json")
	for name, v := range map[string]any{
		path: coreview.Entry{
			Execution: hruntime.Execution{ID: "exec-view", Backend: hruntime.BackendCore, EndpointID: hc.ID, TerminalAddress: address, Evidence: evidence,
				Agent: "claude", HarnessKind: "claude", Desired: hruntime.DesiredRunning, Observation: hruntime.Observation{Program: hruntime.ProgramWorking}},
			CoreSocket: hc.Socket, CoreBinary: self, Socket: srv.Socket, Session: st.ModTime().UTC().Format(time.RFC3339Nano), Label: "view",
			Terminal: address, Pane: "w9:pV", Phase: "starting", Helper: "herdsman",
		},
		path + ".lease": map[string]any{"until": time.Now().Add(time.Hour), "state": "working"},
	} {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, name, string(b))
	}
	master, tty := openPTY(t)
	t.Cleanup(func() { _ = master.Close(); _ = tty.Close() })
	p := newWatched(t, mode, []string{"launch", "--view", path}, append([]string{"HERDR_SOCKET_PATH=" + srv.Socket, testViewDir + "=" + dir}, env...)...)
	p.cmd.Stdin, p.cmd.Stdout = tty, tty
	rig := &viewRig{watchedProc: p, dir: dir, tty: tty, before: terminalOf(t, tty)}
	p.start()
	helper.Store(int64(p.cmd.Process.Pid))
	p.untilFile(filepath.Join(dir, "pid"))
	if terminalOf(t, tty) == rig.before {
		t.Fatal("the attach program did not change the terminal")
	}
	return rig
}

// closed checks that the attach program is gone and the terminal is as before.
func (r *viewRig) closed() {
	r.t.Helper()
	b, err := os.ReadFile(filepath.Join(r.dir, "pid"))
	if err != nil {
		r.t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		r.t.Fatal(err)
	}
	if err := syscall.Kill(pid, 0); err == nil {
		r.t.Error("the attach program still runs")
	}
	if after := terminalOf(r.t, r.tty); after != r.before {
		r.t.Errorf("the terminal is not as before: %+v, was %+v", after, r.before)
	}
}

func TestWatchdogEndsTheView(t *testing.T) {
	r := newViewRig(t, "exit")
	r.breach()
	r.ends(watchdog.ExitWatchdog, wellBeforeTheLimit)
	r.closed()
	if got := r.flags(); !strings.Contains(got, "watchdog launch --view RSS ") {
		t.Fatalf("flags = %q", got)
	}
}

func TestSignalsWhileTheWatchdogEndsTheView(t *testing.T) {
	t.Run("one", func(t *testing.T) {
		gate := newStopGate(t)
		r := newViewRig(t, "exit", gate.env())
		r.breach()
		r.untilFile(gate.started())
		r.signal(syscall.SIGTERM)
		r.stays(200 * time.Millisecond)
		r.touch(gate.release())
		r.ends(watchdog.ExitWatchdog, wellBeforeTheLimit)
		r.closed()
	})
	t.Run("two", func(t *testing.T) {
		r := newViewRig(t, "exit", testViewStuck+"=1")
		r.breach()
		r.untilFile(filepath.Join(r.dir, "interrupted"))
		r.signal(syscall.SIGTERM)
		r.stays(100 * time.Millisecond)
		r.signal(syscall.SIGTERM)
		r.ends(128+int(syscall.SIGTERM), 3*time.Second)
		r.closed()
	})
}

// With warn a signal ends the view as it always did, and takes the flag away.
func TestViewSignalWithWarn(t *testing.T) {
	r := newViewRig(t, "warn")
	r.breach()
	r.until("flag", func() bool { return r.flags() != "" })
	r.signal(syscall.SIGTERM)
	r.ends(-1, 10*time.Second)
	if ws := r.cmd.ProcessState.Sys().(syscall.WaitStatus); !ws.Signaled() || ws.Signal() != syscall.SIGTERM {
		t.Fatalf("it ended with %v", r.cmd.ProcessState)
	}
	r.closed()
	if got := r.flags(); got != "" {
		t.Fatalf("flags = %q", got)
	}
}
