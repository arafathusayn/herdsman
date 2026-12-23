//go:build acceptance

package modelcheck

import (
	"fmt"
	"sort"
	"strings"
)

// DefaultMaxStates is the fail-closed exploration cap when Machine.MaxStates
// is unset.
const DefaultMaxStates = 50_000

type State string
type Event string
type Vars map[string]string

type Guard func(Vars) bool
type Update func(Vars) Vars
type Check func(State, Vars) error

type Transition struct {
	Name      string
	From, To  State
	On        Event
	Guard     Guard
	Update    Update
	Effect    string
	Forbidden bool
}

type Invariant struct {
	Name      string
	Check     Check
	ModelOnly bool
}

type Config struct {
	State State
	Vars  Vars
}

type Machine struct {
	Name        string
	States      []State
	Initial     []Config
	Events      []Event
	Transitions []Transition
	Terminal    map[State]bool
	Ignored     map[State]map[Event]bool
	ModelOnly   map[string]string
	Invariants  []Invariant
	MaxStates   int
}

type Step struct {
	Event      Event
	Transition string
	Config     Config
	Effect     string
}

type Trace struct {
	Initial Config
	Steps   []Step
}

type CheckResult struct {
	StatesExplored    int
	TransitionsTaken  int
	Reachable         map[State]bool
	TransitionsFired  map[string]bool
	Shortest          map[string]Trace
	StateWitness      map[State]Trace
	TransitionWitness map[string]Trace
}

type CheckError struct {
	Kind       string
	Invariant  string
	State      State
	Event      Event
	Transition string
	Trace      Trace
	Err        error
}

func (e *CheckError) Error() string {
	var b strings.Builder
	b.WriteString("modelcheck: ")
	b.WriteString(e.Kind)
	if e.Invariant != "" {
		b.WriteString(" invariant=")
		b.WriteString(e.Invariant)
	}
	if e.Transition != "" {
		b.WriteString(" transition=")
		b.WriteString(e.Transition)
	}
	if e.State != "" {
		b.WriteString(" state=")
		b.WriteString(string(e.State))
	}
	if e.Event != "" {
		b.WriteString(" event=")
		b.WriteString(string(e.Event))
	}
	if e.Err != nil {
		b.WriteString(": ")
		b.WriteString(e.Err.Error())
	}
	b.WriteByte('\n')
	b.WriteString(formatTrace(e.Trace))
	return b.String()
}

func (e *CheckError) Unwrap() error { return e.Err }

func cloneVars(v Vars) Vars {
	out := make(Vars, len(v))
	for k, value := range v {
		out[k] = value
	}
	return out
}

func canonicalVars(v Vars) string {
	if len(v) == 0 {
		return ""
	}
	keys := make([]string, 0, len(v))
	for k := range v {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		value := v[k]
		fmt.Fprintf(&b, "%d:%s=%d:%s;", len(k), k, len(value), value)
	}
	return b.String()
}

func configKey(c Config) string {
	return string(c.State) + "\x00" + canonicalVars(c.Vars)
}

func formatVars(v Vars) string {
	keys := make([]string, 0, len(v))
	for k := range v {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	b.WriteByte('{')
	for i, k := range keys {
		if i > 0 {
			b.WriteByte(' ')
		}
		fmt.Fprintf(&b, "%s=%q", k, v[k])
	}
	b.WriteByte('}')
	return b.String()
}

func formatTrace(tr Trace) string {
	if tr.Initial.State == "" && len(tr.Steps) == 0 {
		return "no trace"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "initial %s %s", tr.Initial.State, formatVars(tr.Initial.Vars))
	for _, step := range tr.Steps {
		fmt.Fprintf(&b, "\n--%s/%s(%s)--> %s %s", step.Event, step.Transition, step.Effect, step.Config.State, formatVars(step.Config.Vars))
	}
	return b.String()
}

func defError(format string, args ...any) *CheckError {
	return &CheckError{Kind: "definition", Err: fmt.Errorf(format, args...)}
}

func sortedTransitions(in []Transition) []Transition {
	out := append([]Transition(nil), in...)
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].From != out[j].From {
			return out[i].From < out[j].From
		}
		if out[i].On != out[j].On {
			return out[i].On < out[j].On
		}
		return out[i].Name < out[j].Name
	})
	return out
}

