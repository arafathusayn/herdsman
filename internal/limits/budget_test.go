package limits

import (
	"bytes"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestEmbeddedBudgetsSchema(t *testing.T) {
	f, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if f.Schema != 1 {
		t.Errorf("schema = %d; want 1", f.Schema)
	}
	if f.Entries == nil {
		t.Error("entries is nil; want empty array")
	}
	for i, e := range f.Entries {
		if e.OS == "" || e.Arch == "" || e.Command == "" || e.Scenario == "" || e.WindowMS <= 0 {
			t.Errorf("entry %d is incomplete: %+v", i, e)
		}
	}
	if _, err := parseFile([]byte(`{"schema":1,"entries":[{"os":"linux","arch":"amd64","command":"wait","scenario":"idle","window_ms":20000,"budgets":{"cpu_ms":-1}}]}`)); err == nil {
		t.Error("parseFile accepted a negative budget")
	}
	if f.Formula.CPU == "" || f.Formula.PeakRSS == "" || f.Formula.Growth == "" || f.Formula.FDelta != 2 {
		t.Errorf("formula = %+v", f.Formula)
	}
	if f.WatchdogSlack.CPUMultiplier != 2 || f.WatchdogSlack.PeakRSSExtra == "" || f.WatchdogSlack.GrowthMultiplier != 2 || f.WatchdogSlack.FDeltaMultiplier != 2 {
		t.Errorf("watchdog slack = %+v", f.WatchdogSlack)
	}
	slackJSON, err := json.Marshal(f.WatchdogSlack)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(slackJSON), `"cpu_min_ms_per_30s":3000`) {
		t.Errorf("watchdog slack JSON = %s; want cpu_min_ms_per_30s 3000", slackJSON)
	}
	if _, err := parseFile([]byte(`{"schema":1,"unknown":true,"formula":{"cpu":"x","peak_rss":"x","growth":"x","fd_delta":2},` +
		`"watchdog_slack":{"cpu_min_ms_per_30s":3000,"cpu_multiplier":2,"peak_rss_extra":"x","growth_multiplier":2,"fd_multiplier":2},"entries":[]}`)); err == nil {
		t.Error("strict decode accepted unknown field")
	}
}

