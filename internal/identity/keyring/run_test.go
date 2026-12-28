package keyring

import (
	"context"
	"errors"
	"os/exec"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/identity"
)

// A child that the tool leaves behind can hold its output open for as long as it runs,
// and can still write the rest of it.
func TestAToolThatLeavesAChildHoldsNobodyUp(t *testing.T) {
	began := time.Now()
	out, _, code, err := run(t.Context(), "", "sh", "-c", "sleep 60 & echo item")
	if !errors.Is(err, exec.ErrWaitDelay) || code != 0 {
		t.Errorf("%q, %d, %v", out, code, err)
	}
	if took := time.Since(began); took > 30*time.Second {
		t.Errorf("it took %v", took)
	}
}

// Half an item can look like a whole one. A tool that wrote an item did so all the same.
func TestAnAnswerThatIsCutOffIsNoItem(t *testing.T) {
	for _, os := range []string{"darwin", "linux"} {
		s := Store{OS: os, Service: "herdsman/usage", Run: func(context.Context, string, string, ...string) (string, string, int, error) {
			return "YWJj", "", 0, exec.ErrWaitDelay
		}}
		if got, err := s.Load(t.Context(), "sign-in"); err == nil || errors.Is(err, identity.ErrNoSecret) || got != nil {
			t.Errorf("%s: a read: %q, %v", os, got, err)
		}
		if err := s.Save(t.Context(), "sign-in", []byte("abcdef")); err != nil {
			t.Errorf("%s: a write: %v", os, err)
		}
		if err := s.Delete(t.Context(), "sign-in"); err != nil {
			t.Errorf("%s: a removal: %v", os, err)
		}
	}
}
