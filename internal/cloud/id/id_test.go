package id

import (
	"errors"
	"strings"
	"testing"
)

func TestCheckTakesIDsAndNoText(t *testing.T) {
	for _, good := range []string{New("person"), "86abc12", "https://accounts.google.com", "0b9f-11", "member_of"} {
		if err := Check(good); err != nil {
			t.Errorf("%s: %v", good, err)
		}
	}
	for _, bad := range []string{"", "a title", "ada@example.com", "Straße", "a\nb", strings.Repeat("a", longest+1)} {
		err := Check("ok", bad)
		if !errors.Is(err, ErrInvalid) || bad != "" && strings.Contains(err.Error(), bad) {
			t.Errorf("%q: %v", bad, err)
		}
	}
	if a, b := New("a"), New("a"); a == b {
		t.Error("two equal ids")
	}
}
