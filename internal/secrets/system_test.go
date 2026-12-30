package secrets

import (
	"bytes"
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

// This test binary is each program that a test here starts, under a name that begins with
// this. A name is no variable that a caller could hand on, and needs no PATH.
const standInName = "stand-in-"

// shippedTool is what System runs outside the tests.
var shippedTool = tool

// TestMain takes the real tool away: a test that brings no stand-in gets an error.
func TestMain(m *testing.M) {
	SetTool("herdsman-test-no-keychain")
	if mode, ok := strings.CutPrefix(filepath.Base(os.Args[0]), standInName); ok {
		os.Exit(standIn(mode))
	}
	os.Exit(m.Run())
}

// Files beside a stand-in. Whoever has the lock open still runs, and the kernel frees it
// when the last of them ends, also when nobody collects the process.
const (
	lockFile = "lock"
	pidFile  = "pid" // who has to be ended, once it has the lock
)

const longSleep = time.Minute

// standIn behaves as the system's tool, or as another program of a test.
func standIn(mode string) int {
	dir := filepath.Dir(os.Args[0])
	must := func(err error) {
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(99)
		}
	}
	lock := func() *os.File {
		f, err := os.OpenFile(filepath.Join(dir, lockFile), os.O_RDWR|os.O_CREATE, 0o600)
		must(err)
		must(syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB))
		return f
	}
	say := func(pid int) {
		file := filepath.Join(dir, pidFile)
		must(os.WriteFile(file+".new", []byte(strconv.Itoa(pid)), 0o600))
		must(os.Rename(file+".new", file))
	}
	// child stays behind and has one of the outputs open.
	child := func(stdout, stderr *os.File) {
		c := exec.Command(os.Args[0])
		c.Args = []string{filepath.Join(dir, standInName+"child")}
		c.Stdout, c.Stderr, c.ExtraFiles = stdout, stderr, []*os.File{lock()}
		must(c.Start())
		say(c.Process.Pid)
	}
	private := func() {
		fmt.Println(value)
		fmt.Fprintln(os.Stderr, value, os.Args[1:])
	}
	switch mode {
	case "load": // herdsman itself, with the tool that it is told
		SetTool(os.Args[1])
		_, err := System().Load("s", "a")
		fmt.Println(err)
	case "child":
		time.Sleep(longSleep)
	case "answers":
		fmt.Println(value)
	case "missing":
		code, err := strconv.Atoi(notFoundExit)
		must(err)
		return code
	case "refuses":
		private()
		return 7
	case "hangs":
		private()
		held := lock()
		say(os.Getpid())
		time.Sleep(longSleep)
		runtime.KeepAlive(held)
	case "hangs-with-a-child":
		private()
		child(os.Stdout, nil)
		time.Sleep(longSleep)
	case "leaves-a-child":
		fmt.Print("hunter2")
		child(os.Stdout, nil)
	case "refuses-and-leaves-a-child":
		private()
		child(os.Stdout, nil)
		return 7
	case "leaves-a-child-with-errors":
		fmt.Println(value)
		child(nil, os.Stderr)
	case "is-killed":
		private()
		must(syscall.Kill(os.Getpid(), syscall.SIGKILL))
		time.Sleep(longSleep)
	case "fills": // to the last byte that is allowed
		fmt.Println(strings.Repeat("x", longest-1))
	case "floods":
		signal.Ignore(syscall.SIGPIPE)
		_, _ = os.Stdout.Write(bytes.Repeat([]byte("hunter2"), longest/7+1))
		time.Sleep(longSleep)
	default:
		return 98
	}
	return 0
}

// program is a stand-in with this behaviour. What it leaves behind ends with the test.
func program(t *testing.T, mode string) string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), standInName+mode)
	if err := os.Symlink(self, path); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if pid := running(t, path); pid != 0 {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
		eventually(t, "a stand-in outlives its test", func() bool { return running(t, path) == 0 })
	})
	return path
}

// running is the process that a stand-in named, as long as it runs.
func running(t *testing.T, path string) (pid int) {
	t.Helper()
	dir := filepath.Dir(path)
	text, err := os.ReadFile(filepath.Join(dir, pidFile))
	if errors.Is(err, os.ErrNotExist) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(filepath.Join(dir, lockFile))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil {
		return 0
	}
	if pid, err = strconv.Atoi(string(text)); err != nil {
		t.Fatal(err)
	}
	return pid
}

