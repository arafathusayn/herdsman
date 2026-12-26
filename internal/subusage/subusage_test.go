package subusage

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"
)

// 2026-12-26 21:21:54 UTC, when the examples were captured.
var subusageNow = time.Unix(1798320114, 0).UTC()

type subusageParser func([]byte, time.Time) ([]Reading, error)

var subusageParsers = map[string]subusageParser{
	"claude": ParseClaudeStatusLine, "codex": ParseCodexRateLimits, "antigravity": ParseAntigravityStatusLine,
}

// subusageLine writes a reading as "group plan window state used reset".
func subusageLine(r Reading) string {
	used, reset := "-", "-"
	if r.Used != nil {
		used = fmt.Sprintf("%.4f", *r.Used)
	}
	if r.ResetsAt != nil {
		reset = r.ResetsAt.Format(time.RFC3339Nano)
	}
	return fmt.Sprintf("%q %q %v %s %s %s", r.Group, r.Plan, r.Window, r.State, used, reset)
}

const subusageNothing = `"" "" 0s not_reported - -`

func TestParse(t *testing.T) {
	for _, c := range []struct {
		name, service, in string
		want              []string
	}{
		{"example", "claude", `{"rate_limits":{"seven_day":{"used_percentage":17,"resets_at":1798434000}}}`,
			[]string{`"seven_day" "" 168h0m0s reported 17.0000 2026-12-28T05:00:00Z`}},
		{"zero, above 100 and an unknown window, in order", "claude",
			`{"rate_limits":{"seven_day_fable":{"used_percentage":101.25},"seven_day":{"used_percentage":0},"five_hour":{"used_percentage":3}}}`,
			[]string{`"five_hour" "" 5h0m0s reported 3.0000 -`, `"seven_day" "" 168h0m0s reported 0.0000 -`, `"seven_day_fable" "" 0s reported 101.2500 -`}},
		{"no percentage is not zero", "claude", `{"rate_limits":{"five_hour":{"used_percentage":null,"resets_at":1798434000}}}`,
			[]string{`"five_hour" "" 5h0m0s not_reported - 2026-12-28T05:00:00Z`}},
		{"unusable entries leave the others", "claude",
			`{"rate_limits":{"a":7,"b":{"used_percentage":"7"},"c":{"used_percentage":-1},"d":{"used_percentage":1e999},"e":{"used_percentage":1,"resets_at":"soon"},"f":{"used_percentage":1,"resets_at":1798320114},"g":{"resets_at":1},"h":{"used_percentage":1,"resets_at":1e300},"i":null,"j":{"used_percentage":2}}}`,
			[]string{`"j" "" 0s reported 2.0000 -`}},
		{"not there yet", "claude", `{"rate_limits":null}`, []string{subusageNothing}},
		{"limits of the wrong type", "claude", `{"rate_limits":[1]}`, []string{subusageNothing}},
		{"empty", "claude", `{}`, []string{subusageNothing}},

		{"example", "codex", `{"rateLimits":{"limitId":"codex","planType":"pro","primary":{"usedPercent":4,"windowDurationMins":10080,"resetsAt":1798895247},"secondary":null},"rateLimitsByLimitId":{"codex":{"limitId":"codex","planType":"pro","primary":{"usedPercent":4,"windowDurationMins":10080,"resetsAt":1798895247},"secondary":null}}}`,
			[]string{`"codex" "pro" 168h0m0s reported 4.0000 2027-01-02T13:07:27Z`}},
		{"primary first, limits in order", "codex",
			`{"rateLimitsByLimitId":{"z":{"secondary":{"usedPercent":1},"primary":{"usedPercent":9}},"a":{"planType":"plus","secondary":{"usedPercent":5,"windowDurationMins":300}}}}`,
			[]string{`"a" "plus" 5h0m0s reported 5.0000 -`, `"z" "" 0s reported 9.0000 -`, `"z" "" 0s reported 1.0000 -`}},
		{"odd window lengths", "codex",
			`{"rateLimitsByLimitId":{"a":{"primary":{"usedPercent":1,"windowDurationMins":0},"secondary":{"usedPercent":1,"windowDurationMins":-5}},"b":{"primary":{"usedPercent":1,"windowDurationMins":"5"},"secondary":{"usedPercent":1,"windowDurationMins":153722868}}}}`,
			[]string{`"a" "" 0s reported 1.0000 -`, `"a" "" 0s reported 1.0000 -`, `"b" "" 0s reported 1.0000 -`, `"b" "" 0s reported 1.0000 -`}},
		{"no map: the one limit", "codex", `{"rateLimitsByLimitId":{},"rateLimits":{"planType":"pro","primary":{"usedPercent":4}}}`,
			[]string{`"codex" "pro" 0s reported 4.0000 -`}},
		{"no map: the id of the one limit", "codex", `{"rateLimits":{"limitId":"premium","secondary":{}}}`,
			[]string{`"premium" "" 0s not_reported - -`}},
		{"a map without a usable entry is the answer", "codex",
			`{"rateLimits":{"planType":"no","primary":{"usedPercent":4}},"rateLimitsByLimitId":{"c":{"planType":"pro"},"a":{"planType":7},"b":{"planType":"plus","primary":{"usedPercent":-1}}}}`,
			[]string{`"" "plus" 0s not_reported - -`}},
		{"a limit without windows", "codex", `{"rateLimits":{"planType":"pro","primary":null}}`, []string{`"" "pro" 0s not_reported - -`}},

		{"example", "antigravity", `{"plan_tier":"Google AI Ultra","quota":{"gemini-5h":{"remaining_fraction":0.9793732,"reset_time":"2026-12-27T01:44:57Z","reset_in_seconds":15256},"3p-weekly":{"remaining_fraction":1}}}`,
			[]string{`"3p-weekly" "Google AI Ultra" 168h0m0s reported 0.0000 -`, `"gemini-5h" "Google AI Ultra" 5h0m0s reported 2.0627 2026-12-27T01:44:57Z`}},
		{"disabled wins", "antigravity",
			`{"plan_tier":4,"quota":{"a":{"disabled":true,"remaining_fraction":"x","reset_time":"2020-01-01T00:00:00Z"},"b":{"disabled":true,"reset_time":5},"c":{"disabled":true,"remaining_fraction":0.5,"reset_time":"2026-12-28T06:00:00+01:00"},"d":{"disabled":false,"remaining_fraction":0}}}`,
			[]string{`"a" "" 0s not_applicable - -`, `"b" "" 0s not_applicable - -`, `"c" "" 0s not_applicable - 2026-12-28T05:00:00Z`, `"d" "" 0s reported 100.0000 -`}},
		{"more left than there is, and overdrawn", "antigravity", `{"quota":{"a":{"remaining_fraction":1.5},"b":{"remaining_fraction":-0.5},"c":{"remaining_fraction":-1e308}}}`,
			[]string{`"b" "" 0s reported 150.0000 -`}},
	} {
		t.Run(c.service+" "+c.name, func(t *testing.T) {
			got, err := subusageParsers[c.service]([]byte(c.in), subusageNow)
			if err != nil {
				t.Fatal(err)
			}
			var lines []string
			for _, r := range got {
				lines = append(lines, subusageLine(r))
			}
			if !slices.Equal(lines, c.want) {
				t.Errorf("got\n%s\nwant\n%s", strings.Join(lines, "\n"), strings.Join(c.want, "\n"))
			}
			if problem := subusageProblem(c.service, got); problem != "" {
				t.Error(problem)
			}
		})
	}
}

