package otlplogs_test

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/arafathusayn/herdsman/internal/cloud/adapter/otlplogs"
	"github.com/arafathusayn/herdsman/internal/cloud/usage"
	"github.com/arafathusayn/herdsman/internal/cloud/usage/memory"
	local "github.com/arafathusayn/herdsman/internal/usage"
	"github.com/arafathusayn/herdsman/internal/usage/report"
	"github.com/arafathusayn/herdsman/internal/usage/report/collectorfile"
	"github.com/arafathusayn/herdsman/internal/usage/send/otlphttp"
	"github.com/arafathusayn/herdsman/internal/usage/tools"
	"github.com/arafathusayn/herdsman/internal/usage/usagetest"
)

// outbox is a usage.Outbox of a person who is signed in and shares their own use.
type outbox struct{ events []local.Event }

func (o *outbox) Binding(local.Rules, string) (local.Binding, error) {
	return local.Binding{Person: ann, Series: "series"}, nil
}

func (o *outbox) Deliver(_ local.Rules, h local.Handover) (bool, error) {
	o.events = append(o.events, h.Events...)
	return true, nil
}

// say lets an AI tool speak to the code of rc.1 at a moment. It gives the reports that rc.1
// makes of a status line, and of the numbers that come a second later.
func say(t *testing.T, service string, now time.Time, line []byte, numbers ...usagetest.Point) []local.Event {
	t.Helper()
	out := &outbox{}
	at := now
	tracker := local.New(out, local.NoMemory{}, tools.All(), local.Rules{Services: []string{service}, Accounts: []string{"claude:org"}}, func() time.Time { return at })
	secret, err := usagetest.Begin(tracker, service, now)
	if err != nil {
		t.Fatal(err)
	}
	// A message that cannot be read makes no report, so it is no trouble here.
	if line != nil {
		_ = tracker.Line(secret, line)
	}
	at = now.Add(time.Second)
	for i := range numbers {
		numbers[i].Start, numbers[i].End = now, at
	}
	switch service {
	case "claude":
		_ = tracker.Metrics(secret, usagetest.Claude(numbers...))
	case "codex":
		_ = tracker.Metrics(secret, usagetest.Codex(1, numbers...))
	}
	return out.events
}

