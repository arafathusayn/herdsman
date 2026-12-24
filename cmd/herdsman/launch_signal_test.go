package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/coreview"
	"github.com/arafathusayn/herdsman/internal/hc/hctest"
	"github.com/arafathusayn/herdsman/internal/herdr/herdrpin"
	"github.com/arafathusayn/herdsman/internal/herdr/herdrtest"
	"github.com/arafathusayn/herdsman/internal/inbox"
	"github.com/arafathusayn/herdsman/internal/runtime"
	"github.com/arafathusayn/herdsman/internal/runtime/core"
)

// testAttach names the folder of a stand-in for `hc attach`: this binary, as
// the core binary of a view.
const testAttach = "HERDSMAN_TEST_ATTACH"

// fakeAttach holds the terminal in raw mode while dir/raw exists, and puts it
// back when it is asked to end. With dir/stubborn it notes the request in
// dir/asked and goes on.
func fakeAttach(dir string) {
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	raw := filepath.Join(dir, "raw")
	_ = os.WriteFile(raw+".new", []byte(strconv.Itoa(os.Getpid())), 0o600)
	_ = os.Rename(raw+".new", raw)
	<-sigs
	if inbox.Exists(filepath.Join(dir, "stubborn")) {
		_ = os.WriteFile(filepath.Join(dir, "asked"), nil, 0o600)
		time.Sleep(time.Minute)
	}
	time.Sleep(100 * time.Millisecond)
	_ = os.Remove(raw)
	os.Exit(0)
}

// view is a running `herdsman launch --view` whose attach helper holds the
// terminal.
type view struct {
	cmd    *exec.Cmd
	dir    string
	helper int
	stderr bytes.Buffer
}

func startView(t *testing.T, stubborn bool) *view {
	t.Helper()
	dir := t.TempDir()
	if stubborn {
		if err := os.WriteFile(filepath.Join(dir, "stubborn"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	fake := hctest.Start(t)
	addr := fake.Add(nil)
	fake.Mutate(addr, func(r map[string]any) { r["pid"] = uint32(os.Getpid()) })
	ev, err := core.Evidence(core.SystemProcs{}, os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	var pid atomic.Int64
	srv := herdrtest.Start(t)
	srv.Handle("session.snapshot", func(map[string]any) (any, string) {
		return map[string]any{"type": "session_snapshot", "snapshot": map[string]any{"version": herdrpin.Version(), "protocol": herdrpin.Protocol(),
			"workspaces": []any{}, "tabs": []any{}, "layouts": []any{}, "agents": []any{},
			"panes": []any{map[string]any{"pane_id": "view-pane", "terminal_id": "view-terminal"}}}}, ""
	})
	srv.Handle("pane.process_info", func(map[string]any) (any, string) {
		return map[string]any{"type": "pane_process_info", "process_info": map[string]any{"foreground_processes": []any{map[string]any{"pid": pid.Load()}}}}, ""
	})
	srv.Handle("pane.report_metadata", func(map[string]any) (any, string) { return map[string]any{"type": "ok"}, "" })
	st, err := os.Stat(srv.Socket)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "view.json")
	for p, v := range map[string]any{
		path: coreview.Entry{Execution: runtime.Execution{ID: runtime.NewExecutionID(), Agent: "viewed", EndpointID: fake.ID, TerminalAddress: addr, Evidence: ev},
			CoreSocket: fake.Socket, CoreBinary: self, Socket: srv.Socket, Session: st.ModTime().UTC().Format(time.RFC3339Nano), Terminal: "view-terminal"},
		path + ".lease": map[string]any{"until": time.Now().Add(time.Hour), "state": "working"},
	} {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	w := &view{cmd: exec.Command(self, "launch", "--view", path), dir: dir}
	w.cmd.Env = append(os.Environ(), "HERDSMAN_TEST_MAIN=1", testAttach+"="+dir)
	w.cmd.Stderr = &w.stderr
	// A helper that outlives its view must not hold Wait.
	w.cmd.WaitDelay = time.Second
	if err := w.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid.Store(int64(w.cmd.Process.Pid))
	t.Cleanup(func() {
		_ = w.cmd.Process.Kill()
		if w.alive() {
			_ = syscall.Kill(w.helper, syscall.SIGKILL)
		}
	})
	w.until(t, "raw")
	b, err := os.ReadFile(filepath.Join(dir, "raw"))
	if err != nil {
		t.Fatal(err)
	}
	if w.helper, err = strconv.Atoi(string(b)); err != nil {
		t.Fatal(err)
	}
	return w
}

func (w *view) alive() bool { return w.helper > 1 && syscall.Kill(w.helper, 0) == nil }

func (w *view) until(t *testing.T, name string) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); !inbox.Exists(filepath.Join(w.dir, name)); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the attach helper never wrote %s", name)
		}
	}
}

// endedBy checks that the view ended as an unhandled sig ends it, silently.
func (w *view) endedBy(t *testing.T, sig syscall.Signal) {
	t.Helper()
	_ = w.cmd.Wait()
	st, ok := w.cmd.ProcessState.Sys().(syscall.WaitStatus)
	if !ok || !st.Signaled() || st.Signal() != sig {
		t.Errorf("the view ended with %v, want %v", w.cmd.ProcessState, sig)
	}
	if w.stderr.Len() > 0 {
		t.Errorf("an interrupted view printed %q", w.stderr.String())
	}
}

// A signal to a view lets the attach helper put the terminal back before the
// view ends, and still ends the view as that signal does.
func TestViewSignalRestoresTheTerminal(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP} {
		t.Run(sig.String(), func(t *testing.T) {
			w := startView(t, false)
			_ = w.cmd.Process.Signal(sig)
			w.endedBy(t, sig)
			if inbox.Exists(filepath.Join(w.dir, "raw")) {
				t.Error("the terminal is left in raw mode")
			}
		})
	}
}

// A helper that does not end is not waited for without a limit, and a second
// signal does not wait for it at all.
func TestViewSignalDoesNotWaitForAStuckHelper(t *testing.T) {
	t.Run("one signal", func(t *testing.T) {
		w := startView(t, true)
		_ = w.cmd.Process.Signal(syscall.SIGTERM)
		w.endedBy(t, syscall.SIGTERM)
		if w.alive() {
			t.Error("the stuck helper is left running")
		}
	})
	t.Run("two signals", func(t *testing.T) {
		w := startView(t, true)
		_ = w.cmd.Process.Signal(syscall.SIGTERM)
		w.until(t, "asked")
		_ = w.cmd.Process.Signal(syscall.SIGINT)
		w.endedBy(t, syscall.SIGINT)
		if !w.alive() {
			t.Error("the second signal waited until the helper was killed")
		}
	})
}
