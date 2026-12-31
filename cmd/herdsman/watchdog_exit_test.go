package main

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/daemon"
	"github.com/arafathusayn/herdsman/internal/herdr/herdrtest"
	"github.com/arafathusayn/herdsman/internal/inbox"
	"github.com/arafathusayn/herdsman/internal/inbox/inboxtest"
	"github.com/arafathusayn/herdsman/internal/watchdog"
)

// wellBeforeTheLimit is an end that the command came to by itself.
const wellBeforeTheLimit = 8 * time.Second

// Each command ends by itself with 76, says why, keeps its flag, and leaves
// nothing behind. One signal that comes after the decision changes nothing.
func TestWatchdogEndsEachCommand(t *testing.T) {
	for _, tc := range watchedCases() {
		for _, signalled := range []bool{false, true} {
			name := tc.name
			if signalled {
				name += " with a signal"
			}
			t.Run(name, func(t *testing.T) {
				env, ready := tc.setup(t)
				gate := newStopGate(t)
				if signalled {
					env = append(env, gate.env())
				}
				p := newWatched(t, "exit", tc.args, env...).start()
				p.until("start", func() bool { return ready(p) })
				p.breach()
				if signalled {
					p.untilFile(gate.started())
					p.signal(syscall.SIGTERM)
					p.touch(gate.release())
				}
				p.ends(watchdog.ExitWatchdog, wellBeforeTheLimit)
				said := p.err.String()
				if tc.name == "daemon run" {
					log, _ := os.ReadFile(filepath.Join(p.setting("HERDSMAN_PRIVATE_HOME"), "daemon", "daemon.log"))
					said = string(log)
				}
				for _, want := range []string{watchdog.Notice + "\n", "herdsman watchdog: " + tc.name + " RSS=", "(exiting with code 76)\n"} {
					if !strings.Contains(said, want) {
						t.Errorf("it did not say %q; %s", want, p.says())
					}
				}
				if got, want := p.flags(), "watchdog "+tc.name+" RSS "; !strings.Contains(got, want) || !strings.HasSuffix(got, " (exited)") {
					t.Errorf("flags after the end = %q, want %q", got, want)
				}
				if tc.after != nil {
					tc.after(t, p)
				}
			})
		}
	}
}

// The command's own end does not win against a decision that came first.
func TestWatchdogDecisionBeatsTheCommandsOwnEnd(t *testing.T) {
	env, ready := setupMessages(t)
	gate := newStopGate(t)
	p := newWatched(t, "exit", []string{"message", "wait"}, append(env, gate.env(), "DEADLINE=4")...).start()
	p.until("start", func() bool { return ready(p) })
	p.breach()
	p.untilFile(gate.started())
	p.ends(watchdog.ExitWatchdog, wellBeforeTheLimit)
	if !strings.Contains(p.out.String(), "TICK") {
		t.Fatalf("the command did not come to its deadline; %s", p.says())
	}
}

// cutOff checks an end at the limit, with room for a busy machine.
func cutOff(p *watchedProc, limit time.Duration) {
	p.t.Helper()
	took := p.ends(watchdog.ExitWatchdog, limit+4*time.Second)
	if took < limit-2*time.Second {
		p.t.Fatalf("it ended after %s, before its limit of %s: nothing was stuck; %s", took, limit, p.says())
	}
}

