package daemon

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDaemonWatchdogInvalidEnvAndHelp(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	ph := filepath.Join(t.TempDir(), "ph")
	env := map[string]string{"HERDSMAN_WATCHDOG": "bogus", "HERDSMAN_PRIVATE_HOME": ph, "HOME": home}
	getenv := func(k string) string { return env[k] }
	called := false
	watch := func(context.Context, string, io.Writer) func() {
		called = true
		return nil
	}
	var out, errOut bytes.Buffer
	a := &AdminEnv{Getenv: getenv, Stdout: &out, Stderr: &errOut, Version: testVersion, Watchdog: watch}
	code := RunDaemon(a, []string{"--json", "run", "--help"})
	if code != 0 || !strings.Contains(out.String(), "usage: herdsman daemon") || errOut.Len() != 0 {
		t.Fatalf("help: code=%d out=%q err=%q", code, out.String(), errOut.String())
	}
	if called {
		t.Fatal("--help called the watchdog hook")
	}
	out.Reset()
	errOut.Reset()
	code = RunDaemon(a, []string{"--json", "run"})
	if code != 2 || !strings.Contains(errOut.String(), "HERDSMAN_WATCHDOG") {
		t.Fatalf("run invalid env: code=%d err=%q", code, errOut.String())
	}
	if called {
		t.Fatal("invalid env called the watchdog hook")
	}
	if _, err := os.Lstat(ph); !os.IsNotExist(err) {
		t.Fatalf("invalid env created private home: %v", err)
	}
	errOut.Reset()
	a2 := &AdminEnv{Getenv: getenv, Stdout: io.Discard, Stderr: &errOut, Version: testVersion, Watchdog: watch}
	if code := a2.run(ph, home); code != 2 || !strings.Contains(errOut.String(), "HERDSMAN_WATCHDOG") {
		t.Fatalf("AdminEnv.run invalid env: code=%d err=%q", code, errOut.String())
	}
	if _, err := os.Lstat(ph); !os.IsNotExist(err) {
		t.Fatalf("AdminEnv.run invalid env created private home: %v", err)
	}
}

func TestDaemonWatchdogHookPrivateHomeDir(t *testing.T) {
	dir := shortDir(t)
	ph, home := filepath.Join(dir, "p"), filepath.Join(dir, "h")
	if err := os.Mkdir(ph, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("HERDR_SOCKET_PATH", filepath.Join(dir, "no-herdr.sock"))
	sig := make(chan os.Signal, 1)
	type hookCall struct {
		stateDir string
		stderr   io.Writer
	}
	got := make(chan hookCall, 1)
	stopped := make(chan struct{}, 1)
	a := &AdminEnv{
		Getenv: func(string) string { return "" }, Stdout: io.Discard, Stderr: io.Discard,
		Version: testVersion, Signals: sig,
		Watchdog: func(_ context.Context, stateDir string, stderr io.Writer) func() {
			got <- hookCall{stateDir, stderr}
			return func() { stopped <- struct{}{} }
		},
	}
	done := make(chan int, 1)
	go func() { done <- a.run(ph, home) }()
	var call hookCall
	select {
	case call = <-got:
	case <-time.After(10 * time.Second):
		t.Fatal("daemon Serve never called the watchdog hook")
	}
	if want := filepath.Join(ph, "watchdog"); call.stateDir != want {
		t.Fatalf("hook stateDir = %q, want %q", call.stateDir, want)
	}
	if _, ok := call.stderr.(*boundedLog); !ok {
		t.Fatalf("hook stderr = %T, want the daemon bounded log", call.stderr)
	}
	if !exists(SocketPath(ph)) {
		deadline := time.Now().Add(10 * time.Second)
		for !exists(SocketPath(ph)) && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
	}
	if !exists(SocketPath(ph)) {
		t.Fatal("daemon did not listen")
	}
	sig <- os.Interrupt
	if code := <-done; code != 0 {
		t.Fatalf("daemon exit %d", code)
	}
	select {
	case <-stopped:
	case <-time.After(10 * time.Second):
		t.Fatal("watchdog hook stop was not called")
	}
}
