package checks

import (
	"sync"

	"github.com/arafathusayn/herdsman/internal/usage/doctor"
)

// beside looks at each item at the same time, so that a slow one holds up no other,
// and returns the findings in the order of the items.
func beside[T any](items []T, look func(T) doctor.Finding) []doctor.Finding {
	out := make([]doctor.Finding, len(items))
	var all sync.WaitGroup
	for i, item := range items {
		all.Go(func() { out[i] = look(item) })
	}
	all.Wait()
	return out
}
