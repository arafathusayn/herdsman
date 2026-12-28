//go:build limits

package limits_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/limits"
)

func TestArtifactJSONSchema(t *testing.T) {
	a := limits.Artifact{
		Schema: 1, GeneratedAt: time.Unix(0, 0).UTC(), Command: "wait", Scenario: "idle", Repeat: 0,
		OS: "linux", Arch: "amd64", OSVersion: "test-os", Kernel: "test-kernel", GoVersion: "go1.27.5",
		GOMAXPROCS: 4, PageSizeBytes: 4096, BinarySHA256: "abc", BinaryBytes: 123,
		CPUModel: "cpu", CPUCount: 4, MemTotalBytes: 1024, Runner: limits.Runner{Label: "local", ImageOS: "linux"},
		PinnedEnv: map[string]string{"TMPDIR": "/tmp"},
		WarmupS:   5, WindowS: 20, SampleHz: 1,
		Samples: []limits.SampleJSON{{TMS: 0, CPUS: 0.1, RSSBytes: 10, PeakRSSBytes: 20, PrivateBytes: 5, FDs: 3, Children: 0}},
		Derived: limits.Derived{CPUMS: 100, CPURate: 0.005, PeakRSSBytes: 20, GrowthBytes: 0, FDelta: 0,
			MedianEarlyPrivate: 5, MedianLatePrivate: 5},
		Status: "ok",
	}
	data, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.ToLower(string(data)), "nan") || strings.Contains(strings.ToLower(string(data)), "inf") {
		t.Fatalf("artifact JSON contains NaN/Inf: %s", data)
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"schema", "generated_at", "command", "scenario", "repeat", "os", "arch",
		"os_version", "kernel", "go_version", "gomaxprocs", "page_size_bytes", "binary_sha256", "binary_bytes",
		"cpu_model", "cpu_count", "mem_total_bytes", "runner", "pinned_env", "warmup_s", "window_s",
		"sample_hz", "samples", "derived", "status"} {
		if _, ok := m[key]; !ok {
			t.Errorf("artifact missing key %q", key)
		}
	}
	samples := m["samples"].([]any)
	if len(samples) != 1 {
		t.Fatalf("samples len = %d", len(samples))
	}
	sm := samples[0].(map[string]any)
	for _, key := range []string{"t_ms", "cpu_s", "rss_bytes", "peak_rss_bytes", "private_bytes", "fds", "children"} {
		if _, ok := sm[key]; !ok {
			t.Errorf("sample missing key %q", key)
		}
	}
	dm := m["derived"].(map[string]any)
	for _, key := range []string{"cpu_ms", "cpu_rate", "peak_rss_bytes", "growth_bytes", "fd_delta", "median_early_private", "median_late_private"} {
		if _, ok := dm[key]; !ok {
			t.Errorf("derived missing key %q", key)
		}
	}

	sum := limits.JobSummary{Schema: 1, RunID: "run-1", GeneratedAt: time.Unix(0, 0).UTC(), OS: "linux", Arch: "amd64",
		RunnerImage: "local/test-os", GoVersion: "go1.27.5", Runner: limits.Runner{Label: "local"},
		Scenarios: []limits.ScenarioSummary{{Command: "wait", Scenario: "idle", WindowMS: 20000, Repeats: 3,
			RepeatMedians: []limits.Baseline{{CPUMSMedian: 100}}, Median: limits.Baseline{CPUMSMedian: 100}}}}
	sdata, err := json.Marshal(sum)
	if err != nil {
		t.Fatal(err)
	}
	var smap map[string]any
	if err := json.Unmarshal(sdata, &smap); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"schema", "run_id", "os", "arch", "runner_image", "go_version", "runner", "scenarios"} {
		if _, ok := smap[key]; !ok {
			t.Errorf("job summary missing key %q", key)
		}
	}
	sc := smap["scenarios"].([]any)[0].(map[string]any)
	for _, key := range []string{"command", "scenario", "window_ms", "repeats", "median"} {
		if _, ok := sc[key]; !ok {
			t.Errorf("scenario summary missing key %q", key)
		}
	}
}

