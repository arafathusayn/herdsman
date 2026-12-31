package route_test

import (
	"context"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/herdr"
	"github.com/arafathusayn/herdsman/internal/notice"
	"github.com/arafathusayn/herdsman/internal/ops"
	"github.com/arafathusayn/herdsman/internal/route"
)

// failingAfter is spec cut after step last, with a step that fails in place of
// the rest.
func failingAfter(t *testing.T, spec ops.Spec, last int) ops.Spec {
	t.Helper()
	var fields map[string]any
	if err := json.Unmarshal([]byte(spec.Steps[0].Spec), &fields); err != nil {
		t.Fatal(err)
	}
	fields["folder"] = "/dev/null/route"
	raw, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	spec.Steps = append(append([]ops.StepSpec{}, spec.Steps[:last+1]...),
		ops.StepSpec{Name: "fail", Effect: "route.folder", Key: "fail", Spec: string(raw), Retry: ops.RetryIdempotent})
	return spec
}

// unowned makes spec one of a version that did not name its records' owner.
func unowned(t *testing.T, spec ops.Spec) ops.Spec {
	t.Helper()
	spec.Steps = append([]ops.StepSpec{}, spec.Steps...)
	for i := range spec.Steps {
		var fields map[string]any
		if err := json.Unmarshal([]byte(spec.Steps[i].Spec), &fields); err != nil {
			t.Fatal(err)
		}
		delete(fields, "start")
		raw, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		spec.Steps[i].Spec = string(raw)
	}
	return spec
}

func retried(t *testing.T, spec ops.Spec, failed *ops.Operation, n int) ops.Spec {
	t.Helper()
	next, err := route.Retry(spec, failed, false)
	if err != nil {
		t.Fatal(err)
	}
	next.Key += "#" + itoa(n)
	return next
}

// The agents and services of a failed start still run when up is run again, so
// nothing a failed start sent goes a second time, however often it fails.
func TestARetryOfAFailedStartSendsNothingTwice(t *testing.T) {
	sends := map[string]bool{"route.attach": true, "route.brief": true, "route.service": true, "route.handshake": true}
	probe := newRig(t)
	steps := probe.plan(probe.request("claude --model opus", "codex")).Spec.Steps
	tried := 0
	for i, st := range steps {
		if !sends[st.Effect] {
			continue
		}
		tried++
		for _, older := range []bool{false, true} {
			name := st.Key
			if older {
				name += " of an older version"
			}
			t.Run(name, func(t *testing.T) {
				r := newRig(t)
				e, done := r.engine()
				defer done()
				up := func() *route.UpPlan {
					p := r.plan(r.request("claude --model opus", "codex"))
					r.attest(p.Key)
					return p
				}
				p := up()
				first := failingAfter(t, p.Spec, i)
				if older {
					first = unowned(t, first)
				}
				op := drive(t, e, first)
				if op.State != ops.OpFailed {
					t.Fatalf("the first start: %s: %s", op.State, op.Reason)
				}
				// How a pane was opened is the workspace's record, which every
				// start of the route reads.
				panes := func() (records []string) {
					paths, _ := filepath.Glob(filepath.Join(p.Folder, ".steps", "pane-*"))
					for _, path := range paths {
						records = append(records, filepath.Base(path)+" "+read(t, path))
					}
					return records
				}
				opened := panes()
				if op = drive(t, e, retried(t, failingAfter(t, up().Spec, i), op, 2)); op.State != ops.OpFailed {
					t.Fatalf("the second start: %s: %s", op.State, op.Reason)
				}
				if again := panes(); len(opened) < 2 || !slices.Equal(opened, again) {
					t.Errorf("the pane records %v became %v", opened, again)
				}
				if op = drive(t, e, retried(t, up().Spec, op, 3)); op.State != ops.OpDone {
					t.Fatalf("the third start: %s: %s", op.State, op.Reason)
				}
				texts := 0
				for _, q := range r.srv.Requests() {
					if q.Method == "agent.prompt" {
						texts++
					}
				}
				if texts != 3 {
					t.Errorf("%d texts were sent, not two start lines and the brief", texts)
				}
				for _, label := range []string{"courier", "card-watch", "checkpointer"} {
					if pane := r.world.PaneByLabel(label); pane == "" || len(r.world.Inputs(pane)) != 1 {
						t.Errorf("the %s pane got %d lines", label, len(r.world.Inputs(pane)))
					}
				}
				if sent, _ := filepath.Glob(filepath.Join(p.Inbox, p.OrchestratorName, "new", "*.md")); len(sent) != 1 {
					t.Errorf("the handshake was sent %d times", len(sent))
				}
			})
		}
	}
	if tried != 7 {
		t.Fatalf("%d steps send, not 7", tried)
	}
}

