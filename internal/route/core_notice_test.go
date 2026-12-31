package route_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/notice"
	"github.com/arafathusayn/herdsman/internal/ops"
	"github.com/arafathusayn/herdsman/internal/route"
	"github.com/arafathusayn/herdsman/internal/runtime"
)

// startCore drives a core start to done with an attested shell.
func startCore(t *testing.T, r *coreRig, e *ops.Engine, q route.UpRequest) (*route.UpPlan, *ops.Operation) {
	t.Helper()
	p := r.plan(q)
	op := drive(t, e, p.Spec)
	r.attestShell(p.Key)
	for op.State != ops.OpDone {
		if err := route.Continue(e, r.callers, p, op, nil); err != nil {
			t.Fatal(err)
		}
		var err error
		if op, err = e.Drive(context.Background(), op.ID); err != nil {
			t.Fatal(err)
		}
		if op.State == ops.OpFailed {
			t.Fatalf("start failed: %q", lastError(op))
		}
	}
	start, err := e.Get(op.ID)
	if err != nil {
		t.Fatal(err)
	}
	return p, start
}

func (r *coreRig) execByRole(t *testing.T, role string) runtime.Execution {
	t.Helper()
	all, err := r.w.Records.List(context.Background(), r.repo, "harbor")
	if err != nil {
		t.Fatal(err)
	}
	var out runtime.Execution
	for _, x := range all {
		if x.Role == role && x.Desired == runtime.DesiredRunning {
			out = x
		}
	}
	if out.ID == "" {
		t.Fatalf("no running %s in %+v", role, all)
	}
	return out
}

func controlPlan(t *testing.T, start *ops.Operation, v route.Verb, gen int, edit func(*route.ControlRequest)) *route.ControlPlan {
	t.Helper()
	q := route.ControlRequest{Verb: v, Start: start, Generation: gen, Date: "2026-11-11"}
	if edit != nil {
		edit(&q)
	}
	plan, err := route.PlanControl(context.Background(), q)
	if err != nil {
		t.Fatal(err)
	}
	return plan
}

// A resume marks an agent as one without work only when the journal shows that
// its start still waits for the approval. Any other history leaves it unmarked,
// and a refused delivery is then an error.
func TestAResumeMarksOnlyAnAgentWhoseStartWaits(t *testing.T) {
	r := newCoreRig(t)
	e, done := r.engine()
	defer done()
	p := r.plan(r.request())
	start := drive(t, e, p.Spec)
	enroll, brief := stepWith(t, p.Spec, "core.enroll"), stepWith(t, p.Spec, "core.brief")
	if start.State != ops.OpStopped || start.Steps[brief].State != ops.StepPending {
		t.Fatalf("the start: %s: %s", start.State, start.Reason)
	}
	changed := func(edit func(op *ops.Operation)) *ops.Operation {
		op := *start
		op.Steps = slices.Clone(start.Steps)
		edit(&op)
		return &op
	}
	for name, c := range map[string]struct {
		start  *ops.Operation
		other  *ops.Operation
		marked bool
	}{
		"waits":                         {start: start, marked: true},
		"waits at the approval":         {start: changed(func(op *ops.Operation) { op.Steps[enroll].State = ops.StepIntended }), marked: true},
		"approved":                      {start: changed(func(op *ops.Operation) { op.Steps[enroll].State = ops.StepDone })},
		"perhaps briefed":               {start: changed(func(op *ops.Operation) { op.Steps[brief].State = ops.StepIntended })},
		"done":                          {start: changed(func(op *ops.Operation) { op.State = ops.OpDone })},
		"failed":                        {start: changed(func(op *ops.Operation) { op.State = ops.OpFailed })},
		"without an approval step":      {start: changed(func(op *ops.Operation) { op.Steps = op.Steps[:enroll] })},
		"approved in another operation": {start: start, other: changed(func(op *ops.Operation) { op.ID, op.Steps[enroll].State = "another", ops.StepDone })},
		"briefed in another operation":  {start: start, other: changed(func(op *ops.Operation) { op.ID, op.Steps[brief].State = "another", ops.StepDone })},
	} {
		plan := controlPlan(t, c.start, route.VerbResume, 2, func(q *route.ControlRequest) {
			q.From, q.Earlier = route.ControlPaused, []*ops.Operation{c.start}
			if c.other != nil {
				q.Earlier = append(q.Earlier, c.other)
			}
		})
		if got := strings.Contains(plan.Spec.Steps[stepWith(t, plan.Spec, "core.resume")].Spec, `"unapproved":"`); got != c.marked {
			t.Errorf("%s: marked %t", name, got)
		}
	}
}

