package main

import (
	"runtime/debug"
	"testing"
)

func TestLongRunningHonorsGOMEMLIMIT(t *testing.T) {
	prev := debug.SetMemoryLimit(-1)
	t.Cleanup(func() { debug.SetMemoryLimit(prev) })

	t.Run("env set leaves limit unchanged", func(t *testing.T) {
		t.Setenv("GOMEMLIMIT", "32MiB")
		const sentinel = int64(8 << 20)
		debug.SetMemoryLimit(sentinel)
		longRunning()
		if got := debug.SetMemoryLimit(-1); got != sentinel {
			t.Fatalf("memory limit = %d; want %d left unchanged when GOMEMLIMIT is set", got, sentinel)
		}
	})

	t.Run("env unset sets 14 MiB", func(t *testing.T) {
		t.Setenv("GOMEMLIMIT", "")
		debug.SetMemoryLimit(64 << 20)
		longRunning()
		if got := debug.SetMemoryLimit(-1); got != longRunningMemory {
			t.Fatalf("memory limit = %d; want %d", got, longRunningMemory)
		}
	})
}
