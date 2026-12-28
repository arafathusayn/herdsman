// Package memory is a store of the vault for tests. It forgets everything with the
// process.
package memory

import (
	"bytes"
	"context"
	"maps"
	"slices"
	"sync"

	"github.com/arafathusayn/herdsman/internal/cloud/vault"
)

type slot struct {
	connection string
	purpose    vault.Purpose
}

type state struct {
	master string
	keys   map[slot]vault.Sealed
}

// Store is a vault.Store. The zero Store is empty.
type Store struct {
	mu  sync.Mutex
	now state
}

// Write implements vault.Store.
func (s *Store) Write(ctx context.Context, do func(vault.Tx) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := state{master: s.now.master, keys: maps.Clone(s.now.keys)}
	if next.keys == nil {
		next.keys = map[slot]vault.Sealed{}
	}
	if err := do(&next); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	s.now = next
	return nil
}

// Read implements vault.Store.
func (s *Store) Read(ctx context.Context, connection string, p vault.Purpose) (vault.Sealed, bool, error) {
	if err := ctx.Err(); err != nil {
		return vault.Sealed{}, false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.now.Read(connection, p)
}

func (s *state) Master() (string, error) { return s.master, nil }

func (s *state) SetMaster(name string) error {
	s.master = name
	return nil
}

func (s *state) Read(connection string, p vault.Purpose) (vault.Sealed, bool, error) {
	k, ok := s.keys[slot{connection, p}]
	k.Box = bytes.Clone(k.Box)
	return k, ok, nil
}

func (s *state) Put(k vault.Sealed) error {
	k.Box = bytes.Clone(k.Box)
	s.keys[slot{k.Place.Connection, k.Place.Purpose}] = k
	return nil
}

func (s *state) All() ([]vault.Sealed, error) {
	all := slices.Collect(maps.Values(s.keys))
	for i := range all {
		all[i].Box = bytes.Clone(all[i].Box)
	}
	return all, nil
}

func (s *state) Forget(id string) error {
	maps.DeleteFunc(s.keys, func(_ slot, k vault.Sealed) bool {
		return k.Place.Connection == id || k.Place.Person == id
	})
	return nil
}