// Each of these reads as something else when a number or a time goes through a
// type that cannot hold it.
func TestParseIsExact(t *testing.T) {
	now := time.Unix(1798320114, 200000000).UTC()
	for service, in := range map[string]string{
		"claude":      `{"rate_limits":{"five_hour":{"used_percentage":87,"resets_at":1798320114.2}}}`,
		"codex":       `{"rateLimits":{"primary":{"usedPercent":-1e-400}}}`,
		"antigravity": `{"quota":{"a":{"remaining_fraction":0.5,"reset_time":"2027-01-01T00:00:00+24:60"}}}`,
	} {
		got, err := subusageParsers[service]([]byte(in), now)
		if err != nil || len(got) != 1 || subusageLine(got[0]) != subusageNothing {
			t.Errorf("%s: %v %v", service, got, err)
		}
	}
	got, err := ParseClaudeStatusLine([]byte(`{"rate_limits":{"five_hour":{"used_percentage":-0.0,"resets_at":1798320114.200000001}}}`), now)
	if err != nil || len(got) != 1 || got[0].ResetsAt == nil || got[0].ResetsAt.Sub(now) != time.Nanosecond || got[0].Used == nil || math.Signbit(*got[0].Used) {
		t.Errorf("one nanosecond left: %v %v", got, err)
	}
}