func TestBudgetFormulaFromFiveRuns(t *testing.T) {
	jobs := []Baseline{
		{CPUMSMedian: 10, PeakRSSBytesMedian: 100 << 20, GrowthBytesMedian: 1 << 20, FDsMedian: 3},
		{CPUMSMedian: 20, PeakRSSBytesMedian: 100 << 20, GrowthBytesMedian: 1 << 20, FDsMedian: 4},
		{CPUMSMedian: 30, PeakRSSBytesMedian: 100 << 20, GrowthBytesMedian: 1 << 20, FDsMedian: 5},
		{CPUMSMedian: 40, PeakRSSBytesMedian: 100 << 20, GrowthBytesMedian: 1 << 20, FDsMedian: 6},
		{CPUMSMedian: 50, PeakRSSBytesMedian: 100 << 20, GrowthBytesMedian: 1 << 20, FDsMedian: 7},
	}
	meta := EntryMeta{OS: "linux", Arch: "amd64", RunnerImage: "ubuntu/24.04", GoVersion: "go1.27.5",
		Command: "wait", Scenario: "idle", WindowMS: 20000}
	e, err := ComputeEntry(meta, jobs)
	if err != nil {
		t.Fatalf("ComputeEntry: %v", err)
	}
	if e.Runs != 5 || e.WindowMS != 20000 {
		t.Errorf("runs/window = %d/%d; want 5/20000", e.Runs, e.WindowMS)
	}
	if e.Baseline.CPUMSMedian != 30 || e.Baseline.PeakRSSBytesMedian != 100<<20 ||
		e.Baseline.GrowthBytesMedian != 1<<20 || e.Baseline.FDsMedian != 5 {
		t.Errorf("baseline = %+v", e.Baseline)
	}
	if e.Budgets.CPUMS != 90 {
		t.Errorf("cpu budget = %v; want 90 (3x median)", e.Budgets.CPUMS)
	}
	if e.Budgets.PeakRSSBytes != 125<<20 {
		t.Errorf("peak budget = %d; want 125 MiB", e.Budgets.PeakRSSBytes)
	}
	if e.Budgets.GrowthBytes != 2<<20 || e.Budgets.FDelta != 2 {
		t.Errorf("growth/fd = %d/%d; want 2MiB/2", e.Budgets.GrowthBytes, e.Budgets.FDelta)
	}
	if e.Watchdog.CPUMSPer30S != 3000 {
		t.Errorf("watchdog cpu/30s = %v; want floor 3000", e.Watchdog.CPUMSPer30S)
	}
	if e.Watchdog.PeakRSSBytes != 150<<20 {
		t.Errorf("watchdog peak = %d; want 150 MiB", e.Watchdog.PeakRSSBytes)
	}
	if e.Watchdog.GrowthBytes != 4<<20 || e.Watchdog.FDelta != 4 {
		t.Errorf("watchdog growth/fd = %d/%d; want 4MiB/4", e.Watchdog.GrowthBytes, e.Watchdog.FDelta)
	}

	low := []Baseline{
		{CPUMSMedian: 1, PeakRSSBytesMedian: 1 << 20},
		{CPUMSMedian: 2, PeakRSSBytesMedian: 1 << 20},
		{CPUMSMedian: 3, PeakRSSBytesMedian: 1 << 20},
		{CPUMSMedian: 4, PeakRSSBytesMedian: 1 << 20},
		{CPUMSMedian: 5, PeakRSSBytesMedian: 1 << 20},
	}
	lowEntry, err := ComputeEntry(meta, low)
	if err != nil {
		t.Fatal(err)
	}
	if lowEntry.Budgets.CPUMS != 50 {
		t.Errorf("cpu floor = %v; want 50", lowEntry.Budgets.CPUMS)
	}
	if lowEntry.Budgets.PeakRSSBytes != 11<<20 {
		t.Errorf("peak floor = %d; want 11 MiB (1 + 10)", lowEntry.Budgets.PeakRSSBytes)
	}
	if lowEntry.Watchdog.CPUMSPer30S != 3000 {
		t.Errorf("low watchdog cpu/30s = %v; want floor 3000", lowEntry.Watchdog.CPUMSPer30S)
	}
	high := []Baseline{
		{CPUMSMedian: 400, PeakRSSBytesMedian: 100 << 20},
		{CPUMSMedian: 400, PeakRSSBytesMedian: 100 << 20},
		{CPUMSMedian: 400, PeakRSSBytesMedian: 100 << 20},
		{CPUMSMedian: 400, PeakRSSBytesMedian: 100 << 20},
		{CPUMSMedian: 400, PeakRSSBytesMedian: 100 << 20},
	}
	hi, err := ComputeEntry(meta, high)
	if err != nil {
		t.Fatal(err)
	}
	if hi.Budgets.CPUMS != 1200 {
		t.Errorf("high cpu budget = %v; want 1200 (floor not on harness budget)", hi.Budgets.CPUMS)
	}
	if hi.Watchdog.CPUMSPer30S != 3600 {
		t.Errorf("high watchdog cpu/30s = %v; want 3600", hi.Watchdog.CPUMSPer30S)
	}
	highScaled := meta
	highScaled.WindowMS = 10000
	hs, err := ComputeEntry(highScaled, high)
	if err != nil {
		t.Fatal(err)
	}
	if hs.Budgets.CPUMS != 1200 || hs.Watchdog.CPUMSPer30S != 7200 {
		t.Errorf("high 10s budget/watchdog = %v/%v; want 1200/7200", hs.Budgets.CPUMS, hs.Watchdog.CPUMSPer30S)
	}
	if _, err := ComputeEntry(meta, jobs[:4]); err == nil {
		t.Error("ComputeEntry accepted 4 runs; want error")
	}
	scaled := meta
	scaled.WindowMS = 10000
	s, err := ComputeEntry(scaled, jobs)
	if err != nil {
		t.Fatal(err)
	}
	if s.Budgets.CPUMS != 90 {
		t.Errorf("10s cpu budget = %v; want 90 unchanged", s.Budgets.CPUMS)
	}
	if s.Watchdog.CPUMSPer30S != 3000 {
		t.Errorf("watchdog cpu/30s at 10s window = %v; want floor 3000", s.Watchdog.CPUMSPer30S)
	}
}

