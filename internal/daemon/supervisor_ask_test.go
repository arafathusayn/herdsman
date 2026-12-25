package daemon

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// unaskable makes the account lock of a running daemon name another socket, so
// that stop may not ask it over the one it serves.
func unaskable(t *testing.T, h *harness) {
	t.Helper()
	l, ok := ReadAccountLock(h.home)
	if !ok {
		t.Fatal("no account lock")
	}
	l.Socket += ".other"
	writeLock(t, h.home, l)
}

func writeLock(t *testing.T, home string, l AccountLock) {
	t.Helper()
	b, err := json.Marshal(l)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(AccountLockPath(home), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// askRig is an account whose lock this test process holds and whose socket it
// serves with answer, once per connection. Its supervisor refuses to signal
// and fails the test when it does.
type askRig struct {
	s     *Supervisor
	l     AccountLock
	file  *os.File
	conns atomic.Int32
	bytes atomic.Int32
	asked atomic.Int32
}

// free gives the lock up, as a daemon that ends does.
func (r *askRig) free() { _ = r.file.Close() }

func newAskRig(t *testing.T, answer func(r *askRig, c net.Conn)) *askRig {
	t.Helper()
	dir := shortDir(t)
	home, ph := filepath.Join(dir, "h"), filepath.Join(dir, "p")
	for _, d := range []string{home, filepath.Dir(SocketPath(ph))} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	r := &askRig{
		s: &Supervisor{Home: home, PrivateHome: ph, Binary: "/opt/new/herdsman", Version: "1.0.1", GOOS: "linux", Wait: 2 * time.Second,
			Run:      func(string, ...string) error { return nil },
			Query:    func(string, ...string) (string, error) { return "ActiveState=inactive\nMainPID=0\n", nil },
			Identity: func(int) (ProcID, error) { return ProcID{}, errors.New("no identity in this test") },
			Signal: func(int, syscall.Signal) error {
				t.Error("signalled a process")
				return nil
			}},
		l: AccountLock{PID: os.Getpid(), Version: "1.0.0", Start: 1, PrivateHome: ph, Socket: SocketPath(ph)},
	}
	writeLock(t, home, r.l)
	var err error
	if r.file, err = os.Open(AccountLockPath(home)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.free)
	if err := syscall.Flock(int(r.file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", SocketPath(ph))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			r.conns.Add(1)
			go func() {
				defer c.Close()
				answer(r, c)
			}()
		}
	}()
	return r
}

// request reads one whole request off c.
func (r *askRig) request(c net.Conn) string {
	b := make([]byte, len(shutdownRequest))
	n, _ := io.ReadFull(c, b)
	r.bytes.Add(int32(n))
	if strings.Contains(string(b[:n]), "/Shutdown ") {
		r.asked.Add(1)
	}
	return string(b[:n])
}

const agreed = "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 2\r\nConnection: close\r\n\r\n{}"

// The request is a contract with every other version of the daemon, so its
// bytes are written out here once more.
func TestShutdownRequestIsFrozen(t *testing.T) {
	want := "POST /rpc/herdsman.daemon.v1.MessageService/Shutdown HTTP/1.1\r\nHost: herdsman\r\nContent-Type: application/json\r\nContent-Length: 17\r\nConnection: close\r\n\r\n{\"reason\":\"stop\"}"
	if shutdownRequest != want {
		t.Fatalf("the request changed:\n%q\nwant\n%q", shutdownRequest, want)
	}
	req, err := http.ReadRequest(bufio.NewReader(strings.NewReader(shutdownRequest)))
	if err != nil {
		t.Fatal(err)
	}
	if body, err := io.ReadAll(req.Body); err != nil || string(body) != `{"reason":"stop"}` {
		t.Fatalf("body %q, %v", body, err)
	}
	if _, ok := req.Header[HeaderVersion]; ok {
		t.Fatal("the request declares a version")
	}
}

// A daemon that may not be signalled is asked over its socket, whatever
// version it is; stop and uninstall end when its lock is free.
func TestStopAsksADaemonItMayNotSignal(t *testing.T) {
	for name, command := range map[string]func(*Supervisor) error{"stop": (*Supervisor).Stop, "uninstall": (*Supervisor).Uninstall} {
		t.Run(name, func(t *testing.T) {
			h, _, s := newSup(t, "linux")
			s.Version = "9.9.9"
			s.Wait = 10 * time.Second
			if err := command(s); err != nil {
				t.Fatal(err)
			}
			if lockHeld(h.home) {
				t.Fatal("the daemon still holds the account lock")
			}
		})
	}
}

// Only the free lock counts: the answer of a daemon that ends may be lost, and
// one that agrees may stay.
func TestStopJudgesByTheLock(t *testing.T) {
	leave := func(r *askRig) {
		time.Sleep(300 * time.Millisecond)
		r.free()
	}
	for name, c := range map[string]struct {
		answer func(*askRig, net.Conn)
		want   []string // none: stopped
	}{
		"agrees and ends": {answer: func(r *askRig, c net.Conn) {
			if got := r.request(c); got != shutdownRequest {
				t.Errorf("sent %q", got)
			}
			_, _ = io.WriteString(c, agreed)
			leave(r)
		}},
		"ends without an answer": {answer: func(r *askRig, c net.Conn) {
			r.request(c)
			_ = c.Close()
			leave(r)
		}},
		"garbled answer, ends": {answer: func(r *askRig, c net.Conn) {
			r.request(c)
			_, _ = io.WriteString(c, "nonsense\r\n\r\n")
			leave(r)
		}},
		"agrees and stays": {
			answer: func(r *askRig, c net.Conn) {
				r.request(c)
				_, _ = io.WriteString(c, agreed)
			},
			want: []string{"agreed over its socket to stop, but still holds the account lock after 2s"},
		},
		"never answers": {
			answer: func(r *askRig, c net.Conn) {
				r.request(c)
				_, _ = io.Copy(io.Discard, c)
			},
			want: []string{"gave no clear answer"},
		},
		"redirects": {
			answer: func(r *askRig, c net.Conn) {
				r.request(c)
				_, _ = io.WriteString(c, "HTTP/1.1 307 Temporary Redirect\r\nLocation: /elsewhere\r\nContent-Length: 0\r\n\r\n")
			},
			want: []string{"gave no clear answer", "307"},
		},
		"refuses": {
			answer: func(r *askRig, c net.Conn) {
				r.request(c)
				_, _ = io.WriteString(c, "HTTP/1.1 400 Bad Request\r\nContent-Length: 17\r\n\r\n{\"message\":\"no!\"}")
			},
			want: []string{"asked over its socket to stop and refused", `"no!"`},
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newAskRig(t, c.answer)
			start := time.Now()
			err := r.s.Stop()
			if took := time.Since(start); took > 2*r.s.Wait {
				t.Errorf("took %v, the deadline is %v", took, r.s.Wait)
			}
			if n := r.conns.Load(); n != 1 {
				t.Errorf("%d connections, want one", n)
			}
			if len(c.want) == 0 {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			// The lock still names the daemon: the manual way out follows.
			for _, want := range append(c.want, "cannot be checked", "nothing was signalled", "kill ") {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("%v, want %q", err, want)
				}
			}
		})
	}
}

// Another daemon that takes the lock meanwhile is reported and left alone, and
// no command to end a process is given.
func TestStopLeavesALaterDaemonAlone(t *testing.T) {
	r := newAskRig(t, func(r *askRig, c net.Conn) {
		r.request(c)
		later := r.l
		later.Start, later.Version = r.l.Start+5, "2.0.0"
		writeLock(t, r.s.Home, later)
		_, _ = io.WriteString(c, agreed)
	})
	_, err := r.s.Restart()
	if err == nil || !strings.Contains(err.Error(), "another daemon") || !strings.Contains(err.Error(), "2.0.0") || strings.Contains(err.Error(), "kill") {
		t.Fatalf("got %v", err)
	}
}

// One command stops at most one daemon. When the first one exits while the
// service manager works and another one takes the account lock, that one is
// neither asked nor signalled, and named without a command to end it. The
// first is the one that ran before the manager was asked anything.
func TestStopNeverReachesASecondDaemon(t *testing.T) {
	const firstPID = 4242
	commands := map[string]func(*Supervisor) error{
		"stop":      (*Supervisor).Stop,
		"uninstall": (*Supervisor).Uninstall,
		"restart":   func(s *Supervisor) error { _, err := s.Restart(); return err },
	}
	for _, c := range []struct {
		during     string
		managerPID int // the process of the unit; 0: the first daemon was started by hand
		commands   []string
	}{
		{"bootout", firstPID, []string{"stop", "uninstall"}},
		{"bootout", 0, []string{"stop", "uninstall", "restart"}},
		{"print", 0, []string{"stop", "uninstall", "restart"}},
	} {
		for _, name := range c.commands {
			for _, way := range []string{"request", "signal"} {
				for _, now := range []string{"another daemon", "an unreadable record", "a free lock"} {
					by := "by hand"
					if c.managerPID != 0 {
						by = "by the manager"
					}
					t.Run(strings.Join([]string{c.during, by, name, way, now}, "/"), func(t *testing.T) {
						r := newAskRig(t, func(r *askRig, c net.Conn) { r.request(c) })
						s := r.s
						s.GOOS, s.Wait, s.Binary = "darwin", 300*time.Millisecond, "/usr/bin/true"
						// The second daemon is this process, which may be asked, and
						// which may be signalled too where its identity is confirmed.
						second := r.l
						second.Version, second.Start = "2.0.0", time.Now().Unix()
						if way == "signal" {
							at := time.Unix(second.Start, 0)
							if err := os.Mkdir(filepath.Dir(identityPath(s.PrivateHome)), 0o700); err != nil {
								t.Fatal(err)
							}
							writeIdentity(t, s.PrivateHome, second.PID, s.Binary, at)
							s.Identity = func(int) (ProcID, error) {
								return ProcID{Executable: s.Binary, Args: []string{"herdsman", "daemon", "run"}, Start: at}, nil
							}
						}
						first := r.l
						first.PID = firstPID
						writeLock(t, s.Home, first)
						handoffs := 0
						handoff := func(call string) {
							if call != c.during {
								return
							}
							if handoffs++; handoffs > 1 {
								return
							}
							switch now {
							case "another daemon":
								writeLock(t, s.Home, second)
							case "a free lock":
								r.free()
							default:
								if err := os.Truncate(AccountLockPath(s.Home), 0); err != nil {
									t.Fatal(err)
								}
							}
						}
						s.Run = func(_ string, args ...string) error { handoff(args[0]); return nil }
						s.Query = func(_ string, args ...string) (string, error) {
							handoff(args[0])
							return "\tpid = " + strconv.Itoa(c.managerPID) + "\n", nil
						}
						err := commands[name](s)
						if handoffs != 1 {
							t.Errorf("%d calls of %s, want one", handoffs, c.during)
						}
						if n := r.asked.Load(); n != 0 {
							t.Errorf("asked to stop %d times", n)
						}
						// After a free lock restart starts its program, which is no
						// daemon here, and waits for a hello.
						if n := r.conns.Load(); n != 0 && !(name == "restart" && now == "a free lock") {
							t.Errorf("the second daemon got %d connections", n)
						}
						if now == "a free lock" {
							if err != nil && !(name == "restart" && strings.Contains(err.Error(), "no hello")) {
								t.Fatal(err)
							}
							return
						}
						want := "inspect "
						if now == "another daemon" {
							want = "another daemon (pid " + strconv.Itoa(second.PID) + ", version 2.0.0)"
						}
						if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "kill") {
							t.Fatalf("got %v, want %q", err, want)
						}
					})
				}
			}
		}
	}
}