// holder is an agent's background `herdsman notice wait`, polled until ctx
// ends; report says whether it claims and acknowledges a final report.
type holder struct {
	mu      sync.Mutex
	answers []notice.WaitAnswer
}

func (h *holder) hold(ctx context.Context, svc *notice.Service, e runtime.Execution, id string, report bool) {
	var gen int64
	after := ""
	for ctx.Err() == nil {
		a, err := svc.Wait(ctx, e, notice.WaitRequest{WaitID: id, Generation: gen, After: after})
		if err != nil {
			time.Sleep(5 * time.Millisecond)
			continue
		}
		if a.Answer == notice.AnswerReplaced || a.Answer == notice.AnswerStopped {
			return
		}
		gen = a.Generation
		if a.Answer != notice.AnswerNotice && a.Answer != notice.AnswerRecovery {
			continue
		}
		h.mu.Lock()
		h.answers = append(h.answers, a)
		h.mu.Unlock()
		after = a.Notice.ID
		if report && a.Notice.Kind == notice.KindFinalReport {
			got, err := svc.Read(ctx, e, a.Notice.ID)
			if err == nil && got.Token != "" {
				_, _ = svc.Ack(ctx, e, a.Notice.ID, got.Token, notice.OutcomeCompleted, "wrote the report")
			}
		}
	}
}

func (h *holder) answer(i int) notice.WaitAnswer {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.answers[i]
}

func (h *holder) kinds() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []string
	for _, a := range h.answers {
		out = append(out, a.Answer+":"+a.Notice.Kind)
	}
	return out
}