func TestBudgetLookup(t *testing.T) {
	f := &File{Schema: 1, Entries: []Entry{
		{OS: "linux", Arch: "amd64", Command: "web", Scenario: "idle"},
		{OS: "linux", Arch: "arm64", Command: "web", Scenario: "idle"},
		{OS: "linux", Arch: "amd64", Command: "web", Scenario: "light"},
	}}
	if e, ok := Lookup(f, "linux", "amd64", "web", "light"); !ok || e.Scenario != "light" {
		t.Errorf("Lookup light = %+v, %v", e, ok)
	}
	if e, ok := Lookup(f, "linux", "arm64", "web", "idle"); !ok || e.Arch != "arm64" {
		t.Errorf("Lookup arm64 idle = %+v, %v; want arm64", e, ok)
	}
	if _, ok := Lookup(f, "linux", "riscv64", "web", "idle"); ok {
		t.Error("Lookup fell back to another architecture")
	}
	if _, ok := Lookup(f, "linux", "amd64", "web", "missing"); ok {
		t.Error("Lookup found missing scenario")
	}
	if _, ok := Lookup(f, "darwin", "amd64", "web", "idle"); ok {
		t.Error("Lookup found wrong OS")
	}
	if _, ok := Lookup(nil, "linux", "amd64", "web", "idle"); ok {
		t.Error("Lookup(nil) found an entry")
	}
}

