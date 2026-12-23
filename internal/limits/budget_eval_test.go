//go:build limits

package limits

import (
	"runtime"
	"testing"
)

func TestEvaluateBudgetMatchesArch(t *testing.T) {
	spec := scenarioSpec{name: "wait-idle", command: "wait", scenario: "idle"}
	other := Entry{OS: runtime.GOOS, Arch: "other-" + runtime.GOARCH, Command: "wait", Scenario: "idle", WindowMS: 20000,
		Budgets: Budgets{CPUMS: 1000, PeakRSSBytes: 100 << 20, GrowthBytes: 2 << 20, FDelta: 2}}
	mine := other
	mine.Arch = runtime.GOARCH
	mine.Budgets.CPUMS = 1
	f := &File{Schema: 1, Entries: []Entry{other, mine}}
	sum := ScenarioSummary{Command: "wait", Scenario: "idle", WindowMS: 20000, Repeats: 1, Status: "ok",
		Median: Baseline{CPUMSMedian: 10, PeakRSSBytesMedian: 1 << 20, FDsMedian: 3}}
	calls := 0
	_, _, viol := evaluateScenarioBudget(f, spec, sum, func() (ScenarioSummary, []string) {
		calls++
		return sum, nil
	})
	if calls != 1 || len(viol) == 0 {
		t.Errorf("arch match: calls=%d viol=%v; want breach against own arch entry", calls, viol)
	}
}

func TestEvaluateBudgetWindowScaling(t *testing.T) {
	spec := scenarioSpec{name: "wait-idle", command: "wait", scenario: "idle"}
	entry := Entry{OS: runtime.GOOS, Arch: runtime.GOARCH, Command: "wait", Scenario: "idle", WindowMS: 20000,
		Budgets: Budgets{CPUMS: 90, PeakRSSBytes: 100 << 20, GrowthBytes: 2 << 20, FDelta: 2}}
	f := &File{Schema: 1, Entries: []Entry{entry}}
	sum := ScenarioSummary{Command: "wait", Scenario: "idle", WindowMS: 30000, Repeats: 1, Status: "ok",
		Median: Baseline{CPUMSMedian: 100, PeakRSSBytesMedian: 10 << 20, FDsMedian: 3}}
	calls := 0
	_, _, viol := evaluateScenarioBudget(f, spec, sum, func() (ScenarioSummary, []string) {
		calls++
		return sum, nil
	})
	if calls != 0 || len(viol) != 0 {
		t.Errorf("longer window: calls=%d viol=%v; want 0, none (scaled CPU 135ms)", calls, viol)
	}
	short := sum
	short.WindowMS = 10000
	calls = 0
	_, _, viol = evaluateScenarioBudget(f, spec, short, func() (ScenarioSummary, []string) {
		calls++
		return short, nil
	})
	if calls != 1 || len(viol) == 0 {
		t.Errorf("shorter window: calls=%d viol=%v; want breach without scaling down", calls, viol)
	}
}

func TestEvaluateBudgetStartupFDDelta(t *testing.T) {
	entry := Entry{OS: runtime.GOOS, Arch: runtime.GOARCH, Command: "eval run", Scenario: "startup", WindowMS: 15000,
		Budgets: Budgets{CPUMS: 1000, PeakRSSBytes: 100 << 20, GrowthBytes: 2 << 20, FDelta: 2}}
	f := &File{Schema: 1, Entries: []Entry{entry}}
	spec := scenarioSpec{name: "eval-startup", command: "eval run", scenario: "startup"}
	sum := ScenarioSummary{Command: "eval run", Scenario: "startup", WindowMS: 15000, Repeats: 1, Status: "ok",
		FDDeltaMedian: 9, Median: Baseline{CPUMSMedian: 100}}
	calls := 0
	_, _, viol := evaluateScenarioBudget(f, spec, sum, func() (ScenarioSummary, []string) {
		calls++
		return sum, nil
	})
	if calls != 0 || len(viol) != 0 {
		t.Errorf("startup fd delta: calls=%d viol=%v; want 0, none", calls, viol)
	}
}
