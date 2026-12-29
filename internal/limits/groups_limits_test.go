//go:build limits

package limits

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

var errStopping = errors.New("the harness is stopping")

// groupSet is every process group that the harness started and has not ended. One lock
// covers a start with its registration, each signal, and the end of a group.
type groupSet struct {
	mu     sync.Mutex
	closed bool
	open   map[*procGroup]bool
	launch func(*exec.Cmd) error
	kill   func(group int) error
}

func newGroupSet() *groupSet {
	return &groupSet{
		open:   map[*procGroup]bool{},
		launch: (*exec.Cmd).Start,
		kill:   func(group int) error { return syscall.Kill(-group, syscall.SIGKILL) },
	}
}

var groups = newGroupSet()

// procGroup is led by a process of the harness's own, not by the measured command. The
// system gives the number to nobody else until the harness has waited for that leader,
// and it does so only after the last signal. So the command and its children can end,
// and be reaped by whoever has to, at any time.
type procGroup struct {
	id     int
	set    *groupSet
	leader *exec.Cmd
	reaped chan struct{}
}

// lead starts leader, which must become the leader of a new group, and registers it. It
// starts cmd, if there is one, in that group.
func (s *groupSet) lead(leader, cmd *exec.Cmd) (*procGroup, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, errStopping
	}
	if err := s.launch(leader); err != nil {
		return nil, err
	}
	g := &procGroup{id: leader.Process.Pid, set: s, leader: leader, reaped: make(chan struct{})}
	s.open[g] = true
	if cmd == nil {
		return g, nil
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pgid: g.id}
	if err := s.launch(cmd); err != nil {
		g.retire()
		return nil, err
	}
	return g, nil
}

// start runs cmd in a new group. The leader is a cat that waits for an input which
// ends with the harness.
func (s *groupSet) start(cmd *exec.Cmd) (*procGroup, error) {
	leader := exec.Command("/bin/cat")
	leader.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if _, err := leader.StdinPipe(); err != nil {
		return nil, err
	}
	return s.lead(leader, cmd)
}

// output is cmd.CombinedOutput in a group of its own.
func (s *groupSet) output(cmd *exec.Cmd) ([]byte, error) {
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	g, err := s.start(cmd)
	if err != nil {
		return nil, err
	}
	defer g.end()
	err = cmd.Wait()
	return out.Bytes(), err
}

// retire sends the last signal to the group and gives up its number. The caller has
// the lock.
func (g *procGroup) retire() {
	if !g.set.open[g] {
		return
	}
	_ = g.set.kill(g.id)
	delete(g.set.open, g)
	go func() {
		_ = g.leader.Wait()
		close(g.reaped)
	}()
}

// end kills what is left of the group and waits a moment until it is gone.
func (g *procGroup) end() {
	g.set.mu.Lock()
	g.retire()
	g.set.mu.Unlock()
	select {
	case <-g.reaped:
	case <-time.After(2 * time.Second): // A leader with a terminal waits for its reader.
	}
}

// shut lets nothing start any more, and then kills every group. The process ends after
// it, so it waits for none.
func (s *groupSet) shut() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	for g := range s.open {
		_ = s.kill(g.id)
	}
}

// waitChildPID reads the number that a shell of a test wrote.
func waitChildPID(t *testing.T, path string) int {
	t.Helper()
	pid, err := waitPidfile(path, 5*time.Second)
	if err != nil {
		t.Fatalf("%s: %v", filepath.Base(path), err)
	}
	return pid
}

// gone waits until no process has this number. Signal 0 only asks.
func gone(pid int, limit time.Duration) bool {
	for deadline := time.Now().Add(limit); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
			return true
		}
	}
	return false
}

// A number that was given up can belong to somebody else at once, so nothing may be
// sent to it: not by a second end, and not by the cleanup.
func TestARetiredGroupIsNeverSignalled(t *testing.T) {
	s := newGroupSet()
	send := s.kill
	var sent []int
	s.kill = func(group int) error { sent = append(sent, group); return send(group) }
	cmd := exec.Command("sleep", "30")
	g, err := s.start(cmd)
	if err != nil {
		t.Fatal(err)
	}
	g.end()
	_ = cmd.Wait()
	if want := []int{g.id}; !slices.Equal(sent, want) {
		t.Fatalf("signals = %v; want one to the group, %v", sent, want)
	}
	// From here on the number stands for a group of somebody else.
	s.kill = func(group int) error {
		t.Errorf("a signal went to group %d after it was given up", group)
		return nil
	}
	g.end()
	s.shut()
}

// The leader is alive, or at least not waited for, at each signal, also when the
// command has ended and was reaped long before.
func TestTheNumberIsHeldUntilTheLastSignal(t *testing.T) {
	s := newGroupSet()
	send, signals := s.kill, 0
	var g *procGroup
	s.kill = func(group int) error {
		signals++
		if g.leader.ProcessState != nil {
			t.Error("the leader was reaped before the signal")
		}
		if err := syscall.Kill(group, 0); err != nil {
			t.Errorf("nothing holds the number %d at the signal: %v", group, err)
		}
		return send(group)
	}
	cmd := exec.Command("true")
	var err error
	if g, err = s.start(cmd); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	if cmd.Process.Pid == g.id {
		t.Error("the command leads its group, so nothing holds the number when it ends")
	}
	g.end()
	if signals != 1 {
		t.Errorf("signals = %d; want 1", signals)
	}
	select {
	case <-g.reaped:
	default:
		t.Error("the leader was not reaped")
	}
}

