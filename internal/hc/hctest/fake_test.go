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

// This test has no hook in the fake: it finds a clone after the unlock only by
// chance. It never fails wrongly.
func TestConcurrentAddPIDNoRace(t *testing.T) {
	c := Start(t)
	const n = 100
	for i := 1; i <= n; i++ {
		addr := "t" + strconv.Itoa(i)
		stop := make(chan struct{})
		started := make(chan struct{}, 4)
		var wg sync.WaitGroup
		for k := 0; k < 4; k++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				started <- struct{}{}
				for {
					select {
					case <-stop:
						return
					default:
						c.Mutate(addr, func(term map[string]any) { term["title"] = "mutated" })
					}
				}
			}()
		}
		for k := 0; k < 4; k++ {
			<-started
		}
		got := c.AddPID(map[string]string{"role": "fixture"}, uint32(1000+i))
		close(stop)
		wg.Wait()
		if got != addr {
			t.Fatalf("AddPID address = %q; want %s", got, addr)
		}
	}
}

// A terminal that Add has just made can already be changed by another client;
// the race detector sees a copy that is made without the lock.
func TestAddCopiesTheRecordUnderTheLock(t *testing.T) {
	c := Start(t)
	done := make(chan struct{})
	var clients, adds sync.WaitGroup
	for range 2 {
		clients.Go(func() {
			for {
				select {
				case <-done:
					return
				default:
				}
				if live := c.Live(); len(live) > 0 {
					c.SetStatus(live[len(live)-1]["address"].(string), "working")
				}
			}
		})
	}
	for range 4 {
		adds.Go(func() {
			for range 50 {
				c.Add(map[string]string{"k": "v"})
			}
		})
	}
	adds.Wait()
	close(done)
	clients.Wait()
}
