//go:build acceptance

package modelcheck

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"
)

func validMachine() Machine {
	return Machine{
		Name:        "valid",
		States:      []State{"a", "b"},
		Initial:     []Config{{State: "a", Vars: Vars{"x": "0"}}},
		Events:      []Event{"e"},
		Transitions: []Transition{{Name: "go", From: "a", To: "b", On: "e"}},
		Terminal:    map[State]bool{"b": true},
	}
}

func mustExplore(t *testing.T, m Machine) *CheckResult {
	t.Helper()
	res, err := Explore(m)
	if err != nil {
		t.Fatalf("Explore failed: %v", err)
	}
	if res == nil {
		t.Fatal("Explore returned nil result")
	}
	return res
}

func expectCheckError(t *testing.T, m Machine, kind string) *CheckError {
	t.Helper()
	res, err := Explore(m)
	if err == nil {
		t.Fatalf("Explore unexpectedly succeeded with %d states", res.StatesExplored)
	}
	var ce *CheckError
	if !errors.As(err, &ce) {
		t.Fatalf("error is %T, want *CheckError: %v", err, err)
	}
	if ce.Kind != kind {
		t.Fatalf("kind = %q, want %q: %v", ce.Kind, kind, err)
	}
	if ce.Error() == "" {
		t.Fatal("CheckError.Error is empty")
	}
	return ce
}

func TestModelcheckExploreSuccessDeterministic(t *testing.T) {
	m := Machine{
		Name:   "tie",
		States: []State{"a", "b"},
		Initial: []Config{
			{State: "a", Vars: Vars{"x": "1", "y": "2"}},
		},
		Events: []Event{"e2", "e1"},
		Transitions: []Transition{
			{Name: "go2", From: "a", To: "b", On: "e2"},
			{Name: "go1", From: "a", To: "b", On: "e1"},
		},
		Terminal: map[State]bool{"b": true},
	}
	res := mustExplore(t, m)
	if res.StatesExplored != 2 {
		t.Fatalf("StatesExplored = %d, want 2", res.StatesExplored)
	}
	if res.TransitionsTaken != 2 {
		t.Fatalf("TransitionsTaken = %d, want 2", res.TransitionsTaken)
	}
	for _, st := range []State{"a", "b"} {
		if !res.Reachable[st] {
			t.Fatalf("state %s not reachable", st)
		}
	}
	for _, name := range []string{"go1", "go2"} {
		if !res.TransitionsFired[name] {
			t.Fatalf("transition %s not fired", name)
		}
		witness, ok := res.TransitionWitness[name]
		if !ok || len(witness.Steps) != 1 {
			t.Fatalf("transition witness %s = %+v", name, witness)
		}
	}
	bw := res.StateWitness["b"]
	if len(bw.Steps) != 1 || bw.Steps[0].Event != "e1" {
		t.Fatalf("StateWitness b = %+v, want first sorted event e1", bw)
	}
	if got := res.TransitionWitness["go2"].Steps[0].Event; got != "e2" {
		t.Fatalf("go2 witness event = %s", got)
	}
	initialKey := configKey(Config{State: "a", Vars: Vars{"y": "2", "x": "1"}})
	if _, ok := res.Shortest[initialKey]; !ok {
		t.Fatalf("canonical initial key %q missing from Shortest", initialKey)
	}
	if configKey(Config{State: "a", Vars: Vars{"x": "1", "y": "2"}}) != configKey(Config{State: "a", Vars: Vars{"y": "2", "x": "1"}}) {
		t.Fatal("config key depends on map insertion order")
	}
	res2 := mustExplore(t, m)
	if res2.StatesExplored != res.StatesExplored || res2.TransitionsTaken != res.TransitionsTaken {
		t.Fatal("exploration counts differ between runs")
	}
	if fmt.Sprint(res2.StateWitness["b"].Steps) != fmt.Sprint(res.StateWitness["b"].Steps) {
		t.Fatal("state witness differs between runs")
	}
	if fmt.Sprint(res2.TransitionWitness["go2"].Steps) != fmt.Sprint(res.TransitionWitness["go2"].Steps) {
		t.Fatal("transition witness differs between runs")
	}
}

