//go:build acceptance

package modelcheck

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"testing"
)

// MaxConformTraces is the fixed cap on replayed witness traces.
const MaxConformTraces = 64

type Observation struct {
	Config  Config
	Effects []string
}

type Driver interface {
	Reset(t *testing.T, c Config)
	Supports(ev Event) bool
	Apply(t *testing.T, ev Event, effect string)
	Observe(t *testing.T) Observation
}

func normalizeConfig(c Config) Config {
	return Config{State: c.State, Vars: cloneVars(c.Vars)}
}

func canonicalConfigJSON(c Config) string {
	raw, err := json.Marshal(normalizeConfig(c))
	if err != nil {
		return fmt.Sprintf("config marshal error: %v", err)
	}
	return string(raw)
}

func configsEqual(a, b Config) bool {
	return canonicalConfigJSON(a) == canonicalConfigJSON(b)
}

func canonicalEventSeq(tr Trace) string {
	var b strings.Builder
	for _, step := range tr.Steps {
		fmt.Fprintf(&b, "%d:%s;", len(step.Event), step.Event)
	}
	return b.String()
}

type conformCandidate struct {
	trace Trace
	name  string
	kind  string
	label string
	seq   string
}

func sortedByName(in []Transition) []Transition {
	out := append([]Transition(nil), in...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Conform explores the model fail-closed, checks every replayable transition
// has a real driver seam and every ModelOnly entry does not, then replays the
// deduplicated witness trace set against the real driver and compares observed
// configuration and effects step by step.
func Conform(t *testing.T, m Machine, d Driver) *CheckResult {
	t.Helper()
	res, err := Explore(m)
	if err != nil {
		t.Fatalf("model %q failed exploration: %v", m.Name, err)
	}

	for _, tr := range sortedByName(m.Transitions) {
		if tr.Forbidden {
			if _, ok := m.ModelOnly[tr.Name]; ok {
				t.Fatalf("model %q: forbidden transition %q must not appear in ModelOnly", m.Name, tr.Name)
			}
			continue
		}
		justification, isModelOnly := m.ModelOnly[tr.Name]
		supported := d.Supports(tr.On)
		if isModelOnly {
			if strings.TrimSpace(justification) == "" {
				t.Fatalf("model %q: ModelOnly transition %q needs a non-whitespace justification", m.Name, tr.Name)
			}
			if supported {
				t.Fatalf("model %q: stale ModelOnly seam for %q: driver supports event %q", m.Name, tr.Name, tr.On)
			}
		} else if !supported {
			t.Fatalf("model %q: missing driver seam for %s; add a real seam or list it in ModelOnly with justification", m.Name, tr.Name)
		}
	}

	modelOnlyEvents := make(map[Event]bool)
	for name := range m.ModelOnly {
		for _, tr := range m.Transitions {
			if tr.Name == name {
				modelOnlyEvents[tr.On] = true
			}
		}
	}
	for _, tr := range m.Transitions {
		if tr.Forbidden {
			continue
		}
		if _, isModelOnly := m.ModelOnly[tr.Name]; isModelOnly {
			continue
		}
		if modelOnlyEvents[tr.On] {
			t.Fatalf("model %q: replayable transition %q uses event %q also used by a ModelOnly transition", m.Name, tr.Name, tr.On)
		}
	}

	var candidates []conformCandidate
	addCandidate := func(trace Trace, name, kind, label string) {
		candidates = append(candidates, conformCandidate{
			trace: trace, name: name, kind: kind, label: label,
			seq: configKey(trace.Initial) + "\x00" + canonicalEventSeq(trace),
		})
	}
	for _, tr := range sortedByName(m.Transitions) {
		if tr.Forbidden {
			continue
		}
		if _, isModelOnly := m.ModelOnly[tr.Name]; isModelOnly {
			continue
		}
		trace, ok := res.TransitionWitness[tr.Name]
		if !ok {
			t.Fatalf("model %q: transition %q has no witness trace", m.Name, tr.Name)
		}
		addCandidate(trace, tr.Name, "transition", "transition/"+tr.Name)
	}
	states := append([]State(nil), m.States...)
	for st := range m.Terminal {
		if !slices.Contains(states, st) {
			states = append(states, st)
		}
	}
	sort.Slice(states, func(i, j int) bool { return states[i] < states[j] })
	for _, st := range states {
		trace, ok := res.StateWitness[st]
		if !ok {
			continue
		}
		replayable := true
		for _, step := range trace.Steps {
			if _, isModelOnly := m.ModelOnly[step.Transition]; isModelOnly {
				replayable = false
				break
			}
			if !d.Supports(step.Event) {
				replayable = false
				break
			}
		}
		if !replayable {
			continue
		}
		addCandidate(trace, string(st), "state", "state/"+string(st))
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		if candidates[i].name != candidates[j].name {
			return candidates[i].name < candidates[j].name
		}
		if candidates[i].kind != candidates[j].kind {
			return candidates[i].kind < candidates[j].kind
		}
		return candidates[i].label < candidates[j].label
	})
	var selected []conformCandidate
	seenSeq := make(map[string]bool)
	for _, candidate := range candidates {
		if seenSeq[candidate.seq] {
			continue
		}
		seenSeq[candidate.seq] = true
		selected = append(selected, candidate)
	}
	for _, candidate := range selected {
		for i, step := range candidate.trace.Steps {
			if _, isModelOnly := m.ModelOnly[step.Transition]; isModelOnly {
				t.Fatalf("model %q: trace %s step %d uses ModelOnly transition %q", m.Name, candidate.label, i, step.Transition)
			}
			if !d.Supports(step.Event) {
				t.Fatalf("model %q: trace %s step %d event %q is not supported by the driver", m.Name, candidate.label, i, step.Event)
			}
		}
	}
	if len(selected) > MaxConformTraces {
		t.Fatalf("model %q: %d conform traces exceeds cap %d", m.Name, len(selected), MaxConformTraces)
	}
	for _, candidate := range selected {
		candidate := candidate
		t.Run(candidate.label, func(t *testing.T) {
			replayTrace(t, m.Name, d, candidate.trace)
		})
	}
	return res
}

func replayTrace(t *testing.T, modelName string, d Driver, trace Trace) {
	t.Helper()
	initial := normalizeConfig(trace.Initial)
	d.Reset(t, initial)
	obs := d.Observe(t)
	if !configsEqual(initial, obs.Config) {
		t.Fatalf("model %q conform divergence at initial state:\nfull trace:\n%s\nexpected config: %s\nobserved config: %s\nobserved effects: %v",
			modelName, formatTrace(trace), canonicalConfigJSON(initial), canonicalConfigJSON(obs.Config), obs.Effects)
	}
	if obs.Effects != nil && len(obs.Effects) != 0 {
		t.Fatalf("model %q conform effect log divergence at initial state:\nfull trace:\n%s\nexpected effects: []\nobserved effects: %v",
			modelName, formatTrace(trace), obs.Effects)
	}
	expectedEffects := []string{}
	for i, step := range trace.Steps {
		d.Apply(t, step.Event, step.Effect)
		obs = d.Observe(t)
		if step.Effect != "" {
			expectedEffects = append(expectedEffects, step.Effect)
		}
		want := normalizeConfig(step.Config)
		if !configsEqual(want, obs.Config) {
			t.Fatalf("model %q conform divergence at step %d (event %s, transition %s):\nfull trace:\n%s\nexpected config: %s\nobserved config: %s\nexpected effects: %v\nobserved effects: %v",
				modelName, i, step.Event, step.Transition, formatTrace(trace),
				canonicalConfigJSON(want), canonicalConfigJSON(obs.Config), expectedEffects, obs.Effects)
		}
		if obs.Effects != nil && !slices.Equal(obs.Effects, expectedEffects) {
			t.Fatalf("model %q conform effect log divergence at step %d (event %s, transition %s):\nfull trace:\n%s\nexpected effects: %v\nobserved effects: %v",
				modelName, i, step.Event, step.Transition, formatTrace(trace), expectedEffects, obs.Effects)
		}
	}
}
