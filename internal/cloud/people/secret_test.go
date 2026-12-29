package people

import (
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/origin"
)

func TestAChallengeFromTheFutureIsNone(t *testing.T) {
	home, err := origin.Parse("https://cloud.example.org")
	if err != nil {
		t.Fatal(err)
	}
	all, at := newChallenges(home), time.UnixMilli(1_900_000_000_000)
	text := all.make(at)
	if made, ok := all.open(text, at); !ok || !made.Equal(at) {
		t.Error("one of this moment is refused", made)
	}
	if _, ok := all.open(text, at.Add(-time.Millisecond)); ok {
		t.Error("one from the future is taken")
	}
}
