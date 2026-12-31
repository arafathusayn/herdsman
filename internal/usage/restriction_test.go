package usage

import (
	"math/rand/v2"
	"slices"
	"testing"
)

// Whatever fits each of some settings fits what Meet makes of them, and nothing else does.
// Neither the order nor a repeat matters.
func TestMeetFitsWhatFitsEach(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	some := func(from ...string) (out []string) {
		for _, x := range from {
			if r.IntN(3) > 0 {
				out = append(out, x)
			}
		}
		return out
	}
	fitted := 0
	for range 20000 {
		var list []Rules
		one := func() Rules {
			if r.IntN(12) == 0 {
				return Rules{}
			}
			x := Rules{Endpoints: some("a", "b"), Services: some("claude", "codex"), Accounts: some("claude:1", "claude:2"), Others: some("claude:3")}
			if r.IntN(4) == 0 {
				x.Others = append(x.Others, "claude:1")
			}
			return x
		}
		for range 1 + r.IntN(4) {
			list = append(list, one())
		}
		folded := list[0]
		for _, x := range list[1:] {
			folded = Meet(folded, x)
		}
		backwards := list[len(list)-1]
		for i := len(list) - 2; i >= 0; i-- {
			backwards = Meet(Meet(backwards, list[i]), list[i])
		}
		e := Event{Service: "claude", To: []string{[]string{"a", "b"}[r.IntN(2)]}}
		kind := []string{aboutCompany, aboutPersonal}[r.IntN(2)]
		if r.IntN(4) > 0 {
			e.About = []string{about(kind, []string{"claude:1", "claude:2", "claude:3", "claude:4"}[r.IntN(4)])}
		}
		h := Handover{Events: []Event{e}}
		all := !slices.ContainsFunc(list, func(x Rules) bool { return !x.fits(h) })
		if folded.fits(h) != all || backwards.fits(h) != all {
			t.Fatalf("%+v about %+v: all %v, folded %v, backwards %v", list, e, all, folded.fits(h), backwards.fits(h))
		}
		if all {
			fitted++
		}
	}
	if fitted < 500 {
		t.Errorf("only %d of them fit", fitted)
	}
}

// Rules that fit nothing owe that, and a removal is more: no settings after it bring
// anything back.
func TestARestrictionKnowsThreeStates(t *testing.T) {
	one := Rules{Endpoints: []string{"a"}, Services: []string{"claude"}}
	var nothing, narrow, gone Restriction
	narrow.Add(one)
	narrow.Add(Rules{Endpoints: []string{"b"}, Services: []string{"claude"}})
	gone.Retire()
	gone.Add(one)
	if nothing.Owed() || !narrow.Owed() || !gone.Owed() {
		t.Error("what is owed is not known")
	}
	if got := narrow.Rules(); len(got.Endpoints) != 0 || !slices.Equal(got.Services, one.Services) {
		t.Errorf("a restriction: %+v", got)
	}
	if got := gone.Rules(); len(got.Services) != 0 {
		t.Errorf("a removal: %+v", got)
	}
}
