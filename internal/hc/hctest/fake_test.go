package hctest

import (
	"strconv"
	"sync"
	"testing"
)

func TestAddPIDUsesChosenPID(t *testing.T) {
	c := Start(t)
	chosen := uint32(54321)
	addr := c.AddPID(map[string]string{"role": "fixture"}, chosen)
	term := c.Terminal(addr)
	if term == nil {
		t.Fatalf("Terminal(%q) = nil", addr)
	}
	if got, ok := term["pid"].(uint32); !ok || got != chosen {
		t.Fatalf("chosen pid = %v (%T); want %d", term["pid"], term["pid"], chosen)
	}
	first := c.Add(nil)
	second := c.Add(nil)
	p1, ok1 := c.Terminal(first)["pid"].(uint32)
	p2, ok2 := c.Terminal(second)["pid"].(uint32)
	if !ok1 || !ok2 || p1 == 0 || p2 != p1+1 {
		t.Fatalf("default pids = %v, %v; want consecutive fake pids", p1, p2)
	}
	if addr0 := c.AddPID(nil, 0); c.Terminal(addr0)["pid"].(uint32) == 0 {
		t.Fatal("AddPID(0) produced a zero pid; want next fake pid")
	}
}

func TestConcurrentAddPIDNoRace(t *testing.T) {
	c := Start(t)
	const n = 300
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			for i := 1; i <= n; i++ {
				c.Mutate("t"+strconv.Itoa(i), func(term map[string]any) { term["title"] = "mutated" })
			}
		}
	}()
	for i := 1; i <= n; i++ {
		addr := c.AddPID(map[string]string{"role": "fixture"}, uint32(1000+i))
		if addr != "t"+strconv.Itoa(i) {
			close(stop)
			wg.Wait()
			t.Fatalf("AddPID address = %q; want t%d", addr, i)
		}
	}
	close(stop)
	wg.Wait()
}
