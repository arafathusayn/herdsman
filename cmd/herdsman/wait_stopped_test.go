package main

import (
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/herdr/herdrtest"
	"github.com/arafathusayn/herdsman/internal/watchdog"
)

// stoppedWait is `herdsman wait`, as a process of its own, for one implementer
// whose Herdr can leave one call unanswered.
type stoppedWait struct {
	t    *testing.T
	fx   *herdrtest.Fixture
	env  []string
	hold atomic.Bool   // the next call of the held method gets no answer
	held chan struct{} // gets a value when that call is there
}

func newStoppedWait(t *testing.T, method, screen string) *stoppedWait {
	t.Helper()
	srv := herdrtest.Start(t)
	w := &stoppedWait{t: t, fx: herdrtest.Serve(srv), held: make(chan struct{}, 1)}
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	answer := w.fx.Handler(method)
	srv.Handle(method, func(params map[string]any) (any, string) {
		if w.hold.CompareAndSwap(true, false) {
			w.held <- struct{}{}
			<-release
		}
		return answer(params)
	})
	w.fx.SetAgent("w9:p1", herdrtest.Agent("w9:p1", "sess-a"))
	w.fx.SetScreen("w9:p1", screen)
	w.env = []string{"HERDR_SOCKET_PATH=" + srv.Socket, "HERDSMAN_IMPLEMENTERS=im-a", "HERDSMAN_PANE_im_a=w9:p1", "HERDSMAN_REVIEWERS=rv-1:w9:p2",
		"HERDSMAN_REPORTS=" + t.TempDir(), "HERDSMAN_STATE=" + t.TempDir(), "DEADLINE=0", "POLL=1"}
	return w
}

// inRead starts a run and returns when it waits for the answer that is held.
func (w *stoppedWait) inRead() *watchedProc {
	w.t.Helper()
	w.hold.Store(true)
	p := newWatched(w.t, "exit", []string{"wait"}, w.env...).start()
	p.until("held call", func() bool {
		select {
		case <-w.held:
			return true
		default:
			return false
		}
	})
	return p
}

// whole is a run that comes to its own end.
func (w *stoppedWait) whole() string {
	w.t.Helper()
	p := newWatched(w.t, "exit", []string{"wait"}, w.env...).start()
	p.ends(0, wellBeforeTheLimit)
	if p.flags() != "" || strings.Contains(p.err.String(), "exiting with code") {
		w.t.Errorf("its own end counts as one by the watchdog: flags %q; %s", p.flags(), p.says())
	}
	return p.out.String()
}

// The watchdog ends `herdsman wait` in the middle of a read. The next run does
// not repeat the block that was told, and does not miss the stall that is due.
func TestWaitAfterAStopByTheWatchdog(t *testing.T) {
	for _, method := range []string{"pane.read", "agent.get"} {
		for name, tc := range map[string]struct {
			screen        string
			before, after []string // what the runs before and after the stop say first
		}{
			"a block that was told": {"Password for 'https://example.invalid':", []string{"BLOCKED im-a "}, []string{"TICK "}},
			"a stall that is due":   {"Pursuing goal", []string{"TICK ", "TICK ", "TICK "}, []string{"STALL im-a ", "TICK "}},
		} {
			t.Run(method+" "+name, func(t *testing.T) {
				w := newStoppedWait(t, method, tc.screen)
				says := func(when string, wants []string) {
					t.Helper()
					for i, want := range wants {
						if out := w.whole(); strings.Count(out, "\n") != 1 || !strings.HasPrefix(out, want) {
							t.Errorf("run %d %s the stop printed %q, want only %q", i+1, when, out, want)
						}
					}
				}
				says("before", tc.before)
				p := w.inRead()
				p.breach()
				p.ends(watchdog.ExitWatchdog, wellBeforeTheLimit)
				if out := p.out.String(); strings.Contains(out, "TICK") || strings.Contains(out, "BLOCKED") || strings.Contains(out, "STALL") {
					t.Errorf("the stopped run printed %q", out)
				}
				says("after", tc.after)
			})
		}
	}
}

// An event that is saved before the stop is printed by the stopped run only.
func TestWaitPrintsAnEventBeforeAStopOnce(t *testing.T) {
	w := newStoppedWait(t, "pane.read", "Pursuing goal")
	w.whole()
	reports := ""
	for _, kv := range w.env {
		if v, ok := strings.CutPrefix(kv, "HERDSMAN_REPORTS="); ok {
			reports = v
		}
	}
	writeTestFile(t, filepath.Join(reports, "a.md"), "done\n")
	p := w.inRead()
	p.breach()
	p.ends(watchdog.ExitWatchdog, wellBeforeTheLimit)
	if out := p.out.String(); strings.Count(out, "REPORT a ") != 1 || strings.Contains(out, "TICK") {
		t.Errorf("the stopped run printed %q, want the report once", out)
	}
	if out := w.whole(); strings.Contains(out, "REPORT") {
		t.Errorf("the run after the stop printed %q", out)
	}
}

// A signal is no stop by the watchdog: the run ends with 0 and its TICK.
func TestASignalInAReadOfWaitIsNoStopByTheWatchdog(t *testing.T) {
	for name, signal := range map[string]syscall.Signal{"Ctrl-C": syscall.SIGINT, "SIGTERM": syscall.SIGTERM} {
		t.Run(name, func(t *testing.T) {
			p := newStoppedWait(t, "pane.read", "Pursuing goal").inRead()
			time.Sleep(50 * time.Millisecond) // some samples of the watchdog
			p.signal(signal)
			p.ends(0, wellBeforeTheLimit)
			if out := p.out.String(); strings.Count(out, "\n") != 1 || !strings.HasPrefix(out, "TICK ") {
				t.Errorf("it printed %q, want only a TICK", out)
			}
			if p.flags() != "" || strings.Contains(p.err.String(), "exiting with code") {
				t.Errorf("the signal counts as a stop by the watchdog: flags %q; %s", p.flags(), p.says())
			}
		})
	}
}
