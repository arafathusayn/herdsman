// Package limits holds the budget schema and the always-built helpers shared
// by the measurement harness and the watchdog.
package limits

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"sort"
	"syscall"
	"time"
)

const (
	SchemaVersion = 1

	MinCPUMS                  = 50.0
	RSSMinExtraBytes          = int64(10 << 20)
	GrowthBudgetBytes         = int64(2 << 20)
	FDeltaBudget              = int64(2)
	WatchdogCPUMultiplier     = 2.0
	WatchdogMinCPUPer30SMS    = 3000.0
	WatchdogPeakMinExtraBytes = int64(8 << 20)
	WatchdogGrowthMultiplier  = 2.0
	WatchdogFDeltaMultiplier  = 2.0
	WatchdogWindowMS          = int64(30000)
	defaultWindowMS           = 20000
	expectedBaselineJobs      = 5
	maxSummaryBytes           = 16 << 20
)

//go:embed budgets.json
var embeddedBudgets []byte

// File is the committed budgets table.
type File struct {
	Schema        int           `json:"schema"`
	GeneratedAt   time.Time     `json:"generated_at"`
	Formula       Formula       `json:"formula"`
	WatchdogSlack WatchdogSlack `json:"watchdog_slack"`
	Entries       []Entry       `json:"entries"`
}

type Formula struct {
	CPU     string `json:"cpu"`
	PeakRSS string `json:"peak_rss"`
	Growth  string `json:"growth"`
	FDelta  int64  `json:"fd_delta"`
}

type WatchdogSlack struct {
	CPUMinPer30SMS   float64 `json:"cpu_min_ms_per_30s"`
	CPUMultiplier    float64 `json:"cpu_multiplier"`
	PeakRSSExtra     string  `json:"peak_rss_extra"`
	GrowthMultiplier float64 `json:"growth_multiplier"`
	FDeltaMultiplier float64 `json:"fd_multiplier"`
}

type Entry struct {
	OS          string         `json:"os"`
	Arch        string         `json:"arch"`
	RunnerImage string         `json:"runner_image"`
	GoVersion   string         `json:"go_version"`
	Command     string         `json:"command"`
	Scenario    string         `json:"scenario"`
	WindowMS    int            `json:"window_ms"`
	Runs        int            `json:"runs"`
	Baseline    Baseline       `json:"baseline"`
	Budgets     Budgets        `json:"budgets"`
	Watchdog    WatchdogBudget `json:"watchdog"`
}

type Baseline struct {
	CPUMSMedian        float64 `json:"cpu_ms_median"`
	PeakRSSBytesMedian int64   `json:"peak_rss_bytes_median"`
	GrowthBytesMedian  int64   `json:"growth_bytes_median"`
	FDsMedian          int64   `json:"fds_median"`
}

type Budgets struct {
	CPUMS        float64 `json:"cpu_ms"`
	PeakRSSBytes int64   `json:"peak_rss_bytes"`
	GrowthBytes  int64   `json:"growth_bytes"`
	FDelta       int64   `json:"fd_delta"`
}

type WatchdogBudget struct {
	CPUMSPer30S  float64 `json:"cpu_ms_per_30s"`
	PeakRSSBytes int64   `json:"peak_rss_bytes"`
	GrowthBytes  int64   `json:"growth_bytes"`
	FDelta       int64   `json:"fd_delta"`
}

// EntryMeta identifies one budget entry.
type EntryMeta struct {
	OS          string
	Arch        string
	RunnerImage string
	GoVersion   string
	Command     string
	Scenario    string
	WindowMS    int
}

// Runner is the runner fingerprint recorded with an artifact or job summary.
type Runner struct {
	Label        string            `json:"label"`
	ImageOS      string            `json:"image_os"`
	ImageVersion string            `json:"image_version"`
	Env          map[string]string `json:"env,omitempty"`
}

// SampleJSON is one sample in a repeat artifact.
type SampleJSON struct {
	TMS          int64   `json:"t_ms"`
	CPUS         float64 `json:"cpu_s"`
	RSSBytes     int64   `json:"rss_bytes"`
	PeakRSSBytes int64   `json:"peak_rss_bytes"`
	PrivateBytes int64   `json:"private_bytes"`
	FDs          int     `json:"fds"`
	Children     int     `json:"children"`
}

