package vaulttest

import (
	"testing"

	"github.com/arafathusayn/herdsman/internal/cloud/vault"
)

// The suite is only as good as its comparison: it has to see each difference.
func TestTheSuiteSeesEachDifference(t *testing.T) {
	key := func(change func(*vault.Sealed)) vault.Sealed {
		k := vault.Sealed{Place: Place(1, vault.API), Box: []byte("box")}
		change(&k)
		return k
	}
	kept := func(master, slot string, k vault.Sealed) content {
		return content{master, map[string]vault.Sealed{slot: k}}
	}
	plain := key(func(*vault.Sealed) {})
	if !same(plain, key(func(*vault.Sealed) {})) || !kept("a", "s", plain).equal(kept("a", "s", plain)) {
		t.Error("two equal ones are different")
	}
	for name, other := range map[string]vault.Sealed{
		"box":        key(func(k *vault.Sealed) { k.Box = []byte("bok") }),
		"connection": key(func(k *vault.Sealed) { k.Place.Connection += "1" }),
		"person":     key(func(k *vault.Sealed) { k.Place.Person += "1" }),
		"tool":       key(func(k *vault.Sealed) { k.Place.Tool += "1" }),
		"account":    key(func(k *vault.Sealed) { k.Place.Account += "1" }),
		"purpose":    key(func(k *vault.Sealed) { k.Place.Purpose = vault.Webhook }),
		"version":    key(func(k *vault.Sealed) { k.Place.Version++ }),
	} {
		if same(plain, other) || kept("a", "s", plain).equal(kept("a", "s", other)) {
			t.Errorf("another %s is not seen", name)
		}
	}
	for name, other := range map[string]content{
		"master key": kept("b", "s", plain),
		"slot":       kept("a", "z", plain),
		"number":     {"a", nil},
	} {
		if kept("a", "s", plain).equal(other) {
			t.Errorf("another %s is not seen", name)
		}
	}
}
