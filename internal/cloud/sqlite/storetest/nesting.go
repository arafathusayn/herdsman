// Package storetest is for tests that use the store of the Cloud.
package storetest

import (
	"bytes"
	"fmt"
	"os"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
)

type caller struct {
	store     any
	goroutine string
}

var (
	allowed atomic.Int32
	mu      sync.Mutex
	open    = map[caller][]bool{} // for each open call, whether it writes
	fail    = func(text string) {
		// Not a panic: a handler of requests would catch it.
		fmt.Fprint(os.Stderr, text)
		os.Exit(2)
	}
)

// NoNesting is for sqlite.Calls. It ends the tests at once when a goroutine calls the store
// inside a call to the same store, unless it writes inside a read. Without it a read inside a
// write works in a test, and waits for somebody else in a server.
func NoNesting(store any, writes bool) (ended func()) {
	stack := make([]byte, 64)
	key := caller{store, string(bytes.Fields(stack[:runtime.Stack(stack, false)])[1])}
	mu.Lock()
	defer mu.Unlock()
	around := open[key]
	if allowed.Load() == 0 && len(around) > 0 && (!writes || slices.Contains(around, true)) {
		all := make([]byte, 64<<10)
		fail(fmt.Sprintf("a call to the store inside a call to the store (writes: %v, around it: %v); use the View or Tx that is there\n%s", writes, around, all[:runtime.Stack(all, false)]))
	}
	open[key] = append(around, writes)
	return func() {
		mu.Lock()
		defer mu.Unlock()
		if open[key] = open[key][:len(open[key])-1]; len(open[key]) == 0 {
			delete(open, key)
		}
	}
}

// AllowNesting is for a test of what the store does with such a call.
func AllowNesting(t *testing.T) {
	allowed.Add(1)
	t.Cleanup(func() { allowed.Add(-1) })
}