func sortedEvents(in []Event) []Event {
	out := append([]Event(nil), in...)
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func validateMachine(m Machine) error {
	if len(m.States) == 0 {
		return defError("machine has no states")
	}
	stateSet := make(map[State]bool, len(m.States))
	for _, st := range m.States {
		if st == "" {
			return defError("state name is empty")
		}
		if stateSet[st] {
			return defError("duplicate state %q", st)
		}
		stateSet[st] = true
	}
	eventSet := make(map[Event]bool, len(m.Events))
	for _, ev := range m.Events {
		if ev == "" {
			return defError("event name is empty")
		}
		if eventSet[ev] {
			return defError("duplicate event %q", ev)
		}
		eventSet[ev] = true
	}
	for st := range m.Terminal {
		if !stateSet[st] {
			return defError("terminal names undeclared state %q", st)
		}
	}
	byName := make(map[string]Transition, len(m.Transitions))
	for _, tr := range m.Transitions {
		if tr.Name == "" {
			return defError("transition name is empty")
		}
		if _, dup := byName[tr.Name]; dup {
			return defError("duplicate transition %q", tr.Name)
		}
		byName[tr.Name] = tr
		if !stateSet[tr.From] {
			return &CheckError{Kind: "definition", Transition: tr.Name, State: tr.From, Err: fmt.Errorf("transition from undeclared state %q", tr.From)}
		}
		if !stateSet[tr.To] {
			return &CheckError{Kind: "definition", Transition: tr.Name, State: tr.To, Err: fmt.Errorf("transition to undeclared state %q", tr.To)}
		}
		if !eventSet[tr.On] {
			return &CheckError{Kind: "definition", Transition: tr.Name, Event: tr.On, Err: fmt.Errorf("transition on undeclared event %q", tr.On)}
		}
		if m.Terminal[tr.From] {
			return &CheckError{Kind: "definition", Transition: tr.Name, State: tr.From, Err: fmt.Errorf("terminal state %q has outgoing transition %q", tr.From, tr.Name)}
		}
	}
	if len(m.Initial) == 0 {
		return defError("machine has no initial configuration")
	}
	initialSeen := make(map[string]bool, len(m.Initial))
	for _, cfg := range m.Initial {
		if !stateSet[cfg.State] {
			return &CheckError{Kind: "definition", State: cfg.State, Err: fmt.Errorf("initial configuration names undeclared state %q", cfg.State)}
		}
		key := configKey(cfg)
		if key == "" {
			return defError("initial configuration has empty canonical key")
		}
		if initialSeen[key] {
			return &CheckError{Kind: "definition", State: cfg.State, Err: fmt.Errorf("duplicate initial configuration for state %q", cfg.State)}
		}
		initialSeen[key] = true
	}
	for st, events := range m.Ignored {
		if !stateSet[st] {
			return defError("ignored names undeclared state %q", st)
		}
		for ev, ignored := range events {
			if !eventSet[ev] {
				return defError("ignored names undeclared event %q in state %q", ev, st)
			}
			if !ignored {
				continue
			}
			for _, tr := range m.Transitions {
				if tr.From == st && tr.On == ev {
					return &CheckError{Kind: "definition", State: st, Event: ev, Transition: tr.Name, Err: fmt.Errorf("ignored pair (%q,%q) still declares transition %q", st, ev, tr.Name)}
				}
			}
		}
	}
	modelOnlyEvents := make(map[Event]bool)
	for name, justification := range m.ModelOnly {
		tr, ok := byName[name]
		if !ok {
			return defError("ModelOnly names undeclared transition %q", name)
		}
		if tr.Forbidden {
			return &CheckError{Kind: "definition", Transition: name, Err: fmt.Errorf("forbidden transition %q must not be ModelOnly", name)}
		}
		if strings.TrimSpace(justification) == "" {
			return &CheckError{Kind: "definition", Transition: name, Err: fmt.Errorf("ModelOnly transition %q needs a non-whitespace justification", name)}
		}
		modelOnlyEvents[tr.On] = true
	}
	if len(modelOnlyEvents) > 0 {
		for _, tr := range m.Transitions {
			if tr.Forbidden {
				continue
			}
			if _, isModelOnly := m.ModelOnly[tr.Name]; isModelOnly {
				continue
			}
			if modelOnlyEvents[tr.On] {
				return &CheckError{Kind: "definition", Transition: tr.Name, Event: tr.On, Err: fmt.Errorf("replayable transition %q uses event %q also used by a ModelOnly transition", tr.Name, tr.On)}
			}
		}
	}
	for _, inv := range m.Invariants {
		if inv.Check == nil {
			return &CheckError{Kind: "definition", Invariant: inv.Name, Err: fmt.Errorf("invariant %q has nil Check", inv.Name)}
		}
	}
	return nil
}

func guardHolds(g Guard, vars Vars) bool {
	if g == nil {
		return true
	}
	return g(cloneVars(vars))
}

type bfsItem struct {
	cfg   Config
	key   string
	trace Trace
}

// Explore runs exhaustive finite-state BFS, failing closed on definition
// errors, invariant or forbidden-assertion violations, nondeterminism,
// unhandled events, state-cap overflow, unreachable states, uncovered
// transitions, and liveness failures.
func Explore(m Machine) (*CheckResult, error) {
	if err := validateMachine(m); err != nil {
		return nil, err
	}
	res := &CheckResult{
		Reachable:         make(map[State]bool),
		TransitionsFired:  make(map[string]bool),
		Shortest:          make(map[string]Trace),
		StateWitness:      make(map[State]Trace),
		TransitionWitness: make(map[string]Trace),
	}
	maxStates := m.MaxStates
	if maxStates <= 0 {
		maxStates = DefaultMaxStates
	}
	sortedT := sortedTransitions(m.Transitions)
	events := sortedEvents(m.Events)

	initial := make([]Config, 0, len(m.Initial))
	for _, cfg := range m.Initial {
		initial = append(initial, Config{State: cfg.State, Vars: cloneVars(cfg.Vars)})
	}
	sort.Slice(initial, func(i, j int) bool { return configKey(initial[i]) < configKey(initial[j]) })

	configs := make(map[string]Config)
	order := make([]string, 0, len(initial))
	rev := make(map[string][]string)
	queue := make([]bfsItem, 0, len(initial))

	for _, cfg := range initial {
		key := configKey(cfg)
		trace := Trace{Initial: cfg}
		if _, seen := res.Shortest[key]; seen {
			continue
		}
		if len(res.Shortest) >= maxStates {
			return res, &CheckError{Kind: "state-cap", State: cfg.State, Trace: trace, Err: fmt.Errorf("initial configuration exceeds state cap %d", maxStates)}
		}
		res.Shortest[key] = trace
		configs[key] = cfg
		order = append(order, key)
		res.Reachable[cfg.State] = true
		if _, ok := res.StateWitness[cfg.State]; !ok {
			res.StateWitness[cfg.State] = trace
		}
		queue = append(queue, bfsItem{cfg: cfg, key: key, trace: trace})
	}

	for head := 0; head < len(queue); head++ {
		item := queue[head]
		cfg := item.cfg
		for _, inv := range m.Invariants {
			if err := inv.Check(cfg.State, cloneVars(cfg.Vars)); err != nil {
				return res, &CheckError{Kind: "invariant", Invariant: inv.Name, State: cfg.State, Trace: item.trace, Err: err}
			}
		}
		for _, tr := range sortedT {
			if !tr.Forbidden || tr.From != cfg.State {
				continue
			}
			if guardHolds(tr.Guard, cfg.Vars) {
				return res, &CheckError{Kind: "forbidden", Transition: tr.Name, State: cfg.State, Trace: item.trace, Err: fmt.Errorf("forbidden assertion %q held", tr.Name)}
			}
		}
		for _, ev := range events {
			var enabled []Transition
			for _, tr := range sortedT {
				if tr.Forbidden || tr.From != cfg.State || tr.On != ev {
					continue
				}
				if guardHolds(tr.Guard, cfg.Vars) {
					enabled = append(enabled, tr)
				}
			}
			if len(enabled) > 1 {
				names := make([]string, len(enabled))
				for i, tr := range enabled {
					names[i] = tr.Name
				}
				return res, &CheckError{Kind: "nondeterminism", State: cfg.State, Event: ev, Transition: strings.Join(names, ","), Trace: item.trace, Err: fmt.Errorf("enabled transitions: %s", strings.Join(names, ", "))}
			}
			if len(enabled) == 0 {
				if m.Terminal[cfg.State] {
					continue
				}
				if m.Ignored[cfg.State][ev] {
					continue
				}
				return res, &CheckError{Kind: "unhandled", State: cfg.State, Event: ev, Trace: item.trace, Err: fmt.Errorf("no transition or ignored declaration for (%q,%q)", cfg.State, ev)}
			}
			tr := enabled[0]
			var nextVars Vars
			if tr.Update != nil {
				nextVars = cloneVars(tr.Update(cloneVars(cfg.Vars)))
			} else {
				nextVars = cloneVars(cfg.Vars)
			}
			nextCfg := Config{State: tr.To, Vars: nextVars}
			nextKey := configKey(nextCfg)
			steps := make([]Step, len(item.trace.Steps)+1)
			copy(steps, item.trace.Steps)
			steps[len(item.trace.Steps)] = Step{Event: ev, Transition: tr.Name, Config: nextCfg, Effect: tr.Effect}
			nextTrace := Trace{Initial: item.trace.Initial, Steps: steps}
			if _, seen := res.Shortest[nextKey]; !seen && len(res.Shortest) >= maxStates {
				return res, &CheckError{Kind: "state-cap", State: tr.To, Event: ev, Transition: tr.Name, Trace: nextTrace, Err: fmt.Errorf("state cap %d exceeded", maxStates)}
			}
			res.TransitionsTaken++
			res.TransitionsFired[tr.Name] = true
			if _, ok := res.TransitionWitness[tr.Name]; !ok {
				res.TransitionWitness[tr.Name] = nextTrace
			}
			res.Reachable[tr.To] = true
			rev[nextKey] = append(rev[nextKey], item.key)
			if _, seen := res.Shortest[nextKey]; !seen {
				res.Shortest[nextKey] = nextTrace
				configs[nextKey] = nextCfg
				order = append(order, nextKey)
				if _, ok := res.StateWitness[tr.To]; !ok {
					res.StateWitness[tr.To] = nextTrace
				}
				queue = append(queue, bfsItem{cfg: nextCfg, key: nextKey, trace: nextTrace})
			}
		}
	}
	res.StatesExplored = len(res.Shortest)

	for _, st := range m.States {
		if !res.Reachable[st] {
			return res, &CheckError{Kind: "unreachable", State: st, Err: fmt.Errorf("state %q is unreachable", st)}
		}
	}
	for _, tr := range sortedT {
		if tr.Forbidden {
			continue
		}
		if !res.TransitionsFired[tr.Name] {
			witness, _ := res.StateWitness[tr.From]
			return res, &CheckError{Kind: "uncovered", Transition: tr.Name, State: tr.From, Event: tr.On, Trace: witness, Err: fmt.Errorf("transition %q never fired", tr.Name)}
		}
	}
	marked := make(map[string]bool)
	work := make([]string, 0)
	for _, key := range order {
		if m.Terminal[configs[key].State] {
			marked[key] = true
			work = append(work, key)
		}
	}
	for i := 0; i < len(work); i++ {
		for _, prev := range rev[work[i]] {
			if !marked[prev] {
				marked[prev] = true
				work = append(work, prev)
			}
		}
	}
	for _, key := range order {
		if !marked[key] {
			cfg := configs[key]
			return res, &CheckError{Kind: "liveness", State: cfg.State, Trace: res.Shortest[key], Err: fmt.Errorf("configuration cannot reach a terminal state")}
		}
	}
	return res, nil
}