func TestParseRefusesWhatIsNotAnObject(t *testing.T) {
	for service, parse := range subusageParsers {
		for _, in := range []string{"", "null", "[]", `"x"`, "3", "{", "{} {}"} {
			if got, err := parse([]byte(in), subusageNow); err == nil || got != nil {
				t.Errorf("%s: %q gave %v, %v", service, in, got, err)
			}
		}
	}
}

// subusageProblem names the rule that a list of readings breaks.
func subusageProblem(service string, list []Reading) string {
	if len(list) == 0 {
		return "an empty list without an error"
	}
	for i, r := range list {
		switch {
		case r.Service != service || !r.Observed.Equal(subusageNow):
			return "wrong service or time"
		case (r.Used != nil) != (r.State == StateReported):
			return "a percentage that does not fit the state"
		case r.Used != nil && (*r.Used < 0 || math.IsNaN(*r.Used) || math.IsInf(*r.Used, 0)):
			return "a percentage that cannot be"
		case r.ResetsAt != nil && (!r.ResetsAt.After(subusageNow) || r.ResetsAt.Location() != time.UTC):
			return "a reset that has passed or is not in UTC"
		case r.Window < 0:
			return "a negative window"
		case i > 0 && list[i-1].Group > r.Group:
			return "not in order"
		}
	}
	return ""
}

func subusageFuzz(f *testing.F, service string, seeds ...string) {
	for _, s := range append(seeds, `{}`, `null`, `[]`) {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		list, err := subusageParsers[service](raw, subusageNow)
		var v any
		isObject := false
		if json.Unmarshal(raw, &v) == nil {
			_, isObject = v.(map[string]any)
		}
		// A number too large for any fails the whole decode, not the parser's.
		if err == nil != isObject && !(err == nil && json.Valid(raw)) {
			t.Fatalf("object %v, error %v", isObject, err)
		}
		if err == nil {
			if problem := subusageProblem(service, list); problem != "" {
				t.Fatal(problem)
			}
		}
	})
}

func FuzzParseClaudeStatusLine(f *testing.F) {
	subusageFuzz(f, "claude", `{"rate_limits":{"seven_day":{"used_percentage":17,"resets_at":1798434000}}}`)
}

func FuzzParseCodexRateLimits(f *testing.F) {
	subusageFuzz(f, "codex", `{"rateLimitsByLimitId":{"codex":{"planType":"pro","primary":{"usedPercent":4,"windowDurationMins":10080,"resetsAt":1798895247}}}}`,
		`{"rateLimits":{"limitId":"codex","secondary":{"usedPercent":4}}}`)
}

func FuzzParseAntigravityStatusLine(f *testing.F) {
	subusageFuzz(f, "antigravity", `{"plan_tier":"Pro","quota":{"gemini-5h":{"remaining_fraction":0.97,"reset_time":"2026-12-27T01:44:57Z"},"3p-weekly":{"disabled":true}}}`)
}