// A lock that changes hands while the connection is made: the later holder is
// not asked for the earlier one.
func TestStopChecksTheLockAfterConnecting(t *testing.T) {
	r := newAskRig(t, func(r *askRig, c net.Conn) { r.request(c) })
	earlier := r.l
	earlier.Start--
	r.s.begin()
	mayStop, outcome := r.s.sendShutdown(earlier)
	if mayStop || !strings.Contains(outcome, "the account lock changed") {
		t.Fatalf("%v %q", mayStop, outcome)
	}
	time.Sleep(50 * time.Millisecond)
	if n := r.bytes.Load(); n != 0 {
		t.Fatalf("%d bytes sent", n)
	}
}

// Only the process the lock names, on this private home's own socket, is
// asked: nothing is sent to any other.
func TestStopAsksOnlyTheLocksProcess(t *testing.T) {
	for name, c := range map[string]struct {
		edit func(*AccountLock)
		want string
	}{
		"another process on the socket": {func(l *AccountLock) { l.PID = os.Getppid() }, "the socket belongs to pid"},
		"another private home":          {func(l *AccountLock) { l.PrivateHome += "x" }, "names the private home"},
		"another socket":                {func(l *AccountLock) { l.Socket += "x" }, "names the private home"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newAskRig(t, func(r *askRig, c net.Conn) { r.request(c) })
			c.edit(&r.l)
			if r.l.PID <= 1 {
				t.Skip("this test's parent is pid 1")
			}
			writeLock(t, r.s.Home, r.l)
			err := r.s.Stop()
			if err == nil || !strings.Contains(err.Error(), "It was not asked over its socket") || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got %v", err)
			}
			time.Sleep(50 * time.Millisecond)
			if n := r.bytes.Load(); n != 0 {
				t.Fatalf("%d bytes sent", n)
			}
		})
	}
}

