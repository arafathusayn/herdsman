package wtree

import (
	"strings"
	"testing"
)

// A repository chooses the names in its settings and in its templates.
func TestNearestComparesNoLongNames(t *testing.T) {
	long := strings.Repeat("a", 200_000)
	if got := nearest(long, []string{long[1:] + "b"}); got != "" {
		t.Fatalf("a long name was compared: %d bytes suggested", len(got))
	}
	if got := nearest("brnch", []string{long, "branch"}); got != "branch" {
		t.Fatalf("suggested %.20q for a typo beside a long name", got)
	}
}
