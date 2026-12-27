package tools_test

import (
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/usage"
	"github.com/arafathusayn/herdsman/internal/usage/tools"
	"github.com/arafathusayn/herdsman/internal/usage/usagetest"
)

var at = time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)

// The numbers are the last call of a recorded turn.
func TestAntigravityShowsItsLastCall(t *testing.T) {
	report, err := tools.All()["antigravity"].Line(usagetest.Antigravity("a", 363, 2144, 36), at)
	if err != nil || report.Session != "a" || report.Call == nil || report.Call.Output != 363 || report.Call.Plan != "Pro" {
		t.Fatalf("%+v, %v", report, err)
	}
	if last := report.Call.Last; last[usage.KindInput] != 2144 || last[usage.KindOutput] != 36 || last[usage.KindCacheRead] != 10 || last[usage.KindTotal] != 2180 {
		t.Errorf("%v", last)
	}
	if report, err := tools.All()["antigravity"].Line(usagetest.Antigravity("a", 0, 0, 0), at); err != nil || report.Call == nil || report.Call.Last != nil {
		t.Errorf("before the first call: %+v, %v", report, err)
	}
	if report, err := tools.All()["antigravity"].Line([]byte(`{"session_id":"a","plan_tier":"Pro"}`), at); err != nil || report.Call != nil {
		t.Errorf("a line that says nothing about calls: %+v, %v", report, err)
	}
	for name, raw := range map[string][]byte{
		"a negative call without a total": []byte(`{"session_id":"a","context_window":{"current_usage":{"input_tokens":-4,"output_tokens":5}}}`),
		"a negative call":                 usagetest.Antigravity("a", 30, -2, 30),
		"a negative total":                usagetest.Antigravity("a", -5, 0, 0),
		"a huge total":                    usagetest.Antigravity("a", 1<<60, 5, 5),
		"text":                            []byte(`{"session_id":"a","context_window":{"total_output_tokens":"x"}}`),
	} {
		if report, err := tools.All()["antigravity"].Line(raw, at); err == nil {
			t.Errorf("%s was read: %+v", name, report)
		}
	}
}

func TestMetricsAreRead(t *testing.T) {
	point := usagetest.Point{Session: "s", Account: "org", Kind: "cacheRead", Count: 7, Start: at, End: at.Add(time.Minute), Extra: map[string]string{"anthropic.plan": "max", "user.email": "x@example.com"}}
	report, err := tools.All()["claude"].Metrics(usagetest.Claude(point), at)
	if err != nil || len(report.Numbers) != 2 {
		t.Fatalf("%+v, %v", report, err)
	}
	got := report.Numbers[0]
	if got.Kind != usage.KindCacheRead || got.Count != 7 || got.Session != "s" || got.Account != "org" || got.Plan != "max" || !got.End.Equal(at.Add(time.Minute)) || got.Running {
		t.Errorf("%+v", got)
	}
	if n := report.Numbers[1]; n.Kind != usage.KindTotal || n.Count != 7 || n.Counter == got.Counter {
		t.Errorf("total %+v", n)
	}

	report, err = tools.All()["codex"].Metrics(usagetest.Codex(2, usagetest.Point{Kind: "total", Count: 9, Start: at, End: at}, usagetest.Point{Kind: "reasoning_output", Count: 3, Start: at, End: at}), at)
	if err != nil || len(report.Numbers) != 1 || report.Numbers[0].Kind != usage.KindTotal || report.Numbers[0].Count != 9 || !report.Numbers[0].Running {
		t.Errorf("codex %+v, %v", report, err)
	}
	// The tools send other metrics too.
	if report, err := tools.All()["codex"].Metrics(usagetest.Claude(point), at); err != nil || len(report.Numbers) != 0 {
		t.Errorf("another metric: %+v, %v", report, err)
	}
}

