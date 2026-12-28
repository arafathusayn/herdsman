package vault_test

import (
	"bytes"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/cloud/secret"
	"github.com/arafathusayn/herdsman/internal/cloud/vault"
	"github.com/arafathusayn/herdsman/internal/cloud/vault/memory"
	"github.com/arafathusayn/herdsman/internal/cloud/vault/vaulttest"
)

func TestTheStoreInMemoryKeepsTheContract(t *testing.T) {
	vaulttest.Contract(t, func(*testing.T) func() vault.Store {
		s := new(memory.Store)
		return func() vault.Store { return s }
	})
}

func start(t *testing.T, s vault.Store, installation string) *vault.Vault {
	t.Helper()
	v, err := vault.New(t.Context(), s, installation, vaulttest.Master(t, 1))
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// rewrite changes a stored key behind the back of the vault.
func rewrite(t *testing.T, s vault.Store, connection string, change func(*vault.Sealed)) {
	t.Helper()
	err := s.Write(t.Context(), func(tx vault.Tx) error {
		k, ok, err := tx.Read(connection, vault.API)
		if !ok || err != nil {
			t.Fatal(ok, err)
		}
		change(&k)
		return tx.Put(k)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestAKeyOpensOnlyInItsPlace(t *testing.T) {
	place := vaulttest.Place(1, vault.API)
	changes := map[string]func(*vault.Place){
		"connection": func(p *vault.Place) { p.Connection = "connection_2" },
		"person":     func(p *vault.Place) { p.Person = "person_2" },
		"tool":       func(p *vault.Place) { p.Tool = "other" },
		"account":    func(p *vault.Place) { p.Account = "account_2" },
		"purpose":    func(p *vault.Place) { p.Purpose = vault.Webhook },
		"version":    func(p *vault.Place) { p.Version = 2 },
		// The same letters, cut in another place.
		"border": func(p *vault.Place) { p.Person, p.Tool = "person_1t", "ool" },
	}
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			s := new(memory.Store)
			v := start(t, s, "installation")
			if err := v.Put(t.Context(), place, []byte("canary")); err != nil {
				t.Fatal(err)
			}
			other := place
			change(&other)
			if _, err := v.Open(t.Context(), other); !errors.Is(err, vault.ErrNone) {
				t.Errorf("asked for with another %s: %v", name, err)
			}
			// Somebody writes the other place into the row of the database.
			rewrite(t, s, place.Connection, func(k *vault.Sealed) { k.Place = other })
			if _, err := v.Open(t.Context(), other); !errors.Is(err, vault.ErrDamaged) {
				t.Errorf("moved to another %s: %v", name, err)
			}
		})
	}
	t.Run("installation", func(t *testing.T) {
		s := new(memory.Store)
		if err := start(t, s, "installation").Put(t.Context(), place, []byte("canary")); err != nil {
			t.Fatal(err)
		}
		if _, err := vault.New(t.Context(), s, "another", vaulttest.Master(t, 1)); !errors.Is(err, vault.ErrWrongMaster) {
			t.Error("the data of another installation:", err)
		}
	})
}

func TestAChangedKeyDoesNotOpen(t *testing.T) {
	s, place := new(memory.Store), vaulttest.Place(1, vault.API)
	v := start(t, s, "installation")
	if err := v.Put(t.Context(), place, []byte("canary")); err != nil {
		t.Fatal(err)
	}
	var whole []byte
	rewrite(t, s, place.Connection, func(k *vault.Sealed) { whole = bytes.Clone(k.Box) })
	boxes := map[string][]byte{"nothing": nil, "cut": whole[:len(whole)-1], "too short": whole[:3], "longer": append(bytes.Clone(whole), 0)}
	for i := range whole {
		box := bytes.Clone(whole)
		box[i] ^= 1
		boxes["byte "+string(rune('a'+i))] = box
	}
	for name, box := range boxes {
		rewrite(t, s, place.Connection, func(k *vault.Sealed) { k.Box = box })
		if _, err := v.Open(t.Context(), place); !errors.Is(err, vault.ErrDamaged) {
			t.Errorf("%s: %v", name, err)
		}
		// A master key is not changed over a key that is lost.
		if _, err := vault.New(t.Context(), s, "installation", vaulttest.Master(t, 2), vaulttest.Master(t, 1)); !errors.Is(err, vault.ErrDamaged) {
			t.Errorf("%s, change of the master key: %v", name, err)
		}
	}
	rewrite(t, s, place.Connection, func(k *vault.Sealed) { k.Box = whole })
	if key, err := v.Open(t.Context(), place); err != nil || string(secret.Reveal(key)) != "canary" {
		t.Error("the unchanged key does not open:", err)
	}
}

func TestTheStoreHasNoPlainKeyAndNoEqualOnes(t *testing.T) {
	s, v := new(memory.Store), (*vault.Vault)(nil)
	v = start(t, s, "installation")
	seen := map[string]bool{}
	for n := range 5 {
		if err := v.Put(t.Context(), vaulttest.Place(n, vault.API), []byte("canary")); err != nil {
			t.Fatal(err)
		}
	}
	_ = s.Write(t.Context(), func(tx vault.Tx) error {
		all, _ := tx.All()
		for _, k := range all {
			if bytes.Contains(k.Box, []byte("canary")) {
				t.Error("the key is stored as it is")
			}
			seen[string(k.Box[:12])] = true
		}
		name, _ := tx.Master()
		raw := bytes.Repeat([]byte{1}, 32)
		if name == "" || strings.Contains(base64.StdEncoding.EncodeToString(raw), name) || strings.Contains(name, "010101") {
			t.Error("the name of the master key shows it:", name)
		}
		return nil
	})
	if len(seen) != 5 {
		t.Error("two keys have the same nonce")
	}
}

func TestAWrongMasterKeyIsNoticedAtTheStart(t *testing.T) {
	s := new(memory.Store)
	v := start(t, s, "installation")
	one, two, three := vaulttest.Master(t, 1), vaulttest.Master(t, 2), vaulttest.Master(t, 3)
	for name, keys := range map[string][]vault.MasterKey{
		"another": {two}, "another before": {two, three}, "an empty one before": {two, {}}, "the new one as the old": {two, two},
	} {
		if _, err := vault.New(t.Context(), s, "installation", keys[0], keys[1:]...); !errors.Is(err, vault.ErrWrongMaster) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := vault.New(t.Context(), s, "installation", vault.MasterKey{}, one); !errors.Is(err, vault.ErrInvalid) {
		t.Error("no master key:", err)
	}
	// Data that belongs to no master key at all, by the name that an empty one would have.
	empty := new(memory.Store)
	derived, err := hkdf.Key(sha256.New, nil, []byte("installation"), "herdsman cloud vault: name of the master key", 32)
	if err != nil {
		t.Fatal(err)
	}
	_ = empty.Write(t.Context(), func(tx vault.Tx) error { return tx.SetMaster(hex.EncodeToString(derived[:16])) })
	if _, err := vault.New(t.Context(), empty, "installation", one, vault.MasterKey{}); !errors.Is(err, vault.ErrWrongMaster) {
		t.Error("an empty master key before:", err)
	}
	if _, err := vault.New(t.Context(), s, "", one); !errors.Is(err, vault.ErrInvalid) {
		t.Error("no installation:", err)
	}
	// Stored keys without a name of their master key are no first start.
	nameless := new(memory.Store)
	_ = nameless.Write(t.Context(), func(tx vault.Tx) error { return tx.Put(vault.Sealed{Place: vaulttest.Place(1, vault.API)}) })
	if _, err := vault.New(t.Context(), nameless, "installation", one, two); !errors.Is(err, vault.ErrWrongMaster) {
		t.Error("keys without a master key:", err)
	}
	// A vault that still runs with the old master key adds nothing under it.
	if _, err := vault.New(t.Context(), s, "installation", two, three, one); err != nil {
		t.Fatal(err)
	}
	if err := v.Put(t.Context(), vaulttest.Place(1, vault.API), []byte("canary")); !errors.Is(err, vault.ErrWrongMaster) {
		t.Error("a key under the old master key:", err)
	}
}

func TestPutRefusesWhatCannotBeAKey(t *testing.T) {
	v := start(t, new(memory.Store), "installation")
	good := vaulttest.Place(1, vault.API)
	for name, key := range map[string]string{
		"empty": "", "a line end": "key\r\nHost: other", "a space": "a b", "a line end after it": "key\n", "too long": strings.Repeat("k", 4097), "no ASCII": "ключ", "a zero": "a\x00",
	} {
		if err := v.Put(t.Context(), good, []byte(key)); !errors.Is(err, vault.ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, change := range map[string]func(*vault.Place){
		"no connection": func(p *vault.Place) { p.Connection = "" }, "no person": func(p *vault.Place) { p.Person = "" },
		"no tool": func(p *vault.Place) { p.Tool = "" }, "no account": func(p *vault.Place) { p.Account = "" },
		"long account": func(p *vault.Place) { p.Account = strings.Repeat("a", 201) },
		"no version":   func(p *vault.Place) { p.Version = 0 }, "another purpose": func(p *vault.Place) { p.Purpose = "other" },
	} {
		p := good
		change(&p)
		if err := v.Put(t.Context(), p, []byte("key")); !errors.Is(err, vault.ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := v.Put(t.Context(), good, []byte(strings.Repeat("k", 4096))); err != nil {
		t.Error("the longest key:", err)
	}
	if err := v.Put(t.Context(), good, []byte("again")); !errors.Is(err, vault.ErrOld) {
		t.Error("the same version again:", err)
	}
}

func TestAForgottenKeyIsGone(t *testing.T) {
	v, place := start(t, new(memory.Store), "installation"), vaulttest.Place(1, vault.API)
	if err := v.Put(t.Context(), place, []byte("canary")); err != nil {
		t.Fatal(err)
	}
	if err := v.Forget(t.Context(), place.Person); err != nil {
		t.Fatal(err)
	}
	if _, err := v.Open(t.Context(), place); !errors.Is(err, vault.ErrNone) {
		t.Error(err)
	}
}

func TestParseMasterKey(t *testing.T) {
	good := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32))
	for _, text := range []string{good, good + "\n", good + "\r\n"} {
		if _, err := vault.ParseMasterKey([]byte(text)); err != nil {
			t.Errorf("%q: %v", text, err)
		}
	}
	for name, text := range map[string]string{
		"empty": "", "a password": "correct horse battery staple", "31 bytes": base64.StdEncoding.EncodeToString(make([]byte, 31)), "33 bytes": base64.StdEncoding.EncodeToString(make([]byte, 33)),
		"two lines": good[:20] + "\n" + good[20:], "no filling": strings.TrimRight(good, "="), "a space": " " + good, "text after it": good + " x",
	} {
		_, err := vault.ParseMasterKey([]byte(text))
		if !errors.Is(err, vault.ErrMasterKey) {
			t.Errorf("%s: %v", name, err)
		}
		if err != nil && text != "" && strings.Contains(err.Error(), text) {
			t.Errorf("%s: the error repeats the key", name)
		}
	}
}