// A daemon in inspect mode changes nothing, so it declines, and the manual way
// is what is left.
func TestStopOfAnInspectDaemonStaysManual(t *testing.T) {
	h, _, s := newSup(t, "linux")
	h.stop()
	h.cfg.Inspect = true
	h.start()
	err := s.Stop()
	for _, want := range []string{"refused", "inspect mode", "nothing was signalled", "kill "} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v, want %q", err, want)
		}
	}
	if !lockHeld(h.home) {
		t.Fatal("the inspect daemon stopped")
	}
}

// Status of a daemon of another version sends it to a restart that can work,
// and asks nothing of the daemon that would change anything.
func TestStatusOfAnOlderDaemonOnlyReads(t *testing.T) {
	h, _, s := newSup(t, "linux")
	s.Version = "9.9.9"
	status := func() string {
		t.Helper()
		var out, errb strings.Builder
		a := &AdminEnv{Getenv: func(k string) string {
			if k == "HERDSMAN_PRIVATE_HOME" {
				return h.ph
			}
			return ""
		}, Stdout: &out, Stderr: &errb, Version: "9.9.9", Supervisor: s}
		if code := RunDaemon(a, []string{"status"}); code == 0 {
			t.Fatalf("status of another version: %d %s", code, out.String())
		}
		return errb.String()
	}
	if got := status(); !strings.Contains(got, "herdsman daemon restart") || strings.Contains(got, "cannot replace it") || strings.Contains(got, "kill") {
		t.Fatalf("status: %s", got)
	}
	time.Sleep(300 * time.Millisecond)
	if !lockHeld(h.home) {
		t.Fatal("status stopped the daemon")
	}
	// Where the daemon can be neither signalled nor asked, it still says so.
	unaskable(t, h)
	if got := status(); !strings.Contains(got, "cannot replace it") || !strings.Contains(got, "kill") {
		t.Fatalf("status: %s", got)
	}
}