func TestModelcheckDefinitionErrors(t *testing.T) {
	cases := []struct {
		name string
		make func() Machine
	}{
		{"duplicate state", func() Machine {
			m := validMachine()
			m.States = append(m.States, "a")
			return m
		}},
		{"empty state", func() Machine {
			m := validMachine()
			m.States[0] = ""
			return m
		}},
		{"duplicate event", func() Machine {
			m := validMachine()
			m.Events = append(m.Events, "e")
			return m
		}},
		{"undeclared from", func() Machine {
			m := validMachine()
			m.Transitions[0].From = "z"
			return m
		}},
		{"undeclared to", func() Machine {
			m := validMachine()
			m.Transitions[0].To = "z"
			return m
		}},
		{"undeclared event", func() Machine {
			m := validMachine()
			m.Transitions[0].On = "f"
			return m
		}},
		{"terminal outgoing normal", func() Machine {
			m := validMachine()
			m.Transitions = append(m.Transitions, Transition{Name: "leak", From: "b", To: "a", On: "e"})
			return m
		}},
		{"terminal outgoing forbidden", func() Machine {
			m := validMachine()
			m.Transitions = append(m.Transitions, Transition{Name: "bad", From: "b", To: "b", On: "e", Forbidden: true})
			return m
		}},
		{"ignored overlap false guard", func() Machine {
			m := validMachine()
			m.Transitions[0].Guard = func(Vars) bool { return false }
			m.Ignored = map[State]map[Event]bool{"a": {"e": true}}
			return m
		}},
		{"ignored undeclared event", func() Machine {
			m := validMachine()
			m.Ignored = map[State]map[Event]bool{"a": {"f": true}}
			return m
		}},
		{"ignored undeclared state", func() Machine {
			m := validMachine()
			m.Ignored = map[State]map[Event]bool{"z": {"e": true}}
			return m
		}},
		{"modelonly unknown", func() Machine {
			m := validMachine()
			m.ModelOnly = map[string]string{"missing": "justified"}
			return m
		}},
		{"modelonly forbidden", func() Machine {
			m := validMachine()
			m.Transitions = append(m.Transitions, Transition{Name: "bad", From: "a", To: "a", On: "e", Guard: func(Vars) bool { return false }, Forbidden: true})
			m.ModelOnly = map[string]string{"bad": "justified"}
			return m
		}},
		{"modelonly blank justification", func() Machine {
			m := validMachine()
			m.ModelOnly = map[string]string{"go": " \t\n"}
			return m
		}},
		{"modelonly event collision", func() Machine {
			m := validMachine()
			m.Transitions = append(m.Transitions, Transition{Name: "m", From: "a", To: "b", On: "e", Guard: func(Vars) bool { return false }})
			m.ModelOnly = map[string]string{"m": "justified"}
			return m
		}},
		{"nil invariant check", func() Machine {
			m := validMachine()
			m.Invariants = []Invariant{{Name: "nil"}}
			return m
		}},
		{"duplicate initial", func() Machine {
			m := validMachine()
			m.Initial = append(m.Initial, Config{State: "a", Vars: Vars{"x": "0"}})
			return m
		}},
		{"no initial", func() Machine {
			m := validMachine()
			m.Initial = nil
			return m
		}},
		{"undeclared terminal", func() Machine {
			m := validMachine()
			m.Terminal["z"] = true
			return m
		}},
		{"duplicate transition", func() Machine {
			m := validMachine()
			m.Transitions = append(m.Transitions, Transition{Name: "go", From: "a", To: "b", On: "e"})
			return m
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			expectCheckError(t, tc.make(), "definition")
		})
	}
}

