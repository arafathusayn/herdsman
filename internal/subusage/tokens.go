package subusage

import (
	"cmp"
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
)

// Kind is what a number of tokens counts. The kinds are the tool's own and can
// overlap: Codex's input holds its cached part. KindTotal is the number that
// the tool itself calls its use.
type Kind string

const (
	KindInput      Kind = "input"
	KindOutput     Kind = "output"
	KindCacheRead  Kind = "cache_read"
	KindCacheWrite Kind = "cache_write"
	KindTotal      Kind = "total"
)

// Tokens is one number that a tool reported.
type Tokens struct {
	Session string // the tool's own id of the session; empty when not given
	Account string // the id of the organisation; empty when not given
	Plan    string
	Kind    Kind
	Count   int64
	End     time.Time // UTC
	// Series names the counter that the number is of, so that one that is sent
	// twice counts once. It is empty for a number that comes only once.
	Series string
	// Running says that Count is the counter's total since Start. Otherwise it is
	// what came in since the counter's last number.
	Running bool
	Start   time.Time
	// Missed says that use before this number was not seen.
	Missed bool
}

// Report is what one message of a tool says.
type Report struct {
	Session string // of the limits
	Limits  []Reading
	Tokens  []Tokens
}

// Source reads the messages of one session of a tool, in their order.
type Source interface {
	// Line reads the input of the status line.
	Line(raw []byte, now time.Time) (Report, error)
	// Metrics reads an OTLP metrics request in JSON.
	Metrics(raw []byte, now time.Time) (Report, error)
}

// Tool is a service as this package knows it.
type Tool struct {
	// NamesAccount says that its metrics name the organisation. The account of
	// any other tool cannot be known.
	NamesAccount bool
	New          func() Source
}

// Tools lists the services by their name.
var Tools = map[string]Tool{
	"claude":      {NamesAccount: true, New: func() Source { return claudeSource{} }},
	"codex":       {New: func() Source { return codexSource{} }},
	"antigravity": {New: func() Source { return &antigravitySource{outputs: map[string]int64{}} }},
}

var errNoSuchMessage = errors.New("this tool does not send that")

type claudeSource struct{}

func (claudeSource) Line(raw []byte, now time.Time) (Report, error) {
	limits, err := ParseClaudeStatusLine(raw, now)
	if err != nil {
		return Report{}, err
	}
	top, _ := parseObject(raw)
	return Report{Session: top.text("session_id"), Limits: limits}, nil
}

func (claudeSource) Metrics(raw []byte, _ time.Time) (Report, error) {
	points, err := parsePoints(raw, "claude_code.token.usage", "type", map[string]Kind{
		"input": KindInput, "output": KindOutput, "cacheRead": KindCacheRead, "cacheCreation": KindCacheWrite,
	})
	// Its own report adds the four kinds up.
	for _, p := range slices.Clone(points) {
		p.Kind, p.Series = KindTotal, p.Series+"/total"
		points = append(points, p)
	}
	return Report{Tokens: points}, err
}

type codexSource struct{}

func (codexSource) Line([]byte, time.Time) (Report, error) { return Report{}, errNoSuchMessage }

func (codexSource) Metrics(raw []byte, _ time.Time) (Report, error) {
	// The reasoning part is in the output already.
	points, err := parsePoints(raw, "codex.turn.token_usage", "token_type", map[string]Kind{
		"input": KindInput, "output": KindOutput, "cached_input": KindCacheRead, "cache_write_input": KindCacheWrite, "total": KindTotal,
	})
	return Report{Tokens: points}, err
}

// antigravitySource counts Antigravity's calls. Its status line gives the last
// call, and the total output of the conversation. The total input there is the
// size of the conversation and no use at all, so each call has to be seen.
type antigravitySource struct {
	outputs map[string]int64 // the total output by conversation
}

// maxConversations bounds what one session can make the source remember.
const maxConversations = 256

func (*antigravitySource) Metrics([]byte, time.Time) (Report, error) {
	return Report{}, errNoSuchMessage
}

func (s *antigravitySource) Line(raw []byte, now time.Time) (Report, error) {
	limits, err := ParseAntigravityStatusLine(raw, now)
	if err != nil {
		return Report{}, err
	}
	var line struct {
		Session string `json:"session_id"`
		Plan    string `json:"plan_tier"`
		Context struct {
			Output int64 `json:"total_output_tokens"`
			Last   *struct {
				Input      int64 `json:"input_tokens"`
				Output     int64 `json:"output_tokens"`
				CacheRead  int64 `json:"cache_read_input_tokens"`
				CacheWrite int64 `json:"cache_creation_input_tokens"`
			} `json:"current_usage"`
		} `json:"context_window"`
	}
	if err := json.Unmarshal(raw, &line); err != nil {
		return Report{}, errors.New("the status line has a value of another type")
	}
	report := Report{Session: line.Session, Limits: limits}
	last, total := line.Context.Last, line.Context.Output
	if line.Session == "" || total < 0 || total > maxCount {
		return report, nil
	}
	before, known := s.outputs[line.Session]
	if !known {
		// A new conversation shows itself before its first call, with nothing
		// used. One that is resumed shows its last call, which is old.
		if len(s.outputs) < maxConversations {
			s.outputs[line.Session] = total
		}
		return report, nil
	}
	if last == nil || total <= before {
		return report, nil // the same call again, or a line that came late
	}
	if min(last.Input, last.Output, last.CacheRead, last.CacheWrite) < 0 || max(last.Input, last.Output, last.CacheRead, last.CacheWrite) > maxCount {
		return Report{}, errCount
	}
	s.outputs[line.Session] = total
	add := func(kind Kind, count int64, missed bool) {
		report.Tokens = append(report.Tokens, Tokens{Session: line.Session, Plan: line.Plan, Kind: kind, Count: count, End: now.UTC(), Missed: missed})
	}
	output := total - before
	missed := output != last.Output // the total grew by more than this one call
	add(KindInput, last.Input, missed)
	add(KindOutput, output, missed)
	add(KindCacheRead, last.CacheRead, missed)
	add(KindCacheWrite, last.CacheWrite, missed)
	add(KindTotal, last.Input+output, missed) // as its own report does, without the cache
	return report, nil
}