// Whatever is stuck, the process ends with 76 at the limit.
func TestWatchdogCutsOffWhatIsStuck(t *testing.T) {
	const limit = 10 * time.Second
	t.Run("stop", func(t *testing.T) {
		t.Parallel()
		env, ready := setupWait(t)
		gate := newStopGate(t)
		p := newWatched(t, "exit", []string{"watch", "implementers"}, append(env, gate.env())...).start()
		p.until("start", func() bool { return ready(p) })
		p.breach()
		p.untilFile(gate.started())
		cutOff(p, limit)
		if !strings.Contains(p.err.String(), "did not end within 10s and was cut off (exit code 76)") {
			t.Fatalf("it did not say so; %s", p.says())
		}
	})
	t.Run("flag folder", func(t *testing.T) {
		t.Parallel()
		env, ready := setupWait(t)
		p := newWatched(t, "exit", []string{"watch", "implementers"}, append(env, wdTestNoFlags+"=1")...).start()
		p.until("start", func() bool { return ready(p) })
		p.breach()
		cutOff(p, limit-time.Second)
	})
	t.Run("stdout", func(t *testing.T) {
		t.Parallel()
		p := newWatched(t, "exit", []string{"mcp"})
		p.cmd.Stdout = fullPipe(t)
		p.start()
		_, _ = p.in.Write([]byte(mcpInitialize)) // its answer blocks
		time.Sleep(300 * time.Millisecond)
		p.breach()
		p.until("flag", func() bool { return p.flags() != "" })
		cutOff(p, limit)
	})
	// The lines of the watchdog itself never hold up the end.
	t.Run("stderr", func(t *testing.T) {
		t.Parallel()
		env, ready := setupWait(t)
		p := newWatched(t, "exit", []string{"watch", "implementers"}, env...)
		p.cmd.Stderr = fullPipe(t)
		p.start()
		p.until("start", func() bool { return ready(p) })
		p.breach()
		p.until("flag", func() bool { return p.flags() != "" })
		p.ends(watchdog.ExitWatchdog, limit+4*time.Second)
	})
	t.Run("daemon route", func(t *testing.T) {
		t.Parallel()
		p := stuckDaemon(t)
		p.breach()
		p.until("flag", func() bool { return p.flags() != "" })
		cutOff(p, daemonEndLimit)
	})
}

// fullPipe is an output that takes no more bytes.
func fullPipe(t *testing.T) *os.File {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close(); _ = w.Close() })
	_ = w.SetWriteDeadline(time.Now().Add(100 * time.Millisecond))
	for block := make([]byte, 512); ; {
		if _, err := w.Write(block); err != nil {
			return w
		}
	}
}

// stuckDaemon is a daemon with a route whose worker waits for ever: it reads
// the route's journal for a caller, and a pipe with no writer took the
// journal's place.
func stuckDaemon(t *testing.T) *watchedProc {
	t.Helper()
	const epoch = "0123456789abcdef0123456789abcdef"
	env, ready := setupDaemon(t)
	srv := herdrtest.Start(t)
	fx := herdrtest.Serve(srv)
	c := inboxtest.New(t)
	c.Enroll("sender-pane", "sender-session", "receiver-pane", "receiver-session")
	fx.SetAgent("receiver-pane", herdrtest.Agent("receiver-pane", "receiver-session"))
	writeTestFile(t, filepath.Join(c.Dir, "state", "owner.json"), `{"owner":"daemon","epoch":"`+epoch+`","contract":2,"protocol":1}`)
	writeTestFile(t, filepath.Join(c.Dir, "state", "credentials.json"), `{"`+inboxtest.Orchestrator+`":{"option":"identity"}}`)
	p := newWatched(t, "exit", []string{"daemon", "run"}, append(env, "HERDR_SOCKET_PATH="+srv.Socket)...)
	ph := p.setting("HERDSMAN_PRIVATE_HOME")
	routes, err := json.Marshal(map[string]any{"version": 1, "routes": map[string]any{
		"harbor": map[string]any{"inbox": c.Dir, "repo": "repo", "herdr_socket": srv.Socket, "created": 1}}})
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(ph, "daemon", "routes.json"), string(routes))
	p.start()
	p.until("start", func() bool { return ready(p) })
	journal := filepath.Join(c.Dir, "state", "events", "previous.ndjson")
	_ = os.Remove(journal)
	if err := syscall.Mkfifo(journal, 0o600); err != nil {
		t.Fatal(err)
	}
	client := func() *daemon.Client {
		cl := daemon.NewClient(daemon.SocketPath(ph), daemonVersion())
		cl.Name, cl.Pane = inboxtest.Orchestrator, "receiver-pane"
		t.Cleanup(cl.Close)
		return cl
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	asked := make(chan error, 1)
	go func() { _, err := client().Status(ctx, "harbor"); asked <- err }()
	if err := <-asked; err != nil {
		t.Fatalf("the route does not answer: %v; %s", err, p.says())
	}
	go func() {
		events, err := client().Events(ctx, "harbor", epoch+"-0")
		if err == nil {
			_, err = events.Next()
		}
		asked <- err
	}()
	select {
	case err := <-asked:
		t.Fatalf("the route is not stuck: %v; %s", err, p.says())
	case <-time.After(time.Second):
	}
	return p
}