func TestModelcheckInvariantFailure(t *testing.T) {
	boom := errors.New("broken invariant")
	m := Machine{
		Name:     "inv",
		States:   []State{"a"},
		Initial:  []Config{{State: "a", Vars: Vars{"x": "1"}}},
		Terminal: map[State]bool{"a": true},
		Invariants: []Invariant{{
			Name: "NoA",
			Check: func(st State, vars Vars) error {
				if st == "a" {
					return boom
				}
				return nil
			},
		}},
	}
	ce := expectCheckError(t, m, "invariant")
	if ce.Invariant != "NoA" {
		t.Fatalf("Invariant = %q", ce.Invariant)
	}
	if !errors.Is(ce, boom) {
		t.Fatalf("CheckError does not unwrap underlying error: %v", ce)
	}
	if len(ce.Trace.Steps) != 0 || ce.Trace.Initial.State != "a" {
		t.Fatalf("trace = %+v", ce.Trace)
	}
	if !strings.Contains(ce.Error(), "initial a") || !strings.Contains(ce.Error(), "NoA") {
		t.Fatalf("Error() = %q", ce.Error())
	}
}

func TestModelcheckForbiddenAssertion(t *testing.T) {
	base := Machine{
		Name:     "forbid",
		States:   []State{"a", "b"},
		Initial:  []Config{{State: "a"}},
		Events:   []Event{"e"},
		Terminal: map[State]bool{"b": true},
		Transitions: []Transition{
			{Name: "go", From: "a", To: "b", On: "e"},
			{Name: "bad", From: "a", To: "a", On: "e", Guard: func(Vars) bool { return true }, Forbidden: true},
		},
	}
	ce := expectCheckError(t, base, "forbidden")
	if ce.Transition != "bad" {
		t.Fatalf("Transition = %q", ce.Transition)
	}
	if len(ce.Trace.Steps) != 0 || ce.Trace.Initial.State != "a" {
		t.Fatalf("trace = %+v", ce.Trace)
	}
	base.Transitions[1].Guard = func(Vars) bool { return false }
	res := mustExplore(t, base)
	if !res.TransitionsFired["go"] {
		t.Fatal("normal transition did not fire")
	}
	if res.TransitionsFired["bad"] {
		t.Fatal("forbidden assertion counted as fired")
	}
}

func TestModelcheckNondeterminism(t *testing.T) {
	m := Machine{
		Name:     "nondet",
		States:   []State{"a", "b"},
		Initial:  []Config{{State: "a"}},
		Events:   []Event{"e"},
		Terminal: map[State]bool{"b": true},
		Transitions: []Transition{
			{Name: "n2", From: "a", To: "b", On: "e"},
			{Name: "n1", From: "a", To: "b", On: "e"},
		},
	}
	ce := expectCheckError(t, m, "nondeterminism")
	if ce.State != "a" || ce.Event != "e" || ce.Transition != "n1,n2" {
		t.Fatalf("nondeterminism error fields = state %q event %q transition %q", ce.State, ce.Event, ce.Transition)
	}
	reversed := m
	reversed.Transitions = []Transition{m.Transitions[1], m.Transitions[0]}
	ce2 := expectCheckError(t, reversed, "nondeterminism")
	if ce2.Error() != ce.Error() {
		t.Fatalf("nondeterminism error is order dependent:\n%s\n%s", ce.Error(), ce2.Error())
	}
}

func TestModelcheckUnhandledAndIgnored(t *testing.T) {
	unhandled := Machine{
		Name:     "unhandled",
		States:   []State{"a", "b"},
		Initial:  []Config{{State: "a"}},
		Events:   []Event{"e"},
		Terminal: map[State]bool{"b": true},
	}
	ce := expectCheckError(t, unhandled, "unhandled")
	if ce.State != "a" || ce.Event != "e" {
		t.Fatalf("unhandled fields = state %q event %q", ce.State, ce.Event)
	}

	ignored := Machine{
		Name:    "ignored",
		States:  []State{"a", "b"},
		Initial: []Config{{State: "a"}},
		Events:  []Event{"e", "go"},
		Transitions: []Transition{
			{Name: "advance", From: "a", To: "b", On: "go"},
		},
		Terminal: map[State]bool{"b": true},
		Ignored:  map[State]map[Event]bool{"a": {"e": true}},
	}
	res := mustExplore(t, ignored)
	if res.StatesExplored != 2 || res.TransitionsTaken != 1 {
		t.Fatalf("ignored machine result = %+v", res)
	}

	terminalOnly := Machine{
		Name:     "terminal-only",
		States:   []State{"done"},
		Initial:  []Config{{State: "done"}},
		Events:   []Event{"e"},
		Terminal: map[State]bool{"done": true},
	}
	res = mustExplore(t, terminalOnly)
	if res.StatesExplored != 1 || res.TransitionsTaken != 0 {
		t.Fatalf("terminal machine result = %+v", res)
	}
}

