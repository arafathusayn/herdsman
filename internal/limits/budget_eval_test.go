//go:build limits

package limits_test

import (
	"runtime"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/limits"
)

func TestEvaluateBudgetMatchesArch(t *testing.T) {
	spec := scenarioSpec{name: "wait-idle", command: "wait", scenario: "idle"}
	other := limits.Entry{OS: runtime.GOOS, Arch: "other-" + runtime.GOARCH, Command: "wait", Scenario: "idle", WindowMS: 20000,
		Budgets: limits.Budgets{CPUMS: 1000, PeakRSSBytes: 100 << 20, GrowthBytes: 2 << 20, FDelta: 2}}
	mine := other
	mine.Arch = runtime.GOARCH
	mine.Budgets.CPUMS = 1
	f := &limits.File{Schema: 1, Entries: []limits.Entry{other, mine}}
	sum := limits.ScenarioSummary{Command: "wait", Scenario: "idle", WindowMS: 20000, Repeats: 1, Status: "ok",
		Median: limits.Baseline{CPUMSMedian: 10, PeakRSSBytesMedian: 1 << 20, FDsMedian: 3}}
	calls := 0
	_, _, viol := evaluateScenarioBudget(f, spec, sum, func() (limits.ScenarioSummary, []string) {
		calls++
		return sum, nil
	})
	if calls != 1 || len(viol) == 0 {
		t.Errorf("arch match: calls=%d viol=%v; want breach against own arch entry", calls, viol)
	}
}

func TestEvaluateBudgetWindowScaling(t *testing.T) {
	spec := scenarioSpec{name: "wait-idle", command: "wait", scenario: "idle"}
	entry := limits.Entry{OS: runtime.GOOS, Arch: runtime.GOARCH, Command: "wait", Scenario: "idle", WindowMS: 20000,
		Budgets: limits.Budgets{CPUMS: 90, PeakRSSBytes: 100 << 20, GrowthBytes: 2 << 20, FDelta: 2}}
	f := &limits.File{Schema: 1, Entries: []limits.Entry{entry}}
	sum := limits.ScenarioSummary{Command: "wait", Scenario: "idle", WindowMS: 30000, Repeats: 1, Status: "ok",
		Median: limits.Baseline{CPUMSMedian: 100, PeakRSSBytesMedian: 10 << 20, FDsMedian: 3}}
	calls := 0
	_, _, viol := evaluateScenarioBudget(f, spec, sum, func() (limits.ScenarioSummary, []string) {
		calls++
		return sum, nil
	})
	if calls != 0 || len(viol) != 0 {
		t.Errorf("longer window: calls=%d viol=%v; want 0, none (scaled CPU 135ms)", calls, viol)
	}
	short := sum
	short.WindowMS = 10000
	calls = 0
	_, _, viol = evaluateScenarioBudget(f, spec, short, func() (limits.ScenarioSummary, []string) {
		calls++
		return short, nil
	})
	if calls != 1 || len(viol) == 0 {
		t.Errorf("shorter window: calls=%d viol=%v; want breach without scaling down", calls, viol)
	}
}

func TestEvaluateBudgetStartupFDDelta(t *testing.T) {
	entry := limits.Entry{OS: runtime.GOOS, Arch: runtime.GOARCH, Command: "eval run", Scenario: "startup", WindowMS: 15000,
		Budgets: limits.Budgets{CPUMS: 1000, PeakRSSBytes: 100 << 20, GrowthBytes: 2 << 20, FDelta: 2}}
	f := &limits.File{Schema: 1, Entries: []limits.Entry{entry}}
	spec := scenarioSpec{name: "eval-startup", command: "eval run", scenario: "startup"}
	sum := limits.ScenarioSummary{Command: "eval run", Scenario: "startup", WindowMS: 15000, Repeats: 1, Status: "ok",
		FDDeltaMedian: 9, Median: limits.Baseline{CPUMSMedian: 100}}
	calls := 0
	_, _, viol := evaluateScenarioBudget(f, spec, sum, func() (limits.ScenarioSummary, []string) {
		calls++
		return sum, nil
	})
	if calls != 0 || len(viol) != 0 {
		t.Errorf("startup fd delta: calls=%d viol=%v; want 0, none", calls, viol)
	}
}

