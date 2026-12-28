package collectorfile

import (
	"errors"
	"fmt"
	"io"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/arafathusayn/herdsman/internal/usage/report"
)

func readAll(t *testing.T, l *Log) ([]report.Event, report.Skipped) {
	t.Helper()
	var events []report.Event
	skipped, err := l.Each(func(e report.Event) { events = append(events, e) })
	if err != nil {
		t.Fatal(err)
	}
	return events, skipped
}

// recordOf is one record as the Collector writes it.
func recordOf(name string, attributes ...string) string {
	return fmt.Sprintf(`{"timeUnixNano":"1798070400000000000","body":{},"attributes":[%s],"eventName":%q}`, strings.Join(attributes, ","), name)
}

func lineOf(records ...string) string {
	return `{"resourceLogs":[{"resource":{},"scopeLogs":[{"scope":{},"logRecords":[` + strings.Join(records, ",") + "]}]}]}\n"
}

func attribute(key, value string) string { return fmt.Sprintf(`{"key":%q,"value":%s}`, key, value) }
func text(key, value string) string      { return attribute(key, fmt.Sprintf(`{"stringValue":%q}`, value)) }

func with(base []string, more ...string) []string { return append(base[:len(base):len(base)], more...) }

var (
	ada      = text(verifiedEmail, "ada@example.org")
	aLimit   = []string{text("event.id", "1"), ada, text("service", "claude"), text("account.kind", "company")}
	aTokens  = []string{text("event.id", "1"), ada, text("service", "codex"), text("account.kind", "personal")}
	moment   = time.Unix(1798070400, 0).UTC()
	fortytwo = 42.0
)

func TestWhatIsThereIsRead(t *testing.T) {
	event := func(fact report.Fact) report.Event {
		return report.Event{ID: "1", Email: "ada@example.org", Time: moment, Fact: fact}
	}
	for name, c := range map[string]struct {
		record string
		want   report.Event
	}{
		"active":             {recordOf(eventActive, text("event.id", "1"), ada), event(report.Active{})},
		"a subject":          {recordOf(eventActive, text("event.id", "1"), ada, text(verifiedSubject, "s1")), report.Event{ID: "1", Email: "ada@example.org", Subject: "s1", Time: moment, Fact: report.Active{}}},
		"two subjects":       {recordOf(eventActive, text("event.id", "1"), ada, text(verifiedSubject, "s1"), text(verifiedSubject, "s2")), event(report.Active{})},
		"a time as a number": {strings.Replace(recordOf(eventActive, text("event.id", "1"), ada), `"1798070400000000000"`, "1798070400000000000", 1), event(report.Active{})},
		"a limit": {recordOf(eventLimit, with(aLimit, text("limit.name", "five_hour"), text("limit.state", "reported"), attribute("limit.window_seconds", `{"intValue":"18000"}`),
			attribute("limit.used_percent", `{"doubleValue":42}`), text("limit.resets_at", "2026-12-24T02:00:00.5+01:00"))...),
			event(report.Limit{Service: "claude", Company: true, Name: "five_hour", Window: 5 * time.Hour, Used: &fortytwo, ResetsAt: moment.Add(time.Hour + time.Second/2), Applies: true})},
		"a whole percentage":  {recordOf(eventLimit, with(aLimit, attribute("limit.used_percent", `{"intValue":42}`))...), event(report.Limit{Service: "claude", Company: true, Used: &fortytwo, Applies: true})},
		"a limit without all": {recordOf(eventLimit, aLimit...), event(report.Limit{Service: "claude", Company: true, Applies: true})},
		"no such limit":       {recordOf(eventLimit, with(aLimit, text("limit.state", "not_applicable"))...), event(report.Limit{Service: "claude", Company: true})},
		"tokens": {recordOf(eventTokens, with(aTokens, attribute("tokens.total", `{"intValue":"7"}`), attribute("tokens.input", `{"intValue":"0"}`), attribute("tokens.complete", `{"boolValue":true}`))...),
			event(report.Tokens{Service: "codex", Personal: true, Counts: map[report.Kind]int64{report.Total: 7, report.Input: 0}, Complete: true})},
		"tokens without all": {recordOf(eventTokens, aTokens...), event(report.Tokens{Service: "codex", Personal: true, Counts: map[report.Kind]int64{}})},
	} {
		got, skipped := readAll(t, New(strings.NewReader(lineOf(c.record))))
		if len(got) != 1 || !reflect.DeepEqual(got[0], c.want) || skipped != (report.Skipped{}) {
			t.Errorf("%s: %+v, %+v", name, got, skipped)
		}
	}
}

func TestOnlyTheVerifiedEmailCounts(t *testing.T) {
	mallory := text("user.email", "mallory@example.org")
	for name, c := range map[string]struct {
		attributes []string
		want       string
	}{
		"beside another":  {[]string{ada, mallory}, "ada@example.org"},
		"no verified one": {[]string{mallory}, ""},
		"two":             {[]string{ada, text(verifiedEmail, "mallory@example.org")}, ""},
		"the same twice":  {[]string{ada, ada}, ""},
		"no text":         {[]string{attribute(verifiedEmail, `{"intValue":"1"}`)}, ""},
		"empty":           {[]string{text(verifiedEmail, "")}, ""},
		"too long":        {[]string{text(verifiedEmail, strings.Repeat("a", maxText+1))}, ""},
	} {
		got, skipped := readAll(t, New(strings.NewReader(lineOf(recordOf(eventActive, append(c.attributes, text("event.id", "1"))...)))))
		if len(got) != 1 || got[0].Email != c.want || skipped != (report.Skipped{}) {
			t.Errorf("%s: %+v, %+v", name, got, skipped)
		}
	}
}