func TestModelcheckUnreachable(t *testing.T) {
	m := Machine{
		Name:    "unreachable",
		States:  []State{"a", "b", "c"},
		Initial: []Config{{State: "a"}},
		Events:  []Event{"e"},
		Transitions: []Transition{
			{Name: "go", From: "a", To: "b", On: "e"},
		},
		Terminal: map[State]bool{"b": true, "c": true},
	}
	ce := expectCheckError(t, m, "unreachable")
	if ce.State != "c" {
		t.Fatalf("State = %q, want c", ce.State)
	}
}

func TestModelcheckUncovered(t *testing.T) {
	m := Machine{
		Name:     "uncovered",
		States:   []State{"a", "b"},
		Initial:  []Config{{State: "a"}},
		Events:   []Event{"e"},
		Terminal: map[State]bool{"b": true},
		Transitions: []Transition{
			{Name: "t1", From: "a", To: "b", On: "e"},
			{Name: "t2", From: "a", To: "b", On: "e", Guard: func(Vars) bool { return false }},
		},
	}
	ce := expectCheckError(t, m, "uncovered")
	if ce.Transition != "t2" {
		t.Fatalf("Transition = %q, want t2", ce.Transition)
	}
}

func TestModelcheckLiveness(t *testing.T) {
	m := Machine{
		Name:    "liveness",
		States:  []State{"a"},
		Initial: []Config{{State: "a"}},
		Events:  []Event{"e"},
		Transitions: []Transition{
			{Name: "loop", From: "a", To: "a", On: "e"},
		},
	}
	ce := expectCheckError(t, m, "liveness")
	if ce.State != "a" {
		t.Fatalf("State = %q", ce.State)
	}
	if ce.Trace.Initial.State != "a" {
		t.Fatalf("Trace = %+v", ce.Trace)
	}
}

func TestModelcheckStateCap(t *testing.T) {
	if DefaultMaxStates != 50_000 {
		t.Fatalf("DefaultMaxStates = %d", DefaultMaxStates)
	}
	m := Machine{
		Name:    "cap",
		States:  []State{"a"},
		Initial: []Config{{State: "a", Vars: Vars{"n": "0"}}},
		Events:  []Event{"inc"},
		Transitions: []Transition{{
			Name: "inc", From: "a", To: "a", On: "inc",
			Update: func(v Vars) Vars {
				n, err := strconv.Atoi(v["n"])
				if err != nil {
					panic(err)
				}
				v["n"] = strconv.Itoa(n + 1)
				return v
			},
		}},
		MaxStates: 3,
	}
	ce := expectCheckError(t, m, "state-cap")
	if len(ce.Trace.Steps) != 3 {
		t.Fatalf("state-cap trace steps = %d, want 3", len(ce.Trace.Steps))
	}
}

func TestModelcheckCopyOnWrite(t *testing.T) {
	m := Machine{
		Name:    "copy",
		States:  []State{"a", "b"},
		Initial: []Config{{State: "a", Vars: Vars{"x": "0"}}},
		Events:  []Event{"inc", "stop"},
		Transitions: []Transition{
			{
				Name: "inc", From: "a", To: "a", On: "inc",
				Update: func(v Vars) Vars {
					v["x"] = "1"
					return v
				},
			},
			{
				Name: "stop", From: "a", To: "b", On: "stop",
				Guard: func(v Vars) bool {
					v["x"] = "guard-mutation"
					return true
				},
			},
		},
		Terminal: map[State]bool{"b": true},
	}
	res := mustExplore(t, m)
	initialKey := configKey(Config{State: "a", Vars: Vars{"x": "0"}})
	trace, ok := res.Shortest[initialKey]
	if !ok {
		t.Fatalf("initial configuration mutated or missing; keys %v", keysOf(res.Shortest))
	}
	if trace.Initial.Vars["x"] != "0" || len(trace.Steps) != 0 {
		t.Fatalf("initial trace mutated: %+v", trace)
	}
	for key, tr := range res.Shortest {
		if strings.Contains(key, "guard-mutation") {
			t.Fatalf("guard mutation leaked into config key %q trace %+v", key, tr)
		}
	}
	witness := res.TransitionWitness["inc"]
	if len(witness.Steps) != 1 || witness.Steps[0].Config.Vars["x"] != "1" {
		t.Fatalf("inc witness = %+v", witness)
	}
	if witness.Initial.Vars["x"] != "0" {
		t.Fatalf("inc witness initial mutated: %+v", witness.Initial)
	}
}