func TestEnforceWarnAndFail(t *testing.T) {
	failures := []string{"web repeat 0 status=readiness_timeout: timeout"}
	budgets := []string{"wait/idle cpu 60ms > 50ms"}
	var warn bytes.Buffer
	if err := enforceMode("warn", nil, budgets, &warn); err != nil {
		t.Errorf("warn mode returned error for budget breach: %v", err)
	}
	if !strings.Contains(warn.String(), "WARN limits") || !strings.Contains(warn.String(), budgets[0]) {
		t.Errorf("warn output = %q", warn.String())
	}
	warn.Reset()
	if err := enforceMode("warn", failures, budgets, &warn); err == nil || !strings.Contains(err.Error(), failures[0]) {
		t.Errorf("warn mode = %v; want error naming failed scenario", err)
	}
	if !strings.Contains(warn.String(), budgets[0]) {
		t.Errorf("warn mode output = %q; want budget breach %q", warn.String(), budgets[0])
	}
	if err := enforceMode("fail", nil, budgets, &warn); err == nil || !strings.Contains(err.Error(), budgets[0]) {
		t.Errorf("fail mode = %v; want error naming budget breach", err)
	}
	if err := enforceMode("fail", failures, nil, &warn); err == nil || !strings.Contains(err.Error(), failures[0]) {
		t.Errorf("fail mode = %v; want error naming failed scenario", err)
	}
	if err := enforceMode("fail", failures, budgets, &warn); err == nil ||
		!strings.Contains(err.Error(), failures[0]) || !strings.Contains(err.Error(), budgets[0]) {
		t.Errorf("fail mode = %v; want error naming both failure and budget breach", err)
	}
	if err := enforceMode("fail", nil, nil, &warn); err != nil {
		t.Errorf("fail mode with no violations = %v", err)
	}
	if err := enforceMode("bogus", nil, nil, &warn); err == nil {
		t.Error("invalid enforce mode accepted")
	}
}

func TestParsePairCode(t *testing.T) {
	line := "\n  Pairing request from Browser (127.0.0.1)\n  Code: \x1b[1m123 456\x1b[0m  (expires 10:00:00)\n"
	code, ok := parsePairCode(line)
	if !ok || code != "123456" {
		t.Errorf("parsePairCode = %q, %v; want 123456, true", code, ok)
	}
	if got := stripANSI("Code: \x1b[1m000 001\x1b[0m"); got != "Code: 000 001" {
		t.Errorf("stripANSI = %q", got)
	}
	if _, ok := parsePairCode("no pairing code here"); ok {
		t.Error("parsed a code from unrelated text")
	}
}

func TestTailOutputRedactsSecrets(t *testing.T) {
	cases := []struct {
		name, in string
		forbid   []string
		want     string
	}{
		{"token", "open http://127.0.0.1:3456/#t=SECRET_TOKEN-123 now", []string{"SECRET_TOKEN-123"}, "#t=[redacted]"},
		{"token at end cut", strings.Repeat("x", 700) + " #t=SECRET_TOKEN-456", []string{"SECRET_TOKEN-456", "SECRET_"}, "[redacted]"},
		{"code ansi", "Code: \x1b[1m123 456\x1b[0m  (expires 10:00:00)", []string{"123 456"}, "Code: [redacted]"},
		{"code ansi between", "Code: \x1b[1m1\x1b[0m23 456 (expires)", []string{"23 456"}, "Code: [redacted]"},
		{"plain", "nothing secret here", nil, "nothing secret here"},
	}
	for _, tc := range cases {
		got := tailOutput(tc.in)
		for _, bad := range tc.forbid {
			if strings.Contains(got, bad) {
				t.Errorf("%s: tailOutput contains %q: %q", tc.name, bad, got)
			}
		}
		if !strings.Contains(got, tc.want) {
			t.Errorf("%s: tailOutput = %q; want %q", tc.name, got, tc.want)
		}
	}
}

func TestWebStreamRequestEndsWithContext(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
		_, _ = w.Write([]byte("event: state\n"))
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	resp, err := webStreamRequest(ctx, newHTTPClient(), srv.URL, "device")
	if err == nil {
		_ = resp.Body.Close()
		t.Fatal("webStreamRequest returned a response for a server that held its headers")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("webStreamRequest error = %v; want DeadlineExceeded", err)
	}
}

