package watchdog

import (
	"errors"
	"runtime/metrics"
	"time"

	"github.com/arafathusayn/herdsman/internal/sys"
)

type sample struct {
	CPU        time.Duration
	Trigger    int64
	Growth     int64
	PeakRSS    int64
	FDs        int
	Fallback   bool
	Goroutines int64
}

type sampler interface {
	Sample() (sample, error)
}

var sysSelf = sys.Self

// osSample reads the process itself, while limits budgets are measured over
// the processor tree; budgets are therefore looser than what is checked here.
func triggerBytes(goos string, s sys.Sample) int64 {
	if goos == "darwin" {
		return s.PrivateBytes
	}
	return s.RSSBytes
}

func osSample(goos string, s sys.Sample) sample {
	return sample{
		CPU:     s.CPU,
		Trigger: triggerBytes(goos, s),
		Growth:  s.PrivateBytes,
		PeakRSS: s.PeakRSSBytes,
		FDs:     s.FDs,
	}
}

type runtimeMetrics struct {
	Total      uint64
	Heap       uint64
	Goroutines uint64
}

func readRuntimeMetrics() runtimeMetrics {
	names := []metrics.Sample{
		{Name: "/memory/classes/total:bytes"},
		{Name: "/memory/classes/heap/objects:bytes"},
		{Name: "/sched/goroutines:goroutines"},
	}
	metrics.Read(names)
	var out runtimeMetrics
	if names[0].Value.Kind() == metrics.KindUint64 {
		out.Total = names[0].Value.Uint64()
	}
	if names[1].Value.Kind() == metrics.KindUint64 {
		out.Heap = names[1].Value.Uint64()
	}
	if names[2].Value.Kind() == metrics.KindUint64 {
		out.Goroutines = names[2].Value.Uint64()
	}
	return out
}

type osSampler struct {
	self     func() (sys.Sample, error)
	goos     string
	metrics  func() runtimeMetrics
	fallback bool
}

func (s *osSampler) fallbackSample() sample {
	m := runtimeMetrics{}
	if s.metrics != nil {
		m = s.metrics()
	}
	return sample{
		Trigger:    int64(m.Total),
		Growth:     int64(m.Heap),
		Fallback:   true,
		Goroutines: int64(m.Goroutines),
	}
}

func (s *osSampler) Sample() (sample, error) {
	if s.fallback {
		return s.fallbackSample(), nil
	}
	raw, err := s.self()
	if err == nil {
		return osSample(s.goos, raw), nil
	}
	if !errors.Is(err, sys.ErrUnsupported) {
		return sample{}, err
	}
	s.fallback = true
	return s.fallbackSample(), nil
}