// closePane ends a pane and the agent in it, as a person who closes it does.
func (r *rig) closePane(label string) {
	r.t.Helper()
	pane := r.world.PaneByLabel(label)
	if pane == "" {
		r.t.Fatalf("no %s pane", label)
	}
	r.world.Destroy(pane)
	r.fix.SetAgent(pane, nil)
}

// textsTo counts the texts each agent got since the requests were forgotten.
func (r *rig) textsTo() map[string]int {
	texts := map[string]int{}
	for _, q := range r.srv.Requests() {
		if target, _ := q.Params["target"].(string); q.Method == "agent.prompt" {
			texts[target]++
		}
	}
	return texts
}

// A person who closes a pane of a failed start and runs up again gets a new
// agent or service there, which has been told nothing yet. The panes that
// stayed get nothing again, and nor does the new one after a crash.
func TestARetryTellsAnAgentInANewPaneOnce(t *testing.T) {
	for _, older := range []bool{false, true} {
		for _, crashAt := range []string{"", "route.agent", "route.attach", "route.service", "service:checkpointer"} {
			for _, point := range []string{"intended", "applied"} {
				if crashAt == "" && point == "applied" {
					continue
				}
				name := "no crash"
				if crashAt != "" {
					name = crashAt + " " + point
				}
				if older {
					name += ", older version"
				}
				t.Run(name, func(t *testing.T) {
					r := newRig(t)
					e, done := r.engine()
					p := r.plan(r.request("claude --model opus", "codex"))
					r.attest(p.Key)
					first := failingAfter(t, p.Spec, len(p.Spec.Steps)-1)
					if older {
						first = unowned(t, first)
					}
					failed := drive(t, e, first)
					if failed.State != ops.OpFailed {
						t.Fatalf("the first start: %s: %s", failed.State, failed.Reason)
					}
					r.closePane("orchestrator")
					r.closePane("courier")
					checkpointer := r.world.PaneByLabel("checkpointer")
					r.closePane("checkpointer")
					cardWatch := r.world.PaneByLabel("card-watch")
					r.srv.ForgetRequests()
					next := retried(t, r.plan(r.request("claude --model opus", "codex")).Spec, failed, 2)
					var op *ops.Operation
					if crashAt == "" {
						op = drive(t, e, next)
						done()
					} else {
						for i, st := range next.Steps {
							if st.Key == crashAt || st.Effect == crashAt && !strings.Contains(st.Key, "adjutant") && !strings.Contains(st.Key, "card-watch") && !strings.Contains(st.Key, "checkpointer") {
								r.crashOn = "step:" + itoa(i) + ":" + point
							}
						}
						crashDrive(t, e, next)
						done()
						if r.crashOn != "" {
							t.Fatalf("no crash at %s", r.crashOn)
						}
						e, done = r.engine()
						defer done()
						if err := e.Recover(context.Background()); err != nil {
							t.Fatal(err)
						}
						op, _ = e.Submit(context.Background(), next)
						if op.State == ops.OpStopped {
							// A crash before a text leaves it to a person to
							// say whether it was sent. It was not.
							for _, st := range op.Steps {
								if st.State == ops.StepIntended {
									if err := e.Resolve(op.ID, st.Ordinal, ops.ResolveRerun); err != nil {
										t.Fatal(err)
									}
								}
							}
							var err error
							if op, err = e.Drive(context.Background(), op.ID); err != nil {
								t.Fatal(err)
							}
						}
					}
					if op.State != ops.OpDone {
						t.Fatalf("the retry: %s: %s", op.State, op.Reason)
					}
					if n := r.world.Starts(p.OrchestratorName); n != 2 {
						t.Errorf("the orchestrator was started %d times", n)
					}
					if got := r.textsTo(); got[p.OrchestratorName] != 1 || len(got) != 1 {
						t.Errorf("texts to agents: %v", got)
					}
					if pane := r.world.PaneByLabel("courier"); pane == "" || len(r.world.Inputs(pane)) != 1 {
						t.Errorf("the new courier pane %q got %d lines", pane, len(r.world.Inputs(pane)))
					}
					if r.world.PaneByLabel("card-watch") != cardWatch || len(r.world.Inputs(cardWatch)) != 1 {
						t.Errorf("the card-watch pane that stayed got %d lines", len(r.world.Inputs(cardWatch)))
					}
					pane := r.world.PaneByLabel("checkpointer")
					want := "TARGET=" + r.world.PaneByLabel("orchestrator") + " "
					if in := r.world.Inputs(pane); pane == checkpointer || len(in) != 1 || !strings.HasPrefix(in[0], want) {
						t.Errorf("the checkpointer in %s, before in %s, got %q, not %s", pane, checkpointer, in, want)
					}
				})
			}
		}
	}
}