// The cleanup begins while a start is under way: it waits for the start, ends what was
// started, and nothing starts afterwards.
func TestCleanupWaitsForAStartUnderWay(t *testing.T) {
	s := newGroupSet()
	started, release := make(chan struct{}), make(chan struct{})
	cmd := exec.Command("sleep", "30")
	s.launch = func(c *exec.Cmd) error {
		err := c.Start()
		if c == cmd {
			close(started)
			<-release
		}
		return err
	}
	type result struct {
		g   *procGroup
		err error
	}
	results := make(chan result, 1)
	go func() {
		g, err := s.start(cmd)
		results <- result{g, err}
	}()
	<-started
	shut := make(chan struct{})
	go func() { s.shut(); close(shut) }()
	select {
	case <-shut:
		t.Error("the cleanup ended before the start was registered")
	case <-time.After(200 * time.Millisecond):
	}
	close(release)
	first := <-results
	<-shut
	if first.err != nil {
		t.Fatal(first.err)
	}
	ended := make(chan struct{})
	go func() { _ = cmd.Wait(); close(ended) }()
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Error("the command that was starting survived the cleanup")
		_ = cmd.Process.Kill()
	}
	first.g.end()

	late := exec.Command("true")
	if _, err := s.start(late); !errors.Is(err, errStopping) || late.Process != nil {
		t.Errorf("a start after the cleanup = %v, process %v; want errStopping and none", err, late.Process)
	}
}

// No group is given up while the cleanup goes through them, or it could signal a
// number that is free again.
func TestNoGroupEndsDuringTheCleanup(t *testing.T) {
	s := newGroupSet()
	var all []*procGroup
	for range 2 {
		g, err := s.start(exec.Command("true"))
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, g)
	}
	send, first := s.kill, true
	s.kill = func(group int) error {
		if first {
			first = false
			other := all[0]
			if other.id == group {
				other = all[1]
			}
			go other.end()
			select {
			case <-other.reaped:
				t.Errorf("group %d was given up during the cleanup", other.id)
			case <-time.After(300 * time.Millisecond):
			}
		}
		return send(group)
	}
	s.shut()
	for _, g := range all {
		g.end()
	}
}

// A target that left its group, so that the signal to the group misses it, is ended by
// itself.
func TestTargetStopEndsATargetOutsideItsGroup(t *testing.T) {
	s := newGroupSet()
	s.kill = func(leader int) error { return syscall.Kill(leader, syscall.SIGKILL) }
	cmd := exec.Command("sleep", "30")
	g, err := s.start(cmd)
	if err != nil {
		t.Fatal(err)
	}
	defer cmd.Process.Kill()
	p := &targetProc{pid: cmd.Process.Pid, group: g, cmd: cmd, exitCh: make(chan error, 1)}
	go func() { p.exitCh <- cmd.Wait() }()
	p.stop()
	if !p.exited {
		t.Error("the target outlived stop")
	}
}

// A command that cannot start leaves no leader behind.
func TestAFailedStartEndsItsGroup(t *testing.T) {
	s := newGroupSet()
	var leader *exec.Cmd
	s.launch = func(c *exec.Cmd) error {
		if leader == nil {
			leader = c
		}
		return c.Start()
	}
	if _, err := s.start(exec.Command(filepath.Join(t.TempDir(), "none"))); err == nil {
		t.Fatal("a missing program started")
	}
	if len(s.open) != 0 {
		t.Errorf("%d groups are still registered", len(s.open))
	}
	if !gone(leader.Process.Pid, 2*time.Second) {
		t.Errorf("the leader %d is left", leader.Process.Pid)
	}
}

// The orphan of the terminal is in the group of the helper that the harness holds.
func TestOrphanIsInAHeldGroup(t *testing.T) {
	r := newRepeatEnv(t)
	origBin := limitsBin
	limitsBin = "/bin/sh"
	t.Cleanup(func() { limitsBin = origBin })
	fx := &fixture{dir: r.repo, pty: true, pidfile: filepath.Join(r.tmp, "orphan.pid"),
		args: []string{"-c", "sleep 30 & echo $! > \"$HOME/child\"; echo orphan-ready; read x"}}
	p, err := startTarget(t, fx, r, baseEnvMap(r.home, r.tmp, r.bin))
	if err != nil {
		t.Fatal(err)
	}
	defer p.stop()
	child := waitChildPID(t, filepath.Join(r.home, "child"))
	out, err := exec.Command("ps", "-o", "ppid=,pgid=", "-p", strconv.Itoa(p.pid)).Output()
	if err != nil {
		t.Fatal(err)
	}
	fields := strings.Fields(string(out))
	if len(fields) != 2 || fields[0] == strconv.Itoa(p.group.id) || fields[0] == strconv.Itoa(os.Getpid()) {
		t.Errorf("parent and group = %v; want a parent outside the harness", fields)
	}
	if len(fields) == 2 && fields[1] != strconv.Itoa(p.group.id) {
		t.Errorf("group = %s; want %d, which the harness holds", fields[1], p.group.id)
	}
	if done, _ := p.pollExit(); done {
		t.Error("the orphan counts as ended while it runs")
	}
	p.stop()
	for _, pid := range []int{p.pid, child, p.group.id} {
		if !gone(pid, 2*time.Second) {
			t.Errorf("process %d is left", pid)
		}
	}
}
