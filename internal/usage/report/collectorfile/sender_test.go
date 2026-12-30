package collectorfile_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/usage"
	"github.com/arafathusayn/herdsman/internal/usage/report"
	"github.com/arafathusayn/herdsman/internal/usage/report/collectorfile"
	"github.com/arafathusayn/herdsman/internal/usage/report/staffcsv"
	"github.com/arafathusayn/herdsman/internal/usage/send/otlphttp"
	"github.com/arafathusayn/herdsman/internal/usage/tools"
	"github.com/arafathusayn/herdsman/internal/usage/usagetest"
)

// outbox keeps every event, as a Collector would get them.
type outbox struct{ events []usage.Event }

func (o *outbox) Binding(usage.Rules, string) (usage.Binding, error) {
	return usage.Binding{Person: usage.Person{Issuer: "i", Subject: "ada"}, Series: "yes"}, nil
}

func (o *outbox) Deliver(_ usage.Rules, h usage.Handover) (bool, error) {
	o.events = append(o.events, h.Events...)
	return true, nil
}

// The report reads what herdsman really sends. Nothing else ties the two together,
// because they share no code.
func TestTheReportReadsWhatIsSent(t *testing.T) {
	// The part of the Collector: it adds the sender and writes a line.
	var file strings.Builder
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request map[string]any
		raw, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(raw, &request); err != nil {
			t.Error(err)
		}
		for _, resource := range request["resourceLogs"].([]any) {
			for _, scope := range resource.(map[string]any)["scopeLogs"].([]any) {
				for _, record := range scope.(map[string]any)["logRecords"].([]any) {
					r := record.(map[string]any)
					r["body"] = map[string]any{}
					r["attributes"] = append(r["attributes"].([]any), map[string]any{"key": "verified.email", "value": map[string]any{"stringValue": "ada@example.org"}})
				}
			}
		}
		line, _ := json.Marshal(request)
		file.Write(append(line, '\n'))
	}))
	defer collector.Close()

	now := time.Date(2026, 12, 27, 10, 30, 0, 0, time.UTC)
	reset := time.Date(2026, 12, 28, 3, 0, 0, 0, time.UTC)
	box := &outbox{}
	tracker := usage.New(box, usage.NoMemory{}, tools.All(), usage.Rules{Services: []string{"claude", "codex"}, Accounts: []string{"claude:org"}}, func() time.Time { return now })
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	company, err := usagetest.Begin(tracker, "claude", now)
	must(err)
	must(tracker.Line(company, []byte(fmt.Sprintf(`{"session_id":"s","rate_limits":{"seven_day":{"used_percentage":6.5,"resets_at":%d}}}`, reset.Unix()))))
	now = now.Add(time.Second)
	must(tracker.Metrics(company, usagetest.Claude(usagetest.Point{Session: "s", Account: "org", Kind: "input", Count: 5, Start: now.Add(-time.Second), End: now})))
	own, err := usagetest.Begin(tracker, "codex", now)
	must(err)
	for _, kind := range []string{"input", "total"} {
		for n := int64(1); n <= 2; n++ {
			now = now.Add(time.Second)
			must(tracker.Metrics(own, usagetest.Codex(1, usagetest.Point{Kind: kind, Count: n, Start: now.Add(-time.Second), End: now})))
		}
	}
	exporter, err := otlphttp.New(collector.URL, time.Now)
	must(err)
	for range 2 { // Everything comes twice.
		if answer, err := exporter.Export(t.Context(), "token", box.events); err != nil || answer.Status != 200 {
			t.Fatal(answer, err)
		}
	}

	got, err := report.Make(collectorfile.New(strings.NewReader(file.String())), staffcsv.New(strings.NewReader("email\nada@example.org\n")), report.Week{Year: 2026, Number: 52}, report.Bounds{Near: 80, Low: 10})
	must(err)
	if got.Skipped != (report.Skipped{}) || got.Unverified != 0 || len(got.Seen) != 1 || got.Seen[0] != (report.Person{Email: "ada@example.org", Days: 1, OnStaff: true}) {
		t.Errorf("%+v", got)
	}
	if len(got.Barely) != 1 || got.Barely[0].Service != "claude" || *got.Barely[0].Used != 6.5 || !got.Barely[0].ResetsAt.Equal(reset) || len(got.Unclear) != 0 {
		t.Errorf("barely %+v, unclear %+v", got.Barely, got.Unclear)
	}
	if len(got.Personal) != 1 || got.Personal[0].Service != "codex" || !got.Personal[0].Complete || got.Personal[0].Counts[report.Total] != 3 || got.Personal[0].Counts[report.Input] != 3 {
		t.Errorf("personal %+v", got.Personal)
	}
	if _, given := got.Personal[0].Counts[report.Output]; given {
		t.Error("a number that nobody gave is there")
	}
}