// maxCount is more than anyone uses, and small enough that sums stay exact.
const maxCount = 1 << 50

var errCount = errors.New("a number of tokens cannot be right")

// The part of an OTLP metrics request that is read. Every other field, such as
// the account's email among the attributes, is dropped here.
type (
	otlpMetrics struct {
		ResourceMetrics []struct {
			ScopeMetrics []struct {
				Metrics []otlpMetric `json:"metrics"`
			} `json:"scopeMetrics"`
		} `json:"resourceMetrics"`
	}
	otlpMetric struct {
		Name      string    `json:"name"`
		Sum       *otlpData `json:"sum"`
		Histogram *otlpData `json:"histogram"`
	}
	otlpData struct {
		Points      []json.RawMessage `json:"dataPoints"`
		Temporality json.RawMessage   `json:"aggregationTemporality"`
	}
	otlpPoint struct {
		Attributes []struct {
			Key   string          `json:"key"`
			Value json.RawMessage `json:"value"`
		} `json:"attributes"`
		Start    otlpTime        `json:"startTimeUnixNano"`
		End      otlpTime        `json:"timeUnixNano"`
		AsInt    json.RawMessage `json:"asInt"`
		AsDouble json.RawMessage `json:"asDouble"`
		Sum      json.RawMessage `json:"sum"`
	}
	// otlpTime is a number of nanoseconds, which JSON has as text or as a number.
	otlpTime int64
)

func (t *otlpTime) UnmarshalJSON(raw []byte) error {
	n, err := strconv.ParseInt(strings.Trim(string(raw), `"`), 10, 64)
	if err != nil || n < 0 {
		return errors.New("a time in the metrics cannot be read")
	}
	*t = otlpTime(n)
	return nil
}

func (t otlpTime) time() time.Time { return time.Unix(0, int64(t)).UTC() }

// parsePoints reads one metric. A request that does not have it is fine: a tool
// sends its other metrics too. One value that cannot be read refuses the whole
// request, so that nothing of it counts.
func parsePoints(raw []byte, metric, kindKey string, kinds map[string]Kind) ([]Tokens, error) {
	var request otlpMetrics
	if err := json.Unmarshal(raw, &request); err != nil {
		return nil, errors.New("the metrics request is not OTLP in JSON")
	}
	var out []Tokens
	for _, r := range request.ResourceMetrics {
		for _, s := range r.ScopeMetrics {
			for _, m := range s.Metrics {
				if m.Name != metric {
					continue
				}
				data, histogram := m.Sum, false
				if data == nil {
					data, histogram = m.Histogram, true
				}
				if data == nil {
					return nil, fmt.Errorf("the metric %s is neither a sum nor a histogram", metric)
				}
				running, err := isRunning(data.Temporality)
				if err != nil {
					return nil, err
				}
				for _, p := range data.Points {
					t, ok, err := parsePoint(p, histogram, kindKey, kinds)
					if err != nil {
						return nil, err
					}
					if ok {
						t.Running = running
						out = append(out, t)
					}
				}
			}
		}
	}
	return out, nil
}

// isRunning reads the temporality: 1 is what came in since the last number, 2
// the total since the start.
func isRunning(raw json.RawMessage) (bool, error) {
	switch strings.Trim(string(raw), `"`) {
	case "1", "AGGREGATION_TEMPORALITY_DELTA":
		return false, nil
	case "2", "AGGREGATION_TEMPORALITY_CUMULATIVE":
		return true, nil
	}
	return false, errors.New("the metrics do not say whether their numbers are totals")
}

func parsePoint(raw json.RawMessage, histogram bool, kindKey string, kinds map[string]Kind) (Tokens, bool, error) {
	var p otlpPoint
	if err := json.Unmarshal(raw, &p); err != nil {
		return Tokens{}, false, errors.New("a number in the metrics cannot be read")
	}
	t := Tokens{Start: p.Start.time(), End: p.End.time()}
	slices.SortStableFunc(p.Attributes, func(a, b struct {
		Key   string          `json:"key"`
		Value json.RawMessage `json:"value"`
	}) int {
		return cmp.Compare(a.Key, b.Key)
	})
	series := sha256.New()
	kind := ""
	for _, a := range p.Attributes {
		fmt.Fprintf(series, "%d:%s%d:%s", len(a.Key), a.Key, len(a.Value), a.Value)
		value, _ := parseObject(a.Value)
		text := value.text("stringValue")
		switch a.Key {
		case kindKey:
			kind = text
		case "session.id":
			t.Session = text
		case "organization.id":
			t.Account = text
		case "anthropic.plan":
			t.Plan = text
		}
	}
	t.Series = hex.EncodeToString(series.Sum(nil))
	known := false
	if t.Kind, known = kinds[kind]; !known {
		return Tokens{}, false, nil
	}
	number := p.Sum
	if !histogram {
		number = p.AsInt
		if number == nil {
			number = p.AsDouble
		}
	}
	count, err := strconv.ParseFloat(strings.Trim(string(number), `"`), 64)
	if err != nil || count < 0 || count > maxCount || count != math.Trunc(count) {
		return Tokens{}, false, errCount
	}
	if p.End == 0 {
		return Tokens{}, false, errors.New("a number in the metrics has no time")
	}
	t.Count = int64(count)
	return t, true, nil
}