// A retry that ends between a new pane and its label leaves a pane that nothing
// was sent to. The next one takes that pane and sends its text there once.
func TestAPaneLeftBeforeItsLabelIsToldOnce(t *testing.T) {
	for _, label := range []string{"orchestrator", "courier"} {
		t.Run(label, func(t *testing.T) {
			r := newRig(t)
			e, done := r.engine()
			defer done()
			p := r.plan(r.request("claude --model opus", "codex"))
			r.attest(p.Key)
			failed := drive(t, e, failingAfter(t, p.Spec, len(p.Spec.Steps)-1))
			r.closePane(label)
			if label == "orchestrator" {
				r.closePane("checkpointer")
			}
			r.srv.ForgetRequests()

			r.fix.Fail("pane.rename", "internal")
			second := drive(t, e, retried(t, p.Spec, failed, 2))
			if second.State != ops.OpFailed {
				t.Fatalf("the retry without a label: %s: %s", second.State, second.Reason)
			}
			r.fix.Fail("pane.rename", "")
			if op := drive(t, e, retried(t, p.Spec, second, 3)); op.State != ops.OpDone {
				t.Fatalf("the last retry: %s: %s", op.State, op.Reason)
			}
			opened := 0
			for _, q := range r.srv.Requests() {
				if q.Method == "pane.split" || q.Method == "tab.create" {
					opened++
				}
			}
			want, panes := map[string]int{}, 1
			if label == "orchestrator" {
				want[p.OrchestratorName], panes = 1, 2 // and its checkpointer's
			}
			if opened != panes {
				t.Errorf("%d panes were opened, not %d", opened, panes)
			}
			if got := r.textsTo(); !maps.Equal(got, want) {
				t.Errorf("texts to agents: %v, not %v", got, want)
			}
			for _, service := range []string{"courier", "card-watch", "checkpointer"} {
				if pane := r.world.PaneByLabel(service); pane == "" || len(r.world.Inputs(pane)) != 1 {
					t.Errorf("the %s pane %q got %d lines", service, pane, len(r.world.Inputs(pane)))
				}
			}
		})
	}
}

// A service is the pane that got its line, whatever label a person gives that or
// another one: it is not started twice, and no other service is closed for it.
func TestARetryKnowsAServiceByItsPane(t *testing.T) {
	for _, name := range []string{"courier", "checkpointer", "swapped"} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			e, done := r.engine()
			defer done()
			p := r.plan(r.request("claude --model opus", "codex"))
			r.attest(p.Key)
			failed := drive(t, e, failingAfter(t, p.Spec, checkpointerStep(p.Spec)))
			courier, checkpointer := r.world.PaneByLabel("courier"), r.world.PaneByLabel("checkpointer")
			rename := func(pane, label string) {
				t.Helper()
				if err := herdr.New(r.srv.Socket).Call(t.Context(), "pane.rename", map[string]any{"pane_id": pane, "label": label}, nil); err != nil {
					t.Fatal(err)
				}
			}
			switch name {
			case "swapped":
				rename(checkpointer, "monitor")
				rename(courier, "checkpointer")
				rename(checkpointer, "courier")
				r.closePane("orchestrator")
			default:
				rename(r.world.PaneByLabel(name), "monitor")
			}
			op := drive(t, e, retried(t, p.Spec, failed, 2))
			if name == "swapped" {
				if op.State != ops.OpFailed || !strings.Contains(lastError(op), "herdr pane close "+checkpointer) {
					t.Fatalf("the retry: %s: %s", op.State, lastError(op))
				}
				r.world.Destroy(checkpointer)
				op = drive(t, e, retried(t, p.Spec, op, 3))
				if op.State != ops.OpFailed || !strings.Contains(lastError(op), "herdr pane rename "+courier) {
					t.Fatalf("the next retry: %s: %s", op.State, lastError(op))
				}
				rename(courier, "courier")
				op = drive(t, e, retried(t, p.Spec, op, 4))
				checkpointer = r.world.PaneByLabel("checkpointer")
				r.checkpointed("after the last retry")
			}
			if op.State != ops.OpDone {
				t.Fatalf("the last retry: %s: %s", op.State, lastError(op))
			}
			for _, pane := range []string{courier, checkpointer} {
				if in := r.world.Inputs(pane); len(in) != 1 {
					t.Errorf("%s got %q", pane, in)
				}
			}
			for _, q := range r.srv.Requests() {
				if q.Method == "pane.close" {
					t.Errorf("a retry closed %v", q.Params["pane_id"])
				}
			}
			if name != "swapped" && r.world.PaneByLabel(name) != "" {
				t.Errorf("the %s was started again in %s", name, r.world.PaneByLabel(name))
			}
		})
	}
}