// Derived holds metrics derived from one repeat's samples.
type Derived struct {
	CPUMS              float64 `json:"cpu_ms"`
	CPURate            float64 `json:"cpu_rate"`
	PeakRSSBytes       int64   `json:"peak_rss_bytes"`
	GrowthBytes        int64   `json:"growth_bytes"`
	FDelta             int64   `json:"fd_delta"`
	MedianEarlyPrivate int64   `json:"median_early_private"`
	MedianLatePrivate  int64   `json:"median_late_private"`
}

// Artifact is one repeat's JSON artifact.
type Artifact struct {
	Schema        int               `json:"schema"`
	GeneratedAt   time.Time         `json:"generated_at"`
	Command       string            `json:"command"`
	Scenario      string            `json:"scenario"`
	Repeat        int               `json:"repeat"`
	OS            string            `json:"os"`
	Arch          string            `json:"arch"`
	OSVersion     string            `json:"os_version"`
	Kernel        string            `json:"kernel"`
	GoVersion     string            `json:"go_version"`
	GOMAXPROCS    int               `json:"gomaxprocs"`
	PageSizeBytes int               `json:"page_size_bytes"`
	BinarySHA256  string            `json:"binary_sha256"`
	BinaryBytes   int64             `json:"binary_bytes"`
	CPUModel      string            `json:"cpu_model"`
	CPUCount      int               `json:"cpu_count"`
	MemTotalBytes int64             `json:"mem_total_bytes"`
	Runner        Runner            `json:"runner"`
	PinnedEnv     map[string]string `json:"pinned_env,omitempty"`
	WarmupS       float64           `json:"warmup_s"`
	WindowS       float64           `json:"window_s"`
	SampleHz      float64           `json:"sample_hz"`
	Samples       []SampleJSON      `json:"samples"`
	Derived       Derived           `json:"derived"`
	Status        string            `json:"status"`
	Error         string            `json:"error,omitempty"`
}

// JobSummary is written once per harness invocation.
type JobSummary struct {
	Schema      int               `json:"schema"`
	RunID       string            `json:"run_id"`
	GeneratedAt time.Time         `json:"generated_at"`
	OS          string            `json:"os"`
	Arch        string            `json:"arch"`
	RunnerImage string            `json:"runner_image"`
	GoVersion   string            `json:"go_version"`
	Runner      Runner            `json:"runner"`
	Scenarios   []ScenarioSummary `json:"scenarios"`
}

type ScenarioSummary struct {
	Command       string            `json:"command"`
	Scenario      string            `json:"scenario"`
	WindowMS      int               `json:"window_ms"`
	Repeats       int               `json:"repeats"`
	Status        string            `json:"status,omitempty"`
	PinnedEnv     map[string]string `json:"pinned_env,omitempty"`
	RepeatMedians []Baseline        `json:"repeat_medians,omitempty"`
	Median        Baseline          `json:"median"`
	FDDeltaMedian int64             `json:"fd_delta_median,omitempty"`
}

func defaultFormula() Formula {
	return Formula{CPU: "max(3*median_ms,50ms)", PeakRSS: "median+max(10MiB,25%)", Growth: "2MiB", FDelta: FDeltaBudget}
}

func defaultWatchdogSlack() WatchdogSlack {
	return WatchdogSlack{CPUMinPer30SMS: WatchdogMinCPUPer30SMS, CPUMultiplier: WatchdogCPUMultiplier, PeakRSSExtra: "max(8MiB,20%)",
		GrowthMultiplier: WatchdogGrowthMultiplier, FDeltaMultiplier: WatchdogFDeltaMultiplier}
}

