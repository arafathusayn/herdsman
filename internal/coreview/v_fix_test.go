package coreview

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/hc/hctest"
	"github.com/arafathusayn/herdsman/internal/herdr/herdrtest"
	hruntime "github.com/arafathusayn/herdsman/internal/runtime"
	"github.com/arafathusayn/herdsman/internal/runtime/core"
)

func TestV1InterruptAttachNilProcess(t *testing.T) {
	if err := interruptAttach(&exec.Cmd{}, nil); err != nil {
		t.Fatalf("interruptAttach nil process = %v", err)
	}
}

func TestV1InterruptAttachKillsIgnoringHelper(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "ready")
	cmd := exec.Command("sh", "-c", "trap '' INT; touch "+marker+"; sleep 6")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() { ended <- cmd.Wait() }()
	deadline := time.Now().Add(3 * time.Second)
	for {
		if _, err := os.Stat(marker); err == nil {
			break
		}
		if time.Now().After(deadline) {
			_ = cmd.Process.Kill()
			<-ended
			t.Fatal("helper did not install its signal trap")
		}
		time.Sleep(5 * time.Millisecond)
	}
	start := time.Now()
	err := interruptAttach(cmd, ended)
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("interruptAttach returned nil after killing the helper")
	}
	if elapsed < 1500*time.Millisecond || elapsed > 4*time.Second {
		t.Fatalf("interruptAttach returned after %v, want kill after its 2s limit", elapsed)
	}
}

func TestV1CheckFailureDuringAttachInterruptsHelper(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	coreFake := hctest.Start(t)
	sleeper := exec.Command("sleep", "600")
	if err := sleeper.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sleeper.Process.Kill(); _ = sleeper.Wait() })
	ev, err := core.Evidence(core.SystemProcs{}, sleeper.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	termAddr := coreFake.AddPID(map[string]string{"role": "fixture"}, uint32(sleeper.Process.Pid))
	srv := herdrtest.Start(t)
	srv.Handle("session.snapshot", func(map[string]any) (any, string) {
		return map[string]any{"type": "session_snapshot", "snapshot": map[string]any{
			"version": "0.9.5", "protocol": 22,
			"workspaces": []any{}, "tabs": []any{}, "layouts": []any{}, "agents": []any{},
			"panes": []any{map[string]any{"pane_id": "w9:pV", "terminal_id": termAddr, "workspace_id": "w1", "tab_id": "t1", "label": "view"}},
		}}, ""
	})
	srv.Handle("pane.process_info", func(map[string]any) (any, string) {
		return map[string]any{"type": "pane_process_info", "process_info": map[string]any{
			"pane_id": "w9:pV", "tty": "/dev/pts/0",
			"foreground_processes": []any{map[string]any{"pid": os.Getpid()}},
		}}, ""
	})
	srv.Handle("pane.report_metadata", func(map[string]any) (any, string) { return map[string]any{"type": "ok"}, "" })
	st, err := os.Stat(srv.Socket)
	if err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(t.TempDir(), "attach")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nexec sleep 600\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "view.json")
	desc := Entry{
		Execution: hruntime.Execution{
			ID: "exec-view-v1", Backend: hruntime.BackendCore, EndpointID: coreFake.ID,
			TerminalAddress: termAddr, Evidence: ev, Agent: "claude", HarnessKind: "claude",
			Desired: hruntime.DesiredRunning, Observation: hruntime.Observation{Program: hruntime.ProgramWorking},
		},
		CoreSocket: coreFake.Socket, CoreBinary: script, Socket: srv.Socket,
		Session: st.ModTime().UTC().Format(time.RFC3339Nano), Label: "fixture-view",
		Terminal: termAddr, Pane: "w9:pV", Phase: "starting", Helper: "herdsman",
	}
	b, err := json.Marshal(desc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	lease, _ := json.Marshal(map[string]any{"until": time.Now().Add(400 * time.Millisecond), "state": "working"})
	if err := os.WriteFile(path+".lease", lease, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	err = Run(ctx, path, strings.NewReader(""), io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "lease expired") {
		t.Fatalf("Run error = %v, want lease expired after interrupting attach", err)
	}
}
