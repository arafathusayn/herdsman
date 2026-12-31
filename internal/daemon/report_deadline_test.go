package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/notice"
	"github.com/arafathusayn/herdsman/internal/ops"
	"github.com/arafathusayn/herdsman/internal/route"
	"github.com/arafathusayn/herdsman/internal/runtime"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
)

// reportRig is a daemon that went away while a stop waited for the final reports of
// two agents. Their deadline has passed. The first agent has claimed its notice.
type reportRig struct {
	*workerRig
	stop  string
	grace time.Duration
	old   time.Time
}

const reportToken = "token-1"

func newReportRig(t *testing.T, grace time.Duration) *reportRig {
	t.Helper()
	r := &reportRig{workerRig: newWorkerRig(t, NoticeConfig{Poll: 100 * time.Millisecond}), grace: grace, old: time.Now().Add(-time.Minute).UTC().Truncate(time.Second)}
	r.h.stop()
	r.edit(t, func(c store.Conn) error {
		repo, name := r.execs[0].Repo, r.execs[0].Route
		spec, err := json.Marshal(map[string]any{"route": name, "repo": repo, "folder": r.folder(), "backend": runtime.BackendCore, "socket": r.w.Core.Socket,
			"control": map[string]any{"verb": "stop", "generation": 1, "start": "start-1", "grace_ms": grace.Milliseconds()}})
		if err != nil {
			return err
		}
		op, err := ops.NewEngine(c, ops.Options{Effects: route.Effects(route.Deps{})}).Submit(context.Background(), ops.Spec{Kind: "route.stop", Plan: "stop the route",
			Steps: []ops.StepSpec{{Name: "wait for the reports", Effect: "core.reports", Key: "core-reports", Spec: string(spec)}}})
		if err != nil {
			return err
		}
		r.stop = op.ID
		if err := (noticeTx{c}).PutRoute(notice.RouteState{Repo: repo, Route: name, Stopping: true, StopOp: r.stop, Grace: grace}); err != nil {
			return err
		}
		for i, e := range r.execs {
			n := notice.Notice{ID: fmt.Sprintf("n-%d", i+1), Key: fmt.Sprintf("final-%d", i+1), Kind: notice.KindFinalReport, Repo: repo, Route: name, Agent: e.Agent,
				Execution: e.ID, Generation: e.Generation, Endpoint: e.EndpointID, Issuer: r.stop, Seq: int64(1000 + i), Content: "report", State: notice.StateIssued,
				IssuedAt: r.old.Add(-grace), Deadline: r.old, Boot: "boot-1"}
			if i == 0 {
				n.State, n.Token, n.ClaimedAt = notice.StateClaimed, reportToken, n.IssuedAt
			}
			if err := (noticeTx{c}).PutNotice(n); err != nil {
				return err
			}
		}
		return nil
	})
	return r
}

func (r *reportRig) folder() string { return filepath.Join(r.h.dir, "stopped") }

// edit changes the store while no daemon runs.
func (r *reportRig) edit(t *testing.T, change func(store.Conn) error) {
	t.Helper()
	c, err := store.Open(r.h.d.accountDBPath(), store.Writer, store.KindAccount)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := change(c); err != nil {
		t.Fatal(err)
	}
}

func (r *reportRig) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	r.edit(t, func(c store.Conn) error { _, err := c.Exec(sql, args...); return err })
}

