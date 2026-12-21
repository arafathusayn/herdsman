//go:build limits

package limits_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/sys"
)

func TestDerivedMetrics(t *testing.T) {
	start := time.Unix(1000, 0)
	samples := []sys.Sample{
		{At: start, CPU: time.Second, RSSBytes: 100, PeakRSSBytes: 100, PrivateBytes: 10, FDs: 4, Children: 1},
		{At: start.Add(5 * time.Second), CPU: 1500 * time.Millisecond, RSSBytes: 200, PeakRSSBytes: 300, PrivateBytes: 10, FDs: 5, Children: 1},
		{At: start.Add(10 * time.Second), CPU: 2 * time.Second, RSSBytes: 250, PeakRSSBytes: 600, PrivateBytes: 10, FDs: 5, Children: 1},
		{At: start.Add(15 * time.Second), CPU: 2500 * time.Millisecond, RSSBytes: 300, PeakRSSBytes: 500, PrivateBytes: 40, FDs: 6, Children: 1},
		{At: start.Add(18 * time.Second), CPU: 2800 * time.Millisecond, RSSBytes: 300, PeakRSSBytes: 550, PrivateBytes: 40, FDs: 8, Children: 1},
		{At: start.Add(20 * time.Second), CPU: 3 * time.Second, RSSBytes: 300, PeakRSSBytes: 550, PrivateBytes: 40, FDs: 6, Children: 1},
	}
	d, js := deriveMetrics(samples, 20*time.Second, false)
	if d.CPUMS != 2000 {
		t.Errorf("cpu_ms = %v; want 2000", d.CPUMS)
	}
	if d.CPURate != 0.1 {
		t.Errorf("cpu_rate = %v; want 0.1", d.CPURate)
	}
	if d.PeakRSSBytes != 600 {
		t.Errorf("peak = %d; want 600", d.PeakRSSBytes)
	}
	if d.MedianEarlyPrivate != 10 || d.MedianLatePrivate != 40 || d.GrowthBytes != 30 {
		t.Errorf("private early/late/growth = %d/%d/%d; want 10/40/30", d.MedianEarlyPrivate, d.MedianLatePrivate, d.GrowthBytes)
	}
	if d.FDelta != 4 {
		t.Errorf("fd_delta = %d; want 4", d.FDelta)
	}
	if len(js) != len(samples) || js[5].TMS != 20000 || js[0].CPUS != 1 {
		t.Errorf("samples json = %+v", js)
	}

	startupSamples := []sys.Sample{
		{At: start, CPU: 200 * time.Millisecond, RSSBytes: 50, PeakRSSBytes: 80, PrivateBytes: 20, FDs: 3},
		{At: start.Add(100 * time.Millisecond), CPU: 400 * time.Millisecond, RSSBytes: 70, PeakRSSBytes: 120, PrivateBytes: 30, FDs: 4},
		{At: start.Add(200 * time.Millisecond), CPU: 500 * time.Millisecond, RSSBytes: 60, PeakRSSBytes: 100, PrivateBytes: 40, FDs: 4},
	}
	sd, sjs := deriveMetrics(startupSamples, 200*time.Millisecond, true)
	if sd.CPUMS != 500 {
		t.Errorf("startup cpu_ms = %v; want 500", sd.CPUMS)
	}
	if sd.CPURate != 2.5 {
		t.Errorf("startup cpu_rate = %v; want 2.5", sd.CPURate)
	}
	if sd.PeakRSSBytes != 120 {
		t.Errorf("startup peak = %d; want 120", sd.PeakRSSBytes)
	}
	if len(sjs) != 3 || sjs[1].TMS != 100 {
		t.Errorf("startup samples = %+v", sjs)
	}
}

func TestReadinessTimeout(t *testing.T) {
	start := time.Now()
	err := waitReady(context.Background(), 60*time.Millisecond, func(context.Context) (bool, error) {
		return false, nil
	})
	if !errors.Is(err, errReadinessTimeout) {
		t.Fatalf("waitReady error = %v; want errReadinessTimeout", err)
	}
	if time.Since(start) < 50*time.Millisecond {
		t.Errorf("timeout returned too early: %v", time.Since(start))
	}
	if err := waitReady(context.Background(), time.Second, func(context.Context) (bool, error) {
		return true, nil
	}); err != nil {
		t.Errorf("immediate ready error = %v", err)
	}
	sentinel := errors.New("fatal")
	if err := waitReady(context.Background(), time.Second, func(context.Context) (bool, error) {
		return false, sentinel
	}); !errors.Is(err, sentinel) {
		t.Errorf("check error = %v; want sentinel", err)
	}
}
