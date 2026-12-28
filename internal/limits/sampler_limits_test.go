//go:build limits

package limits_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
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
	if d.FDelta != 1 {
		t.Errorf("fd_delta = %d; want 1 (late median 6 - early median 5, ignoring spike to 8)", d.FDelta)
	}
	if len(js) != len(samples) || js[5].TMS != 20000 || js[0].CPUS != 1 {
		t.Errorf("samples json = %+v", js)
	}

	// Transient child FD spike (e.g. watch-prs spawning gh) must not report a leak.
	spike := []sys.Sample{
		{At: start, FDs: 5}, {At: start.Add(time.Second), FDs: 5}, {At: start.Add(2 * time.Second), FDs: 5},
		{At: start.Add(3 * time.Second), FDs: 5}, {At: start.Add(4 * time.Second), FDs: 11}, {At: start.Add(5 * time.Second), FDs: 5},
	}
	if sd, _ := deriveMetrics(spike, 5*time.Second, false); sd.FDelta != 0 {
		t.Errorf("transient spike fd_delta = %d; want 0", sd.FDelta)
	}

	// A noisy first sample (transient child at t=0) must not mask a real sustained FD leak.
	noisyStartLeak := []sys.Sample{
		{At: start, FDs: 11}, {At: start.Add(time.Second), FDs: 5}, {At: start.Add(2 * time.Second), FDs: 5},
		{At: start.Add(3 * time.Second), FDs: 9}, {At: start.Add(4 * time.Second), FDs: 9}, {At: start.Add(5 * time.Second), FDs: 9},
	}
	if ld, _ := deriveMetrics(noisyStartLeak, 5*time.Second, false); ld.FDelta != 4 {
		t.Errorf("noisy-start leak fd_delta = %d; want 4", ld.FDelta)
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

func TestMedianSamplePrivateEven(t *testing.T) {
	samples := []sys.Sample{{PrivateBytes: 10}, {PrivateBytes: 20}}
	if got := medianSamplePrivate(samples, 0, 2); got != 15 {
		t.Errorf("medianSamplePrivate([10 20]) = %d; want 15", got)
	}
	if got := medianSamplePrivate(samples, 1, 1); got != 0 {
		t.Errorf("medianSamplePrivate(empty) = %d; want 0", got)
	}
	samples = append(samples, sys.Sample{PrivateBytes: 30})
	if got := medianSamplePrivate(samples, 0, 3); got != 20 {
		t.Errorf("medianSamplePrivate([10 20 30]) = %d; want 20", got)
	}
}

func TestRerunArtifactPathsDoNotOverwrite(t *testing.T) {
	dir := t.TempDir()
	first := artifactPath(dir, "wait-idle", 0, 0)
	rerun := artifactPath(dir, "wait-idle", 0, 1)
	if first == rerun {
		t.Fatalf("rerun path %s equals first path", rerun)
	}
	if filepath.Base(first) != "wait-idle-r0.json" || filepath.Base(rerun) != "wait-idle-r0-rerun1.json" {
		t.Errorf("paths = %s, %s", filepath.Base(first), filepath.Base(rerun))
	}
	if err := os.WriteFile(first, []byte("first"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rerun, []byte("rerun"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(first); err != nil || string(got) != "first" {
		t.Errorf("first artifact = %q, %v; want first", got, err)
	}
}
