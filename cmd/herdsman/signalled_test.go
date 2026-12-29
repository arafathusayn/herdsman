package main

import (
	"os"
	"os/exec"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

const (
	// testIgnoredInt marks a test process that keeps the ignored interrupt it was
	// started with.
	testIgnoredInt = "HERDSMAN_TEST_IGNORED_INT"
	// signalLimit is how long a test waits for a command that a signal must end.
	signalLimit = 30 * time.Second
)

// heedIgnoredSignals switches the signals that end a command on again in the
// tests' own process, and so in the commands it starts. Under nohup, or behind
// a script's &, they come ignored, and herdsman leaves such a signal ignored: a
// test that sent one would wait for nothing. The others stay as they are, so an
// interrupt still ends the tests.
func heedIgnoredSignals() {
	for _, sig := range []os.Signal{os.Interrupt, syscall.SIGTERM, syscall.SIGHUP} {
		if signal.Ignored(sig) {
			signal.Notify(make(chan os.Signal, 1), sig)
		}
	}
}

func TestSignalsThatCameIgnoredAreHeeded(t *testing.T) {
	const child = "HERDSMAN_TEST_HEEDS"
	if os.Getenv(child) == "" {
		cmd := exec.Command("/bin/sh", "-c", `trap "" INT TERM HUP; exec "$@"`, "sh", os.Args[0], "-test.run=^"+t.Name()+"$")
		cmd.Env = append(os.Environ(), child+"=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("%v\n%s", err, out)
		}
		return
	}
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP} {
		if signal.Ignored(sig) {
			t.Errorf("%v is ignored in the tests", sig)
		}
		cmd := exec.Command("/bin/sleep", "5")
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		_ = cmd.Process.Signal(sig)
		_ = cmd.Wait()
		if st := cmd.ProcessState.Sys().(syscall.WaitStatus); !st.Signaled() || st.Signal() != sig {
			t.Errorf("%v: a command of the tests ended with %v", sig, cmd.ProcessState)
		}
	}
}

// callUntil runs a command line as call does, sends this process sig once ready
// says so, and returns how the command ended.
func callUntil(t *testing.T, sig syscall.Signal, ready func() bool, args ...string) (out, errOut string, code int) {
	t.Helper()
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		out, errOut, code = call(t, args...)
	}()
	line, limit := strings.Join(args, " "), time.After(signalLimit)
	for !ready() {
		select {
		case <-ended:
			t.Fatalf("herdsman %s ended before the signal: %d %q %q", line, code, out, errOut)
		case <-limit:
			t.Fatalf("herdsman %s was not ready for the signal within %v", line, signalLimit)
		case <-time.After(5 * time.Millisecond):
		}
	}
	if err := syscall.Kill(os.Getpid(), sig); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ended:
	case <-time.After(signalLimit):
		t.Fatalf("herdsman %s still runs %v after the signal %v", line, signalLimit, sig)
	}
	return out, errOut, code
}

// waitSignalled is cmd.Wait for a command that a signal must end.
func waitSignalled(t *testing.T, cmd *exec.Cmd) error {
	t.Helper()
	ended := make(chan error, 1)
	go func() { ended <- cmd.Wait() }()
	select {
	case err := <-ended:
		return err
	case <-time.After(signalLimit):
		_ = cmd.Process.Kill()
		t.Fatalf("%q still runs %v after its signal", slices.Clone(cmd.Args), signalLimit)
		return nil
	}
}
