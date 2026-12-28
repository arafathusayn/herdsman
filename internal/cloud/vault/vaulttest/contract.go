// Package vaulttest has the suite that every store of the vault has to pass.
package vaulttest

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"testing"

	"github.com/arafathusayn/herdsman/internal/cloud/secret"
	"github.com/arafathusayn/herdsman/internal/cloud/vault"
)

// Contract checks a store. Each call of start begins with an empty one, and gives a
// function that opens the same data again, as after a new start of the server.
func Contract(t *testing.T, start func(*testing.T) (open func() vault.Store)) {
	for name, check := range map[string]func(*testing.T, func() vault.Store){
		"keeps all of a key":                         keepsAll,
		"keeps nothing of a transaction that failed": keepsNothing,
		"forgets by connection and by person":        forgets,
		"changes the master key at once or not":      changesMaster,
		"lets the latest version win":                latestWins,
	} {
		t.Run(name, func(t *testing.T) { check(t, start(t)) })
	}
}

// Place is a place for tests, different for each n.
func Place(n int, p vault.Purpose) vault.Place {
	return vault.Place{
		Connection: fmt.Sprint("connection_", n), Person: fmt.Sprint("person_", n), Tool: "tool", Account: fmt.Sprint("account_", n),
		Purpose: p, Version: 1,
	}
}

