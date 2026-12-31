package main

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/herdr/herdrtest"
	"github.com/arafathusayn/herdsman/internal/inbox"
	"github.com/arafathusayn/herdsman/internal/inbox/inboxtest"
	"github.com/arafathusayn/herdsman/internal/secrets"
)

// testHoldWrite names the channel file whose write a command started by a
// test stops at, and testHeldMark the file it creates once it has stopped.
const (
	testHoldWrite = "HERDSMAN_TEST_HOLD_WRITE"
	testHeldMark  = "HERDSMAN_TEST_HELD_MARK"
	testLastWords = "HERDSMAN_TEST_LAST_WORDS" // what a message command prints before it runs
)

func holdWrite(name, mark string) {
	if name == "" {
		return
	}
	inbox.SetFileOps(inbox.FileOps{Rename: func(from, to string) error {
		if filepath.Base(to) == name {
			_ = os.WriteFile(mark, nil, 0o600)
			time.Sleep(10 * time.Second)
		}
		return os.Rename(from, to)
	}})
}

// startHeldSend starts a `herdsman message send` that stops at the write of
// the file named hold, and returns it with its standard error.
func startHeldSend(t *testing.T, c *inboxtest.Case, hold, kind string) (*exec.Cmd, *bytes.Buffer) {
	t.Helper()
	srv := herdrtest.Start(t)
	fx := herdrtest.Serve(srv)
	c.Enroll("sender-pane", "sender-session", "receiver-pane", "receiver-session")
	for _, a := range []map[string]any{herdrtest.Agent("sender-pane", "sender-session"), herdrtest.Agent("receiver-pane", "receiver-session")} {
		fx.SetAgent(a["pane_id"].(string), a)
	}
	body, mark := filepath.Join(c.Base, "body.txt"), filepath.Join(c.Base, "held")
	c.Write(body, "full brief\n")
	cmd := exec.Command(os.Args[0], "message", "send", inboxtest.Orchestrator, body, kind)
	cmd.Env = append(append(os.Environ(), c.Env()...), "HERDSMAN_TEST_MAIN=1", "HERDR_SOCKET_PATH="+srv.Socket,
		"HERDR_PANE_ID=sender-pane", "HERDSMAN_NAME="+inboxtest.Adjutant, testHoldWrite+"="+hold, testHeldMark+"="+mark)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	for deadline := time.Now().Add(10 * time.Second); !inbox.Exists(mark); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the send never wrote %s", hold)
		}
	}
	return cmd, &stderr
}

// An interrupted send removes the envelope it staged, and no other file that
// is staged beside it.
func TestMessageSignalRemovesItsStagedEnvelope(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP} {
		t.Run(sig.String(), func(t *testing.T) {
			c := inboxtest.New(t)
			box := filepath.Join(c.Dir, inboxtest.Orchestrator)
			other := filepath.Join(box, "tmp", ".send.other")
			c.Write(other, "another sender's\n")
			cmd, stderr := startHeldSend(t, c, "envelope", "brief")
			staged := func() []string {
				all, _ := filepath.Glob(filepath.Join(box, "tmp", ".send.*"))
				return all
			}
			if n := len(staged()); n != 2 {
				t.Fatalf("%d staged files, want the send's and the other", n)
			}
			_ = cmd.Process.Signal(sig)
			err := waitSignalled(t, cmd)
			if code := cmd.ProcessState.ExitCode(); code != 128+int(sig) {
				t.Errorf("exit %d (%v), want %d", code, err, 128+int(sig))
			}
			if left := staged(); len(left) != 1 || left[0] != other {
				t.Errorf("staged files after the signal: %q, want only %q", left, other)
			}
			if inbox.Exists(filepath.Join(c.Dir, inbox.ChannelLock)) {
				t.Error("the queue lock is left behind")
			}
			if stderr.Len() > 0 {
				t.Errorf("an interrupted send printed %q", stderr)
			}
		})
	}
}

// The first signal waits for a publication in progress; an interrupt after it
// does not.
func TestMessageSecondSignalEndsAtOnce(t *testing.T) {
	c := inboxtest.New(t)
	c.Write(filepath.Join(c.Dir, "state", "exposure-pending", "1.json"), `{"agents":[],"time":1}`+"\n")
	cmd, _ := startHeldSend(t, c, "boundary-tainted", "side_agent_data")
	_ = cmd.Process.Signal(syscall.SIGTERM)
	time.Sleep(300 * time.Millisecond)
	_ = cmd.Process.Signal(syscall.SIGINT)
	since := time.Now()
	_ = waitSignalled(t, cmd)
	if code := cmd.ProcessState.ExitCode(); code != 128+int(syscall.SIGTERM) || time.Since(since) > signalFreeLimit/2 {
		t.Errorf("the send ended with %v after %v", cmd.ProcessState, time.Since(since))
	}
}

