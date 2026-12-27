// Package tools reads what Claude Code, Codex and Antigravity send, for the usage
// package. Everything that a message has besides the limits, the token counts,
// the plan and the ids is dropped here.
package tools

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/arafathusayn/herdsman/internal/subusage"
	"github.com/arafathusayn/herdsman/internal/usage"
)

// All returns the tools by the name of their service.
func All() map[string]usage.Tool {
	return map[string]usage.Tool{"claude": claude{}, "codex": codex{}, "antigravity": antigravity{}}
}

var errNoSuchMessage = errors.New("this tool does not send that")

type claude struct{}

func (claude) NamesAccount() bool { return true }

func (claude) Line(raw []byte, now time.Time) (usage.Report, error) {
	limits, err := subusage.ParseClaudeStatusLine(raw, now)
	if err != nil {
		return usage.Report{}, err
	}
	var line struct {
		Session string `json:"session_id"`
	}
	if json.Unmarshal(raw, &line) != nil {
		return usage.Report{}, errType
	}
	return usage.Report{Session: line.Session, Limits: asLimits(limits)}, nil
}

func (claude) Metrics(raw []byte, _ time.Time) (usage.Report, error) {
	numbers, err := parseNumbers(raw, "claude_code.token.usage", "type", map[string]usage.Kind{
		"input": usage.KindInput, "output": usage.KindOutput, "cacheRead": usage.KindCacheRead, "cacheCreation": usage.KindCacheWrite,
	})
	// Its own report adds the four kinds up.
	for _, n := range slices.Clone(numbers) {
		n.Kind, n.Counter = usage.KindTotal, n.Counter+"/total"
		numbers = append(numbers, n)
	}
	return usage.Report{Numbers: numbers}, err
}

type codex struct{}

func (codex) NamesAccount() bool { return false }

func (codex) Line([]byte, time.Time) (usage.Report, error) {
	return usage.Report{}, errNoSuchMessage
}

func (codex) Metrics(raw []byte, _ time.Time) (usage.Report, error) {
	// The reasoning part is in the output already.
	numbers, err := parseNumbers(raw, "codex.turn.token_usage", "token_type", map[string]usage.Kind{
		"input": usage.KindInput, "output": usage.KindOutput, "cached_input": usage.KindCacheRead, "cache_write_input": usage.KindCacheWrite, "total": usage.KindTotal,
	})
	return usage.Report{Numbers: numbers}, err
}

type antigravity struct{}

func (antigravity) NamesAccount() bool { return false }

func (antigravity) Metrics([]byte, time.Time) (usage.Report, error) {
	return usage.Report{}, errNoSuchMessage
}

// Line gives the last call. The total input in the status line is the size of the
// conversation and no use at all, so each call has to be seen.
func (antigravity) Line(raw []byte, now time.Time) (usage.Report, error) {
	limits, err := subusage.ParseAntigravityStatusLine(raw, now)
	if err != nil {
		return usage.Report{}, err
	}
	var line struct {
		Session string `json:"session_id"`
		Plan    string `json:"plan_tier"`
		Context struct {
			Output *int64 `json:"total_output_tokens"`
			Last   *struct {
				Input      int64 `json:"input_tokens"`
				Output     int64 `json:"output_tokens"`
				CacheRead  int64 `json:"cache_read_input_tokens"`
				CacheWrite int64 `json:"cache_creation_input_tokens"`
			} `json:"current_usage"`
		} `json:"context_window"`
	}
	if json.Unmarshal(raw, &line) != nil {
		return usage.Report{}, errType
	}
	report := usage.Report{Session: line.Session, Limits: asLimits(limits)}
	total := line.Context.Output
	counts, call := []int64{0}, &usage.Call{Plan: line.Plan}
	if total != nil {
		counts, call.Output = []int64{*total}, *total
	}
	if last := line.Context.Last; last != nil {
		counts = append(counts, last.Input, last.Output, last.CacheRead, last.CacheWrite)
		call.Last = map[usage.Kind]int64{
			usage.KindInput: last.Input, usage.KindOutput: last.Output, usage.KindCacheRead: last.CacheRead, usage.KindCacheWrite: last.CacheWrite,
			usage.KindTotal: last.Input + last.Output, // as its own report does, without the cache
		}
	}
	if slices.Min(counts) < 0 || slices.Max(counts) > maxCount {
		return usage.Report{}, errCount
	}
	if total != nil { // Without it nobody can tell whether the call is a new one.
		report.Call = call
	}
	return report, nil
}

func asLimits(readings []subusage.Reading) []usage.Limit {
	out := make([]usage.Limit, 0, len(readings))
	for _, r := range readings {
		out = append(out, usage.Limit{Name: r.Group, Plan: r.Plan, State: string(r.State), Window: r.Window, Used: r.Used, ResetsAt: r.ResetsAt, Observed: r.Observed})
	}
	return out
}

// maxCount is more than anyone uses, and small enough that sums stay exact.
const maxCount = 1 << 50

var (
	errCount = errors.New("a number of tokens cannot be right")
	errTime  = errors.New("a time in the metrics cannot be right")
	errStart = errors.New("a running total does not say when it began, so nobody can tell what is new in it")
	errType  = errors.New("the status line has a value of another type")
)

