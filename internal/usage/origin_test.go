package usage

import (
	"fmt"
	"math/rand/v2"
	"testing"
)

// Two doubts of a conversation decide as all of them would.
func TestTwoDoubtsAreEnough(t *testing.T) {
	random := rand.New(rand.NewPCG(1, 2))
	of := Origin{Conversation: "x"}
	for range 2000 {
		few, all := doubts{}, []doubt{}
		for range 1 + random.IntN(6) {
			x := doubt{fmt.Sprint(random.IntN(3)), random.Int64N(6)}
			all = append(all, x)
			few.add(of, x)
		}
		if len(few[of]) > 2 {
			t.Fatalf("%d are kept", len(few[of]))
		}
		for account := range 4 {
			for by := range int64(7) {
				e, want := Event{About: []string{fmt.Sprint(account)}, Origin: Origin{Conversation: "x", By: by}}, false
				for _, x := range all {
					want = want || x.about != e.About[0] && x.at <= by
				}
				if few.hit(e) != want {
					t.Fatalf("%v for %+v, with %v of %v", !want, e, few[of], all)
				}
			}
		}
	}
}

// Nothing of a session is left to ask when all of it is taken back.
func TestAWholeSessionIsTakenBack(t *testing.T) {
	d, one, two := doubts{}, KeyOf("one"), KeyOf("two")
	for _, id := range []SessionKey{one, two} {
		d.add(Origin{Session: id, Conversation: "x"}, doubt{"a", 5})
	}
	d.retire(one)
	if len(d) != 2 || !d.hit(Event{Origin: Origin{Session: one}}) || d.hit(Event{Origin: Origin{Session: two}}) {
		t.Errorf("%v", d)
	}
}