func parseFile(data []byte) (*File, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var f File
	if err := dec.Decode(&f); err != nil {
		return nil, err
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		if err == nil {
			return nil, errors.New("budgets has trailing data")
		}
		return nil, fmt.Errorf("budgets has trailing data: %w", err)
	}
	if f.Schema != SchemaVersion {
		return nil, fmt.Errorf("budgets schema = %d; want %d", f.Schema, SchemaVersion)
	}
	if f.Entries == nil {
		return nil, errors.New("budgets entries is missing")
	}
	if f.Formula.CPU == "" || f.Formula.PeakRSS == "" || f.Formula.Growth == "" || f.Formula.FDelta <= 0 {
		return nil, errors.New("budgets formula is incomplete")
	}
	if f.WatchdogSlack.CPUMinPer30SMS <= 0 || f.WatchdogSlack.CPUMultiplier <= 0 || f.WatchdogSlack.PeakRSSExtra == "" ||
		f.WatchdogSlack.GrowthMultiplier <= 0 || f.WatchdogSlack.FDeltaMultiplier <= 0 {
		return nil, errors.New("budgets watchdog_slack is incomplete")
	}
	seen := map[[4]string]int{}
	for i, e := range f.Entries {
		if e.OS == "" || e.Arch == "" || e.Command == "" || e.Scenario == "" {
			return nil, fmt.Errorf("budgets entry %d is incomplete", i)
		}
		if e.WindowMS <= 0 {
			return nil, fmt.Errorf("budgets entry %d window_ms = %d; want positive", i, e.WindowMS)
		}
		if e.Runs < 0 || e.Baseline.CPUMSMedian < 0 || e.Baseline.PeakRSSBytesMedian < 0 ||
			e.Baseline.FDsMedian < 0 ||
			e.Budgets.CPUMS < 0 || e.Budgets.PeakRSSBytes < 0 || e.Budgets.GrowthBytes < 0 || e.Budgets.FDelta < 0 ||
			e.Watchdog.CPUMSPer30S < 0 || e.Watchdog.PeakRSSBytes < 0 || e.Watchdog.GrowthBytes < 0 || e.Watchdog.FDelta < 0 {
			return nil, fmt.Errorf("budgets entry %d has a negative number", i)
		}
		key := [4]string{e.OS, e.Arch, e.Command, e.Scenario}
		if prev, ok := seen[key]; ok {
			return nil, fmt.Errorf("duplicate budget entry for %s/%s/%s/%s (entries %d and %d)",
				e.OS, e.Arch, e.Command, e.Scenario, prev, i)
		}
		seen[key] = i
	}
	return &f, nil
}

// Load parses the embedded placeholder or committed budget table.
func Load() (*File, error) {
	return parseFile(embeddedBudgets)
}

// Parse validates a budgets table with the same rules as Load.
func Parse(data []byte) (*File, error) {
	return parseFile(data)
}

// Lookup finds the budget entry for an OS, architecture, command and scenario.
func Lookup(f *File, goos, goarch, command, scenario string) (Entry, bool) {
	if f == nil {
		return Entry{}, false
	}
	for _, e := range f.Entries {
		if e.OS == goos && e.Arch == goarch && e.Command == command && e.Scenario == scenario {
			return e, true
		}
	}
	return Entry{}, false
}

func medianFloat(values []float64) float64 {
	if len(values) == 0 {
		return 0
	}
	cp := append([]float64(nil), values...)
	sort.Float64s(cp)
	n := len(cp)
	if n%2 == 1 {
		return cp[n/2]
	}
	return (cp[n/2-1] + cp[n/2]) / 2
}

func medianInt64(values []int64) int64 {
	if len(values) == 0 {
		return 0
	}
	cp := append([]int64(nil), values...)
	sort.Slice(cp, func(i, j int) bool { return cp[i] < cp[j] })
	n := len(cp)
	if n%2 == 1 {
		return cp[n/2]
	}
	return cp[n/2-1] + (cp[n/2]-cp[n/2-1])/2
}