func TestRenderSummaryMarkdown(t *testing.T) {
	sum := limits.JobSummary{
		Schema: 1, RunID: "run-1", OS: "linux", Arch: "amd64", GoVersion: "go1.27.5",
		Scenarios: []limits.ScenarioSummary{
			{Command: "wait", Scenario: "idle", WindowMS: 20000, Repeats: 3, Status: "ok",
				FDDeltaMedian: 1, Median: limits.Baseline{CPUMSMedian: 60, PeakRSSBytesMedian: 30 << 20, GrowthBytesMedian: 1 << 20}},
			{Command: "up", Scenario: "startup", WindowMS: 20000, Repeats: 3, Status: "ok",
				FDDeltaMedian: 5, Median: limits.Baseline{CPUMSMedian: 250, PeakRSSBytesMedian: 40 << 20, GrowthBytesMedian: 8 << 20}},
			{Command: "mcp", Scenario: "idle", WindowMS: 20000, Repeats: 3, Status: "error",
				Median: limits.Baseline{CPUMSMedian: 0, PeakRSSBytesMedian: 0}},
		},
	}
	budgets := &limits.File{
		Schema: 1,
		Entries: []limits.Entry{
			{OS: "linux", Arch: "amd64", Command: "wait", Scenario: "idle", WindowMS: 20000,
				Budgets: limits.Budgets{CPUMS: 50, PeakRSSBytes: 100 << 20, GrowthBytes: 2 << 20, FDelta: 2}},
			{OS: "linux", Arch: "amd64", Command: "mcp", Scenario: "idle", WindowMS: 20000,
				Budgets: limits.Budgets{CPUMS: 50, PeakRSSBytes: 100 << 20, GrowthBytes: 2 << 20, FDelta: 2}},
		},
	}
	md := renderSummaryMarkdown(sum, budgets, "warn",
		[]string{"mcp repeat 0: <nil>\nline2\rline3"},
		[]string{"wait/idle cpu 60.00ms > 50.00ms"})
	for _, want := range []string{
		"## Limits (linux/amd64, go1.27.5, enforce=warn)",
		"| `wait` | idle | ok | 60.0 / 50.0 ms | 30.0 MiB / 100.0 MiB | 1.0 MiB | 1 | breach |",
		"| `up` | startup | ok | 250.0 ms | 40.0 MiB | — | — | none |",
		"| `mcp` | idle | error | 0.0 / 50.0 ms | 0.0 MiB / 100.0 MiB | 0.0 MiB | 0 | — |",
		"### Failures\n\n```text\nmcp repeat 0: <nil> line2 line3\n```",
		"### Budget breaches",
		"wait/idle cpu 60.00ms > 50.00ms",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("summary markdown missing %q:\n%s", want, md)
		}
	}
}

func TestCommittedBudgetsCoverAllScenarios(t *testing.T) {
	f, err := limits.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	specs := scenarioSpecs()
	if err := validateBudgetCoverage(f, specs); err != nil {
		t.Fatalf("committed budgets coverage: %v", err)
	}

	// Complete synthetic table passes.
	complete := &limits.File{Schema: 1}
	for _, sp := range specs {
		complete.Entries = append(complete.Entries, limits.Entry{
			OS: "linux", Arch: "amd64", Command: sp.command, Scenario: sp.scenario, WindowMS: 20000,
		})
	}
	if err := validateBudgetCoverage(complete, specs); err != nil {
		t.Fatalf("complete table rejected: %v", err)
	}

	// Missing scenario must fail.
	missing := &limits.File{Schema: 1, Entries: complete.Entries[1:]}
	if err := validateBudgetCoverage(missing, specs); err == nil || !strings.Contains(err.Error(), "missing entry") {
		t.Errorf("missing scenario err = %v; want missing entry", err)
	}

	// Stale/unknown scenario must fail.
	stale := &limits.File{Schema: 1, Entries: append(append([]limits.Entry(nil), complete.Entries...), limits.Entry{
		OS: "linux", Arch: "amd64", Command: "old-cmd", Scenario: "idle", WindowMS: 20000,
	})}
	if err := validateBudgetCoverage(stale, specs); err == nil || !strings.Contains(err.Error(), "stale entry") {
		t.Errorf("stale scenario err = %v; want stale entry", err)
	}
}