// final reads the report of an agent, 1 or 2, while a daemon runs.
func (r *reportRig) final(t *testing.T, agent int) (n notice.Notice) {
	t.Helper()
	if err := r.h.d.ops.Read(func(c store.Conn) (err error) {
		n, _, err = noticeTx{c}.NoticeByID(fmt.Sprintf("n-%d", agent))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return n
}

func (r *reportRig) moved(n notice.Notice) bool { return n.DeadlineMoved || !n.Deadline.Equal(r.old) }

// goneOn waits until the stop has ended its wait for the reports.
func (r *reportRig) goneOn(t *testing.T) {
	t.Helper()
	for end := time.Now().Add(30 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		op, err := r.h.d.ops.Get(r.stop)
		if err != nil {
			t.Fatal(err)
		}
		if op.State == ops.OpDone {
			return
		}
		if op.State != ops.OpRunning || time.Now().After(end) {
			t.Fatalf("the stop still waits: %s %q", op.State, op.Reason)
		}
	}
}

func inTime(n notice.Notice) bool {
	return n.State == notice.StateHandled && !n.HandledAt.After(n.Deadline)
}

// The grace counts from the moment in which the daemon begins to serve, however long
// it needed between its open sockets and that.
func TestASlowStartTakesNothingFromTheGraceOfAReport(t *testing.T) {
	const grace = 5 * time.Second
	r := newReportRig(t, grace)
	d := New(r.h.cfg)
	if err := d.Start(); err != nil {
		t.Fatal(err)
	}
	r.h.d = d
	time.Sleep(grace + 200*time.Millisecond)
	for agent := 1; agent <= 2; agent++ {
		if n := r.final(t, agent); r.moved(n) {
			t.Errorf("moved before the daemon serves: %+v", n)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	begin := time.Now()
	go func() { served <- d.Serve(ctx) }()
	t.Cleanup(func() { cancel(); <-served })

	call := testCtxD(t)
	one := r.as(t, int(r.execs[0].Evidence.PID))
	if _, err := one.Ack(call, &daemonv1.NoticeServiceAckRequest{Id: "n-1", Token: reportToken, Outcome: notice.OutcomeCompleted, Record: "wrote the report"}); err != nil {
		t.Fatal(err)
	}
	two := r.as(t, int(r.execs[1].Evidence.PID))
	got, err := two.Read(call, &daemonv1.NoticeServiceReadRequest{Id: "n-2"})
	if err != nil || got.GetToken() == "" {
		t.Fatalf("a claim just after the start: %+v %v", got, err)
	}
	if _, err := two.Ack(call, &daemonv1.NoticeServiceAckRequest{Id: "n-2", Token: got.GetToken(), Outcome: notice.OutcomeCompleted, Record: "wrote the report"}); err != nil {
		t.Fatal(err)
	}
	r.goneOn(t)
	first, second := r.final(t, 1), r.final(t, 2)
	if !inTime(first) || !inTime(second) || first.Deadline.Before(begin.Add(grace)) || !first.Deadline.Equal(second.Deadline) {
		t.Errorf("begun %v:\n%+v\n%+v", begin, first, second)
	}
}

// A planned stop, by a signal or by the daemon itself, leaves the stop of the route
// to the next start, with the same deadline.
func TestASecondRestartNeitherExtendsNorLosesTheGraceOfAReport(t *testing.T) {
	for name, end := range map[string]func(*harness){
		"a signal":             (*harness).stop,
		"the daemon by itself": func(h *harness) { h.d.Stop("upgrade"); h.stop() },
	} {
		for _, passed := range []bool{false, true} {
			t.Run(name+map[bool]string{false: ", back in time", true: ", back after the deadline"}[passed], func(t *testing.T) {
				r := newReportRig(t, 10*time.Minute)
				r.h.start()
				call := func(agent int, token string) {
					t.Helper()
					svc := r.as(t, int(r.execs[agent-1].Evidence.PID))
					if _, err := svc.Ack(testCtxD(t), &daemonv1.NoticeServiceAckRequest{Id: fmt.Sprintf("n-%d", agent), Token: token, Outcome: notice.OutcomeCompleted, Record: "wrote the report"}); err != nil {
						t.Fatal(err)
					}
				}
				call(1, reportToken)
				first, second := r.final(t, 1), r.final(t, 2)
				if !inTime(first) || !r.moved(second) {
					t.Fatalf("%+v\n%+v", first, second)
				}
				r.waits(t)
				end(r.h)
				r.edit(t, func(c store.Conn) error {
					if passed {
						second.Deadline = time.Now().Add(-time.Second)
						return noticeTx{c}.PutNotice(second)
					}
					return nil
				})
				r.h.start()
				if !passed {
					r.waits(t)
					got, err := r.as(t, int(r.execs[1].Evidence.PID)).Read(testCtxD(t), &daemonv1.NoticeServiceReadRequest{Id: "n-2"})
					if err != nil || got.GetToken() == "" {
						t.Fatalf("%+v %v", got, err)
					}
					call(2, got.GetToken())
				}
				r.goneOn(t)
				again, still := r.final(t, 1), r.final(t, 2)
				if !again.Deadline.Equal(first.Deadline) || !still.Deadline.Equal(second.Deadline) || !inTime(again) || inTime(still) == passed {
					t.Errorf("%+v\n%+v", again, still)
				}
			})
		}
	}
}

// waits waits until the stop of the route waits for the reports.
func (r *reportRig) waits(t *testing.T) {
	t.Helper()
	for end := time.Now().Add(30 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		op, err := r.h.d.ops.Get(r.stop)
		if err != nil {
			t.Fatal(err)
		}
		if op.State == ops.OpRunning && op.Steps[0].State == ops.StepIntended {
			return
		}
		if op.State != ops.OpRunning || time.Now().After(end) {
			t.Fatalf("the stop does not wait: %s %q", op.State, op.Reason)
		}
	}
}

// A signal ends the background work before the daemon drains its routes, and by the
// cause of a planned stop.
func TestASignalEndsTheBackgroundWorkAtOnce(t *testing.T) {
	h := newAccountHarness(t)
	h.stop()
	reached := false
	h.cfg.Crash = func(point string) {
		if point != "stop.routes" {
			return
		}
		reached = true
		h.d.mu.Lock()
		work := h.d.opsCtx
		h.d.mu.Unlock()
		select {
		case <-work.Done():
			if cause := context.Cause(work); !errors.Is(cause, ops.ErrShutdown) {
				t.Errorf("its cause: %v", cause)
			}
		case <-time.After(5 * time.Second):
			t.Error("it goes on")
		}
	}
	h.start()
	for end := time.Now().Add(30 * time.Second); ; time.Sleep(time.Millisecond) {
		h.d.mu.Lock()
		begun := h.d.opsCtx != nil
		h.d.mu.Unlock()
		if begun {
			break
		}
		if time.Now().After(end) {
			t.Fatal("the background work does not begin")
		}
	}
	h.stop()
	if !reached {
		t.Error("the stop did not come to its routes")
	}
}

// Only a stop that still waits, in an operation that runs, gives its agents time.
func TestARestartMovesNoOtherDeadline(t *testing.T) {
	r := newReportRig(t, 10*time.Minute)
	state := func(state string) func(*testing.T) {
		return func(t *testing.T) { r.exec(t, "UPDATE operations SET state = ? WHERE id = ?", state, r.stop) }
	}
	control := filepath.Join(r.folder(), ".control", "start-1")
	for _, c := range []struct {
		name   string
		before func(*testing.T)
		says   string
	}{
		{name: "a person has to decide about the stop", before: state("stopped")},
		{name: "the stop is in conflict", before: state("conflict")},
		{name: "the stop failed", before: state("failed")},
		{name: "the stop is done", before: state("done")},
		{name: "nobody can say whether the wait ended", says: "final reports: the time that this daemon was down counts against the agents of the stop " + r.stop,
			before: func(t *testing.T) {
				state("running")(t)
				if err := errors.Join(os.MkdirAll(filepath.Dir(control), 0o700), os.WriteFile(control, nil, 0o600)); err != nil {
					t.Fatal(err)
				}
			}},
		{name: "the wait ended, and the journal does not say so yet", before: func(t *testing.T) {
			state("running")(t)
			if err := errors.Join(os.RemoveAll(control), os.MkdirAll(control, 0o700), os.WriteFile(filepath.Join(control, "reports-1.done"), nil, 0o600)); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			c.before(t)
			log := r.serveOnce(t, false)
			for agent := 1; agent <= 2; agent++ {
				if n := r.final(t, agent); r.moved(n) {
					t.Errorf("%+v", n)
				}
			}
			if got := strings.Contains(log, "final reports:"); got != (c.says != "") || !strings.Contains(log, c.says) {
				t.Errorf("the log:\n%s", log)
			}
		})
	}
}

// A stop that nobody can read takes no time from the agents of another one.
func TestARestartSkipsOnlyTheStopThatCannotBeRead(t *testing.T) {
	r := newReportRig(t, 10*time.Minute)
	r.edit(t, func(c store.Conn) error {
		e := ops.NewEngine(c, ops.Options{Effects: route.Effects(route.Deps{})})
		for range 8 { // Before the other one and behind it, whatever their ids are.
			if _, err := e.Submit(context.Background(), ops.Spec{Kind: "route.stop", Plan: "stop a route",
				Steps: []ops.StepSpec{{Name: "wait for the reports", Effect: "core.reports", Key: "core-reports", Spec: "{}"}}}); err != nil {
				return err
			}
		}
		return nil
	})
	log := r.serveOnce(t, false)
	if n := r.final(t, 1); !r.moved(n) || strings.Count(log, "final reports:") != 8 {
		t.Errorf("%+v\n%s", n, log)
	}
}

// serveOnce lets a daemon do what it does first when it serves, and nothing of what
// comes behind that. It leaves the daemon open for reads until the test ends.
func (r *reportRig) serveOnce(t *testing.T, inspect bool) string {
	t.Helper()
	log := &logLines{}
	cfg := r.h.cfg
	cfg.Log, cfg.Inspect = log.add, inspect
	d := New(cfg)
	if err := d.Start(); err != nil {
		t.Fatal(err)
	}
	r.h.d = d
	t.Cleanup(func() { d.Stop("stop") })
	d.moveReportDeadlines()
	return log.String()
}

// The one move belongs to a daemon that serves agents, and one that does not serve
// takes no report either: it would count against the old deadline for good.
func TestADaemonThatWillNotServeAgentsMovesNoDeadline(t *testing.T) {
	for _, c := range []struct {
		name    string
		inspect bool
		before  func(*Daemon, context.CancelFunc)
	}{
		{name: "it only shows its state", inspect: true},
		{name: "its start is cancelled", before: func(_ *Daemon, cancel context.CancelFunc) { cancel() }},
		{name: "it is stopping", before: func(d *Daemon, _ context.CancelFunc) { d.beginStop() }},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newReportRig(t, 10*time.Minute)
			ack := &daemonv1.NoticeServiceAckRequest{Id: "n-1", Token: reportToken, Outcome: notice.OutcomeCompleted, Record: "wrote the report"}
			answered := make(chan error, 1)
			cfg := r.h.cfg
			cfg.Inspect = c.inspect
			cfg.Crash = func(point string) {
				if point != "stop.routes" || c.inspect {
					return
				}
				select { // The stop waits here for as long as the agent has no answer.
				case err := <-answered:
					if err == nil {
						t.Error("a daemon that does not serve took a report")
					}
				case <-time.After(10 * time.Second):
					t.Error("the agent was not turned away")
				}
			}
			d := New(cfg)
			if err := d.Start(); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if !c.inspect {
				one := r.as(t, int(r.execs[0].Evidence.PID))
				go func() { _, err := one.Ack(testCtxD(t), ack); answered <- err }()
				time.Sleep(100 * time.Millisecond) // It waits in the open socket.
				c.before(d, cancel)
			}
			served := make(chan error, 1)
			go func() { served <- d.Serve(ctx) }()
			if c.inspect {
				time.Sleep(100 * time.Millisecond)
				cancel()
			}
			select {
			case err := <-served:
				if err != nil {
					t.Error(err)
				}
			case <-time.After(30 * time.Second):
				t.Fatal("the daemon does not end")
			}
			for _, socket := range []string{r.sock, SocketPath(r.h.ph)} {
				if exists(socket) {
					t.Errorf("%s is left behind", socket)
				}
			}
			for name, held := range map[string]func() (bool, error){
				"account": func() (bool, error) { return accountLockState(r.h.home) },
				"state":   func() (bool, error) { return stateLockState(r.h.ph) },
			} {
				if left, err := held(); left || err != nil {
					t.Errorf("the lock of the %s: %v %v", name, left, err)
				}
			}
			r.edit(t, func(c store.Conn) error {
				n, _, err := noticeTx{c}.NoticeByID("n-1")
				if err == nil && (r.moved(n) || n.State != notice.StateClaimed) {
					t.Errorf("%+v", n)
				}
				return err
			})

			r.h.start()
			if _, err := r.as(t, int(r.execs[0].Evidence.PID)).Ack(testCtxD(t), ack); err != nil {
				t.Fatal(err)
			}
			if n := r.final(t, 1); !inTime(n) {
				t.Errorf("the next start gives the grace: %+v", n)
			}
		})
	}
}

// Either every deadline moves or none, and the daemon serves without the move.
func TestADaemonServesWhenADeadlineCannotBeMoved(t *testing.T) {
	r := newReportRig(t, 10*time.Minute)
	r.exec(t, "CREATE TRIGGER refuse BEFORE UPDATE ON notices WHEN NEW.id = 'n-2' BEGIN SELECT RAISE(ABORT, 'refused'); END")
	log := &logLines{}
	r.h.cfg.Log = log.add
	r.h.start()
	one := r.as(t, int(r.execs[0].Evidence.PID))
	if _, err := one.Ack(testCtxD(t), &daemonv1.NoticeServiceAckRequest{Id: "n-1", Token: reportToken, Outcome: notice.OutcomeCompleted, Record: "wrote the report"}); err != nil {
		t.Fatal(err)
	}
	r.goneOn(t)
	first, second := r.final(t, 1), r.final(t, 2)
	if r.moved(first) || r.moved(second) || first.State != notice.StateHandled || inTime(first) {
		t.Errorf("%+v\n%+v", first, second)
	}
	if got := log.String(); strings.Count(got, "final reports: the time that this daemon was down counts against the agents of a stop: ") != 1 {
		t.Errorf("the log:\n%s", got)
	}
}