func keysOf(m map[string]Trace) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestModelcheckConformHappyPath(t *testing.T) {
	m := Machine{
		Name:    "happy",
		States:  []State{"a", "b"},
		Initial: []Config{{State: "a", Vars: Vars{"x": "0"}}},
		Events:  []Event{"e"},
		Transitions: []Transition{{
			Name: "go", From: "a", To: "b", On: "e", Effect: "write",
			Update: func(Vars) Vars { return Vars{"x": "1"} },
		}},
		Terminal: map[State]bool{"b": true},
	}
	d := &happyDriver{}
	res := Conform(t, m, d)
	if res == nil || !res.TransitionsFired["go"] {
		t.Fatalf("result = %+v", res)
	}
	if d.resets == 0 || len(d.applies) == 0 {
		t.Fatalf("driver was not exercised: resets=%d applies=%v", d.resets, d.applies)
	}
	for _, ev := range d.applies {
		if ev != "e" {
			t.Fatalf("unexpected apply event %q", ev)
		}
	}
}

type happyDriver struct {
	state   State
	vars    Vars
	effects []string
	resets  int
	applies []Event
}

func (d *happyDriver) Reset(t *testing.T, c Config) {
	d.resets++
	d.state = c.State
	d.vars = cloneVars(c.Vars)
	d.effects = []string{}
}

func (d *happyDriver) Supports(ev Event) bool { return ev == "e" }

func (d *happyDriver) Apply(t *testing.T, ev Event, effect string) {
	d.applies = append(d.applies, ev)
	d.state = "b"
	d.vars = Vars{"x": "1"}
	d.effects = append(d.effects, "write")
}

func (d *happyDriver) Observe(t *testing.T) Observation {
	return Observation{Config: Config{State: d.state, Vars: cloneVars(d.vars)}, Effects: append([]string{}, d.effects...)}
}

func TestModelcheckConformMultiInitial(t *testing.T) {
	m := Machine{
		Name:   "multi-initial",
		States: []State{"left", "right", "done"},
		Initial: []Config{
			{State: "left", Vars: Vars{"side": "left"}},
			{State: "right", Vars: Vars{"side": "right"}},
		},
		Events: []Event{"go"},
		Transitions: []Transition{
			{Name: "left-go", From: "left", To: "done", On: "go",
				Update: func(Vars) Vars { return Vars{"side": "left-done"} }},
			{Name: "right-go", From: "right", To: "done", On: "go",
				Update: func(Vars) Vars { return Vars{"side": "right-done"} }},
		},
		Terminal: map[State]bool{"done": true},
	}
	d := &multiInitialDriver{applied: map[string]int{}}
	Conform(t, m, d)
	if d.resets != 4 {
		t.Fatalf("resets = %d, want 4: both empty initial traces and both one-event witnesses must replay", d.resets)
	}
	if d.applied["left"] != 1 || d.applied["right"] != 1 {
		t.Fatalf("applied by initial = %v, want one left and one right", d.applied)
	}
}

type multiInitialDriver struct {
	state   State
	vars    Vars
	resets  int
	applied map[string]int
}

func (d *multiInitialDriver) Reset(t *testing.T, c Config) {
	d.resets++
	d.state = c.State
	d.vars = cloneVars(c.Vars)
}

func (d *multiInitialDriver) Supports(ev Event) bool { return ev == "go" }

func (d *multiInitialDriver) Apply(t *testing.T, ev Event, effect string) {
	side := d.vars["side"]
	d.applied[side]++
	d.state = "done"
	d.vars = Vars{"side": side + "-done"}
}

