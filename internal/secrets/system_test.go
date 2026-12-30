package secrets

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// loadEnv makes a process of this test binary read one item with the program that it names.
const loadEnv = "HERDSMAN_TEST_LOAD_WITH"

// shippedTool is what System runs outside the tests.
var shippedTool = tool

// TestMain takes the real tool away: a test that brings no stand-in gets an error.
func TestMain(m *testing.M) {
	SetTool("herdsman-test-no-keychain")
	if program := os.Getenv(loadEnv); program != "" {
		SetTool(program)
		_, err := System().Load("s", "a")
		fmt.Println(err)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// standIn is a shell script in the place of the system's tool.
func standIn(t *testing.T, script string) (program string) {
	t.Helper()
	program = filepath.Join(t.TempDir(), "stand-in")
	if err := os.WriteFile(program, []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(SetTool(program))
	return program
}

// macOS has its tool in one place, so no other program of that name in PATH is asked.
// secret-tool has no fixed place.
func TestTheSystemsToolAndItsLimit(t *testing.T) {
	want := map[string]string{"darwin": "/usr/bin/security", "linux": "secret-tool"}[runtime.GOOS]
	if shippedTool != want || ToolName != want {
		t.Errorf("System runs %q and names %q, want %q", shippedTool, ToolName, want)
	}
	if k := System().(systemKeychain); k.limit != 2*time.Minute || k.drain <= 0 || k.drain > 5*time.Second {
		t.Errorf("the limits are %+v", k)
	}
}

func TestATestWithoutAStandInAsksNobody(t *testing.T) {
	if got, err := System().Load("s", "a"); err == nil || errors.Is(err, os.ErrNotExist) {
		t.Fatalf("%q, %v", got, err)
	}
}

func TestSystemKeychain(t *testing.T) {
	standIn(t, "printf '%s\\n' \""+value+"\"\n")
	got, err := System().Load("s", "a")
	if err != nil || got != value {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestSystemKeychainNotFound(t *testing.T) {
	standIn(t, "exit "+notFoundExit+"\n")
	if _, err := System().Load("s", "a"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("err = %v", err)
	}
}

// A run ends in time, whatever the tool and its children do, and no error says what the tool
// wrote or what it was asked for.
func TestSystemKeychainFailures(t *testing.T) {
	const service, account = "private-service", "private-account"
	k := systemKeychain{limit: 2 * time.Second, drain: 100 * time.Millisecond}
	print := "echo " + value + "; echo " + value + " $* >&2\n"
	for name, c := range map[string]struct{ script, says string }{
		"it refuses":                      {print + "exit 7", "exited with code 7"},
		"it never ends":                   {print + "exec sleep 30", "within 2s"},
		"it never ends, nor its child":    {print + "sleep 30 &\nwait", "within 2s"},
		"its child holds the output":      {"printf hunter2; sleep 30 &\nexit 0", "did not end its answer"},
		"it refuses, and its child holds": {print + "sleep 30 &\nexit 7", "exited with code 7"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			program := filepath.Join(t.TempDir(), "stand-in")
			if err := os.WriteFile(program, []byte("#!/bin/sh\n"+c.script+"\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			began := time.Now()
			got, err := k.load(program, service, account)
			if took := time.Since(began); took > 15*time.Second {
				t.Errorf("it took %v", took)
			}
			if err == nil || got != "" || !strings.Contains(err.Error(), c.says) {
				t.Fatalf("%q, %v", got, err)
			}
			for _, private := range []string{value, "hunter2", service, account} {
				if strings.Contains(err.Error(), private) {
					t.Errorf("the error has %q: %v", private, err)
				}
			}
			if c.says == "within 2s" && !strings.Contains(err.Error(), "again") {
				t.Errorf("the error does not say what to do: %v", err)
			}
		})
	}
}

// A child that keeps only standard error has nothing of the answer.
func TestSystemKeychainDoesNotWaitForStandardError(t *testing.T) {
	standIn(t, "sleep 30 >/dev/null &\necho "+value+"\n")
	began := time.Now()
	if got, err := System().Load("s", "a"); err != nil || got != value || time.Since(began) > 15*time.Second {
		t.Fatalf("%q, %v after %v", got, err, time.Since(began))
	}
}

// Ctrl-C reaches every program of the terminal's group: herdsman and the tool both end.
func TestCtrlCEndsTheWaitAtOnce(t *testing.T) {
	if signal.Ignored(os.Interrupt) {
		t.Skip("the caller of this test ignores Ctrl-C")
	}
	mark := filepath.Join(t.TempDir(), "pid")
	program := standIn(t, "echo $$ > '"+mark+".new' && mv '"+mark+".new' '"+mark+"'\nexec sleep 30\n")
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), loadEnv+"="+program)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) })
	wait := func(what string, done func() bool) {
		t.Helper()
		for end := time.Now().Add(15 * time.Second); !done(); time.Sleep(10 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatal(what)
			}
		}
	}
	var pid int
	wait("the tool never ran", func() bool {
		text, err := os.ReadFile(mark)
		if err == nil {
			pid, err = strconv.Atoi(strings.TrimSpace(string(text)))
		}
		return err == nil
	})
	if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	_ = cmd.Wait()
	if st := cmd.ProcessState.Sys().(syscall.WaitStatus); !st.Signaled() || st.Signal() != syscall.SIGINT || time.Since(began) > 10*time.Second {
		t.Errorf("it ended with %v after %v", cmd.ProcessState, time.Since(began))
	}
	wait("the tool still runs", func() bool { return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) })
}
