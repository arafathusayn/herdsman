// Package runname names the runs of the Cloud's clock. It is internal to the usage, so that
// nobody outside can choose a name: a store forgets some runs, and with the name of one of
// them its old samples would count again.
package runname

import "github.com/arafathusayn/herdsman/internal/cloud/id"

// Source gives a name to each run. The zero Source gives random ones.
type Source struct{ next func() string }

// Fixed is a Source for tests, which know the name of the next run.
func Fixed(name string) Source { return Source{func() string { return name }} }

// Next returns the name of a new run.
func (s Source) Next() string {
	if s.next == nil {
		return id.New("clock")
	}
	return s.next()
}