func (d *multiInitialDriver) Observe(t *testing.T) Observation {
	return Observation{Config: Config{State: d.state, Vars: cloneVars(d.vars)}, Effects: []string{}}
}

func TestModelcheckConformModelOnly(t *testing.T) {
	m := Machine{
		Name:    "modelonly",
		States:  []State{"a", "b", "c"},
		Initial: []Config{{State: "a", Vars: Vars{"v": "0"}}},
		Events:  []Event{"e", "f"},
		Transitions: []Transition{
			{Name: "m", From: "a", To: "b", On: "e"},
			{Name: "go", From: "a", To: "c", On: "f"},
		},
		Terminal:  map[State]bool{"b": true, "c": true},
		ModelOnly: map[string]string{"m": "covered by unit test"},
	}
	d := &modelOnlyDriver{}
	res := Conform(t, m, d)
	if res == nil || !res.TransitionsFired["m"] || !res.TransitionsFired["go"] {
		t.Fatalf("result = %+v", res)
	}
	for _, ev := range d.applies {
		if ev == "e" {
			t.Fatal("ModelOnly event e was replayed")
		}
	}
	if len(d.applies) != 1 || d.applies[0] != "f" {
		t.Fatalf("applies = %v, want [f]", d.applies)
	}
}

type modelOnlyDriver struct {
	state   State
	vars    Vars
	effects []string
	applies []Event
}

func (d *modelOnlyDriver) Reset(t *testing.T, c Config) {
	d.state = c.State
	d.vars = cloneVars(c.Vars)
	d.effects = []string{}
}

func (d *modelOnlyDriver) Supports(ev Event) bool { return ev == "f" }

func (d *modelOnlyDriver) Apply(t *testing.T, ev Event, effect string) {
	d.applies = append(d.applies, ev)
	d.state = "c"
}

func (d *modelOnlyDriver) Observe(t *testing.T) Observation {
	return Observation{Config: Config{State: d.state, Vars: cloneVars(d.vars)}, Effects: append([]string{}, d.effects...)}
}

type funcDriver struct {
	supports  func(Event) bool
	reset     func(*testing.T, Config)
	apply     func(*testing.T, Event, string)
	observe   func(*testing.T) Observation
	applies   []Event
	resetCall int
}

func (d *funcDriver) Reset(t *testing.T, c Config) {
	d.resetCall++
	if d.reset != nil {
		d.reset(t, c)
	}
}

func (d *funcDriver) Supports(ev Event) bool {
	if d.supports == nil {
		return false
	}
	return d.supports(ev)
}

func (d *funcDriver) Apply(t *testing.T, ev Event, effect string) {
	d.applies = append(d.applies, ev)
	if d.apply != nil {
		d.apply(t, ev, effect)
	}
}

func (d *funcDriver) Observe(t *testing.T) Observation {
	if d.observe == nil {
		return Observation{}
	}
	return d.observe(t)
}

func TestModelcheckConformFailures(t *testing.T) {
	cases := []struct {
		scenario string
		want     string
	}{
		{"stale-modelonly", "stale ModelOnly"},
		{"missing-seam", "missing driver seam"},
		{"trace-cap", "exceeds cap 64"},
		{"observation-divergence", "conform divergence"},
		{"effect-divergence", "effect log divergence"},
		{"initial-divergence", "conform divergence at initial state"},
		{"invalid-model", "failed exploration"},
	}
	for _, tc := range cases {
		t.Run(tc.scenario, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run", "^TestModelcheckConformFailureChild$", "-test.v")
			cmd.Env = append(os.Environ(), "MODELCHECK_CONFORM_CHILD="+tc.scenario)
			out, err := cmd.CombinedOutput()
			if ctx.Err() != nil {
				t.Fatalf("child timed out: %v\n%s", ctx.Err(), out)
			}
			if err == nil {
				t.Fatalf("child scenario %q unexpectedly passed:\n%s", tc.scenario, out)
			}
			if !strings.Contains(string(out), tc.want) {
				t.Fatalf("child scenario %q output missing %q:\n%s", tc.scenario, tc.want, out)
			}
		})
	}
}