// A pane that had the label when the checkpointer first started got its line. It
// may be another service's or a person's: a retry asks once, and then opens one.
func TestARetryDoesNotCloseABorrowedPane(t *testing.T) {
	r := newRig(t)
	e, done := r.engine()
	defer done()
	p := r.plan(r.request("claude --model opus", "codex"))
	r.attest(p.Key)
	i := checkpointerStep(p.Spec)
	r.onFault = func(point string) {
		if point == "step:"+itoa(i)+":intended" {
			r.fix.Fail("pane.split", "internal")
		}
	}
	first := drive(t, e, p.Spec)
	if first.State != ops.OpFailed {
		t.Fatalf("the first start: %s: %s", first.State, lastError(first))
	}
	r.onFault = nil
	r.fix.Fail("pane.split", "")
	courier := r.world.PaneByLabel("courier")
	rename := func(label string) {
		t.Helper()
		if err := herdr.New(r.srv.Socket).Call(t.Context(), "pane.rename", map[string]any{"pane_id": courier, "label": label}, nil); err != nil {
			t.Fatal(err)
		}
	}
	rename("checkpointer")
	second := drive(t, e, retried(t, failingAfter(t, p.Spec, i), first, 2))
	rename("courier")
	r.closePane("orchestrator")
	third := drive(t, e, retried(t, p.Spec, second, 3))
	if third.State != ops.OpFailed || !strings.Contains(lastError(third), "the pane "+courier) {
		t.Fatalf("the third start: %s: %s", third.State, lastError(third))
	}
	if op := drive(t, e, retried(t, p.Spec, third, 4)); op.State != ops.OpDone {
		t.Fatalf("the last start: %s: %s", op.State, lastError(op))
	}
	if r.world.PaneByLabel("courier") != courier {
		t.Error("the courier's pane is gone")
	}
	r.checkpointed("after the last start")
}

// A pane that the route opened for one service is not another's, also not when a
// person cleared its label.
func TestAPaneWithoutItsLabelIsNotAnotherServices(t *testing.T) {
	r := newRig(t)
	e, done := r.engine()
	defer done()
	p := r.plan(r.request("claude --model opus", "codex"))
	r.attest(p.Key)
	r.onFault = func(point string) {
		if point == "step:"+itoa(checkpointerStep(p.Spec))+":intended" {
			r.fix.Fail("pane.split", "internal")
		}
	}
	first := drive(t, e, p.Spec)
	r.onFault = nil
	r.fix.Fail("pane.split", "")
	courier := r.world.PaneByLabel("courier")
	if err := herdr.New(r.srv.Socket).Call(t.Context(), "pane.rename", map[string]any{"pane_id": courier}, nil); err != nil {
		t.Fatal(err)
	}
	if op := drive(t, e, retried(t, p.Spec, first, 2)); op.State != ops.OpDone {
		t.Fatalf("the retry: %s: %s", op.State, lastError(op))
	}
	if in := r.world.Inputs(courier); len(in) != 1 {
		t.Errorf("the courier's pane got %q", in)
	}
	r.checkpointed("after the retry")
}

// A person closes the checkpointer's pane, as they are asked to, and gives its
// label to one of their own. That pane is not used.
func TestARetryLeavesAPaneThatGotTheLabel(t *testing.T) {
	for name, stop := range map[string]bool{"then up again": false, "then stop": true} {
		t.Run(name, func(t *testing.T) { retryLeavesAPane(t, stop) })
	}
}

func retryLeavesAPane(t *testing.T, stop bool) {
	r := newRig(t)
	e, done := r.engine()
	defer done()
	p := r.plan(r.request("claude --model opus", "codex"))
	r.attest(p.Key)
	op := drive(t, e, failingAfter(t, p.Spec, checkpointerStep(p.Spec)))
	c := herdr.New(r.srv.Socket)
	var split struct {
		Pane struct {
			PaneID string `json:"pane_id"`
		} `json:"pane"`
	}
	own := r.world.PaneByLabel("checkpointer")
	if err := c.Call(t.Context(), "pane.split", map[string]any{"target_pane_id": own, "direction": "right"}, &split); err != nil {
		t.Fatal(err)
	}
	theirs := split.Pane.PaneID
	rename := func(label string) {
		t.Helper()
		if err := c.Call(t.Context(), "pane.rename", map[string]any{"pane_id": theirs, "label": label}, nil); err != nil {
			t.Fatal(err)
		}
	}
	r.closePane("orchestrator")
	for n, advice := range []string{"herdr pane close " + own, "herdr pane rename " + theirs, "herdr pane rename " + theirs} {
		op = drive(t, e, retried(t, p.Spec, op, n+2))
		if op.State != ops.OpFailed || !strings.Contains(lastError(op), advice) {
			t.Fatalf("retry %d: %s: %s", n+1, op.State, lastError(op))
		}
		if n == 0 {
			r.world.Destroy(own)
			rename("checkpointer")
		}
	}
	if stop {
		if op = drive(t, e, control(t, op, route.VerbStop, 1).Spec); op.State != ops.OpDone {
			t.Fatalf("the stop: %s: %s", op.State, lastError(op))
		}
		if got := r.world.PaneByLabel("checkpointer"); got != theirs {
			t.Errorf("the stop closed the pane %s that up had refused", theirs)
		}
		return
	}
	rename("mine")
	if op = drive(t, e, retried(t, p.Spec, op, 5)); op.State != ops.OpDone {
		t.Fatalf("the last retry: %s: %s", op.State, lastError(op))
	}
	if in := r.world.Inputs(theirs); len(in) != 0 {
		t.Errorf("the other pane got %v", in)
	}
	r.checkpointed("after the last retry")
}

