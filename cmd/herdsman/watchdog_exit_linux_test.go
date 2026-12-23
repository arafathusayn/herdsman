//go:build linux

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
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
)

const getTermios = syscall.TCGETS

func ioctl(t *testing.T, f *os.File, request uintptr, arg unsafe.Pointer) {
	t.Helper()
	raw, err := f.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var errno syscall.Errno
	if err := raw.Control(func(fd uintptr) {
		_, _, errno = syscall.Syscall(syscall.SYS_IOCTL, fd, request, uintptr(arg))
	}); err != nil {
		t.Fatal(err)
	}
	if errno != 0 {
		t.Fatalf("ioctl %#x: %v", request, errno)
	}
}

func openPTY(t *testing.T) (master, slave *os.File) {
	t.Helper()
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	var unlock, number int32
	ioctl(t, master, syscall.TIOCSPTLCK, unsafe.Pointer(&unlock))
	ioctl(t, master, syscall.TIOCGPTN, unsafe.Pointer(&number))
	slave, err = os.OpenFile(fmt.Sprintf("/dev/pts/%d", number), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = master.Close()
		_ = slave.Close()
	})
	return master, slave
}

func termiosOf(t *testing.T, f *os.File) syscall.Termios {
	t.Helper()
	var state syscall.Termios
	ioctl(t, f, getTermios, unsafe.Pointer(&state))
	return state
}

func TestWatchdogExitLaunchViewRestoresTerminal(t *testing.T) {
	coreFake := hctest.Start(t)
	sleeper := exec.Command("sleep", "600")
	if err := sleeper.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = sleeper.Process.Kill()
		_ = sleeper.Wait()
	})
	ev, err := core.Evidence(core.SystemProcs{}, sleeper.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	termAddr := coreFake.AddPID(map[string]string{"role": "fixture"}, uint32(sleeper.Process.Pid))
	srv := herdrtest.Start(t)
	var helperPID atomic.Int64
	srv.Handle("session.snapshot", func(map[string]any) (any, string) {
		return map[string]any{"type": "session_snapshot", "snapshot": map[string]any{
			"version": "0.9.5", "protocol": 22,
			"workspaces": []any{}, "tabs": []any{}, "layouts": []any{}, "agents": []any{},
			"panes": []any{map[string]any{"pane_id": "w9:pV", "terminal_id": termAddr, "workspace_id": "w1", "tab_id": "t1", "label": "view"}},
		}}, ""
	})
	srv.Handle("pane.process_info", func(map[string]any) (any, string) {
		pid := int(helperPID.Load())
		if pid <= 0 {
			return nil, "pane_not_found"
		}
		return map[string]any{"type": "pane_process_info", "process_info": map[string]any{
			"pane_id": "w9:pV", "tty": "/dev/pts/0",
			"foreground_processes": []any{map[string]any{"pid": pid}},
		}}, ""
	})
	srv.Handle("pane.report_metadata", func(map[string]any) (any, string) {
		return map[string]any{"type": "ok"}, ""
	})
	st, err := os.Stat(srv.Socket)
	if err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	desc := coreview.Entry{
		Execution: hruntime.Execution{
			ID: "exec-view-fixture", Backend: hruntime.BackendCore, EndpointID: coreFake.ID,
			TerminalAddress: termAddr, Evidence: ev, Agent: "claude", HarnessKind: "claude",
			Desired: hruntime.DesiredRunning, Observation: hruntime.Observation{Program: hruntime.ProgramWorking},
		},
		CoreSocket: coreFake.Socket, CoreBinary: self, Socket: srv.Socket,
		Session: st.ModTime().UTC().Format(time.RFC3339Nano), Label: "fixture-view",
		Terminal: termAddr, Pane: "w9:pV", Phase: "starting", Helper: "herdsman",
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "view.json")
	b, err := json.Marshal(desc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	lease, _ := json.Marshal(map[string]any{"until": time.Now().Add(time.Hour), "state": "working"})
	if err := os.WriteFile(path+".lease", lease, 0o600); err != nil {
		t.Fatal(err)
	}
	markerDir := t.TempDir()
	wdDir := t.TempDir()
	_ = os.Chmod(wdDir, 0o700)
	exitGate := filepath.Join(wdDir, "exitgate")
	gate := filepath.Join(wdDir, "gate")
	master, slave := openPTY(t)
	_ = master
	before := termiosOf(t, slave)
	cmd := exec.Command(self, "launch", "--view", path)
	cmd.Stdin, cmd.Stdout = slave, slave
	var stderr lockedBuffer
	cmd.Stderr = &stderr
	cmd.Env = subprocessEnv("HERDSMAN_TEST_MAIN=1", "HERDSMAN_TEST_WATCHDOG_FAST=1",
		testWatchdogGateEnv+"="+gate, "HERDSMAN_TEST_WATCHDOG_INTERVAL_MS=300", "HERDSMAN_TEST_FAKE_HC=1",
		"HERDSMAN_TEST_FAKE_HC_DIR="+markerDir, "HERDSMAN_WATCHDOG=exit",
		"HERDSMAN_WATCHDOG_DIR="+wdDir, "HERDSMAN_TEST_WATCHDOG_EXIT_GATE="+exitGate, "HOME="+t.TempDir(), "HERDR_SOCKET_PATH="+srv.Socket)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	helperPID.Store(int64(cmd.Process.Pid))
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
		}
	})
	waitFile(t, filepath.Join(markerDir, "raw"), 10*time.Second)
	openWatchdogGate(t, gate)
	at := waitAnyFlagTime(t, wdDir, 10*time.Second)
	waitFile(t, exitGate+".started", 10*time.Second)
	waiter := startWait(cmd)
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("signal during launch --view exit was too late: %v", err)
	}
	select {
	case err := <-waiter:
		t.Fatalf("signal ended launch --view during exit: %v", err)
	case <-time.After(150 * time.Millisecond):
	}
	if err := os.WriteFile(exitGate+".release", []byte("go\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, _ := waitCode(t, cmd, waiter, 12*time.Second)
	if code != 76 {
		t.Fatalf("exit %d, want 76; stderr %q", code, stderr.String())
	}
	elapsed := time.Since(at)
	if elapsed >= 6*time.Second {
		t.Fatalf("exit took %v after flag file, want under 6s; stderr %q", elapsed, stderr.String())
	}
	t.Logf("launch --view: exit after flag %v", elapsed)
	if _, err := os.Stat(filepath.Join(markerDir, "restored")); err != nil {
		t.Fatalf("fake hc did not restore the terminal: %v; stderr %q", err, stderr.String())
	}
	after := termiosOf(t, slave)
	if after != before {
		t.Fatalf("terminal state changed after launch --view exit 76: before %+v after %+v", before, after)
	}
	if flags, _ := filepath.Glob(filepath.Join(wdDir, "*.flag")); len(flags) == 0 {
		t.Fatal("launch --view flag file did not stay after exit 76")
	}
}