// A publication that hangs keeps the locks busy, but not the process for ever.
func TestMessageSignalHasALimit(t *testing.T) {
	c := inboxtest.New(t)
	c.Write(filepath.Join(c.Dir, "state", "exposure-pending", "1.json"), `{"agents":[],"time":1}`+"\n")
	cmd, _ := startHeldSend(t, c, "boundary-tainted", "side_agent_data")
	since := time.Now()
	_ = cmd.Process.Signal(syscall.SIGHUP)
	time.Sleep(signalFreeLimit / 2)
	_ = cmd.Process.Signal(syscall.SIGTERM)
	_ = waitSignalled(t, cmd)
	if took := time.Since(since); cmd.ProcessState.ExitCode() != 128+int(syscall.SIGHUP) || took < signalFreeLimit || took > 2*signalFreeLimit {
		t.Errorf("the send ended with %v after %v", cmd.ProcessState, took)
	}
}

// A terminal that closes sends a hangup twice and then a TERM. A service that
// is still about to free its lock then goes on, and the next one can start.
func TestFurtherSignalsLeaveNoLock(t *testing.T) {
	for _, mode := range []string{"off", "exit"} {
		for _, service := range []string{"courier", "card-watch"} {
			for _, second := range []syscall.Signal{syscall.SIGHUP, syscall.SIGTERM} {
				t.Run(mode+"/"+service+"/"+second.String(), func(t *testing.T) {
					env, ready := setupMessages(t)
					gate := newStopGate(t)
					p := newWatched(t, mode, []string{"message", service}, append(env, wdTestFreeGate+"="+string(gate))...).start()
					p.until("start", func() bool { return ready(p) })
					lock := filepath.Join(p.setting("HERDSMAN_INBOX"), map[string]string{"courier": "courier.lock", "card-watch": "watch.lock"}[service])
					if !inbox.Exists(lock) {
						t.Fatal("the service has no lock")
					}
					p.signal(syscall.SIGHUP)
					p.untilFile(gate.started())
					p.signal(second)
					p.stays(200 * time.Millisecond)
					p.touch(string(gate) + ".release")
					p.ends(128+int(syscall.SIGHUP), signalFreeLimit/2)
					if inbox.Exists(lock) {
						t.Error("the lock is left behind")
					}
				})
			}
		}
	}
}

// startCourier starts a courier, as a program of under if any, and returns it
// once it runs, with its lock.
func startCourier(t *testing.T, stdout io.Writer, env []string, under ...string) (cmd *exec.Cmd, lock string) {
	t.Helper()
	srv := herdrtest.Start(t)
	fx := herdrtest.Serve(srv)
	c := inboxtest.New(t)
	c.Enroll("sender-pane", "sender-session", "receiver-pane", "receiver-session")
	for _, a := range []map[string]any{herdrtest.Agent("sender-pane", "sender-session"), herdrtest.Agent("receiver-pane", "receiver-session")} {
		fx.SetAgent(a["pane_id"].(string), a)
	}
	args := append(under, os.Args[0], "message", "courier")
	cmd = exec.Command(args[0], args[1:]...)
	cmd.Env = append(append(os.Environ(), c.Env()...), "HERDSMAN_TEST_MAIN=1", "HERDR_SOCKET_PATH="+srv.Socket,
		"HERDR_PANE_ID=sender-pane", "HERDSMAN_NAME=route-adjutant", "RUN_FOR=0", "SWEEP=60")
	cmd.Env = append(cmd.Env, env...)
	cmd.Stdout = stdout
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	lock = filepath.Join(c.Dir, "courier.lock")
	deadline := time.Now().Add(10 * time.Second)
	for !inbox.Exists(lock) || srv.Subscribers() == 0 {
		if time.Now().After(deadline) {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			t.Fatal("the courier never took its lock and subscribed")
		}
		time.Sleep(20 * time.Millisecond)
	}
	return cmd, lock
}

// A running herdsman message courier that gets INT, TERM or HUP frees its
// courier lock and exits 128+signal, as the script's traps do.
func TestMessageSignalReleasesLocks(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP} {
		t.Run(sig.String(), func(t *testing.T) {
			cmd, lock := startCourier(t, nil, nil)
			_ = cmd.Process.Signal(sig)
			err := waitSignalled(t, cmd)
			if code := cmd.ProcessState.ExitCode(); code != 128+int(sig) {
				t.Errorf("exit %d (%v), want %d", code, err, 128+int(sig))
			}
			if inbox.Exists(lock) {
				t.Error("the courier lock is left behind")
			}
		})
	}
}

// What a redacting stream holds back comes out before a signal ends the command.
func TestMessageKeepsItsLastWordsOnASignal(t *testing.T) {
	var out bytes.Buffer
	cmd, _ := startCourier(t, &out, []string{secrets.RefsVariable + "=T=s/a", wdTestSecret + "=supersecretvalue", testLastWords + "=last words super"})
	_ = cmd.Process.Signal(syscall.SIGTERM)
	err := waitSignalled(t, cmd)
	if code := cmd.ProcessState.ExitCode(); code != 128+int(syscall.SIGTERM) {
		t.Errorf("exit %d (%v)", code, err)
	}
	if got := out.String(); got != "last words "+secrets.Marker {
		t.Errorf("output %q", got)
	}
}

func TestCourierIgnoresAnIgnoredHangup(t *testing.T) {
	cmd, _ := startCourier(t, nil, nil, slices.Clone(ignoringHUP)...)
	endsOnTERMOnly(t, cmd)
}
