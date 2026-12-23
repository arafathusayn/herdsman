package web

import (
	"fmt"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func pairTestDevice(t *testing.T, d *devices, name string) string {
	t.Helper()
	sec, code, _, err := d.begin("tok", name)
	if err != nil {
		t.Fatal(err)
	}
	dev, err := d.confirm(sec, code)
	if err != nil {
		t.Fatal(err)
	}
	return dev
}

func TestPairedDevicesLRUEvictsOldest(t *testing.T) {
	d := newDevices("tok")
	secrets := make([]string, 0, 64)
	for i := range 64 {
		secrets = append(secrets, pairTestDevice(t, d, fmt.Sprintf("dev-%d", i)))
	}
	if !d.isPaired(secrets[0]) {
		t.Fatal("oldest device is not paired")
	}
	latest := pairTestDevice(t, d, "dev-64")
	d.mu.Lock()
	n := len(d.paired)
	d.mu.Unlock()
	if n > 64 {
		t.Fatalf("paired map has %d entries, want <= 64", n)
	}
	if !d.isPaired(secrets[0]) {
		t.Fatal("the touched oldest device was evicted")
	}
	if d.isPaired(secrets[1]) {
		t.Fatal("the least recently used device was not evicted")
	}
	if !d.isPaired(latest) {
		t.Fatal("the newest device is not paired")
	}
}

func TestPendingPairingsCappedAtEight(t *testing.T) {
	d := newDevices("tok")
	for i := range 8 {
		if _, _, _, err := d.begin("tok", fmt.Sprintf("dev-%d", i)); err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
	}
	if _, _, _, err := d.begin("tok", "dev-8"); err == nil || !strings.Contains(err.Error(), "too many open pairing requests") {
		t.Fatalf("ninth open request: %v", err)
	}
	d.mu.Lock()
	n := len(d.pending)
	d.mu.Unlock()
	if n != 8 {
		t.Fatalf("pending map has %d entries, want 8", n)
	}
}

func TestPairedDeviceChurnStaysBounded(t *testing.T) {
	d := newDevices("tok")
	for i := range 64 {
		pairTestDevice(t, d, fmt.Sprintf("warm-%d", i))
	}
	goroutines := runtime.NumGoroutine()
	heap := liveHeap()
	const total = 1000
	var next atomic.Int64
	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				n := next.Add(1)
				if n > total {
					return
				}
				sec, code, _, err := d.begin("tok", fmt.Sprintf("dev-%d", n))
				if err != nil {
					errs <- err
					return
				}
				dev, err := d.confirm(sec, code)
				if err != nil {
					errs <- err
					return
				}
				d.isPaired(dev)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	d.mu.Lock()
	paired, pending := len(d.paired), len(d.pending)
	d.mu.Unlock()
	if paired > 64 {
		t.Fatalf("paired map has %d entries after 1000 pairings, want <= 64", paired)
	}
	if pending != 0 {
		t.Fatalf("pending map has %d entries after all pairings finished", pending)
	}
	if grown := int64(liveHeap()) - int64(heap); grown > 1<<20 {
		t.Fatalf("live heap grew %d bytes over 1000 pairings", grown)
	}
	waitUntil(t, func() bool { return runtime.NumGoroutine() <= goroutines })
}
