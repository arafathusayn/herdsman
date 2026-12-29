package watchdog

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"time"

	"github.com/arafathusayn/herdsman/internal/limits"
)

// sample is one look at the process.
type sample struct {
	CPU     time.Duration
	Trigger int64 // the memory that is held against the memory budget
	Growth  int64 // the memory whose growth is watched
	FDs     int
}

type sampleRecord struct {
	at time.Time
	s  sample
}

const (
	overToStart = 3 // samples in a row over a budget start a breach
	underToEnd  = 2 // samples in a row under it end the breach
)

type metricState struct {
	active bool
	over   int
	under  int
}

type reading struct {
	actual string
	budget string
}

// breach is one metric that has been over its budget for some samples.
type breach struct {
	metric  string
	reading reading
	samples int
}

// change is what one sample changed.
type change struct {
	started []breach
	ended   []string
}

// rules decide from samples alone when a breach starts and when it ends. They
// know no clock, no process and no file.
type rules struct {
	budget      limits.WatchdogBudget
	order       []string
	states      map[string]*metricState
	recent      [7]sampleRecord // enough for a CPU window of 30 s
	n           int
	fdBaseline  int
	earlyMedian int64
}

// newRules watches each metric that has a budget. noFDS leaves out the open
// files, for a command whose clients open connections of their own.
func newRules(b limits.WatchdogBudget, noFDS bool) *rules {
	r := &rules{budget: b, states: map[string]*metricState{}}
	for _, m := range []struct {
		name string
		on   bool
	}{{"CPU", b.CPUMSPer30S > 0}, {"RSS", b.PeakRSSBytes > 0}, {"GROWTH", b.GrowthBytes > 0}, {"FDS", b.FDelta > 0 && !noFDS}} {
		if m.on {
			r.order = append(r.order, m.name)
			r.states[m.name] = &metricState{}
		}
	}
	return r
}

func (r *rules) at(n int) sampleRecord { return r.recent[n%len(r.recent)] }

// add takes the next sample.
func (r *rules) add(at time.Time, s sample) change {
	r.n++
	r.recent[r.n%len(r.recent)] = sampleRecord{at: at, s: s}
	if r.n == 2 {
		r.fdBaseline = s.FDs
	}
	if r.n == 5 {
		r.earlyMedian = r.growthMedian()
	}
	var out change
	for _, name := range r.order {
		reading, over, ready := r.read(name)
		if !ready {
			continue
		}
		m := r.states[name]
		switch {
		case over && m.active:
			m.under = 0
		case over:
			if m.over++; m.over >= overToStart {
				m.active, m.under = true, 0
				out.started = append(out.started, breach{metric: name, reading: reading, samples: m.over})
			}
		case m.active:
			if m.under++; m.under >= underToEnd {
				*m = metricState{}
				out.ended = append(out.ended, name)
			}
		default:
			m.over = 0
		}
	}
	return out
}

// read is a metric's value against its budget. It is not ready before there
// are enough samples.
func (r *rules) read(name string) (reading, bool, bool) {
	cur := r.at(r.n)
	switch name {
	case "RSS":
		v, limit := cur.s.Trigger, r.budget.PeakRSSBytes
		return reading{formatBytes(v), formatBytes(limit)}, v > limit, r.n >= 3
	case "FDS":
		v, limit := int64(cur.s.FDs), int64(r.fdBaseline)+r.budget.FDelta
		return reading{strconv.FormatInt(v, 10), strconv.FormatInt(limit, 10)}, v > limit, r.n >= 3
	case "CPU":
		if r.n < 8 {
			return reading{}, false, false
		}
		base := r.at(r.n - 6)
		window := cur.at.Sub(base.at)
		if window <= 0 {
			window = 30 * time.Second
		}
		rate := float64(cur.s.CPU-base.s.CPU) / float64(time.Millisecond) * 30000 / (float64(window) / float64(time.Millisecond))
		return formatCPUReading(rate, r.budget.CPUMSPer30S), rate > r.budget.CPUMSPer30S, true
	case "GROWTH":
		if r.n < 8 {
			return reading{}, false, false
		}
		v, limit := r.growthMedian()-r.earlyMedian, r.budget.GrowthBytes
		return reading{formatBytes(v), formatBytes(limit)}, v > limit, true
	}
	return reading{}, false, false
}

func (r *rules) growthMedian() int64 {
	return median3(r.at(r.n-2).s.Growth, r.at(r.n-1).s.Growth, r.at(r.n).s.Growth)
}

func median3(a, b, c int64) int64 {
	v := []int64{a, b, c}
	slices.Sort(v)
	return v[1]
}

func formatBytes(v int64) string { return fmt.Sprintf("%dB", v) }

func formatCPU(ms float64) string { return fmt.Sprintf("%.0fms", math.Round(ms)) }

// formatCPUReading never shows a breach as equal to its budget.
func formatCPUReading(rate, limit float64) reading {
	actualMS := math.Round(rate)
	limitMS := math.Round(limit)
	if rate > limit && actualMS <= limitMS {
		actualMS = limitMS + 1
	}
	return reading{actual: formatCPU(actualMS), budget: formatCPU(limitMS) + "/30s"}
}
