package keyring

import (
	"testing"
	"time"
)

// A child that the tool leaves behind can hold its output open for as long as it runs.
func TestAToolThatLeavesAChildHoldsNobodyUp(t *testing.T) {
	began := time.Now()
	out, _, code, err := run(t.Context(), "", "sh", "-c", "sleep 60 & echo item")
	if err != nil || code != 0 || out != "item\n" {
		t.Errorf("%q, %d, %v", out, code, err)
	}
	if took := time.Since(began); took > 30*time.Second {
		t.Errorf("it took %v", took)
	}
}