// ComputeEntry applies the D8 formula to five per-job baseline medians.
func ComputeEntry(meta EntryMeta, jobs []Baseline) (Entry, error) {
	if len(jobs) != expectedBaselineJobs {
		return Entry{}, fmt.Errorf("budget needs %d baseline jobs, got %d", expectedBaselineJobs, len(jobs))
	}
	if meta.WindowMS <= 0 {
		meta.WindowMS = defaultWindowMS
	}
	if meta.OS == "" || meta.Arch == "" || meta.Command == "" || meta.Scenario == "" {
		return Entry{}, errors.New("budget entry metadata is incomplete")
	}
	cpuVals := make([]float64, len(jobs))
	peakVals := make([]int64, len(jobs))
	growthVals := make([]int64, len(jobs))
	fdVals := make([]int64, len(jobs))
	for i, b := range jobs {
		if math.IsNaN(b.CPUMSMedian) || math.IsInf(b.CPUMSMedian, 0) {
			return Entry{}, errors.New("non-finite baseline cpu metric")
		}
		if b.CPUMSMedian < 0 || b.PeakRSSBytesMedian < 0 || b.FDsMedian < 0 {
			return Entry{}, errors.New("negative baseline metric")
		}
		cpuVals[i] = b.CPUMSMedian
		peakVals[i] = b.PeakRSSBytesMedian
		growthVals[i] = b.GrowthBytesMedian
		fdVals[i] = b.FDsMedian
	}
	base := Baseline{
		CPUMSMedian:        medianFloat(cpuVals),
		PeakRSSBytesMedian: medianInt64(peakVals),
		GrowthBytesMedian:  medianInt64(growthVals),
		FDsMedian:          medianInt64(fdVals),
	}
	cpuBudget := math.Max(3*base.CPUMSMedian, MinCPUMS)
	// A normally busy command (mcp ~360ms/30s) must not trip the watchdog;
	// the floor leaves it to find a spinning command (~30000ms/30s).
	watchdogCPU := math.Max(cpuBudget*WatchdogCPUMultiplier*float64(WatchdogWindowMS)/float64(meta.WindowMS), WatchdogMinCPUPer30SMS)
	if math.IsNaN(cpuBudget) || math.IsInf(cpuBudget, 0) || math.IsNaN(watchdogCPU) || math.IsInf(watchdogCPU, 0) {
		return Entry{}, errors.New("cpu budget overflows float64")
	}
	peakExtraFloat := math.Ceil(math.Max(float64(RSSMinExtraBytes), 0.25*float64(base.PeakRSSBytesMedian)))
	if math.IsNaN(peakExtraFloat) || math.IsInf(peakExtraFloat, 0) || peakExtraFloat >= float64(math.MaxInt64) {
		return Entry{}, errors.New("peak rss budget overflows int64")
	}
	peakExtra := int64(peakExtraFloat)
	if peakExtra > math.MaxInt64-base.PeakRSSBytesMedian {
		return Entry{}, errors.New("peak rss budget overflows int64")
	}
	peakBudget := base.PeakRSSBytesMedian + peakExtra
	watchdogPeakExtraFloat := math.Ceil(math.Max(float64(WatchdogPeakMinExtraBytes), 0.20*float64(peakBudget)))
	if math.IsNaN(watchdogPeakExtraFloat) || math.IsInf(watchdogPeakExtraFloat, 0) || watchdogPeakExtraFloat >= float64(math.MaxInt64) {
		return Entry{}, errors.New("watchdog peak rss budget overflows int64")
	}
	watchdogPeakExtra := int64(watchdogPeakExtraFloat)
	if watchdogPeakExtra > math.MaxInt64-peakBudget {
		return Entry{}, errors.New("watchdog peak rss budget overflows int64")
	}
	return Entry{
		OS: meta.OS, Arch: meta.Arch, RunnerImage: meta.RunnerImage, GoVersion: meta.GoVersion,
		Command: meta.Command, Scenario: meta.Scenario, WindowMS: meta.WindowMS, Runs: len(jobs),
		Baseline: base,
		Budgets:  Budgets{CPUMS: cpuBudget, PeakRSSBytes: peakBudget, GrowthBytes: GrowthBudgetBytes, FDelta: FDeltaBudget},
		Watchdog: WatchdogBudget{CPUMSPer30S: watchdogCPU, PeakRSSBytes: peakBudget + watchdogPeakExtra,
			GrowthBytes: int64(float64(GrowthBudgetBytes) * WatchdogGrowthMultiplier),
			FDelta:      int64(float64(FDeltaBudget) * WatchdogFDeltaMultiplier)},
	}, nil
}

type scenarioKey struct {
	os, arch, command, scenario string
}

type jobScenario struct {
	jobID       string
	windowMS    int
	runnerImage string
	goVersion   string
	baseline    Baseline
}

func readSummaryFile(path string) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: not a regular file", path)
	}
	if info.Size() > maxSummaryBytes {
		return nil, fmt.Errorf("%s: %d bytes exceeds %d", path, info.Size(), maxSummaryBytes)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxSummaryBytes+1))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if len(data) > maxSummaryBytes {
		return nil, fmt.Errorf("%s: exceeds %d bytes", path, maxSummaryBytes)
	}
	return data, nil
}