func waitUntil(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Wake without input: Claude's start line has it hold a background wait, and
// its first brief reaches it through that wait with nothing typed.
// Stop reports and interrupt discipline: a stop asks every execution that
// holds a wait for its final report, waits for the reports or their
// deadline with nothing typed, interrupts only what is still in a turn,
// once, and records each execution's report outcome.
func TestCoreStopReportsAndInterruptDiscipline(t *testing.T) {
	r := newCoreRig(t)
	r.w.OpenApp()
	e, closeDB := r.engine()
	defer closeDB()
	p, start := startCore(t, r, e, r.request())
	svc := r.w.Notices
	adjutant, orchestrator := r.execByRole(t, "adjutant"), r.execByRole(t, "orchestrator")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var ha, ho holder
	go ha.hold(ctx, svc, adjutant, "wait-a", true)
	go ho.hold(ctx, svc, orchestrator, "wait-o", false)
	waitUntil(t, "both briefs to wake their agents", func() bool {
		return len(ha.kinds()) > 0 && len(ho.kinds()) > 0
	})
	if got := ha.kinds()[0]; got != "notice:brief" {
		t.Fatalf("adjutant's first wake: %s", got)
	}
	// The adjutant handles its brief and rests; the orchestrator claims its
	// brief and is still in that turn when the stop comes.
	brief := ha.answer(0).Notice
	got, err := svc.Read(ctx, adjutant, brief.ID)
	if err != nil || !strings.Contains(got.Content, "herdsman adjutant --name") {
		t.Fatalf("adjutant's brief: %+v %v", got, err)
	}
	if _, err := svc.Ack(ctx, adjutant, brief.ID, got.Token, notice.OutcomeCompleted, "briefed"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Read(ctx, orchestrator, ho.answer(0).Notice.ID); err != nil {
		t.Fatal(err)
	}

	op := drive(t, e, controlPlan(t, start, route.VerbStop, 1, func(q *route.ControlRequest) { q.Grace = 700 * time.Millisecond }).Spec)
	if op.State != ops.OpDone {
		t.Fatalf("stop: %s %q", op.State, lastError(op))
	}
	rec, _ := route.ReadControlRecord(p.Folder)
	statuses := map[string]string{}
	for _, row := range rec.Agents {
		statuses[row.Name] = row.Status
	}
	if s := statuses[adjutant.Agent]; !strings.HasPrefix(s, notice.ReportReported) {
		t.Errorf("adjutant: %q", s)
	}
	if s := statuses[orchestrator.Agent]; !strings.HasPrefix(s, notice.ReportTimeout+" (unclaimed)") {
		t.Errorf("orchestrator: %q", s)
	}
	if n := r.w.Core.Calls("terminal.interrupt"); n != 1 {
		t.Errorf("interrupts = %d, want 1 (the orchestrator in its turn)", n)
	}
	if n := len(r.w.EventsOf("report_outcome")); n != 2 {
		t.Errorf("report_outcome events = %d", n)
	}
	// No automated submit: nothing on the core path typed or keyed.
	for _, m := range []string{"terminal.send", "terminal.keys"} {
		if n := r.w.Core.Calls(m); n != 0 {
			t.Errorf("%s called %d times", m, n)
		}
	}
	// After the stop, nothing is served to the stopped executions.
	for _, x := range []runtime.Execution{adjutant, orchestrator} {
		list, _ := svc.List(x.ID)
		for _, n := range list {
			if n.State == notice.StateIssued || n.State == notice.StateClaimed {
				t.Errorf("%s left %s %s", x.Agent, n.Kind, n.State)
			}
		}
	}
}

// An execution that holds no wait cannot be asked: its report is
// unavailable at once, and the stop does not wait for it.
func TestCoreStopWithoutAWaitIsUnavailable(t *testing.T) {
	r := newCoreRig(t)
	r.w.OpenApp()
	e, closeDB := r.engine()
	defer closeDB()
	q := r.request()
	q.NoAdjutant = true
	p, start := startCore(t, r, e, q)
	orchestrator := r.execByRole(t, "orchestrator")
	began := time.Now()
	op := drive(t, e, controlPlan(t, start, route.VerbStop, 1, func(q *route.ControlRequest) { q.Grace = time.Minute }).Spec)
	if op.State != ops.OpDone || time.Since(began) > 30*time.Second {
		t.Fatalf("stop: %s %q after %s", op.State, lastError(op), time.Since(began))
	}
	rec, _ := route.ReadControlRecord(p.Folder)
	if len(rec.Agents) != 1 || !strings.HasPrefix(rec.Agents[0].Status, notice.ReportUnavailable+" ("+"not_waiting") {
		t.Fatalf("row: %+v (%s)", rec.Agents, orchestrator.Agent)
	}
	if n := r.w.Core.Calls("terminal.interrupt"); n != 0 {
		t.Errorf("an agent at rest was interrupted %d times", n)
	}
}

// Stop reports across a daemon restart: the daemon was away past the deadline of a
// report. Before it serves an agent it moves that deadline once, by one grace, and
// the stop goes on whenever it is its turn. What the agent acknowledges by then
// counts, and what comes later does not.
func TestCoreStopReportsSurviveADaemonRestart(t *testing.T) {
	for name, c := range map[string]struct{ first, late bool }{
		"the agent reports first":                     {first: true},
		"the stop goes on first":                      {},
		"the agent is late, and the stop still later": {first: true, late: true},
	} {
		t.Run(name, func(t *testing.T) { stopAcrossARestart(t, c.first, c.late) })
	}
}

func stopAcrossARestart(t *testing.T, agentFirst, late bool) {
	r := newCoreRig(t)
	r.w.OpenApp()
	first, closeFirst := r.engine()
	q := r.request()
	q.NoAdjutant = true
	p, start := startCore(t, r, first, q)
	orchestrator := r.execByRole(t, "orchestrator")
	ctx, cancel := context.WithCancel(context.Background())
	var h holder
	go h.hold(ctx, r.w.Notices, orchestrator, "wait-1", false)
	waitUntil(t, "the first wait", func() bool { return r.w.Notices.Holding(orchestrator.ID) })

	// The stop goes on as soon as the report is there, so a long grace costs
	// nothing, and a slow machine does not pass it.
	const grace = 10 * time.Minute
	plan := controlPlan(t, start, route.VerbStop, 1, func(q *route.ControlRequest) { q.Grace = grace })
	reports := -1
	for i, s := range plan.Spec.Steps {
		if s.Key == "core-reports" {
			reports = i
		}
	}
	r.crashOn = "step:" + itoa(reports) + ":intended"
	crashDriveIfReached(t, first, plan.Spec)
	closeFirst()
	r.crashOn = ""
	cancel()

	// The daemon comes back: a new notice service on the same store, with
	// its own boot.
	svc := r.w.NewNotices(notice.Config{Poll: 200 * time.Millisecond, GenerationGap: time.Millisecond, Boot: "boot-2"})
	r.w.Notices = svc
	final := func() notice.Notice {
		list, err := svc.FinalReports(orchestrator.Repo, orchestrator.Route)
		if err != nil || len(list) != 1 {
			t.Fatalf("one final report: %+v %v", list, err)
		}
		return list[0]
	}
	passed := func() {
		n := final()
		n.Deadline = time.Now().Add(-time.Second)
		if err := r.w.NoticeStore.Tx(func(tx notice.Tx) error { return tx.PutNotice(n) }); err != nil {
			t.Fatal(err)
		}
	}
	passed()
	second, closeSecond := r.engine()
	defer closeSecond()
	running, err := second.Running()
	if err != nil || len(running) != 1 {
		t.Fatalf("the stop is the one running operation: %+v %v", running, err)
	}
	stop, waits, err := route.AwaitsReports(running[0])
	if err != nil || !waits {
		t.Fatalf("the stop waits for its report: %+v %v", stop, err)
	}
	back := time.Now()
	if err := svc.MoveDeadlines([]notice.Stop{stop}); err != nil {
		t.Fatal(err)
	}
	moved := final()
	if !moved.DeadlineMoved || moved.Deadline.Before(back.Add(grace)) {
		t.Fatalf("the report has one grace from the restart: %+v", moved)
	}

	ctx2, cancel2 := context.WithCancel(context.Background())
	var h2 holder
	var agent sync.WaitGroup
	defer agent.Wait()
	defer cancel2()
	if late {
		// It claims in time, and does not end in time.
		got, err := svc.Read(ctx2, orchestrator, moved.ID)
		if err != nil || got.Token == "" {
			t.Fatalf("%+v %v", got, err)
		}
		passed()
		moved = final()
		if _, err := svc.Ack(ctx2, orchestrator, moved.ID, got.Token, notice.OutcomeCompleted, "wrote the report"); err != nil {
			t.Fatal(err)
		}
	} else {
		agent.Go(func() { h2.hold(ctx2, svc, orchestrator, "wait-2", true) })
	}
	if agentFirst {
		waitUntil(t, "the report", func() bool { return final().State == notice.StateHandled })
	}
	if err := second.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	op, err := second.Drive(context.Background(), stop.Op)
	if err != nil || op.State != ops.OpDone {
		t.Fatalf("stop after the restart: %v %s %q", err, op.State, lastError(op))
	}
	if n := final(); n.State != notice.StateHandled || !n.Deadline.Equal(moved.Deadline) {
		t.Fatalf("the report is handled, and the stop leaves its deadline: %+v", n)
	}
	want := notice.ReportReported + " "
	if late {
		want = notice.ReportTimeout + " "
	}
	rec, _ := route.ReadControlRecord(p.Folder)
	if len(rec.Agents) != 1 || !strings.HasPrefix(rec.Agents[0].Status, want) {
		t.Fatalf("row: %+v, not %s", rec.Agents, want)
	}
	if stop, waits, err := route.AwaitsReports(op); waits || err != nil {
		t.Errorf("a stop that ended waits for no report: %+v %v", stop, err)
	}
}

// Which operations wait for final reports: a stop and a forced delete, until the
// journal or the file of the wait says that the wait ended. When the file cannot be
// looked for, nobody can say.
func TestAwaitsReports(t *testing.T) {
	r := newCoreRig(t)
	r.w.OpenApp()
	e, closeDB := r.engine()
	defer closeDB()
	q := r.request()
	q.NoAdjutant = true
	p, start := startCore(t, r, e, q)
	control := filepath.Join(p.Folder, ".control", start.ID)
	marker := filepath.Join(control, "reports-1.done")
	for name, c := range map[string]struct {
		verb   route.Verb
		before func(*ops.Operation)
		waits  bool
		fails  bool
	}{
		"a stop":          {verb: route.VerbStop, waits: true},
		"a forced delete": {verb: route.VerbDelete, waits: true},
		"a pause":         {verb: route.VerbPause},
		"its step is done": {verb: route.VerbStop, before: func(op *ops.Operation) {
			for i := range op.Steps {
				op.Steps[i].State = ops.StepDone
			}
		}},
		"only its file says that it ended": {verb: route.VerbStop, before: func(*ops.Operation) {
			if err := errors.Join(os.MkdirAll(control, 0o700), os.WriteFile(marker, nil, 0o600)); err != nil {
				t.Fatal(err)
			}
		}},
		"its file cannot be looked for": {verb: route.VerbStop, fails: true, before: func(*ops.Operation) {
			// A file in the place of the folder: neither there nor surely absent.
			if err := errors.Join(os.RemoveAll(control), os.MkdirAll(filepath.Dir(control), 0o700), os.WriteFile(control, nil, 0o600)); err != nil {
				t.Fatal(err)
			}
		}},
		"its step cannot be read": {verb: route.VerbStop, fails: true, before: func(op *ops.Operation) {
			for i := range op.Steps {
				op.Steps[i].Spec = "{"
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			if err := os.RemoveAll(control); err != nil {
				t.Fatal(err)
			}
			plan := controlPlan(t, start, c.verb, 1, func(q *route.ControlRequest) { q.Force = c.verb == route.VerbDelete })
			op := &ops.Operation{ID: "op-1", Kind: plan.Spec.Kind}
			for i, s := range plan.Spec.Steps {
				op.Steps = append(op.Steps, ops.Step{StepSpec: s, OpID: op.ID, Ordinal: i, State: ops.StepPending})
			}
			if c.before != nil {
				c.before(op)
			}
			got, waits, err := route.AwaitsReports(op)
			want := notice.Stop{}
			if c.waits {
				want = notice.Stop{Repo: r.repo, Route: "harbor", Op: "op-1"}
			}
			if got != want || waits != c.waits || (err != nil) != c.fails {
				t.Fatalf("%+v %v %v", got, waits, err)
			}
		})
	}
}

// Pause and resume by adapter: a pause holds the route, interrupts a Claude
// turn once and an agent at rest never; the resume lifts the hold and the
// interrupted claim comes back to its wait as a recovery answer.
func TestCorePauseInATurnAndResume(t *testing.T) {
	r := newCoreRig(t)
	r.w.OpenApp()
	e, closeDB := r.engine()
	defer closeDB()
	q := r.request()
	q.NoAdjutant = true
	_, start := startCore(t, r, e, q)
	svc := r.w.Notices
	orchestrator := r.execByRole(t, "orchestrator")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var h holder
	go h.hold(ctx, svc, orchestrator, "wait-1", false)
	waitUntil(t, "the brief", func() bool { return len(h.kinds()) > 0 })
	brief := h.answer(0).Notice
	if _, err := svc.Read(ctx, orchestrator, brief.ID); err != nil {
		t.Fatal(err)
	}
	r.w.Core.SetStatus(orchestrator.TerminalAddress, "working")

	if op := drive(t, e, controlPlan(t, start, route.VerbPause, 1, nil).Spec); op.State != ops.OpDone {
		t.Fatalf("pause: %s %q", op.State, lastError(op))
	}
	if n := r.w.Core.Calls("terminal.interrupt"); n != 1 {
		t.Fatalf("interrupts = %d, want 1", n)
	}
	if rs, _ := svc.RouteState(r.repo, "harbor"); !rs.Held {
		t.Fatal("the pause did not hold the route")
	}
	// Under the hold nothing new is served.
	if _, err := svc.Issue(ctx, notice.IssueRequest{Key: "t:held", Kind: notice.KindDispatch, Execution: orchestrator.ID, Content: "x", Issuer: "op-t"}); notice.GateOf(err) != notice.GateHeld {
		t.Fatalf("issue under a hold: %v", err)
	}

	r.w.Core.SetStatus(orchestrator.TerminalAddress, "idle")
	if op := drive(t, e, controlPlan(t, start, route.VerbResume, 2, func(q *route.ControlRequest) { q.From = route.ControlPaused }).Spec); op.State != ops.OpDone {
		t.Fatalf("resume: %s %q", op.State, lastError(op))
	}
	if rs, _ := svc.RouteState(r.repo, "harbor"); rs.Held {
		t.Fatal("the resume left the hold")
	}
	waitUntil(t, "the recovery answer", func() bool {
		for _, k := range h.kinds() {
			if k == "recovery:brief" {
				return true
			}
		}
		return false
	})
	if n := r.w.Core.Calls("terminal.interrupt"); n != 1 {
		t.Errorf("interrupts after resume = %d", n)
	}
	for _, m := range []string{"terminal.send", "terminal.keys"} {
		if n := r.w.Core.Calls(m); n != 0 {
			t.Errorf("%s called %d times", m, n)
		}
	}
}

// A resume that an earlier version journaled does not name the launches whose
// work it carries on. They come from the journal, and while that cannot be read
// the resume waits for a person. A resume that names none carries on nothing.
func TestCoreResumeOfAnEarlierVersionFindsTheWorkLeft(t *testing.T) {
	for _, c := range []struct {
		name         string
		predecessors any
		unread       bool
		carries      bool
	}{
		{name: "no list", carries: true},
		{name: "no list, journal not readable at first", unread: true, carries: true},
		{name: "an empty list", predecessors: []string{}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newCoreRig(t)
			r.w.OpenApp()
			e, closeDB := r.engine()
			defer closeDB()
			q := r.request()
			q.NoAdjutant = true
			p, start := startCore(t, r, e, q)
			old := r.execByRole(t, "orchestrator")
			brief, err := r.w.Notices.Read(t.Context(), old, "")
			if err != nil || brief.Token == "" || brief.Notice.Kind != notice.KindBrief {
				t.Fatalf("claim the brief: %+v %v", brief, err)
			}
			order := notice.IssueRequest{Key: "order", Kind: notice.KindDispatch, Execution: old.ID, Content: "the pending order", Issuer: "op-t"}
			if _, err := r.w.Notices.Issue(t.Context(), order); err != nil {
				t.Fatal(err)
			}
			if op := drive(t, e, controlPlan(t, start, route.VerbStop, 1, nil).Spec); op.State != ops.OpDone {
				t.Fatalf("stop: %s %q", op.State, lastError(op))
			}

			spec := controlPlan(t, start, route.VerbResume, 2, func(q *route.ControlRequest) { q.From = route.ControlStopped }).Spec
			i := stepWith(t, spec, "core.brief")
			var fields map[string]any
			if err := json.Unmarshal([]byte(spec.Steps[i].Spec), &fields); err != nil {
				t.Fatal(err)
			}
			launch := fields["core"].(map[string]any)
			if launch["predecessors"] == nil {
				t.Fatal("the resume names no predecessors")
			}
			delete(launch, "predecessors")
			if c.predecessors != nil {
				launch["predecessors"] = c.predecessors
			}
			raw, err := json.Marshal(fields)
			if err != nil {
				t.Fatal(err)
			}
			spec.Steps[i].Spec = string(raw)

			if c.unread {
				r.unread = errors.New("the journal is locked")
			}
			op := drive(t, e, spec)
			waited := false
			for n := 0; n < 7 && op.State == ops.OpStopped; n++ {
				if op.Steps[i].State != ops.StepPending {
					waited = true
					if !strings.Contains(op.Reason, "the journal is locked") || !strings.Contains(op.Reason, "herdsman resume harbor again") {
						t.Fatalf("the resume says: %s", op.Reason)
					}
					r.unread = nil
				}
				r.attestShell(p.Key)
				if err := route.ResolveHalted(e, op); err != nil {
					t.Fatal(err)
				}
				if op, err = e.Drive(t.Context(), op.ID); err != nil {
					t.Fatal(err)
				}
			}
			if op.State != ops.OpDone || waited != c.unread {
				t.Fatalf("the resume: %s, waited for the journal %v: %s", op.State, waited, lastError(op))
			}

			got, err := r.w.Notices.List(r.execByRole(t, "orchestrator").ID)
			if err != nil {
				t.Fatal(err)
			}
			briefs, orders := 0, 0
			for _, n := range got {
				switch n.Kind {
				case notice.KindBrief:
					briefs++
					if carried := strings.Contains(n.Previous, brief.Notice.ID); carried != c.carries {
						t.Errorf("the brief carries on %q", n.Previous)
					}
				case notice.KindDispatch:
					orders++
				}
			}
			if briefs != 1 || (orders == 1) != c.carries || orders > 1 {
				t.Errorf("the new agent has %d briefs and %d orders", briefs, orders)
			}
		})
	}
}

// Wait capacity: a launch that could not hold its wait is refused in
// preflight, before any terminal starts.
func TestCoreLaunchBeyondTheWaitBudgetIsRefused(t *testing.T) {
	r := newCoreRig(t)
	r.w.OpenApp()
	r.w.Notices = r.w.NewNotices(notice.Config{MaxWaits: 1})
	e, closeDB := r.engine()
	defer closeDB()
	p := r.plan(r.request())
	r.attestShell(p.Key)
	op := drive(t, e, p.Spec)
	for range 4 {
		if op.State != ops.OpStopped || strings.Contains(lastError(op), "wait_budget") {
			break
		}
		if err := route.Continue(e, r.callers, p, op, nil); err != nil {
			t.Fatal(err)
		}
		var err error
		if op, err = e.Drive(context.Background(), op.ID); err != nil {
			t.Fatal(err)
		}
	}
	if !strings.Contains(lastError(op), "wait_budget") {
		t.Fatalf("second launch: %s %q", op.State, lastError(op))
	}
	if live := len(r.w.Core.Live()); live != 1 {
		t.Fatalf("terminals = %d, want 1", live)
	}
}