// Master is a master key for tests, different for each n.
func Master(t testing.TB, n byte) vault.MasterKey {
	t.Helper()
	key, err := vault.ParseMasterKey([]byte(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{n}, 32))))
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func must(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

type content struct {
	Master string
	Keys   map[string]vault.Sealed
}

func read(t *testing.T, s vault.Store) content {
	t.Helper()
	c := content{Keys: map[string]vault.Sealed{}}
	must(t, s.Write(t.Context(), func(tx vault.Tx) error {
		var err error
		if c.Master, err = tx.Master(); err != nil {
			return err
		}
		all, err := tx.All()
		for _, k := range all {
			slot := k.Place.Connection + " " + string(k.Place.Purpose)
			if _, twice := c.Keys[slot]; twice {
				t.Error("two keys for", slot)
			}
			c.Keys[slot] = k
		}
		return err
	}))
	return c
}

func put(t *testing.T, s vault.Store, keys ...vault.Sealed) {
	t.Helper()
	must(t, s.Write(t.Context(), func(tx vault.Tx) error {
		for _, k := range keys {
			if err := tx.Put(k); err != nil {
				return err
			}
		}
		return nil
	}))
}

func keepsAll(t *testing.T, open func() vault.Store) {
	s := open()
	if c := read(t, s); c.Master != "" || len(c.Keys) != 0 {
		t.Fatal("a new store is not empty")
	}
	api, hook := vault.Sealed{Place: Place(1, vault.API), Box: []byte{0, 1, 255, 0}}, vault.Sealed{Place: Place(1, vault.Webhook), Box: []byte("hook")}
	put(t, s, vault.Sealed{Place: api.Place, Box: []byte("before")}, hook)
	api.Place = vault.Place{Connection: api.Place.Connection, Person: "another person", Tool: "another tool", Account: "ä'\"%", Purpose: vault.API, Version: 1<<62 + 1}
	must(t, s.Write(t.Context(), func(tx vault.Tx) error {
		must(t, tx.SetMaster("first"))
		must(t, tx.SetMaster("second"))
		must(t, tx.Put(api))
		if name, err := tx.Master(); err != nil || name != "second" {
			t.Error("a transaction does not see its own master key:", name, err)
		}
		if k, ok, err := tx.Read(api.Place.Connection, vault.API); err != nil || !ok || !reflect.DeepEqual(k, api) {
			t.Error("a transaction does not see its own key:", k, ok, err)
		}
		return nil
	}))
	s = open()
	if got, want := read(t, s), (content{"second", map[string]vault.Sealed{"connection_1 api": api, "connection_1 webhook": hook}}); !reflect.DeepEqual(got, want) {
		t.Errorf("kept %v, want %v", got, want)
	}
	for _, want := range []vault.Sealed{api, hook} {
		if k, ok, err := s.Read(t.Context(), want.Place.Connection, want.Place.Purpose); err != nil || !ok || !reflect.DeepEqual(k, want) {
			t.Errorf("read %v %v %v, want %v", k, ok, err, want)
		}
	}
	if _, ok, err := s.Read(t.Context(), "connection_2", vault.API); ok || err != nil {
		t.Error("a key that nobody put:", ok, err)
	}
}

func keepsNothing(t *testing.T, open func() vault.Store) {
	s := open()
	put(t, s, vault.Sealed{Place: Place(1, vault.API), Box: []byte("one")}, vault.Sealed{Place: Place(2, vault.API), Box: []byte("two")})
	before := read(t, s)
	change := func(tx vault.Tx) {
		must(t, tx.SetMaster("other"))
		must(t, tx.Put(vault.Sealed{Place: Place(1, vault.API), Box: []byte("other")}))
		must(t, tx.Put(vault.Sealed{Place: Place(3, vault.API), Box: []byte("three")}))
		must(t, tx.Forget("person_2"))
	}
	stop := errors.New("stop")
	if err := s.Write(t.Context(), func(tx vault.Tx) error { change(tx); return stop }); !errors.Is(err, stop) {
		t.Error("the error of the transaction is lost:", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	if err := s.Write(ctx, func(tx vault.Tx) error { change(tx); cancel(); return nil }); err == nil {
		t.Error("a caller who went away got a yes")
	}
	if after := read(t, open()); !reflect.DeepEqual(after, before) {
		t.Errorf("kept %v, want %v", after, before)
	}
}

func forgets(t *testing.T, open func() vault.Store) {
	s := open()
	same := Place(3, vault.API)
	same.Person = "person_1"
	other := Place(4, vault.API)
	other.Tool, other.Account = "person_1", "person_1"
	put(t, s, vault.Sealed{Place: Place(1, vault.API)}, vault.Sealed{Place: Place(1, vault.Webhook)}, vault.Sealed{Place: Place(2, vault.API)},
		vault.Sealed{Place: same}, vault.Sealed{Place: other}, vault.Sealed{Place: Place(11, vault.API)}, vault.Sealed{Place: Place(11, vault.Webhook)})
	for _, step := range []struct {
		id   string
		left int
	}{{"", 7}, {"%", 7}, {"person_", 7}, {"person_1", 4}, {"connection_11", 2}, {"connection_11", 2}} {
		must(t, s.Write(t.Context(), func(tx vault.Tx) error { return tx.Forget(step.id) }))
		if left := len(read(t, open()).Keys); left != step.left {
			t.Errorf("after %q is forgotten, %d keys are left, want %d", step.id, left, step.left)
		}
	}
}

// changesMaster stops the change of the master key before each step in turn.
func changesMaster(t *testing.T, open func() vault.Store) {
	const keys = 4
	first, second := Master(t, 1), Master(t, 2)
	v, err := vault.New(t.Context(), open(), "installation", first)
	must(t, err)
	for n := range keys {
		must(t, v.Put(t.Context(), Place(n, vault.API), fmt.Appendf(nil, "key-%d", n)))
	}
	check := func(when string, master, wrong vault.MasterKey) {
		t.Helper()
		if _, err := vault.New(t.Context(), open(), "installation", wrong); !errors.Is(err, vault.ErrWrongMaster) {
			t.Fatalf("%s: the other master key gives %v", when, err)
		}
		v, err := vault.New(t.Context(), open(), "installation", master)
		if err != nil {
			t.Fatalf("%s: %v", when, err)
		}
		for n := range keys {
			if key, err := v.Open(t.Context(), Place(n, vault.API)); err != nil || string(secret.Reveal(key)) != fmt.Sprintf("key-%d", n) {
				t.Fatalf("%s: key %d does not open: %v", when, n, err)
			}
		}
	}
	steps := 0
	for ; ; steps++ {
		s := &stopping{Store: open(), after: steps}
		_, err := vault.New(t.Context(), s, "installation", second, first)
		if err == nil {
			break
		}
		if !errors.Is(err, errStopped) {
			t.Fatal(err)
		}
		check(fmt.Sprintf("stopped before step %d", steps), first, second)
	}
	// It reads the name and the keys, writes each key, writes the name, and ends.
	if steps < keys+3 {
		t.Errorf("the change was stopped at %d steps only", steps)
	}
	check("after the change", second, first)
	_, err = vault.New(t.Context(), open(), "installation", second, first)
	must(t, err)
	check("after a second start with both", second, first)
}

var errStopped = errors.New("stopped")

// stopping lets a number of steps through and fails from then on.
type stopping struct {
	vault.Store
	after int
}

func (s *stopping) step() error {
	if s.after == 0 {
		return errStopped
	}
	s.after--
	return nil
}

func (s *stopping) Write(ctx context.Context, do func(vault.Tx) error) error {
	return s.Store.Write(ctx, func(tx vault.Tx) error {
		if err := do(stoppingTx{tx, s}); err != nil {
			return err
		}
		return s.step()
	})
}

type stoppingTx struct {
	vault.Tx
	s *stopping
}

func (t stoppingTx) Master() (string, error) {
	if err := t.s.step(); err != nil {
		return "", err
	}
	return t.Tx.Master()
}

func (t stoppingTx) All() ([]vault.Sealed, error) {
	if err := t.s.step(); err != nil {
		return nil, err
	}
	return t.Tx.All()
}

func (t stoppingTx) Put(k vault.Sealed) error {
	if err := t.s.step(); err != nil {
		return err
	}
	return t.Tx.Put(k)
}

func (t stoppingTx) SetMaster(name string) error {
	if err := t.s.step(); err != nil {
		return err
	}
	return t.Tx.SetMaster(name)
}

func latestWins(t *testing.T, open func() vault.Store) {
	s := open()
	v, err := vault.New(t.Context(), s, "installation", Master(t, 1))
	must(t, err)
	const versions = 20
	var all sync.WaitGroup
	for n := range versions {
		all.Go(func() {
			p := Place(1, vault.API)
			p.Version = int64(n + 1)
			if err := v.Put(t.Context(), p, fmt.Appendf(nil, "key-%d", n+1)); err != nil && !errors.Is(err, vault.ErrOld) {
				t.Error(err)
			}
		})
	}
	all.Wait()
	p := Place(1, vault.API)
	p.Version = versions
	if key, err := v.Open(t.Context(), p); err != nil || string(secret.Reveal(key)) != fmt.Sprintf("key-%d", versions) {
		t.Error("the latest version did not win:", err)
	}
}