func TestMetricsRefuseWhatCannotBeRight(t *testing.T) {
	good := string(usagetest.Claude(usagetest.Point{Session: "s", Kind: "input", Count: 5, Start: at, End: at}))
	for name, raw := range map[string]string{
		"not JSON":        "x",
		"negative":        strings.Replace(good, `"asDouble":5`, `"asDouble":-5`, 1),
		"a fraction":      strings.Replace(good, `"asDouble":5`, `"asDouble":5.5`, 1),
		"text":            strings.Replace(good, `"asDouble":5`, `"asDouble":"NaN"`, 1),
		"too large":       strings.Replace(good, `"asDouble":5`, `"asDouble":1e30`, 1),
		"no number":       strings.Replace(good, `"asDouble":5`, `"other":5`, 1),
		"no temporality":  strings.Replace(good, `"aggregationTemporality":1`, `"aggregationTemporality":0`, 1),
		"no time":         strings.Replace(good, `"timeUnixNano"`, `"other"`, 1),
		"an empty start":  strings.Replace(good, `"startTimeUnixNano":"`, `"startTimeUnixNano":"","x":"`, 1),
		"a start of text": strings.Replace(good, `"startTimeUnixNano":"1`, `"startTimeUnixNano":"x1`, 1),
	} {
		if raw == good {
			t.Fatalf("%s: nothing was replaced in %s", name, good)
		}
		if report, err := tools.All()["claude"].Metrics([]byte(raw), at); err == nil {
			t.Errorf("%s was read: %+v", name, report)
		}
	}
	if _, err := tools.All()["claude"].Metrics([]byte(strings.Replace(good, `"asDouble":5`, `"asInt":"5"`, 1)), at); err != nil {
		t.Errorf("a number as text: %v", err)
	}
	null := strings.Replace(good, `"asDouble":5`, `"asInt":null,"asDouble":5`, 1)
	report, err := tools.All()["claude"].Metrics([]byte(null), at)
	if err != nil || report.Numbers[0].Count != 5 {
		t.Errorf("null beside the number: %+v, %v", report, err)
	}
}

// Nothing came in, but the rest of the point has to be right.
func TestAnEmptyHistogramWithABadTime(t *testing.T) {
	good := string(usagetest.Codex(1, usagetest.Point{Kind: "cached_input", Start: at, End: at}))
	good = strings.Replace(strings.Replace(good, `"count":1,`, "", 1), `"sum":0,`, "", 1)
	if _, err := tools.All()["codex"].Metrics([]byte(good), at); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"startTimeUnixNano", "timeUnixNano"} {
		bad := strings.Replace(good, `"`+key+`":"`, `"`+key+`":"x`, 1)
		if _, err := tools.All()["codex"].Metrics([]byte(bad), at); bad == good || err == nil {
			t.Errorf("%s was taken", bad)
		}
	}
}

func TestAHistogramWithNothingInIt(t *testing.T) {
	for _, count := range []string{`"count":"0",`, ""} {
		raw := strings.Replace(string(usagetest.Codex(1, usagetest.Point{Kind: "cached_input", Start: at, End: at}, usagetest.Point{Kind: "total", Count: 9, Start: at, End: at})), `"count":1,`, count, 1)
		raw = strings.Replace(raw, `"sum":0,`, "", 1)
		report, err := tools.All()["codex"].Metrics([]byte(raw), at)
		if err != nil || len(report.Numbers) != 1 || report.Numbers[0].Count != 9 {
			t.Errorf("%s: %+v, %v", raw, report, err)
		}
	}
}

// The same point can come again in another order and spacing.
func TestACounterHasOneName(t *testing.T) {
	name := func(attributes string) string {
		raw := `{"resourceMetrics":[{"scopeMetrics":[{"metrics":[{"name":"claude_code.token.usage","sum":{"aggregationTemporality":1,"dataPoints":[{"startTimeUnixNano":"1","timeUnixNano":2,"asInt":5,"attributes":[` + attributes + `]}]}}]}]}]}`
		report, err := tools.All()["claude"].Metrics([]byte(raw), at)
		if err != nil || len(report.Numbers) == 0 {
			t.Fatalf("%+v, %v", report, err)
		}
		return report.Numbers[0].Counter
	}
	first := name(`{"key":"type","value":{"stringValue":"input"}},{"key":"model","value":{"stringValue":"a"}}`)
	if again := name(`{"value": {"stringValue": "a"}, "key": "model"}, {"key":"type", "value":{ "stringValue":"input"}}`); again != first {
		t.Error("another name for the same counter")
	}
	if other := name(`{"key":"type","value":{"stringValue":"input"}},{"key":"model","value":{"stringValue":"b"}}`); other == first {
		t.Error("one name for two counters")
	}
}
