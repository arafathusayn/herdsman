package daemon

import (
	"bytes"
	"fmt"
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
	var out, errOut bytes.Buffer
	a := &AdminEnv{Getenv: func(k string) string { return env[k] }, Stdout: &out, Stderr: &errOut, Version: testVersion,
		Watch: func(string, io.Writer, func()) (Watch, int) {
			t.Error("the watchdog was started")
			return nil, 0
		}}
	if code := RunDaemon(a, []string{"--json", "run", "--help"}); code != 0 || !strings.Contains(out.String(), "usage: herdsman daemon") || errOut.Len() != 0 {
		t.Fatalf("help: code=%d out=%q err=%q", code, out.String(), errOut.String())
	}
	if code := RunDaemon(a, []string{"--json", "run"}); code != 2 || !strings.Contains(errOut.String(), "HERDSMAN_WATCHDOG") {
		t.Fatalf("run: code=%d err=%q", code, errOut.String())
	}
	if _, err := os.Lstat(ph); !os.IsNotExist(err) {
		t.Fatalf("a bad setting made the private home: %v", err)
	}
}

// orderWatch writes to the log for as long as it may, as a watchdog does.
type orderWatch struct {
	ph       string
	log      io.Writer
	atFinish chan string
}

func (w orderWatch) Settle() { fmt.Fprintln(w.log, "the last line of the watchdog") }

func (w orderWatch) Finish() {
	state := "socket=" + fmt.Sprint(exists(SocketPath(w.ph)))
	if w.log.(*boundedLog).f == nil {
		state += " log=closed"
	}
	w.atFinish <- state
}

// The exit of the watchdog comes last: its lines are in the log, and the
// socket and the log are closed.
func TestDaemonWatchdogFinishesLast(t *testing.T) {
	dir := shortDir(t)
	ph, home := filepath.Join(dir, "p"), filepath.Join(dir, "h")
	for _, d := range []string{ph, home} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	t.Setenv("HERDR_SOCKET_PATH", filepath.Join(dir, "no-herdr.sock"))
	w := orderWatch{ph: ph, atFinish: make(chan string, 1)}
	stops := make(chan func(), 1)
	a := &AdminEnv{
		Getenv: func(string) string { return "" }, Stdout: io.Discard, Stderr: io.Discard,
		Version: testVersion, Signals: make(chan os.Signal),
		Watch: func(privateHome string, stderr io.Writer, stop func()) (Watch, int) {
			if privateHome != ph {
				t.Errorf("private home = %q, want %q", privateHome, ph)
			}
			w.log = stderr
			stops <- stop
			return w, 0
		},
	}
	done := make(chan int, 1)
	go func() { done <- a.run(ph, home) }()
	var stop func()
	select {
	case stop = <-stops:
	case code := <-done:
		t.Fatalf("the daemon ended with %d", code)
	}
	for deadline := time.Now().Add(10 * time.Second); !exists(SocketPath(ph)); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the daemon does not listen")
		}
	}
	stop()
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("the daemon ended with %d", code)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the daemon did not end when the watchdog asked")
	}
	if got := <-w.atFinish; got != "socket=false log=closed" {
		t.Fatalf("at the end: %s", got)
	}
	log, _ := os.ReadFile(filepath.Join(ph, "daemon", "daemon.log"))
	if !strings.Contains(string(log), "the last line of the watchdog") {
		t.Fatalf("the watchdog's last line is not in the log: %q", log)
	}
}