func writeSummary(t *testing.T, dir string, sum JobSummary) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	data, err := json.MarshalIndent(sum, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "job-summary.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	// A same-named repeat file in each run directory must not collide during recursion.
	if err := os.WriteFile(filepath.Join(dir, "repeat-0.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func makeSummary(runID string, cpu float64, peak int64, runnerImage, goVersion string) JobSummary {
	return JobSummary{
		Schema: 1, RunID: runID, GeneratedAt: time.Unix(0, 0).UTC(),
		OS: "linux", Arch: "amd64", RunnerImage: runnerImage, GoVersion: goVersion,
		Scenarios: []ScenarioSummary{{
			Command: "wait", Scenario: "idle", WindowMS: 20000, Repeats: 3, Status: "ok",
			Median: Baseline{CPUMSMedian: cpu, PeakRSSBytesMedian: peak, GrowthBytesMedian: 1 << 20, FDsMedian: 4},
		}},
	}
}

func TestBuildBudgetsFromArtifacts(t *testing.T) {
	root := t.TempDir()
	cp := []float64{10, 20, 30, 40, 50}
	peak := []int64{100 << 20, 100 << 20, 100 << 20, 100 << 20, 100 << 20}
	for i := 0; i < 5; i++ {
		dir := filepath.Join(root, "job-"+string(rune('a'+i)), "limits-artifacts")
		writeSummary(t, dir, makeSummary("run-"+string(rune('a'+i)), cp[i], peak[i], "ubuntu/24.04", "go1.27.5"))
	}
	f, err := BuildFromArtifacts(root)
	if err != nil {
		t.Fatalf("BuildFromArtifacts: %v", err)
	}
	if len(f.Entries) != 1 {
		t.Fatalf("entries = %d; want 1", len(f.Entries))
	}
	e := f.Entries[0]
	if e.Baseline.CPUMSMedian != 30 || e.Budgets.CPUMS != 90 {
		t.Errorf("cpu median/budget = %v/%v; want 30/90", e.Baseline.CPUMSMedian, e.Budgets.CPUMS)
	}
	if e.OS != "linux" || e.Arch != "amd64" || e.Command != "wait" || e.Scenario != "idle" {
		t.Errorf("entry metadata = %+v", e)
	}

	short := t.TempDir()
	for i := 0; i < 4; i++ {
		writeSummary(t, filepath.Join(short, "job-"+string(rune('a'+i))), makeSummary("short-"+strconv.Itoa(i), cp[i], peak[i], "ubuntu/24.04", "go1.27.5"))
	}
	if _, err := BuildFromArtifacts(short); err == nil {
		t.Error("BuildFromArtifacts accepted only 4 runs")
	} else if !strings.Contains(err.Error(), "need 5 baseline runs") {
		t.Errorf("4-run error = %v; want need 5 baseline runs", err)
	}

	dup := t.TempDir()
	for i := 0; i < 5; i++ {
		writeSummary(t, filepath.Join(dup, "job-"+string(rune('a'+i))), makeSummary("same-id", cp[i], peak[i], "ubuntu/24.04", "go1.27.5"))
	}
	if _, err := BuildFromArtifacts(dup); err == nil {
		t.Error("BuildFromArtifacts accepted duplicate run_id")
	}

	mismatch := t.TempDir()
	for i := 0; i < 5; i++ {
		img := "ubuntu/24.04"
		if i == 4 {
			img = "ubuntu/26.04"
		}
		writeSummary(t, filepath.Join(mismatch, "job-"+string(rune('a'+i))), makeSummary("run-"+string(rune('a'+i)), cp[i], peak[i], img, "go1.27.5"))
	}
	if _, err := BuildFromArtifacts(mismatch); err == nil {
		t.Error("BuildFromArtifacts accepted fingerprint mismatch")
	}
}

func TestBuildBudgetsRejectsNonOKScenario(t *testing.T) {
	root := t.TempDir()
	cp := []float64{10, 20, 30, 40, 50}
	peak := []int64{100 << 20, 100 << 20, 100 << 20, 100 << 20, 100 << 20}
	for i := 0; i < 5; i++ {
		sum := makeSummary("run-"+string(rune('a'+i)), cp[i], peak[i], "ubuntu/24.04", "go1.27.5")
		if i == 4 {
			sum.Scenarios[0].Status = "error"
		}
		writeSummary(t, filepath.Join(root, "job-"+string(rune('a'+i))), sum)
	}
	if _, err := BuildFromArtifacts(root); err == nil {
		t.Error("BuildFromArtifacts accepted a non-ok scenario summary")
	}
}

func TestParseFileRejectsInvalid(t *testing.T) {
	good := `{"schema":1,"formula":{"cpu":"x","peak_rss":"x","growth":"x","fd_delta":2},` +
		`"watchdog_slack":{"cpu_min_ms_per_30s":3000,"cpu_multiplier":2,"peak_rss_extra":"x","growth_multiplier":2,"fd_multiplier":2},` +
		`"entries":[{"os":"linux","arch":"amd64","command":"wait","scenario":"idle","window_ms":20000,` +
		`"baseline":{"cpu_ms_median":1},"budgets":{"cpu_ms":1},"watchdog":{"cpu_ms_per_30s":1}}]}`
	if _, err := parseFile([]byte(good)); err != nil {
		t.Fatalf("valid file rejected: %v", err)
	}
	cases := []struct {
		name string
		data string
	}{
		{"trailing", good + `{"schema":1}`},
		{"missing os", strings.Replace(good, `"os":"linux"`, `"os":""`, 1)},
		{"missing arch", strings.Replace(good, `"arch":"amd64"`, `"arch":""`, 1)},
		{"missing command", strings.Replace(good, `"command":"wait"`, `"command":""`, 1)},
		{"missing scenario", strings.Replace(good, `"scenario":"idle"`, `"scenario":""`, 1)},
		{"zero window", strings.Replace(good, `"window_ms":20000`, `"window_ms":0`, 1)},
		{"negative window", strings.Replace(good, `"window_ms":20000`, `"window_ms":-1`, 1)},
		{"negative baseline", strings.Replace(good, `"cpu_ms_median":1`, `"cpu_ms_median":-1`, 1)},
		{"negative budget", strings.Replace(good, `"cpu_ms":1`, `"cpu_ms":-1`, 1)},
		{"negative watchdog", strings.Replace(good, `"cpu_ms_per_30s":1`, `"cpu_ms_per_30s":-1`, 1)},
		{"duplicate key", strings.Replace(good, `]}`,
			`,{"os":"linux","arch":"amd64","command":"wait","scenario":"idle","window_ms":20000}]}`, 1)},
	}
	for _, tc := range cases {
		if _, err := parseFile([]byte(tc.data)); err == nil {
			t.Errorf("parseFile accepted %s", tc.name)
		}
	}
}

func TestMedianEvenMean(t *testing.T) {
	if got := medianFloat([]float64{10, 20}); got != 15 {
		t.Errorf("medianFloat([10 20]) = %v; want 15", got)
	}
	if got := medianInt64([]int64{10, 20}); got != 15 {
		t.Errorf("medianInt64([10 20]) = %v; want 15", got)
	}
	if got := medianFloat([]float64{30, 10, 20, 40}); got != 25 {
		t.Errorf("medianFloat([30 10 20 40]) = %v; want 25", got)
	}
}

func TestBuildBudgetsRefusesSymlinkAndOversize(t *testing.T) {
	cp := []float64{10, 20, 30, 40, 50}
	peak := []int64{100 << 20, 100 << 20, 100 << 20, 100 << 20, 100 << 20}
	root := t.TempDir()
	for i := 0; i < 5; i++ {
		writeSummary(t, filepath.Join(root, "job-"+string(rune('a'+i))), makeSummary("run-"+string(rune('a'+i)), cp[i], peak[i], "ubuntu/24.04", "go1.27.5"))
	}
	linkJob := filepath.Join(root, "job-a")
	linkPath := filepath.Join(linkJob, "job-summary.json")
	target := filepath.Join(t.TempDir(), "target.json")
	data, err := json.MarshalIndent(makeSummary("run-a", cp[0], peak[0], "ubuntu/24.04", "go1.27.5"), "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(linkPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, linkPath); err != nil {
		t.Fatal(err)
	}
	if _, err := BuildFromArtifacts(root); err == nil {
		t.Error("BuildFromArtifacts followed a symlinked job-summary.json")
	} else if !strings.Contains(err.Error(), linkPath) {
		t.Errorf("symlink error %q does not name %s", err, linkPath)
	}

	bigRoot := t.TempDir()
	for i := 0; i < 5; i++ {
		writeSummary(t, filepath.Join(bigRoot, "job-"+string(rune('a'+i))), makeSummary("run-"+string(rune('a'+i)), cp[i], peak[i], "ubuntu/24.04", "go1.27.5"))
	}
	bigPath := filepath.Join(bigRoot, "job-a", "job-summary.json")
	if err := os.WriteFile(bigPath, append(append([]byte{}, data...), bytes.Repeat([]byte(" "), 16<<20+1)...), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := BuildFromArtifacts(bigRoot); err == nil {
		t.Error("BuildFromArtifacts accepted a job-summary larger than 16 MiB")
	} else if !strings.Contains(err.Error(), bigPath) || !strings.Contains(err.Error(), "exceeds") {
		t.Errorf("size error %q does not name %s as exceeds", err, bigPath)
	}

	fifoRoot := t.TempDir()
	for i := 0; i < 5; i++ {
		writeSummary(t, filepath.Join(fifoRoot, "job-"+string(rune('a'+i))), makeSummary("run-"+string(rune('a'+i)), cp[i], peak[i], "ubuntu/24.04", "go1.27.5"))
	}
	fifoPath := filepath.Join(fifoRoot, "job-a", "job-summary.json")
	if err := os.Remove(fifoPath); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(fifoPath, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := BuildFromArtifacts(fifoRoot); err == nil {
		t.Error("BuildFromArtifacts accepted a FIFO job-summary.json")
	} else if !strings.Contains(err.Error(), fifoPath) || !strings.Contains(err.Error(), "not a regular file") {
		t.Errorf("FIFO error %q does not name %s as not regular", err, fifoPath)
	}
}

func TestBuildBudgetsRejectsEmptyScenarios(t *testing.T) {
	root := t.TempDir()
	for i := 0; i < 5; i++ {
		sum := makeSummary("run-"+string(rune('a'+i)), 10, 100<<20, "ubuntu/24.04", "go1.27.5")
		sum.Scenarios = nil
		writeSummary(t, filepath.Join(root, "job-"+string(rune('a'+i))), sum)
	}
	if _, err := BuildFromArtifacts(root); err == nil {
		t.Error("BuildFromArtifacts accepted job summaries without scenarios")
	}
}

func TestParseFileValidationEdges(t *testing.T) {
	base := `{"schema":1,"formula":{"cpu":"x","peak_rss":"x","growth":"x","fd_delta":2},` +
		`"watchdog_slack":{"cpu_min_ms_per_30s":3000,"cpu_multiplier":2,"peak_rss_extra":"x","growth_multiplier":2,"fd_multiplier":2},"entries":%s}`
	valid := strings.Replace(base, `%s`, `[]`, 1)
	if _, err := parseFile([]byte(valid)); err != nil {
		t.Fatalf("empty entries rejected: %v", err)
	}
	cases := []struct{ name, data string }{
		{"trailing object", valid + `{}`},
		{"schema", strings.Replace(valid, `"schema":1`, `"schema":2`, 1)},
		{"nil entries", strings.Replace(base, `%s`, `null`, 1)},
		{"slack", strings.Replace(valid, `"cpu_multiplier":2`, `"cpu_multiplier":0`, 1)},
		{"missing cpu floor", strings.Replace(valid, `"cpu_min_ms_per_30s":3000,`, ``, 1)},
		{"zero cpu floor", strings.Replace(valid, `"cpu_min_ms_per_30s":3000`, `"cpu_min_ms_per_30s":0`, 1)},
	}
	for _, tc := range cases {
		if _, err := parseFile([]byte(tc.data)); err == nil {
			t.Errorf("parseFile accepted %s", tc.name)
		}
	}
}

func TestMedianEmpty(t *testing.T) {
	if got := medianFloat(nil); got != 0 {
		t.Errorf("medianFloat(nil) = %v; want 0", got)
	}
	if got := medianInt64(nil); got != 0 {
		t.Errorf("medianInt64(nil) = %v; want 0", got)
	}
}

func TestComputeEntryValidation(t *testing.T) {
	jobs := []Baseline{
		{CPUMSMedian: 10, PeakRSSBytesMedian: 100 << 20, FDsMedian: 4},
		{CPUMSMedian: 20, PeakRSSBytesMedian: 100 << 20, FDsMedian: 4},
		{CPUMSMedian: 30, PeakRSSBytesMedian: 100 << 20, FDsMedian: 4},
		{CPUMSMedian: 40, PeakRSSBytesMedian: 100 << 20, FDsMedian: 4},
		{CPUMSMedian: 50, PeakRSSBytesMedian: 100 << 20, FDsMedian: 4},
	}
	meta := EntryMeta{OS: "linux", Arch: "amd64", Command: "wait", Scenario: "idle"}
	e, err := ComputeEntry(meta, jobs)
	if err != nil {
		t.Fatal(err)
	}
	if e.WindowMS != defaultWindowMS {
		t.Errorf("default window = %d; want %d", e.WindowMS, defaultWindowMS)
	}
	if _, err := ComputeEntry(EntryMeta{Arch: "amd64", Command: "wait", Scenario: "idle"}, jobs); err == nil {
		t.Error("ComputeEntry accepted missing OS")
	}
	neg := append([]Baseline(nil), jobs...)
	neg[0].CPUMSMedian = -1
	if _, err := ComputeEntry(meta, neg); err == nil {
		t.Error("ComputeEntry accepted negative CPU baseline")
	}
}

func writeRawSummary(t *testing.T, dir, content string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "job-summary.json"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestBuildFromArtifactsErrorPaths(t *testing.T) {
	one := func(t *testing.T, mutate func(*JobSummary)) string {
		t.Helper()
		root := t.TempDir()
		sum := makeSummary("run-a", 10, 100<<20, "ubuntu/24.04", "go1.27.5")
		mutate(&sum)
		data, err := json.Marshal(sum)
		if err != nil {
			t.Fatal(err)
		}
		writeRawSummary(t, filepath.Join(root, "job-a"), string(data))
		return root
	}
	if _, err := BuildFromArtifacts(one(t, func(*JobSummary) {})); err == nil {
		t.Error("one run accepted")
	} else if !strings.Contains(err.Error(), "need 5 baseline runs") {
		t.Errorf("one run error = %v", err)
	}
	if _, err := BuildFromArtifacts(one(t, func(s *JobSummary) { s.OS = "" })); err == nil {
		t.Error("incomplete fingerprint accepted")
	}
	if _, err := BuildFromArtifacts(one(t, func(s *JobSummary) { s.Scenarios[0].Command = "" })); err == nil {
		t.Error("incomplete scenario accepted")
	}
	if _, err := BuildFromArtifacts(one(t, func(s *JobSummary) { s.Scenarios = append(s.Scenarios, s.Scenarios[0]) })); err == nil {
		t.Error("duplicate scenario accepted")
	}
	negRoot := t.TempDir()
	for i := 0; i < 5; i++ {
		sum := makeSummary("neg-"+string(rune('a'+i)), 10, 100<<20, "ubuntu/24.04", "go1.27.5")
		sum.Scenarios[0].Median.CPUMSMedian = -1
		writeSummary(t, filepath.Join(negRoot, "job-"+string(rune('a'+i))), sum)
	}
	if _, err := BuildFromArtifacts(negRoot); err == nil {
		t.Error("negative ComputeEntry result accepted")
	} else if len(strings.TrimSpace(err.Error())) == 0 {
		t.Error("empty negative error")
	}
	bad := t.TempDir()
	writeRawSummary(t, filepath.Join(bad, "job-a"), "{")
	if _, err := BuildFromArtifacts(bad); err == nil {
		t.Error("malformed JSON accepted")
	}
	wrongSchema := one(t, func(s *JobSummary) { s.Schema = 2 })
	// writeSummary path not used here; rewrite with schema 2 via raw JSON
	data, _ := json.Marshal(makeSummary("run-b", 10, 100<<20, "ubuntu/24.04", "go1.27.5"))
	_ = wrongSchema
	if err := os.WriteFile(filepath.Join(wrongSchema, "job-a", "job-summary.json"), append([]byte(strings.Replace(string(data), `"schema":1`, `"schema":2`, 1)), '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := BuildFromArtifacts(wrongSchema); err == nil {
		t.Error("wrong summary schema accepted")
	}
	empty := t.TempDir()
	if _, err := BuildFromArtifacts(empty); err == nil {
		t.Error("empty artifact root accepted")
	}
}

func TestBuildFromArtifactsNoRunIDAndSortKeys(t *testing.T) {
	root := t.TempDir()
	cp := []float64{10, 20, 30, 40, 50}
	peak := []int64{100 << 20, 100 << 20, 100 << 20, 100 << 20, 100 << 20}
	for i := 0; i < 5; i++ {
		sum := makeSummary("", cp[i], peak[i], "ubuntu/24.04", "go1.27.5")
		writeSummary(t, filepath.Join(root, "job-"+string(rune('a'+i))), sum)
	}
	f, err := BuildFromArtifacts(root)
	if err != nil {
		t.Fatalf("no run_id: %v", err)
	}
	if len(f.Entries) != 1 || f.Entries[0].Baseline.CPUMSMedian != 30 {
		t.Errorf("entries = %+v", f.Entries)
	}

	// Different keys exercise every comparison in the key sort before the
	// five-runs check fails.
	sortRoot := t.TempDir()
	specs := []struct {
		os, arch, command, scenario string
	}{
		{"b", "b", "b", "z"}, {"a", "z", "z", "z"}, {"b", "a", "z", "z"},
		{"b", "b", "a", "z"}, {"b", "b", "b", "a"},
	}
	for i, sp := range specs {
		sum := makeSummary("sort-"+strconv.Itoa(i), 10, 100<<20, "ubuntu/24.04", "go1.27.5")
		sum.OS, sum.Arch = sp.os, sp.arch
		sum.Scenarios[0].Command, sum.Scenarios[0].Scenario = sp.command, sp.scenario
		writeSummary(t, filepath.Join(sortRoot, "job-"+string(rune('a'+i))), sum)
	}
	if _, err := BuildFromArtifacts(sortRoot); err == nil || !strings.Contains(err.Error(), "need 5 baseline runs") {
		t.Errorf("sort-key error = %v; want need 5 baseline runs", err)
	}
}

func TestNegativeGrowthMedianRoundTrips(t *testing.T) {
	root := t.TempDir()
	for i := 0; i < 5; i++ {
		sum := makeSummary("neg-growth-"+strconv.Itoa(i), 10, 100<<20, "ubuntu/24.04", "go1.27.5")
		sum.Scenarios[0].Median.GrowthBytesMedian = -(1 << 20)
		writeSummary(t, filepath.Join(root, "job-"+string(rune('a'+i))), sum)
	}
	f, err := BuildFromArtifacts(root)
	if err != nil {
		t.Fatalf("BuildFromArtifacts: %v", err)
	}
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	data = append(data, '\n')
	if _, err := parseFile(data); err != nil {
		t.Errorf("parseFile rejected a negative baseline growth median: %v", err)
	}
}

func TestComputeEntryValidationEdges(t *testing.T) {
	validMeta := EntryMeta{OS: "linux", Arch: "amd64", Command: "wait", Scenario: "idle", WindowMS: 20000}
	validJobs := func() []Baseline {
		return []Baseline{
			{CPUMSMedian: 10, PeakRSSBytesMedian: 10 << 20, FDsMedian: 5},
			{CPUMSMedian: 10, PeakRSSBytesMedian: 10 << 20, FDsMedian: 5},
			{CPUMSMedian: 10, PeakRSSBytesMedian: 10 << 20, FDsMedian: 5},
			{CPUMSMedian: 10, PeakRSSBytesMedian: 10 << 20, FDsMedian: 5},
			{CPUMSMedian: 10, PeakRSSBytesMedian: 10 << 20, FDsMedian: 5},
		}
	}

	noArch := validMeta
	noArch.Arch = ""
	if _, err := ComputeEntry(noArch, validJobs()); err == nil {
		t.Error("ComputeEntry accepted empty Arch")
	}

	nanJobs := validJobs()
	nanJobs[0].CPUMSMedian = math.NaN()
	if _, err := ComputeEntry(validMeta, nanJobs); err == nil {
		t.Error("ComputeEntry accepted NaN CPU median")
	}

	infJobs := validJobs()
	infJobs[0].CPUMSMedian = math.Inf(1)
	if _, err := ComputeEntry(validMeta, infJobs); err == nil {
		t.Error("ComputeEntry accepted +Inf CPU median")
	}

	hugeCPU := validJobs()
	for i := range hugeCPU {
		hugeCPU[i].CPUMSMedian = 1e308
	}
	if _, err := ComputeEntry(validMeta, hugeCPU); err == nil {
		t.Error("ComputeEntry accepted CPU median overflowing budget to +Inf")
	}

	hugeRSS := validJobs()
	for i := range hugeRSS {
		hugeRSS[i].PeakRSSBytesMedian = math.MaxInt64
	}
	if _, err := ComputeEntry(validMeta, hugeRSS); err == nil {
		t.Error("ComputeEntry accepted PeakRSSBytesMedian overflowing int64")
	}
}

func TestBuildFromArtifactsFingerprintMismatchDetails(t *testing.T) {
	root := t.TempDir()
	for i := 0; i < 5; i++ {
		img := "ubuntu/24.04"
		if i == 3 {
			img = "ubuntu/26.04"
		}
		sum := makeSummary("fp-"+strconv.Itoa(i), 10, 100<<20, img, "go1.27.5")
		writeSummary(t, filepath.Join(root, "job-"+strconv.Itoa(i)), sum)
	}
	_, err := BuildFromArtifacts(root)
	if err == nil {
		t.Fatal("expected runner fingerprint mismatch error")
	}
	for _, want := range []string{"runner fingerprint mismatch", "runner_image", "ubuntu/24.04", "ubuntu/26.04", "fp-0", "fp-3"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %q; want %q", err.Error(), want)
		}
	}
}