func TestModelcheckConformFailureChild(t *testing.T) {
	scenario := os.Getenv("MODELCHECK_CONFORM_CHILD")
	if scenario == "" {
		return
	}
	switch scenario {
	case "stale-modelonly":
		m := Machine{
			Name:    "stale",
			States:  []State{"a", "b"},
			Initial: []Config{{State: "a"}},
			Events:  []Event{"e"},
			Transitions: []Transition{
				{Name: "m", From: "a", To: "b", On: "e"},
			},
			Terminal:  map[State]bool{"b": true},
			ModelOnly: map[string]string{"m": "justified"},
		}
		d := &funcDriver{
			supports: func(Event) bool { return true },
			reset:    func(t *testing.T, _ Config) { t.Fatal("validation should fail before replay") },
		}
		Conform(t, m, d)
		t.Fatal("Conform unexpectedly passed")
	case "missing-seam":
		m := validMachine()
		d := &funcDriver{
			supports: func(Event) bool { return false },
			reset:    func(t *testing.T, _ Config) { t.Fatal("validation should fail before replay") },
		}
		Conform(t, m, d)
		t.Fatal("Conform unexpectedly passed")
	case "trace-cap":
		events := make([]Event, 65)
		transitions := make([]Transition, 65)
		for i := range events {
			ev := Event(fmt.Sprintf("e%02d", i))
			events[i] = ev
			transitions[i] = Transition{Name: fmt.Sprintf("t%02d", i), From: "a", To: "done", On: ev}
		}
		m := Machine{
			Name:        "trace-cap",
			States:      []State{"a", "done"},
			Initial:     []Config{{State: "a"}},
			Events:      events,
			Transitions: transitions,
			Terminal:    map[State]bool{"done": true},
		}
		d := &funcDriver{
			supports: func(Event) bool { return true },
			reset:    func(t *testing.T, _ Config) { t.Fatal("replay should not start past cap") },
		}
		Conform(t, m, d)
		t.Fatal("Conform unexpectedly passed")
	case "observation-divergence":
		m := validMachine()
		state := State("a")
		d := &funcDriver{
			supports: func(Event) bool { return true },
			reset:    func(t *testing.T, c Config) { state = c.State },
			apply:    func(t *testing.T, ev Event, effect string) { state = "a" },
			observe: func(t *testing.T) Observation {
				return Observation{Config: Config{State: state}, Effects: []string{}}
			},
		}
		Conform(t, m, d)
		t.Fatal("Conform unexpectedly passed")
	case "effect-divergence":
		m := Machine{
			Name:    "effect",
			States:  []State{"a", "b"},
			Initial: []Config{{State: "a"}},
			Events:  []Event{"e"},
			Transitions: []Transition{{
				Name: "go", From: "a", To: "b", On: "e", Effect: "write",
			}},
			Terminal: map[State]bool{"b": true},
		}
		state := State("a")
		effects := []string{}
		d := &funcDriver{
			supports: func(Event) bool { return true },
			reset: func(t *testing.T, c Config) {
				state = c.State
				effects = []string{}
			},
			apply: func(t *testing.T, ev Event, effect string) {
				state = "b"
				effects = []string{"other"}
			},
			observe: func(t *testing.T) Observation {
				return Observation{Config: Config{State: state}, Effects: append([]string{}, effects...)}
			},
		}
		Conform(t, m, d)
		t.Fatal("Conform unexpectedly passed")
	case "initial-divergence":
		m := validMachine()
		d := &funcDriver{
			supports: func(Event) bool { return true },
			reset:    func(t *testing.T, _ Config) {},
			observe: func(t *testing.T) Observation {
				return Observation{Config: Config{State: "b"}, Effects: []string{}}
			},
		}
		Conform(t, m, d)
		t.Fatal("Conform unexpectedly passed")
	case "invalid-model":
		m := validMachine()
		m.Transitions = append(m.Transitions, Transition{Name: "leak", From: "b", To: "a", On: "e"})
		d := &funcDriver{}
		Conform(t, m, d)
		t.Fatal("Conform unexpectedly passed")
	default:
		t.Fatalf("unknown scenario %q", scenario)
	}
}
