package hctest

import (
	"sync"
	"testing"
)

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