func eventually(t *testing.T, otherwise string, done func() bool) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); !done(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal(otherwise)
		}
	}
}

// use puts a stand-in in the place of the system's tool.
func use(t *testing.T, mode string) {
	t.Helper()
	t.Cleanup(SetTool(program(t, mode)))
}

// macOS has its tool in one place, so no other program of that name in PATH is asked.
// secret-tool has no fixed place.
func TestTheSystemsToolAndItsLimit(t *testing.T) {
	want := map[string]string{"darwin": "/usr/bin/security", "linux": "secret-tool"}[runtime.GOOS]
	if shippedTool != want || ToolName != want {
		t.Errorf("System runs %q and names %q, want %q", shippedTool, ToolName, want)
	}
	if k := System().(systemKeychain); k != (systemKeychain{limit: 2 * time.Minute, drain: time.Second}) {
		t.Errorf("the limits are %+v", k)
	}
}

func TestATestWithoutAStandInAsksNobody(t *testing.T) {
	if got, err := System().Load("s", "a"); err == nil || errors.Is(err, os.ErrNotExist) {
		t.Fatalf("%q, %v", got, err)
	}
}

func TestSystemKeychain(t *testing.T) {
	use(t, "answers")
	if got, err := System().Load("s", "a"); err != nil || got != value {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestSystemKeychainNotFound(t *testing.T) {
	use(t, "missing")
	if _, err := System().Load("s", "a"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("err = %v", err)
	}
}

// A run ends in time, whatever the tool and its children do, and no error says what the tool
// wrote or what it was asked for.
func TestSystemKeychainFailures(t *testing.T) {
	const service, account = "private-service", "private-account"
	hangs := systemKeychain{limit: 2 * time.Second, drain: 100 * time.Millisecond}
	ends := systemKeychain{limit: 40 * time.Second, drain: 100 * time.Millisecond} // longer than the test allows
	for mode, c := range map[string]struct {
		k    systemKeychain
		says string
	}{
		"refuses":                    {ends, "exited with code 7"},
		"hangs":                      {hangs, "within 2s"},
		"hangs-with-a-child":         {hangs, "within 2s"},
		"leaves-a-child":             {ends, "did not end its answer"},
		"refuses-and-leaves-a-child": {ends, "exited with code 7"},
		"is-killed":                  {ends, "was ended by a signal"},
		"floods":                     {ends, "wrote more than 1048576 bytes"},
	} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			tool := program(t, mode)
			began := time.Now()
			got, err := c.k.load(tool, service, account)
			if took := time.Since(began); took > 20*time.Second {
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
			if c.k == hangs && !strings.Contains(err.Error(), "again") {
				t.Errorf("the error does not say what to do: %v", err)
			}
		})
	}
}

func TestSystemKeychainTakesAnAnswerUpToTheLimit(t *testing.T) {
	use(t, "fills")
	if got, err := System().Load("s", "a"); err != nil || len(got) != longest-1 {
		t.Fatalf("%d bytes, %v", len(got), err)
	}
}

// A child that keeps only standard error has nothing of the answer.
func TestSystemKeychainDoesNotWaitForStandardError(t *testing.T) {
	use(t, "leaves-a-child-with-errors")
	if got, err := System().Load("s", "a"); err != nil || got != value {
		t.Fatalf("%q, %v", got, err)
	}
}

// Ctrl-C reaches every program of the terminal's group: herdsman and the tool both end.
func TestCtrlCEndsTheWaitAtOnce(t *testing.T) {
	if signal.Ignored(os.Interrupt) {
		t.Skip("the caller of this test ignores Ctrl-C")
	}
	tool := program(t, "hangs")
	cmd := exec.Command(program(t, "load"), tool)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan struct{})
	go func() { _ = cmd.Wait(); close(ended) }()
	t.Cleanup(func() { _ = cmd.Process.Kill(); <-ended })
	eventually(t, "the tool never ran", func() bool { return running(t, tool) != 0 })
	if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ended:
	case <-time.After(20 * time.Second):
		t.Fatal("herdsman still runs")
	}
	if st := cmd.ProcessState.Sys().(syscall.WaitStatus); !st.Signaled() || st.Signal() != syscall.SIGINT {
		t.Errorf("it ended with %v", cmd.ProcessState)
	}
	eventually(t, "the tool still runs", func() bool { return running(t, tool) == 0 })
}
