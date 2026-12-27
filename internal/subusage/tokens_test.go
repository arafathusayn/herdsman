package subusage_test

import (
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/subusage"
	"github.com/arafathusayn/herdsman/internal/usage/usagetest"
)

var at = time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)

func sums(tokens []subusage.Tokens) map[subusage.Kind]int64 {
	out := map[subusage.Kind]int64{}
	for _, n := range tokens {
		out[n.Kind] += n.Count
	}
	return out
}

// The numbers are one recorded turn of five calls and the turn after it. The
// tool's own report said 44119 in, 376 out and 44495 together.
func TestAntigravityCountsEachCallOnce(t *testing.T) {
	source := subusage.Tools["antigravity"].New()
	var all []subusage.Tokens
	send := func(raw []byte) {
		t.Helper()
		report, err := source.Line(raw, at)
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, report.Tokens...)
	}
	send(usagetest.Antigravity("", 0, 0, 0))
	send(usagetest.Antigravity("a", 0, 0, 0))
	total := int64(0)
	for _, call := range [][2]int64{{17282, 144}, {2407, 61}, {2145, 61}, {2145, 61}, {2144, 36}, {17996, 13}} {
		total += call[1]
		send(usagetest.Antigravity("a", total, call[0], call[1]))
		send(usagetest.Antigravity("a", total, call[0], call[1]))
	}
	send(usagetest.Antigravity("a", total-13, 2144, 36)) // late
	got := sums(all)
	if got[subusage.KindInput] != 44119 || got[subusage.KindOutput] != 376 || got[subusage.KindTotal] != 44495 {
		t.Errorf("counted %v", got)
	}
	for _, n := range all {
		if n.Missed {
			t.Fatalf("a call was missed: %+v", n)
		}
	}
}

func TestAntigravityDoesNotCountAnOldCall(t *testing.T) {
	source := subusage.Tools["antigravity"].New()
	for i, line := range []struct {
		raw    []byte
		in     int64
		missed bool
	}{
		{usagetest.Antigravity("resumed", 23, 17254, 23), 0, false},
		{usagetest.Antigravity("resumed", 46, 17790, 23), 17790, false},
		{usagetest.Antigravity("new", 0, 0, 0), 0, false},
		{usagetest.Antigravity("new", 50, 300, 20), 300, true}, // the call before it was not seen
	} {
		report, err := source.Line(line.raw, at)
		if err != nil {
			t.Fatal(err)
		}
		missed := len(report.Tokens) > 0 && report.Tokens[0].Missed
		if got := sums(report.Tokens)[subusage.KindInput]; got != line.in || missed != line.missed {
			t.Errorf("line %d: input %d, missed %v", i, got, missed)
		}
	}
}

func TestMetricsAreRead(t *testing.T) {
	point := usagetest.Point{Session: "s", Account: "org", Kind: "cacheRead", Count: 7, Start: at, End: at.Add(time.Minute), Extra: map[string]string{"anthropic.plan": "max", "user.email": "x@example.com"}}
	report, err := subusage.Tools["claude"].New().Metrics(usagetest.Claude(point), at)
	if err != nil || len(report.Tokens) != 2 {
		t.Fatalf("%+v, %v", report, err)
	}
	got := report.Tokens[0]
	if got.Kind != subusage.KindCacheRead || got.Count != 7 || got.Session != "s" || got.Account != "org" || got.Plan != "max" || !got.End.Equal(at.Add(time.Minute)) || got.Running {
		t.Errorf("%+v", got)
	}
	if n := report.Tokens[1]; n.Kind != subusage.KindTotal || n.Count != 7 || n.Series == got.Series {
		t.Errorf("total %+v", n)
	}

	report, err = subusage.Tools["codex"].New().Metrics(usagetest.Codex(2, usagetest.Point{Kind: "total", Count: 9, Start: at, End: at}, usagetest.Point{Kind: "reasoning_output", Count: 3, Start: at, End: at}), at)
	if err != nil || len(report.Tokens) != 1 || report.Tokens[0].Kind != subusage.KindTotal || report.Tokens[0].Count != 9 || !report.Tokens[0].Running {
		t.Errorf("codex %+v, %v", report, err)
	}
	// The tools send other metrics too.
	if report, err := subusage.Tools["codex"].New().Metrics(usagetest.Claude(point), at); err != nil || len(report.Tokens) != 0 {
		t.Errorf("another metric: %+v, %v", report, err)
	}
}

func TestMetricsRefuseWhatCannotBeRight(t *testing.T) {
	good := string(usagetest.Claude(usagetest.Point{Session: "s", Kind: "input", Count: 5, Start: at, End: at}))
	for name, raw := range map[string]string{
		"not JSON":       "x",
		"negative":       strings.Replace(good, `"asDouble":5`, `"asDouble":-5`, 1),
		"a fraction":     strings.Replace(good, `"asDouble":5`, `"asDouble":5.5`, 1),
		"text":           strings.Replace(good, `"asDouble":5`, `"asDouble":"NaN"`, 1),
		"too large":      strings.Replace(good, `"asDouble":5`, `"asDouble":1e30`, 1),
		"no number":      strings.Replace(good, `"asDouble":5`, `"other":5`, 1),
		"no temporality": strings.Replace(good, `"aggregationTemporality":1`, `"aggregationTemporality":0`, 1),
		"no time":        strings.Replace(good, `"timeUnixNano"`, `"other"`, 1),
	} {
		if raw == good {
			t.Fatalf("%s: nothing was replaced in %s", name, good)
		}
		if report, err := subusage.Tools["claude"].New().Metrics([]byte(raw), at); err == nil {
			t.Errorf("%s was read: %+v", name, report)
		}
	}
	if _, err := subusage.Tools["claude"].New().Metrics([]byte(strings.Replace(good, `"asDouble":5`, `"asInt":"5"`, 1)), at); err != nil {
		t.Errorf("a number as text: %v", err)
	}
}