// The part of an OTLP metrics request that is read.
type (
	otlpMetrics struct {
		ResourceMetrics []struct {
			ScopeMetrics []struct {
				Metrics []struct {
					Name      string    `json:"name"`
					Sum       *otlpData `json:"sum"`
					Histogram *otlpData `json:"histogram"`
				} `json:"metrics"`
			} `json:"scopeMetrics"`
		} `json:"resourceMetrics"`
	}
	otlpData struct {
		Points      []otlpPoint `json:"dataPoints"`
		Temporality any         `json:"aggregationTemporality"`
	}
	otlpPoint struct {
		Attributes []otlpAttribute `json:"attributes"`
		Start      otlpNumber      `json:"startTimeUnixNano"`
		End        otlpNumber      `json:"timeUnixNano"`
		AsInt      otlpNumber      `json:"asInt"`
		AsDouble   otlpNumber      `json:"asDouble"`
		Sum        otlpNumber      `json:"sum"`
		Count      otlpNumber      `json:"count"`
	}
	otlpAttribute struct {
		Key   string         `json:"key"`
		Value map[string]any `json:"value"`
	}
	// otlpNumber is a number that JSON has as itself or as text. It is empty when
	// it is absent or null.
	otlpNumber string
)

func (n *otlpNumber) UnmarshalJSON(raw []byte) error {
	switch text := string(raw); text {
	case "null":
	case `""`:
		return errCount
	default:
		*n = otlpNumber(strings.Trim(text, `"`))
	}
	return nil
}

func (n otlpNumber) time() (time.Time, bool) {
	nanos, err := strconv.ParseInt(string(n), 10, 64)
	if err != nil || nanos <= 0 {
		return time.Time{}, false
	}
	return time.Unix(0, nanos).UTC(), true
}

// parseNumbers reads one metric. A request that does not have it is fine: a tool
// sends its other metrics too. One value that cannot be read refuses the whole
// request, so that nothing of it counts.
func parseNumbers(raw []byte, metric, kindKey string, kinds map[string]usage.Kind) ([]usage.Number, error) {
	var request otlpMetrics
	if json.Unmarshal(raw, &request) != nil {
		return nil, errors.New("the metrics request is not OTLP in JSON")
	}
	var out []usage.Number
	for _, r := range request.ResourceMetrics {
		for _, s := range r.ScopeMetrics {
			for _, m := range s.Metrics {
				if m.Name != metric {
					continue
				}
				data := m.Sum
				if data == nil {
					data = m.Histogram
				}
				if data == nil {
					return nil, fmt.Errorf("the metric %s is neither a sum nor a histogram", metric)
				}
				running := false
				switch data.Temporality {
				case 1.0, "AGGREGATION_TEMPORALITY_DELTA":
				case 2.0, "AGGREGATION_TEMPORALITY_CUMULATIVE":
					running = true
				default:
					return nil, errors.New("the metrics do not say whether their numbers are totals")
				}
				for _, p := range data.Points {
					n, ok, err := parsePoint(p, data == m.Histogram, kindKey, kinds)
					if err != nil {
						return nil, err
					}
					if ok {
						if running && n.Start.IsZero() {
							return nil, errStart
						}
						n.Running = running
						out = append(out, n)
					}
				}
			}
		}
	}
	return out, nil
}

func parsePoint(p otlpPoint, histogram bool, kindKey string, kinds map[string]usage.Kind) (usage.Number, bool, error) {
	var n usage.Number
	kind := ""
	for _, a := range p.Attributes {
		text, _ := a.Value["stringValue"].(string)
		switch a.Key {
		case kindKey:
			kind = text
		case "session.id":
			n.Session = text
		case "organization.id":
			n.Account = text
		case "anthropic.plan":
			n.Plan = text
		}
	}
	counted := false
	if n.Kind, counted = kinds[kind]; !counted {
		return usage.Number{}, false, nil
	}
	started, known := p.Start.time()
	if unset := p.Start == "" || p.Start == "0"; !known && !unset {
		return usage.Number{}, false, errTime
	}
	ended, ok := p.End.time()
	if !ok || ended.Before(started) {
		return usage.Number{}, false, errTime
	}
	count := p.Sum
	switch {
	case histogram && count == "" && (p.Count == "" || p.Count == "0"):
		return usage.Number{}, false, nil // nothing came in
	case !histogram && p.AsInt != "":
		count = p.AsInt
	case !histogram:
		count = p.AsDouble
	}
	value, err := strconv.ParseFloat(string(count), 64)
	if err != nil || value < 0 || value > maxCount || value != math.Trunc(value) {
		return usage.Number{}, false, errCount
	}
	n.Count = int64(value)
	n.Start, n.End, n.Counter = started, ended, counter(p.Attributes)
	return n, true, nil
}

// counter names the counter of a point by its attributes, however the request
// was written.
func counter(attributes []otlpAttribute) string {
	facts := make([]string, 0, len(attributes))
	for _, a := range attributes {
		value, _ := json.Marshal(a.Value) // in the order of the keys
		facts = append(facts, fmt.Sprintf("%d:%s%s", len(a.Key), a.Key, value))
	}
	slices.Sort(facts)
	sum := sha256.Sum256([]byte(strings.Join(facts, "\n")))
	return hex.EncodeToString(sum[:])
}
