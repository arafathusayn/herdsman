package watchdog

import (
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/limits"
)

// feed gives the samples to the rules, 5 s apart, and is what changed at which
// sample, counted from 1.
func feed(r *rules, samples []sample) map[int]change {
	out := map[int]change{}
	at := time.Unix(0, 0)
	for i, s := range samples {
		at = at.Add(sampleInterval)
		if c := r.add(at, s); len(c.started)+len(c.ended) > 0 {
			out[i+1] = c
		}
	}
	return out
}

func flat(n int, s sample) []sample {
	out := make([]sample, n)
	for i := range out {
		out[i] = s
	}
	return out
}

func only(t *testing.T, got map[int]change, at int, metric, actual, budget string) {
	t.Helper()
	c, ok := got[at]
	if len(got) != 1 || !ok || len(c.started) != 1 || len(c.ended) != 0 {
		t.Fatalf("changes = %+v, want one breach at sample %d", got, at)
	}
	if b := c.started[0]; b.metric != metric || b.reading != (reading{actual, budget}) || b.samples != 3 {
		t.Fatalf("breach = %+v", b)
	}
}

func TestEarliestBreachOfEachMetric(t *testing.T) {
	t.Run("RSS", func(t *testing.T) {
		got := feed(newRules(limits.WatchdogBudget{PeakRSSBytes: 1000}, false), flat(12, sample{Trigger: 1001}))
		only(t, got, 5, "RSS", "1001B", "1000B")
	})
	t.Run("FDS", func(t *testing.T) {
		v := append(flat(2, sample{FDs: 10}), flat(6, sample{FDs: 15})...)
		only(t, feed(newRules(limits.WatchdogBudget{FDelta: 4}, false), v), 5, "FDS", "15", "14")
	})
	t.Run("CPU", func(t *testing.T) {
		v := flat(12, sample{})
		for i := range v {
			v[i].CPU = time.Duration(i) * time.Second
		}
		only(t, feed(newRules(limits.WatchdogBudget{CPUMSPer30S: 5999}, false), v), 10, "CPU", "6000ms", "5999ms/30s")
	})
	t.Run("GROWTH", func(t *testing.T) {
		v := append(flat(5, sample{Growth: 100}), flat(7, sample{Growth: 300})...)
		only(t, feed(newRules(limits.WatchdogBudget{GrowthBytes: 199}, false), v), 10, "GROWTH", "200B", "199B")
	})
}

func TestAtTheBudgetIsNoBreach(t *testing.T) {
	b := limits.WatchdogBudget{CPUMSPer30S: 6000, PeakRSSBytes: 1000, GrowthBytes: 200, FDelta: 4}
	v := append(flat(2, sample{Trigger: 1000, Growth: 100, FDs: 10}), flat(3, sample{Trigger: 1000, Growth: 100, FDs: 14})...)
	v = append(v, flat(15, sample{Trigger: 1000, Growth: 300, FDs: 14})...)
	for i := range v {
		v[i].CPU = time.Duration(i) * time.Second
	}
	if got := feed(newRules(b, false), v); len(got) != 0 {
		t.Fatalf("changes = %+v", got)
	}
}

func TestOnlyBudgetedMetricsAreWatched(t *testing.T) {
	v := append(flat(2, sample{}), flat(20, sample{Trigger: 1 << 40, Growth: 1 << 40, FDs: 1000, CPU: time.Hour})...)
	if got := feed(newRules(limits.WatchdogBudget{}, false), v); len(got) != 0 {
		t.Fatalf("no budget: %+v", got)
	}
	if got := feed(newRules(limits.WatchdogBudget{FDelta: 1}, true), v); len(got) != 0 {
		t.Fatalf("noFDS: %+v", got)
	}
}

// The rules keep a few samples whatever the length of a run, and answer the
// same as at its start.
func TestLongRun(t *testing.T) {
	const quiet = 5000
	b := limits.WatchdogBudget{CPUMSPer30S: 5, PeakRSSBytes: 1000, GrowthBytes: 100, FDelta: 4}
	v := append(flat(quiet, sample{Trigger: 500, Growth: 100, FDs: 10}), flat(3, sample{Trigger: 2000, Growth: 100, FDs: 15})...)
	got := feed(newRules(b, false), v)
	if c := got[quiet+3]; len(got) != 1 || len(c.started) != 2 || c.started[0].metric != "RSS" || c.started[1].metric != "FDS" {
		t.Fatalf("changes = %+v", got)
	}
}

func TestRecoveryNeedsTwoGoodSamplesInARow(t *testing.T) {
	over, under := sample{Trigger: 2}, sample{}
	v := append(flat(5, over), under, over, under, under, over)
	got := feed(newRules(limits.WatchdogBudget{PeakRSSBytes: 1}, false), v)
	if len(got) != 2 || len(got[5].started) != 1 || len(got[9].ended) != 1 {
		t.Fatalf("changes = %+v", got)
	}
}

func TestCPUBreachIsNeverShownAsEqual(t *testing.T) {
	for _, c := range []struct {
		rate, limit float64
		want        reading
	}{
		{3000.4, 3000, reading{"3001ms", "3000ms/30s"}},
		{5.7, 5.6, reading{"7ms", "6ms/30s"}},
		{3000, 3000, reading{"3000ms", "3000ms/30s"}},
	} {
		if got := formatCPUReading(c.rate, c.limit); got != c.want {
			t.Errorf("%v of %v = %+v", c.rate, c.limit, got)
		}
	}
}

func TestClockThatStandsStill(t *testing.T) {
	r := newRules(limits.WatchdogBudget{CPUMSPer30S: 5}, false)
	now := time.Unix(0, 0)
	for i := range 8 {
		r.add(now, sample{CPU: time.Duration(i) * time.Millisecond})
	}
	if got, over, ready := r.read("CPU"); got.actual != "6ms" || !over || !ready {
		t.Fatalf("CPU = %+v, %v, %v", got, over, ready)
	}
}