// BuildFromArtifacts walks root recursively for job-summary.json files and
// computes one budget entry per OS/arch/command/scenario from five distinct
// jobs.
func BuildFromArtifacts(root string) (*File, error) {
	type summaryFile struct {
		rel string
		sum JobSummary
	}
	var files []summaryFile
	seenID := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || d.Name() != "job-summary.json" {
			return nil
		}
		data, err := readSummaryFile(path)
		if err != nil {
			return err
		}
		var sum JobSummary
		if err := json.Unmarshal(data, &sum); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		if sum.Schema != SchemaVersion {
			return fmt.Errorf("%s: schema = %d; want %d", path, sum.Schema, SchemaVersion)
		}
		relDir, err := filepath.Rel(root, filepath.Dir(path))
		if err != nil {
			return err
		}
		jobID := sum.RunID
		if jobID == "" {
			jobID = filepath.ToSlash(relDir)
		}
		if prev, dup := seenID[jobID]; dup {
			return fmt.Errorf("duplicate baseline job %q at %s and %s", jobID, prev, path)
		}
		seenID[jobID] = path
		files = append(files, summaryFile{rel: relDir, sum: sum})
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("no job-summary.json under %s", root)
	}
	groups := map[scenarioKey][]jobScenario{}
	for _, f := range files {
		id := f.sum.RunID
		if id == "" {
			id = filepath.ToSlash(f.rel)
		}
		if f.sum.OS == "" || f.sum.Arch == "" || f.sum.RunnerImage == "" || f.sum.GoVersion == "" {
			return nil, fmt.Errorf("%s: incomplete runner fingerprint", id)
		}
		if len(f.sum.Scenarios) == 0 {
			return nil, fmt.Errorf("%s: no scenarios", id)
		}
		seenInJob := map[string]bool{}
		for _, sc := range f.sum.Scenarios {
			if sc.Command == "" || sc.Scenario == "" || sc.WindowMS <= 0 {
				return nil, fmt.Errorf("%s: incomplete scenario summary", id)
			}
			if sc.Status != "ok" {
				return nil, fmt.Errorf("%s: scenario %s/%s status %q; baseline needs ok", id, sc.Command, sc.Scenario, sc.Status)
			}
			dupKey := sc.Command + "\x00" + sc.Scenario
			if seenInJob[dupKey] {
				return nil, fmt.Errorf("%s: duplicate scenario %s/%s", id, sc.Command, sc.Scenario)
			}
			seenInJob[dupKey] = true
			key := scenarioKey{os: f.sum.OS, arch: f.sum.Arch, command: sc.Command, scenario: sc.Scenario}
			groups[key] = append(groups[key], jobScenario{
				jobID: id, windowMS: sc.WindowMS, runnerImage: f.sum.RunnerImage,
				goVersion: f.sum.GoVersion, baseline: sc.Median,
			})
		}
	}
	keys := make([]scenarioKey, 0, len(groups))
	for k := range groups {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].os != keys[j].os {
			return keys[i].os < keys[j].os
		}
		if keys[i].arch != keys[j].arch {
			return keys[i].arch < keys[j].arch
		}
		if keys[i].command != keys[j].command {
			return keys[i].command < keys[j].command
		}
		return keys[i].scenario < keys[j].scenario
	})
	entries := make([]Entry, 0, len(keys))
	for _, key := range keys {
		jobs := groups[key]
		if len(jobs) != expectedBaselineJobs {
			return nil, fmt.Errorf("%s/%s/%s: need %d baseline jobs, got %d", key.os, key.command, key.scenario, expectedBaselineJobs, len(jobs))
		}
		first := jobs[0]
		baselines := make([]Baseline, len(jobs))
		seenJobs := map[string]bool{}
		for i, j := range jobs {
			if seenJobs[j.jobID] {
				return nil, fmt.Errorf("%s/%s/%s: duplicate job %q", key.os, key.command, key.scenario, j.jobID)
			}
			seenJobs[j.jobID] = true
			if j.windowMS != first.windowMS {
				return nil, fmt.Errorf("%s/%s/%s: runner fingerprint mismatch (window_ms %d in %q vs %d in %q)",
					key.os, key.command, key.scenario, first.windowMS, first.jobID, j.windowMS, j.jobID)
			}
			if j.runnerImage != first.runnerImage {
				return nil, fmt.Errorf("%s/%s/%s: runner fingerprint mismatch (runner_image %q in %q vs %q in %q)",
					key.os, key.command, key.scenario, first.runnerImage, first.jobID, j.runnerImage, j.jobID)
			}
			if j.goVersion != first.goVersion {
				return nil, fmt.Errorf("%s/%s/%s: runner fingerprint mismatch (go_version %q in %q vs %q in %q)",
					key.os, key.command, key.scenario, first.goVersion, first.jobID, j.goVersion, j.jobID)
			}
			baselines[i] = j.baseline
		}
		e, err := ComputeEntry(EntryMeta{OS: key.os, Arch: key.arch, RunnerImage: first.runnerImage,
			GoVersion: first.goVersion, Command: key.command, Scenario: key.scenario, WindowMS: first.windowMS}, baselines)
		if err != nil {
			return nil, err
		}
		entries = append(entries, e)
	}
	return &File{
		Schema: SchemaVersion, GeneratedAt: time.Now().UTC(),
		Formula: defaultFormula(), WatchdogSlack: defaultWatchdogSlack(), Entries: entries,
	}, nil
}