// What cannot be read is counted, and spoils nothing beside it.
func TestABadReportIsLeftOut(t *testing.T) {
	good := recordOf(eventActive, text("event.id", "1"), ada)
	bad := map[string]string{
		"no time":            strings.Replace(good, "1798070400000000000", "0", 1),
		"no number as time":  strings.Replace(good, "1798070400000000000", "soon", 1),
		"no id":              recordOf(eventActive, ada),
		"two ids":            recordOf(eventActive, ada, text("event.id", "1"), text("event.id", "2")),
		"attributes as text": strings.Replace(good, `"attributes":[`, `"attributes":"x","x":[`, 1),
		"no service":         recordOf(eventLimit, text("event.id", "1"), text("account.kind", "company")),
		"no kind of account": recordOf(eventLimit, text("event.id", "1"), text("service", "claude")),
		"a long service":     recordOf(eventLimit, text("event.id", "1"), text("account.kind", "company"), text("service", strings.Repeat("x", maxText+1))),
	}
	for name, value := range map[string]string{
		"limit.used_percent": `{"doubleValue":-1}`, "limit.used_percent ": `{"doubleValue":"NaN"}`, "limit.used_percent  ": `{"stringValue":"42"}`, "limit.used_percent   ": `{"doubleValue":1e300}`,
		"limit.window_seconds": `{"intValue":"-1"}`, "limit.window_seconds ": `{"intValue":"9223372036854775807"}`, "limit.window_seconds  ": `{"intValue":"1.5"}`,
		"limit.resets_at": `{"stringValue":"tomorrow"}`, "limit.resets_at ": `{"stringValue":"2026-12-24T00:00:00Z"}`, "limit.name": `{"boolValue":true}`,
		"limit.resets_at  ": `{"stringValue":"9999-12-31T23:59:59-01:00"}`,
	} {
		bad[name+value] = recordOf(eventLimit, with(aLimit, attribute(strings.TrimSpace(name), value))...)
	}
	for _, value := range []string{`{"intValue":"-1"}`, `{"intValue":"9223372036854775807"}`, `{}`, `null`} {
		bad["tokens.total"+value] = recordOf(eventTokens, with(aTokens, attribute("tokens.total", value))...)
	}
	bad["tokens.complete"] = recordOf(eventTokens, with(aTokens, attribute("tokens.complete", `{"stringValue":"yes"}`))...)
	for name, record := range bad {
		got, skipped := readAll(t, New(strings.NewReader(lineOf(good, record, good))))
		if len(got) != 2 || skipped != (report.Skipped{Reports: 1}) {
			t.Errorf("%s: %d events, %+v", name, len(got), skipped)
		}
	}
}

func TestLinesThatAreNoReports(t *testing.T) {
	good := lineOf(recordOf(eventActive, text("event.id", "1"), ada))
	in := good + "\n  \n" + "{\"resourceLogs\":[\n" + "[1]\n" + `{"resourceLogs":7}` + "\n" + `{"resourceMetrics":[]}` + "\n" +
		lineOf(`{"body":{"stringValue":"x"}}`, `7`) + `{"resourceLogs":[]}` + "\r\n" + strings.TrimSpace(good) // without an end
	got, skipped := readAll(t, New(strings.NewReader(in)))
	if want := (report.Skipped{Lines: 3, Others: 3}); len(got) != 2 || skipped != want {
		t.Errorf("%d events, %+v", len(got), skipped)
	}
	broken := errors.New("broken")
	if _, err := New(io.MultiReader(strings.NewReader(good), iotest.ErrReader(broken))).Each(func(report.Event) {}); !errors.Is(err, broken) {
		t.Error(err)
	}
}

func TestALongLineIsLeftOut(t *testing.T) {
	good := lineOf(recordOf(eventActive, text("event.id", "1"), ada))
	l := New(strings.NewReader(good + strings.Repeat("x", len(good)) + "\n" + good))
	l.maxLine = len(good)
	if got, skipped := readAll(t, l); len(got) != 2 || skipped.Lines != 1 {
		t.Errorf("%d events, %+v", len(got), skipped)
	}

	// One line of a gigabyte.
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	got, skipped := readAll(t, New(io.MultiReader(io.LimitReader(zeros{}, 1<<30), strings.NewReader("\n"+good))))
	runtime.ReadMemStats(&after)
	if len(got) != 1 || skipped.Lines != 1 {
		t.Errorf("%d events, %+v", len(got), skipped)
	}
	if grew := after.TotalAlloc - before.TotalAlloc; grew > 10*maxLine {
		t.Errorf("%d bytes for a line that is not kept", grew)
	}
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) { return len(p), nil }

func FuzzEach(f *testing.F) {
	f.Add(lineOf(recordOf(eventLimit, with(aLimit, attribute("limit.used_percent", `{"doubleValue":42}`))...)))
	f.Add(lineOf(recordOf(eventTokens, aTokens...)) + "x")
	f.Fuzz(func(t *testing.T, in string) {
		skipped, err := New(strings.NewReader(in)).Each(func(e report.Event) {
			if e.ID == "" || e.Fact == nil || e.Time.Unix() < 0 || len(e.Email) > maxText {
				t.Errorf("%+v", e)
			}
			if l, ok := e.Fact.(report.Limit); ok && (l.Service == "" || l.Window < 0 || l.Used != nil && !(*l.Used >= 0) || !l.ResetsAt.IsZero() && !l.ResetsAt.After(e.Time)) {
				t.Errorf("%+v", l)
			}
		})
		if err != nil || skipped.Lines > strings.Count(in, "\n")+1 {
			t.Errorf("%+v, %v", skipped, err)
		}
	})
}