// A second signal ends the process at once, wherever the watchdog's end
// stands. For a command with locks only an interrupt does.
func TestSecondSignalEndsAtOnce(t *testing.T) {
	const want = 128 + int(syscall.SIGTERM)
	// prompting is a checkpointer that does not end when it is asked.
	prompting := func(t *testing.T, extra ...string) (*watchedProc, string) {
		srv := herdrtest.Start(t)
		fx := herdrtest.Serve(srv)
		c := inboxtest.New(t)
		c.Enroll("sender-pane", "sender-session", "receiver-pane", "receiver-session")
		fx.SetAgent("receiver-pane", herdrtest.Agent("receiver-pane", "receiver-session"))
		marks, transcript := t.TempDir(), filepath.Join(t.TempDir(), "t.jsonl")
		writeTestFile(t, transcript, `{"type":"assistant","message":{"usage":{"input_tokens":7}}}`)
		p := newWatched(t, "exit", []string{"checkpointer"}, append(append(c.Env(), "HERDR_SOCKET_PATH="+srv.Socket,
			"TARGET=receiver-pane", "HERDSMAN_ORCHESTRATOR="+inboxtest.Orchestrator, "TRANSCRIPT="+transcript, "LOG="+filepath.Join(marks, "log"),
			"PROMPT=/save-memory now", "LIMIT=1", "INTERVAL=1", "LOCK_WAIT=60", wdTestPromptDir+"="+marks), extra...)...).start()
		p.untilFile(filepath.Join(marks, "prompting"))
		return p, marks
	}
	t.Run("before the decision", func(t *testing.T) {
		p, marks := prompting(t)
		p.signal(syscall.SIGTERM)
		p.untilFile(filepath.Join(marks, "cancelled"))
		p.signal(syscall.SIGTERM)
		p.signal(syscall.SIGHUP)
		p.stays(200 * time.Millisecond)
		p.signal(syscall.SIGINT)
		p.ends(want, signalFreeLimit/2)
	})
	t.Run("a prompt that goes on", func(t *testing.T) {
		p, marks := prompting(t)
		p.signal(syscall.SIGTERM)
		p.untilFile(filepath.Join(marks, "cancelled"))
		p.signal(syscall.SIGTERM)
		p.stays(signalFreeLimit / 2)
		p.ends(want, signalFreeLimit)
	})
	t.Run("across the decision", func(t *testing.T) {
		gate := newStopGate(t)
		p, marks := prompting(t, gate.env())
		p.signal(syscall.SIGTERM)
		p.untilFile(filepath.Join(marks, "cancelled"))
		p.breach()
		p.untilFile(gate.started())
		p.stays(200 * time.Millisecond)
		p.signal(syscall.SIGINT)
		p.ends(want, 3*time.Second)
	})
	t.Run("both during the end", func(t *testing.T) {
		gate := newStopGate(t)
		p, _ := prompting(t, gate.env())
		p.breach()
		p.untilFile(gate.started())
		p.signal(syscall.SIGTERM)
		p.stays(200 * time.Millisecond)
		p.signal(syscall.SIGINT)
		p.ends(want, 3*time.Second)
	})
	// These leave signals to the system until the decision.
	for _, tc := range watchedCases() {
		t.Run("during the end of "+tc.name, func(t *testing.T) {
			env, ready := tc.setup(t)
			gate := newStopGate(t)
			p := newWatched(t, "exit", tc.args, append(env, gate.env(), wdTestNoFlags+"=1")...).start()
			p.until("start", func() bool { return ready(p) })
			p.breach()
			p.untilFile(gate.started())
			p.signal(syscall.SIGTERM)
			p.stays(200 * time.Millisecond)
			if tc.locks {
				p.signal(syscall.SIGINT)
			} else {
				p.signal(syscall.SIGTERM)
			}
			p.ends(want, 3*time.Second)
		})
	}
	// A prompt that ends in time gives the exit back to the watchdog, and the
	// input lock is free.
	t.Run("one signal, then the end", func(t *testing.T) {
		p, marks := prompting(t)
		lock := filepath.Join(p.setting("HERDSMAN_INBOX"), inbox.MutationLock)
		if !inbox.Exists(lock) {
			t.Fatal("the checkpointer does not hold the input lock")
		}
		p.breach()
		p.untilFile(filepath.Join(marks, "cancelled"))
		p.signal(syscall.SIGTERM)
		p.touch(filepath.Join(marks, "release"))
		p.ends(watchdog.ExitWatchdog, wellBeforeTheLimit)
		if inbox.Exists(lock) {
			t.Fatal("the input lock is left behind")
		}
	})
}

