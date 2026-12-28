// Package vaulttest has the suite that every store of the vault has to pass.
package vaulttest

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"sync"
	"testing"
	"time"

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
		"shows nothing that may still be taken back": noDirtyRead,
		"does not read for a caller who is gone":     readsForNobody,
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

func (c content) equal(other content) bool {
	return c.Master == other.Master && maps.EqualFunc(c.Keys, other.Keys, same)
}

func same(a, b vault.Sealed) bool { return a.Place == b.Place && bytes.Equal(a.Box, b.Box) }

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
			if _, twice := c.Keys[slot(k.Place)]; twice {
				t.Error("two keys for", slot(k.Place))
			}
			k.Box = bytes.Clone(k.Box) // So that it cannot change together with the store.
			c.Keys[slot(k.Place)] = k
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
	put(t, s, vault.Sealed{Place: api.Place, Box: []byte("before")}, vault.Sealed{Place: hook.Place, Box: []byte("before")})
	put(t, s, hook) // The same place again, as in a change of the master key.
	api.Place = vault.Place{Connection: api.Place.Connection, Person: "another person", Tool: "another tool", Account: "ä'\"%", Purpose: vault.API, Version: 1<<62 + 1}
	must(t, s.Write(t.Context(), func(tx vault.Tx) error {
		must(t, tx.SetMaster("first"))
		must(t, tx.SetMaster("second"))
		must(t, tx.Put(api))
		if name, err := tx.Master(); err != nil || name != "second" {
			t.Error("a transaction does not see its own master key:", name, err)
		}
		if k, ok, err := tx.Read(api.Place.Connection, vault.API); err != nil || !ok || !same(k, api) {
			t.Error("a transaction does not see its own key:", k, ok, err)
		}
		return nil
	}))
	s = open()
	if got, want := read(t, s), (content{"second", map[string]vault.Sealed{"connection_1 api": api, "connection_1 webhook": hook}}); !got.equal(want) {
		t.Errorf("kept %v, want %v", got, want)
	}
	for _, want := range []vault.Sealed{api, hook} {
		if k, ok, err := s.Read(t.Context(), want.Place.Connection, want.Place.Purpose); err != nil || !ok || !same(k, want) {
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
	must(t, s.Write(t.Context(), func(tx vault.Tx) error { return tx.SetMaster("master") }))
	before := read(t, s)
	change := func(tx vault.Tx) {
		all, err := tx.All()
		must(t, err)
		one, _, err := tx.Read("connection_1", vault.API)
		must(t, err)
		for _, k := range append(all, one) {
			k.Box[0] = '?' // Whoever gets a key gets a copy.
		}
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
	func() {
		defer func() {
			if recover() == nil {
				t.Error("the panic of a transaction is lost")
			}
		}()
		_ = s.Write(t.Context(), func(tx vault.Tx) error { change(tx); panic("stop") })
	}()
	// The one that was used and a new one: neither may be stuck.
	for _, s := range []vault.Store{s, open()} {
		if after := read(t, s); !after.equal(before) {
			t.Errorf("kept %v, want %v", after, before)
		}
	}
}

func forgets(t *testing.T, open func() vault.Store) {
	s := open()
	same := Place(3, vault.API)
	same.Person = "person_1"
	other := Place(4, vault.API)
	other.Tool, other.Account = "person_1", "person_1"
	left := content{"master", map[string]vault.Sealed{}}
	for _, p := range []vault.Place{Place(1, vault.API), Place(1, vault.Webhook), Place(2, vault.API), same, other, Place(11, vault.API), Place(11, vault.Webhook)} {
		k := vault.Sealed{Place: p, Box: []byte(p.Connection + p.Person)}
		put(t, s, k)
		left.Keys[slot(p)] = k
	}
	must(t, s.Write(t.Context(), func(tx vault.Tx) error { return tx.SetMaster("master") }))
	for _, step := range []struct {
		id   string
		gone []vault.Place
	}{
		{"", nil}, {"%", nil}, {"person_", nil}, {"master", nil},
		{"person_1", []vault.Place{Place(1, vault.API), Place(1, vault.Webhook), same}},
		{"connection_11", []vault.Place{Place(11, vault.API), Place(11, vault.Webhook)}},
		{"connection_11", nil},
	} {
		must(t, s.Write(t.Context(), func(tx vault.Tx) error { return tx.Forget(step.id) }))
		for _, p := range step.gone {
			delete(left.Keys, slot(p))
		}
		if got := read(t, open()); !got.equal(left) {
			t.Errorf("after %q is forgotten: %v, want %v", step.id, got, left)
		}
	}
}

func slot(p vault.Place) string { return p.Connection + " " + string(p.Purpose) }

// noDirtyRead reads while a transaction is open that then fails. The reader may wait for
// its end or see the state before it.
func noDirtyRead(t *testing.T, open func() vault.Store) {
	s := open()
	old := vault.Sealed{Place: Place(1, vault.API), Box: []byte("old")}
	put(t, s, old)
	type answer struct {
		k   vault.Sealed
		ok  bool
		err error
	}
	answers := make(chan answer, 2)
	stop := errors.New("stop")
	err := s.Write(t.Context(), func(tx vault.Tx) error {
		must(t, tx.Put(vault.Sealed{Place: old.Place, Box: []byte("new")}))
		for _, s := range []vault.Store{s, open()} {
			go func() {
				k, ok, err := s.Read(context.WithoutCancel(t.Context()), old.Place.Connection, vault.API)
				answers <- answer{k, ok, err}
			}()
		}
		time.Sleep(50 * time.Millisecond) // Time for a store that does not wait.
		return stop
	})
	if !errors.Is(err, stop) {
		t.Error(err)
	}
	for range 2 {
		if a := <-answers; a.err != nil || !a.ok || !same(a.k, old) {
			t.Errorf("a reader got %v %v %v, want %v", a.k, a.ok, a.err, old)
		}
	}
}

func readsForNobody(t *testing.T, open func() vault.Store) {
	s := open()
	put(t, s, vault.Sealed{Place: Place(1, vault.API), Box: []byte("one")})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if k, ok, err := s.Read(ctx, "connection_1", vault.API); err == nil || ok {
		t.Error("it read", k, ok, err)
	}
}

// changesMaster stops the change of the master key before each step in turn.
func changesMaster(t *testing.T, open func() vault.Store) {
	// Two connections, each with both kinds of key.
	places := []vault.Place{Place(1, vault.API), Place(1, vault.Webhook), Place(2, vault.API), Place(2, vault.Webhook)}
	first, second := Master(t, 1), Master(t, 2)
	v, err := vault.New(t.Context(), open(), "installation", first)
	must(t, err)
	for n, p := range places {
		must(t, v.Put(t.Context(), p, fmt.Appendf(nil, "key-%d", n)))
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
		for n, p := range places {
			if key, err := v.Open(t.Context(), p); err != nil || string(secret.Reveal(key)) != fmt.Sprintf("key-%d", n) {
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
	if steps < len(places)+3 {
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