// The label is taken when the route's own pane is to get it. Once it is free
// again, a retry goes on with the pane that is there.
func TestARetryAfterTheLabelWasTaken(t *testing.T) {
	r := newRig(t)
	e, done := r.engine()
	defer done()
	p := r.plan(r.request("claude --model opus", "codex"))
	r.attest(p.Key)
	r.onFault = func(point string) {
		if point == "step:"+itoa(checkpointerStep(p.Spec))+":intended" {
			r.fix.Fail("pane.rename", "internal")
		}
	}
	op := drive(t, e, p.Spec)
	r.onFault = nil
	r.fix.Fail("pane.rename", "")
	courier := r.world.PaneByLabel("courier")
	for n, label := range []string{"checkpointer", "courier"} {
		if op.State != ops.OpFailed {
			t.Fatalf("start %d: %s: %s", n+1, op.State, lastError(op))
		}
		if err := herdr.New(r.srv.Socket).Call(t.Context(), "pane.rename", map[string]any{"pane_id": courier, "label": label}, nil); err != nil {
			t.Fatal(err)
		}
		op = drive(t, e, retried(t, p.Spec, op, n+2))
	}
	if op.State != ops.OpDone {
		t.Fatalf("the last start: %s: %s", op.State, lastError(op))
	}
	if in := r.world.Inputs(courier); len(in) != 1 {
		t.Errorf("the courier's pane got %q", in)
	}
	r.checkpointed("after the last start")
}

// checkpointerStep is the ordinal of the step that starts the checkpointer.
func checkpointerStep(spec ops.Spec) int {
	return slices.IndexFunc(spec.Steps, func(st ops.StepSpec) bool { return st.Key == "service:checkpointer" })
}

// checkpointed checks that the one line in the checkpointer's pane names the
// orchestrator's pane.
func (r *rig) checkpointed(when string) {
	r.t.Helper()
	want := "TARGET=" + r.world.PaneByLabel("orchestrator") + " "
	if in := r.world.Inputs(r.world.PaneByLabel("checkpointer")); len(in) != 1 || !strings.HasPrefix(in[0], want) {
		r.t.Errorf("%s the checkpointer got %q, not %s", when, in, want)
	}
}

// A lookup of the orchestrator that fails does not say that its pane is the
// same: the step fails, and the next start looks again.
func TestARetryDoesNotTakeAFailedLookupForTheSamePane(t *testing.T) {
	r := newRig(t)
	e, done := r.engine()
	defer done()
	p := r.plan(r.request("claude --model opus", "codex"))
	r.attest(p.Key)
	i := checkpointerStep(p.Spec)
	failed := drive(t, e, failingAfter(t, p.Spec, i))
	r.closePane("orchestrator")
	r.onFault = func(point string) {
		if point == "step:"+itoa(i)+":intended" {
			r.fix.Fail("agent.get", "internal")
		}
	}
	second := drive(t, e, retried(t, p.Spec, failed, 2))
	if second.State != ops.OpFailed || second.Steps[i].State != ops.StepPending {
		t.Fatalf("the retry without a lookup: %s, the step %s: %s", second.State, second.Steps[i].State, lastError(second))
	}
	r.onFault = nil
	r.fix.Fail("agent.get", "")
	r.closePane("checkpointer")
	if op := drive(t, e, retried(t, p.Spec, second, 3)); op.State != ops.OpDone {
		t.Fatalf("the next retry: %s: %s", op.State, lastError(op))
	}
	r.checkpointed("after the next retry")
}

