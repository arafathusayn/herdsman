package usage_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/arafathusayn/herdsman/internal/usage"
)

type memory struct {
	signIn string
	held   map[string]usage.Consent
}

func (m *memory) SignIn() (string, error) { return m.signIn, nil }

func (m *memory) Consent(service string) (usage.Consent, bool, error) {
	yes, found := m.held[service]
	return yes, found, nil
}

func (m *memory) Put(yes usage.Consent) error { m.held[yes.Service] = yes; return nil }

func TestAYesIsForOneSignInAndItsAddresses(t *testing.T) {
	m := &memory{signIn: "one", held: map[string]usage.Consent{}}
	agree := func(revision string, addresses ...string) error { return usage.Agree(m, "claude", addresses, revision) }
	for name, c := range map[string]struct {
		revision string
		want     error
	}{
		"no revision":      {"", usage.ErrOtherQuestion},
		"another sign-in":  {usage.Revision("two", []string{"a"}), usage.ErrOtherQuestion},
		"another address":  {usage.Revision("one", []string{"b"}), usage.ErrOtherQuestion},
		"one address more": {usage.Revision("one", []string{"a", "b"}), usage.ErrOtherQuestion},
	} {
		if err := agree(c.revision, "a"); !errors.Is(err, c.want) || len(m.held) != 0 {
			t.Errorf("%s: %v, %v", name, err, m.held)
		}
	}
	if err := agree(usage.Revision("one", []string{"b", "a"}), "a", "b"); err != nil {
		t.Fatal(err)
	}
	first := m.held["claude"]
	if got := first.Reaches("one", []string{"c", "b"}); !slices.Equal(got, []string{"b"}) {
		t.Errorf("it reaches %v", got)
	}
	if got := append(first.Reaches("two", []string{"a"}), usage.Consent{}.Reaches("", []string{"a"})...); len(got) != 0 {
		t.Errorf("another sign-in reaches %v", got)
	}
	if err := agree(usage.Revision("one", []string{"a", "b"}), "b", "a"); err != nil || m.held["claude"].Series != first.Series {
		t.Errorf("the same yes twice began new totals: %v", err)
	}
	if err := agree(usage.Revision("one", []string{"a"}), "a"); err != nil || m.held["claude"].Series == first.Series {
		t.Errorf("another yes goes on with the old totals: %v", err)
	}
	m.signIn = ""
	if err := agree(usage.Revision("", []string{"a"}), "a"); !errors.Is(err, usage.ErrNoSignIn) {
		t.Errorf("nobody said yes: %v", err)
	}
}

func TestAnAddressThatNoYesNames(t *testing.T) {
	agreed := []usage.Consent{{Service: "claude", Addresses: []string{"a"}}, {Service: "codex", Addresses: []string{"a", "b"}}}
	for address, want := range map[string]string{"a": "", "b": "", "c": "claude"} {
		if service, not := usage.NotAgreed(agreed, address); service != want || not != (want != "") {
			t.Errorf("%s: %q, %v", address, service, not)
		}
	}
	if _, not := usage.NotAgreed(nil, "a"); not {
		t.Error("nobody was asked, and it counts as a no")
	}
}