// oddNames has the first, a middle and the last letter of each kind that Unicode knows, and
// what an AI tool could write by mistake.
func oddNames() []string {
	names := []string{"", " ", "Extra\u00a0capacity", "a\nb", "\x00", "\x1b[31m", "\u200b", "a\u200db", "\u202e", "\ufeff", "\ufffd", "\u3000", "👩‍🚀",
		"e\u0301", "\ue000", "\u2028", "\U0010ffff", `"\`, "<&>", strings.Repeat("x", 320), strings.Repeat("é", 160), strings.Repeat("x", 321)}
	for _, kind := range slices.Sorted(maps.Keys(unicode.Categories)) {
		var all []rune
		for _, r := range unicode.Categories[kind].R16 {
			all = append(all, rune(r.Lo), rune(r.Hi))
		}
		for _, r := range unicode.Categories[kind].R32 {
			all = append(all, rune(r.Lo), rune(r.Hi))
		}
		for _, r := range []rune{all[0], all[len(all)/2], all[len(all)-1]} {
			names = append(names, "a"+string(r)+"b")
		}
	}
	return names
}

// rc.1 drops a report for good when it is refused by itself. So what the local report takes
// of the reports that the code of rc.1 can make, the Cloud takes too. The one exception is
// in docs/adr/0050: the name of a limit with a sign that nothing shows.
func TestNothingThatTheLocalReportTakesIsRefused(t *testing.T) {
	hour := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	var events []local.Event
	status := func(now time.Time, limits map[string]any) {
		line, err := json.Marshal(map[string]any{"session_id": "s", "rate_limits": limits})
		if err != nil {
			t.Fatal(err)
		}
		events = append(events, say(t, "claude", now, line, usagetest.Point{Session: "s", Account: "org", Kind: "input", Count: 1})...)
	}
	for _, name := range oddNames() {
		status(hour, map[string]any{name: map[string]any{"used_percentage": 5, "resets_at": hour.Add(time.Hour).Unix()}})
	}
	for _, now := range []time.Time{hour, hour.Add(1), hour.Add(time.Hour - 1), time.Date(1971, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2262, 1, 1, 0, 0, 0, 0, time.UTC)} {
		seconds := func(after string) json.Number { return json.Number(fmt.Sprint(now.Unix()) + after) }
		for _, reset := range []any{nil, seconds(".0000004"), seconds(".0004"), seconds(".9999999999"), seconds("0"), 253402300799, 253402300799.4} {
			for _, used := range []any{nil, 0, json.Number("-0"), json.Number("5e-324"), json.Number("1e-400"), 0.1, 100, 100.5, 1e6, 1e6 + 1, json.Number("1e308")} {
				status(now, map[string]any{"five_hour": map[string]any{"used_percentage": used, "resets_at": reset}, "x": map[string]any{"used_percentage": used}})
			}
		}
		status(now, nil)
		for _, service := range []string{"claude", "codex", "antigravity"} {
			for _, n := range []int64{0, 1, 1<<50 - 1, 1 << 50} {
				for _, plan := range []string{"", "Pro\u00a0Max", "a\nb", strings.Repeat("x", 400)} {
					var line []byte
					var points []usagetest.Point
					if service == "antigravity" {
						line = []byte(strings.Replace(string(usagetest.Antigravity("s", n, n, n)), `"Pro"`, string(mustJSON(t, plan)), 1))
					}
					for _, kind := range []string{"input", "output", "cacheRead", "total", "cached_input"} {
						points = append(points, usagetest.Point{Session: "s", Account: "own", Kind: kind, Count: n, Extra: map[string]string{"plan": plan, "anthropic.plan": plan}})
					}
					events = append(events, say(t, service, now, line, points...)...)
				}
			}
		}
	}

	var body []byte
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { body, _ = io.ReadAll(r.Body) }))
	defer server.Close()
	exporter, err := otlphttp.New(server.URL, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	limits, sums, both, hidden := 0, 0, 0, 0
	for _, e := range events {
		if _, err := exporter.Export(ctx, "token", []local.Event{e}); err != nil {
			t.Fatal(err)
		}
		var there []report.Event
		if _, err := collectorfile.New(strings.NewReader(string(body) + "\n")).Each(func(e report.Event) { there = append(there, e) }); err != nil {
			t.Fatal(err)
		}
		reports, _, err := otlplogs.Decode(body)
		if err != nil {
			t.Fatalf("%v of %s", err, body)
		}
		refused, err := usage.NewReports(&memory.Store{}).Keep(ctx, "ann", reports)
		if err != nil {
			t.Fatal(err)
		}
		here := len(reports) == 1 && refused == 0
		switch e.Name {
		case local.EventLimit:
			limits++
		case local.EventTokens:
			sums++
		}
		name, _ := e.Attributes["limit.name"].(string)
		shown := !strings.ContainsFunc(name, func(r rune) bool { return !unicode.IsGraphic(r) })
		switch {
		case len(there) == 0:
		case !shown && !here:
			hidden++
		case !shown:
			t.Errorf("%q is taken, and docs/adr/0050 says that it is not", name)
		case !here:
			t.Errorf("only the local report takes %s", body)
		default:
			both++
			if l, ok := reports[0].Fact.(usage.Limit); ok && l.Name != name {
				t.Errorf("the name %q is read as %q", name, l.Name)
			}
		}
	}
	if limits < 500 || sums < 100 || both < 500 || hidden < 10 {
		t.Errorf("the tools said too little: %d limits, %d sums, %d that both take, %d with a hidden sign", limits, sums, both, hidden)
	}
	t.Logf("%d limits, %d sums, %d that both take, %d with a hidden sign", limits, sums, both, hidden)
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
