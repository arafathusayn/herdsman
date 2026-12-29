package watchdog

import (
	"github.com/arafathusayn/herdsman/internal/sys"
)

// sampler looks at the process once.
type sampler interface {
	Sample() (sample, error)
}

// osSampler reads this process from the operating system. The budgets were
// measured over the process and its children, so they are a little looser than
// what is held against them here.
type osSampler struct {
	self func() (sys.Sample, error)
	goos string
}

func (s osSampler) Sample() (sample, error) {
	raw, err := s.self()
	if err != nil {
		return sample{}, err
	}
	return osSample(s.goos, raw), nil
}

func triggerBytes(goos string, s sys.Sample) int64 {
	if goos == "darwin" {
		return s.PrivateBytes
	}
	return s.RSSBytes
}

func osSample(goos string, s sys.Sample) sample {
	return sample{CPU: s.CPU, Trigger: triggerBytes(goos, s), Growth: s.PrivateBytes, FDs: s.FDs}
}