func TestEvaluateBudgetStartupSkipsGrowth(t *testing.T) {
	entry := limits.Entry{OS: runtime.GOOS, Arch: runtime.GOARCH, Command: "up", Scenario: "startup", WindowMS: 20000,
		Budgets: limits.Budgets{CPUMS: 1000, PeakRSSBytes: 100 << 20, GrowthBytes: 2 << 20, FDelta: 2}}
	f := &limits.File{Schema: 1, Entries: []limits.Entry{entry}}
	spec := scenarioSpec{name: "up-startup", command: "up", scenario: "startup"}
	sum := limits.ScenarioSummary{Command: "up", Scenario: "startup", WindowMS: 20000, Repeats: 1, Status: "ok",
		Median: limits.Baseline{CPUMSMedian: 100, PeakRSSBytesMedian: 40 << 20, GrowthBytesMedian: 8 << 20}}
	calls := 0
	_, _, viol := evaluateScenarioBudget(f, spec, sum, func() (limits.ScenarioSummary, []string) {
		calls++
		return sum, nil
	})
	if calls != 0 || len(viol) != 0 {
		t.Errorf("startup growth: calls=%d viol=%v; want 0, none", calls, viol)
	}
}

func TestCheckBudgetReportsAllMetricsWithContext(t *testing.T) {
	entry := limits.Entry{
		OS: runtime.GOOS, Arch: runtime.GOARCH, Command: "wait", Scenario: "idle", WindowMS: 20000,
		Baseline: limits.Baseline{CPUMSMedian: 12, PeakRSSBytesMedian: 80 << 20, GrowthBytesMedian: 0, FDsMedian: 5},
		Budgets:  limits.Budgets{CPUMS: 50, PeakRSSBytes: 100 << 20, GrowthBytes: 2 << 20, FDelta: 2},
	}
	d := limits.Derived{CPUMS: 100, PeakRSSBytes: 120 << 20, GrowthBytes: 5 << 20, FDelta: 4}
	got := checkBudget(d, entry, entry.WindowMS)
	for _, want := range []string{"cpu", "peak rss", "growth", "fd delta", "baseline", "2.00x"} {
		if !strings.Contains(got, want) {
			t.Errorf("checkBudget = %q; want substring %q", got, want)
		}
	}
}

func TestPostWaveRerunHelpers(t *testing.T) {
	if got := rerunConcurrency(1, maxQuietReruns, 7); got != 1 {
		t.Errorf("rerunConcurrency(1) = %d; want 1", got)
	}
	if got := rerunConcurrency(maxQuietReruns, maxQuietReruns, 7); got != 1 {
		t.Errorf("rerunConcurrency(%d) = %d; want 1", maxQuietReruns, got)
	}
	if got := rerunConcurrency(maxQuietReruns+1, maxQuietReruns, 7); got != 7 {
		t.Errorf("rerunConcurrency(%d) = %d; want 7", maxQuietReruns+1, got)
	}
	spec := scenarioSpec{name: "wait-idle", command: "wait", scenario: "idle"}
	entry := limits.Entry{OS: runtime.GOOS, Arch: runtime.GOARCH, Command: "wait", Scenario: "idle", WindowMS: 20000,
		Budgets: limits.Budgets{CPUMS: 50, PeakRSSBytes: 100 << 20, GrowthBytes: 2 << 20, FDelta: 2}}
	f := &limits.File{Schema: 1, Entries: []limits.Entry{entry}}
	okSum := limits.ScenarioSummary{Command: "wait", Scenario: "idle", WindowMS: 20000, Status: "ok", Median: limits.Baseline{CPUMSMedian: 10}}
	if _, need := needsBudgetRerun(f, spec, okSum); need {
		t.Error("within-budget summary requested rerun")
	}
	badSum := okSum
	badSum.Median.CPUMSMedian = 80
	if breach, need := needsBudgetRerun(f, spec, badSum); !need || !strings.Contains(breach, "cpu") {
		t.Errorf("breached summary = (%q, %v); want cpu breach, true", breach, need)
	}
	errSum := badSum
	errSum.Status = "error"
	if _, need := needsBudgetRerun(f, spec, errSum); need {
		t.Error("error-status summary requested budget rerun")
	}
}
