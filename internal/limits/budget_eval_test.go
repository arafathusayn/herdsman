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
	_, viol := evaluateScenarioBudget(f, spec, sum, func() (ScenarioSummary, []string) {
		calls++
		return sum, nil
	})
	if calls != 1 || len(viol) == 0 {
		t.Errorf("arch match: calls=%d viol=%v; want breach against own arch entry", calls, viol)
	}
}
