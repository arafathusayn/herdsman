// Package vault keeps the keys with which people's connections reach their task tools. It
// encrypts each one for the single place that it belongs to, under a master key that the
// data does not contain. A key goes in as bytes and comes out as a secret.Text, which only
// what sends or checks a request can read.
package vault

import (
	"bytes"
	"context"
	"errors"

	"github.com/arafathusayn/herdsman/internal/cloud/secret"
)

// Purpose is what a key is good for.
type Purpose string

const (
	// API is the personal key that a connection calls its tool with.
	API Purpose = "api"
	// Webhook is the secret that a tool signs its reports with.
	Webhook Purpose = "webhook"
)

// Place is where a key belongs. All of it is bound to the encrypted key: one that is moved
// to another place does not open.
type Place struct {
	Connection, Person, Tool, Account string
	Purpose                           Purpose
	// Version grows each time the connection gets another key.
	Version int64
}

func (p Place) valid() bool {
	for _, s := range []string{p.Connection, p.Person, p.Tool, p.Account} {
		if s == "" || len(s) > 200 {
			return false
		}
	}
	return p.Version > 0 && (p.Purpose == API || p.Purpose == Webhook)
}

// Sealed is an encrypted key and its place.
type Sealed struct {
	Place Place
	Box   []byte
}

// Store keeps at most one key for each connection and purpose.
//
// What it replaces or deletes has to leave the disk as well: Put, SetMaster and Forget must
// not leave the old bytes in free parts of a file or in its log. For SQLite that is
// secure_delete, and emptying the write-ahead log after a change of the master key and after
// Forget. Until then, whoever has the file and the old master key can open the old values.
type Store interface {
	// Write runs do in one transaction, which keeps nothing when do fails. It joins the
	// transaction that ctx carries, if the store knows of one, so that a connection and
	// its key begin and end together.
	Write(ctx context.Context, do func(Tx) error) error
	// Read gives the key of a connection, and false when there is none.
	Read(ctx context.Context, connection string, p Purpose) (Sealed, bool, error)
}

// Tx is a transaction of the store.
type Tx interface {
	// Master is the name of the master key in use, "" before the first one.
	Master() (string, error)
	SetMaster(name string) error
	Read(connection string, p Purpose) (Sealed, bool, error)
	// Put replaces the key of that connection and purpose.
	Put(Sealed) error
	All() ([]Sealed, error)
	// Forget deletes every key whose connection or person has this id.
	Forget(id string) error
}

var (
	// ErrWrongMaster says that the data belongs to another master key.
	ErrWrongMaster = errors.New("this master key is not the one that the stored keys belong to")
	// ErrNone says that there is no key for exactly this place.
	ErrNone = errors.New("there is no key for this connection")
	// ErrDamaged says that a stored key was changed or belongs to another place.
	ErrDamaged = errors.New("a stored key does not open; connect again")
	// ErrInvalid says that a key or its place cannot be right.
	ErrInvalid = errors.New("this cannot be a key of a connection")
	// ErrOld says that a key of the same or a later version is there.
	ErrOld = errors.New("the connection has a later key already")
)

// maxKey is far above the keys of the known tools.
const maxKey = 4096

// Vault encrypts and opens keys. It keeps none of them.
type Vault struct {
	store        Store
	installation string
	master       MasterKey
}

// New starts with the master key that the stored keys belong to. The very first one is
// taken as it is. When the stored keys belong to one of before, New encrypts all of them
// again for master, in one transaction. Stopped at any point, either the old or the new
// master key is the right one, and New with both goes on.
func New(ctx context.Context, store Store, installation string, master MasterKey, before ...MasterKey) (*Vault, error) {
	if installation == "" || !master.valid() {
		return nil, ErrInvalid
	}
	v := &Vault{store: store, installation: installation, master: master}
	if err := store.Write(ctx, func(tx Tx) error { return v.start(tx, before) }); err != nil {
		return nil, err
	}
	return v, nil
}

func (v *Vault) start(tx Tx, before []MasterKey) error {
	name, err := tx.Master()
	if err != nil || name == v.master.name(v.installation) {
		return err
	}
	all, err := tx.All()
	if err != nil {
		return err
	}
	if name == "" && len(all) == 0 {
		return tx.SetMaster(v.master.name(v.installation))
	}
	for _, old := range before {
		if old.valid() && old.name(v.installation) == name {
			return v.change(tx, old, all)
		}
	}
	return ErrWrongMaster
}

func (v *Vault) change(tx Tx, old MasterKey, all []Sealed) error {
	for _, s := range all {
		key, err := old.open(v.installation, s)
		if err != nil {
			return err
		}
		if err := tx.Put(v.master.seal(v.installation, s.Place, key)); err != nil {
			return err
		}
	}
	return tx.SetMaster(v.master.name(v.installation))
}

// Put keeps the key of a place, instead of an earlier version of it.
func (v *Vault) Put(ctx context.Context, p Place, key []byte) error {
	// The key goes into a header, where a space or a line end would mean something.
	odd := func(r rune) bool { return r <= ' ' || r > '~' }
	if !p.valid() || len(key) == 0 || len(key) > maxKey || bytes.ContainsFunc(key, odd) {
		return ErrInvalid
	}
	return v.store.Write(ctx, func(tx Tx) error {
		// Another process can have changed the master key meanwhile.
		if name, err := tx.Master(); err != nil {
			return err
		} else if name != v.master.name(v.installation) {
			return ErrWrongMaster
		}
		if there, ok, err := tx.Read(p.Connection, p.Purpose); err != nil {
			return err
		} else if ok && there.Place.Version >= p.Version {
			return ErrOld
		}
		return tx.Put(v.master.seal(v.installation, p, key))
	})
}

// Open gives the key of exactly this place.
func (v *Vault) Open(ctx context.Context, p Place) (secret.Text, error) {
	s, ok, err := v.store.Read(ctx, p.Connection, p.Purpose)
	if err != nil {
		return secret.Text{}, err
	}
	if !ok || s.Place != p {
		return secret.Text{}, ErrNone
	}
	key, err := v.master.open(v.installation, s)
	if err != nil {
		return secret.Text{}, err
	}
	return secret.New(key), nil
}

// Forget deletes every key of a connection or of a person.
func (v *Vault) Forget(ctx context.Context, id string) error {
	return v.store.Write(ctx, func(tx Tx) error { return tx.Forget(id) })
}