// A tool call that was taken is answered, and nothing after it, though the
// client keeps its end open.
func TestWatchdogLetsMCPAnswer(t *testing.T) {
	release := make(chan struct{})
	var calls atomic.Int32
	sock := filepath.Join(shortSocketDir(t), "d.sock")
	serveUnixHTTP(t, sock, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		<-release
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("{}"))
	}))
	p := newWatched(t, "exit", []string{"mcp", "--socket", sock}).start()
	send := func(line string) {
		t.Helper()
		if _, err := p.in.Write([]byte(line + "\n")); err != nil {
			t.Fatal(err)
		}
	}
	send(strings.TrimSpace(mcpInitialize))
	send(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"daemon_message_authority","arguments":{}}}`)
	p.until("call", func() bool { return calls.Load() > 0 })
	p.breach()
	p.until("decision", func() bool { return strings.Contains(p.err.String(), "exiting with code 76") })
	p.stays(200 * time.Millisecond)
	send(`{"jsonrpc":"2.0","id":3,"method":"ping"}`)
	send(`{"jsonrpc":"2.0","id":4,"method":"tools/list"}`)
	p.stays(200 * time.Millisecond)
	close(release)
	p.ends(watchdog.ExitWatchdog, wellBeforeTheLimit)
	out := p.out.String()
	if !strings.Contains(out, `"id":2`) {
		t.Fatalf("the call was not answered; %s", p.says())
	}
	if strings.Contains(out, `"id":3`) || strings.Contains(out, `"id":4`) {
		t.Fatalf("a later request was answered; %s", p.says())
	}
}

// A daemon that is asked to stop over its socket ends as usual, and one that
// the watchdog ends at the same time ends with 76.
func TestWatchdogAndDaemonShutdown(t *testing.T) {
	shutdown := func(t *testing.T, p *watchedProc) {
		t.Helper()
		c := daemon.NewClient(daemon.SocketPath(p.setting("HERDSMAN_PRIVATE_HOME")), daemonVersion())
		defer c.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := c.Shutdown(ctx, "stop"); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("alone", func(t *testing.T) {
		env, ready := setupDaemon(t)
		p := newWatched(t, "exit", []string{"daemon", "run"}, env...).start()
		p.until("start", func() bool { return ready(p) })
		shutdown(t, p)
		p.ends(0, 20*time.Second)
		if p.flags() != "" || strings.Contains(p.err.String(), "herdsman watchdog:") {
			t.Fatalf("a usual end left flags %q; %s", p.flags(), p.says())
		}
		daemonStartsAgain(t, p)
	})
	t.Run("together", func(t *testing.T) {
		env, ready := setupDaemon(t)
		gate := newStopGate(t)
		p := newWatched(t, "exit", []string{"daemon", "run"}, append(env, gate.env())...).start()
		p.until("start", func() bool { return ready(p) })
		p.breach()
		p.untilFile(gate.started())
		shutdown(t, p)
		p.ends(watchdog.ExitWatchdog, 20*time.Second)
		if strings.Contains(p.err.String(), "panic") {
			t.Fatal(p.says())
		}
		daemonStartsAgain(t, p)
	})
}