// An earlier version did not record which pane its checkpointer works on. When
// the orchestrator got another pane since, a person closes the checkpointer's;
// otherwise the checkpointer stays as it is.
func TestARetryAsksAboutACheckpointerOfAnEarlierVersion(t *testing.T) {
	for _, moved := range []bool{true, false} {
		t.Run(map[bool]string{true: "new pane", false: "same pane"}[moved], func(t *testing.T) {
			r := newRig(t)
			e, done := r.engine()
			defer done()
			p := r.plan(r.request("claude --model opus", "codex"))
			r.attest(p.Key)
			failed := drive(t, e, unowned(t, failingAfter(t, p.Spec, checkpointerStep(p.Spec))))
			if failed.State != ops.OpFailed {
				t.Fatalf("the first start: %s: %s", failed.State, lastError(failed))
			}
			records, _ := filepath.Glob(filepath.Join(p.Folder, ".steps", "pane-*"))
			for _, record := range records {
				if err := os.Remove(record); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(p.Folder, ".steps", "service-checkpointer"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := route.NameMarkers([]*ops.Operation{failed}, p.Folder); err != nil {
				t.Fatal(err)
			}
			pane := r.world.PaneByLabel("checkpointer")
			if moved {
				r.closePane("orchestrator")
			}
			op := drive(t, e, retried(t, p.Spec, failed, 2))
			if moved {
				if op.State != ops.OpFailed || !strings.Contains(op.Reason, "herdr pane close "+pane+",") {
					t.Fatalf("the retry: %s: %s", op.State, op.Reason)
				}
				r.closePane("checkpointer")
				op = drive(t, e, retried(t, p.Spec, op, 3))
			}
			if op.State != ops.OpDone {
				t.Fatalf("the last retry: %s: %s", op.State, lastError(op))
			}
			if now := r.world.PaneByLabel("checkpointer"); (now != pane) != moved {
				t.Errorf("the checkpointer was in %s and is in %s", pane, now)
			}
			r.checkpointed("after the last retry")
		})
	}
}

func stepWith(t *testing.T, spec ops.Spec, effect string) int {
	t.Helper()
	i := slices.IndexFunc(spec.Steps, func(st ops.StepSpec) bool { return st.Effect == effect })
	if i < 0 {
		t.Fatalf("no %s step", effect)
	}
	return i
}

// handshakes are the messages in the orchestrator's queue, by its folder.
func handshakes(p *route.UpPlan, state string) []string {
	got, _ := filepath.Glob(filepath.Join(p.Inbox, p.OrchestratorName, state, "*.md"))
	return got
}

// unstamped removes the one record that the handshake was sent, as a crash
// right after the send leaves it.
func unstamped(t *testing.T, p *route.UpPlan) {
	t.Helper()
	stamps, _ := filepath.Glob(filepath.Join(p.Folder, ".steps", "*", "handshake-body.sent"))
	if len(stamps) != 1 {
		t.Fatalf("the handshake's records: %v", stamps)
	}
	if err := os.Remove(stamps[0]); err != nil {
		t.Fatal(err)
	}
}

// A crash between the send and its record leaves the message as the only
// evidence. The recovery keeps it, so that a later retry does not send another,
// also when the message is gone by then.
func TestARecoveredHandshakeIsNotSentAgain(t *testing.T) {
	for _, gone := range []bool{false, true} {
		t.Run(map[bool]string{false: "queued", true: "gone"}[gone], func(t *testing.T) {
			r := newRig(t)
			p := r.plan(r.request("claude --model opus", "codex"))
			r.attest(p.Key)
			i := stepWith(t, p.Spec, "route.handshake")
			spec := failingAfter(t, p.Spec, i)
			e, done := r.engine()
			r.crashOn = "step:" + itoa(i) + ":applied"
			crashDrive(t, e, spec)
			done()
			unstamped(t, p)
			e, done = r.engine()
			defer done()
			if err := e.Recover(context.Background()); err != nil {
				t.Fatal(err)
			}
			failed, err := e.Submit(context.Background(), spec)
			if err != nil || failed.State != ops.OpFailed || failed.Steps[i].State != ops.StepDone {
				t.Fatalf("the recovered start: %v %v", failed.State, err)
			}
			sent := handshakes(p, "new")
			if len(sent) != 1 {
				t.Fatalf("the first start sent %v", sent)
			}
			want := 1
			if gone {
				if want = 0; os.Remove(sent[0]) != nil {
					t.Fatal("the message stayed")
				}
			}
			if op := drive(t, e, retried(t, p.Spec, failed, 2)); op.State != ops.OpDone {
				t.Fatalf("the retry: %s: %s", op.State, op.Reason)
			}
			if got := handshakes(p, "new"); len(got) != want {
				t.Errorf("the queue holds %v, not %d", got, want)
			}
		})
	}
}

// The send looks for the message too, on herdr-core as on the TUI.
func TestACoreHandshakeInTheQueueIsNotSentAgain(t *testing.T) {
	r := newCoreRig(t)
	r.w.OpenApp()
	e, done := r.engine()
	defer done()
	p := r.plan(r.request())
	r.attestShell(p.Key)
	i := stepWith(t, p.Spec, "core.handshake")
	op := r.settled(e, p, failingAfter(t, p.Spec, i))
	if op.State != ops.OpFailed {
		t.Fatalf("the first start: %s %q", op.State, lastError(op))
	}
	unstamped(t, p)
	if op = r.settled(e, p, retried(t, p.Spec, op, 2)); op.State != ops.OpDone {
		t.Fatalf("the retry: %s %q", op.State, lastError(op))
	}
	if r.channel.handshake != 1 {
		t.Errorf("the handshake was sent %d times", r.channel.handshake)
	}
}

// A record of an earlier version names no start. One that a deleted route left
// in a kept folder says nothing of the new inbox, so the message decides.
func TestAnOldHandshakeRecordCountsOnlyWithItsMessage(t *testing.T) {
	for _, state := range []string{"", "new", "cur"} {
		t.Run("message in "+state, func(t *testing.T) {
			r := newRig(t)
			e, done := r.engine()
			defer done()
			p := r.plan(r.request("claude --model opus", "codex"))
			r.attest(p.Key)
			failed := drive(t, e, unowned(t, failingAfter(t, p.Spec, stepWith(t, p.Spec, "route.handshake"))))
			if failed.State != ops.OpFailed {
				t.Fatalf("the first start: %s: %s", failed.State, failed.Reason)
			}
			if _, err := os.Stat(filepath.Join(p.Folder, ".steps", "handshake-body.sent")); err != nil {
				t.Fatal(err)
			}
			sent := handshakes(p, "new")
			if len(sent) != 1 {
				t.Fatalf("the first start sent %v", sent)
			}
			switch state {
			case "":
				if err := os.Remove(sent[0]); err != nil {
					t.Fatal(err)
				}
			case "cur":
				if err := os.Rename(sent[0], filepath.Join(p.Inbox, p.OrchestratorName, "cur", filepath.Base(sent[0]))); err != nil {
					t.Fatal(err)
				}
			}
			if op := drive(t, e, retried(t, p.Spec, failed, 2)); op.State != ops.OpDone {
				t.Fatalf("the retry: %s: %s", op.State, op.Reason)
			}
			if got := append(handshakes(p, "new"), handshakes(p, "cur")...); len(got) != 1 {
				t.Errorf("the inbox holds %v", got)
			}
		})
	}
}

// Verbs are numbered from 1 for each start, so those of a retry do not take
// the records of the failed start's verbs for their own.
func TestVerbsOfARetryDoTheirOwnSteps(t *testing.T) {
	for _, older := range []bool{false, true} {
		r := newRig(t)
		e, done := r.engine()
		defer done()
		p := r.plan(r.request("claude --model opus", "codex"))
		r.attest(p.Key)
		first := failingAfter(t, p.Spec, len(p.Spec.Steps)-1)
		if older {
			first = unowned(t, first)
		}
		round := func(start *ops.Operation) {
			t.Helper()
			r.srv.ForgetRequests()
			pause := drive(t, e, control(t, start, route.VerbPause, 1).Spec)
			if got := r.keysSent("esc"); len(got) != 2 {
				t.Errorf("the pause interrupted %v", got)
			}
			if record, err := route.ReadControlRecord(p.Folder); err != nil || record.Operation != pause.ID {
				t.Errorf("the last record is %+v %v, not the pause's", record, err)
			}
			drive(t, e, control(t, start, route.VerbResume, 2, func(q *route.ControlRequest) { q.From = route.ControlPaused }).Spec)
			told := 0
			for _, q := range r.srv.Requests() {
				if text, _ := q.Params["text"].(string); q.Method == "agent.prompt" && strings.Contains(text, "When the route was paused") {
					told++
				}
			}
			if told != 2 {
				t.Errorf("%d agents were told to continue after the pause", told)
			}
		}
		op := drive(t, e, first)
		if op.State != ops.OpFailed {
			t.Fatalf("the first start: %s: %s", op.State, op.Reason)
		}
		round(op)
		if op = drive(t, e, retried(t, p.Spec, op, 2)); op.State != ops.OpDone {
			t.Fatalf("the retry: %s: %s", op.State, op.Reason)
		}
		round(op)
	}
}

// settled drives a core start through its waits for a person.
func (r *coreRig) settled(e *ops.Engine, p *route.UpPlan, spec ops.Spec) *ops.Operation {
	r.t.Helper()
	op := drive(r.t, e, spec)
	for i := 0; op.State == ops.OpStopped; i++ {
		if i > 12 {
			r.t.Fatalf("start: %s %q", op.State, lastError(op))
		}
		if err := route.Continue(e, r.callers, p, op, nil); err != nil {
			r.t.Fatal(err)
		}
		var err error
		if op, err = e.Drive(context.Background(), op.ID); err != nil {
			r.t.Fatal(err)
		}
	}
	return op
}

// On herdr-core the briefs, the handshake, the services and the approved pair
// of a failed start stand as well.
func TestARetryOfAFailedCoreStartSendsNothingTwice(t *testing.T) {
	sends := map[string]bool{"core.enroll": true, "core.brief": true, "core.service": true, "core.handshake": true}
	probe := newCoreRig(t)
	steps := probe.plan(probe.request()).Spec.Steps
	tried := 0
	for i, st := range steps {
		if !sends[st.Effect] {
			continue
		}
		tried++
		for _, older := range []bool{false, true} {
			name := st.Key
			if older {
				name += " of an older version"
			}
			t.Run(name, func(t *testing.T) {
				r := newCoreRig(t)
				r.w.OpenApp()
				e, done := r.engine()
				defer done()
				p := r.plan(r.request())
				r.attestShell(p.Key)
				first := failingAfter(t, p.Spec, i)
				if older {
					first = unowned(t, first)
				}
				op := r.settled(e, p, first)
				if op.State != ops.OpFailed {
					t.Fatalf("the first start: %s %q", op.State, lastError(op))
				}
				sum, approved, err := route.CorePairState(op)
				if err != nil || !approved {
					t.Fatalf("the first start's pair: %v %v", approved, err)
				}
				if op = r.settled(e, p, retried(t, failingAfter(t, p.Spec, i), op, 2)); op.State != ops.OpFailed {
					t.Fatalf("the second start: %s %q", op.State, lastError(op))
				}
				// The pair a person approved stands without a new approval.
				if again, approved, err := route.CorePairState(op); err != nil || !approved || again != sum {
					t.Errorf("the second start's pair: %s %v %v", again, approved, err)
				}
				if op = r.settled(e, p, retried(t, p.Spec, op, 3)); op.State != ops.OpDone {
					t.Fatalf("the third start: %s %q", op.State, lastError(op))
				}
				if r.channel.handshake != 1 {
					t.Errorf("the handshake was sent %d times", r.channel.handshake)
				}
				if len(r.services.starts) != len(r.services.names()) {
					t.Errorf("services were started %v", r.services.starts)
				}
				execs, err := r.w.Records.List(context.Background(), r.repo, "harbor")
				if err != nil || len(execs) != 2 {
					t.Fatalf("%d executions: %v", len(execs), err)
				}
				for _, x := range execs {
					got, err := r.w.Notices.List(x.ID)
					if err != nil {
						t.Fatal(err)
					}
					briefs := 0
					for _, n := range got {
						if n.Kind == notice.KindBrief {
							briefs++
						}
					}
					if briefs != 1 {
						t.Errorf("%s got %d briefs", x.Agent, briefs)
					}
				}
			})
		}
	}
	if tried < 5 {
		t.Fatalf("only %d steps send", tried)
	}
}

// Only a start that never got to end the phase an earlier delete left passes
// that on. A retry after it, or one after a verb, leaves a person's hold.
func TestARetryKeepsAPersonsHold(t *testing.T) {
	r := newCoreRig(t)
	r.w.OpenApp()
	e, done := r.engine()
	defer done()
	p := r.plan(r.request())
	r.attestShell(p.Key)
	restart := -1
	for i, st := range p.Spec.Steps {
		if st.Effect == "core.restart" {
			restart = i
		}
	}
	if restart < 1 {
		t.Fatal("a new start does not end an earlier phase")
	}
	restarts := func(spec ops.Spec) (n int) {
		for _, st := range spec.Steps {
			if st.Effect == "core.restart" {
				n++
			}
		}
		return n
	}
	before := drive(t, e, failingAfter(t, p.Spec, restart-1))
	if got := restarts(retried(t, p.Spec, before, 2)); got != 0 {
		// The step is absent from the cut start, as from one of an older version.
		t.Errorf("a start without the step passed it on")
	}
	cut := failingAfter(t, p.Spec, restart-1)
	cut.Key += "#2"
	cut.Steps = append(cut.Steps, p.Spec.Steps[restart])
	unreached := drive(t, e, cut)
	if unreached.State != ops.OpFailed || restarts(retried(t, p.Spec, unreached, 3)) != 1 {
		t.Errorf("a start that failed before the step did not pass it on (%s)", unreached.State)
	}
	if next, err := route.Retry(p.Spec, unreached, true); err != nil || restarts(next) != 0 {
		t.Errorf("a retry after a verb ends the phase: %v", err)
	}
	later := failingAfter(t, p.Spec, restart)
	later.Key += "#3"
	op := drive(t, e, later)
	if op.State != ops.OpFailed {
		t.Fatalf("%s %q", op.State, lastError(op))
	}
	if err := r.w.Notices.Hold(r.repo, "harbor", true, "a pause"); err != nil {
		t.Fatal(err)
	}
	r.settled(e, p, retried(t, p.Spec, op, 4))
	if rs, err := r.w.Notices.RouteState(r.repo, "harbor"); err != nil || !rs.Held {
		t.Errorf("the retry lifted the hold: %+v %v", rs, err)
	}
}
