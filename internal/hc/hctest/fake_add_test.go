package hctest

import (
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
)

func TestCoreAddCopiesBeforeUnlock(t *testing.T) {
	c := Start(t)
	var stop atomic.Bool
	var wg sync.WaitGroup
	for range 100 {
		c.mu.Lock()
		addr := "t" + strconv.Itoa(c.next)
		c.mu.Unlock()
		wg.Add(1)
		go func() {
			defer wg.Done()
			for !stop.Load() {
				c.Mutate(addr, func(t map[string]any) { t["turn"] = 1 })
			}
		}()
		got := c.Add(map[string]string{"k": "v"})
		stop.Store(true)
		wg.Wait()
		stop.Store(false)
		if got != addr {
			t.Fatalf("Add returned %q, want %q", got, addr)
		}
	}
}
