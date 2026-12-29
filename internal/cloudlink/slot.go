package cloudlink

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/arafathusayn/herdsman/sdk/cloud"
)

// patience is how long the keychain has for one step. It can ask the person something.
const patience = 30 * time.Second

// account is the person at the provider, beside the session that they have at the Cloud.
type account struct {
	provider Provider
	subject  string
	email    string
	grant    Grant
}

// Format keeps the grant out of everything that fmt writes.
func (a account) Format(w fmt.State, _ rune) { _, _ = io.WriteString(w, "an account") }

func (a account) same(b account) bool {
	return a.provider.Issuer == b.provider.Issuer && a.subject == b.subject
}

// turn lets one in at a time. Whoever waits for it can give up.
type turn chan struct{}

func (t turn) take(ctx context.Context) error {
	select {
	case t <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	if err := ctx.Err(); err != nil { // Both were ready.
		t.give()
		return err
	}
	return nil
}

func (t turn) give() { <-t }

// slot is the place of one sign-in in the keychain. The session and the provider's grant
// are one item, so there is never the session of one person with the grant of another.
//
// Everything that is written here is newer than what it takes the place of, and of the
// same sign-in. So an item that was or was not written over is good either way, and what
// could not be written is written later.
type slot struct {
	vault Vault
	name  string
	io    turn // held while the keychain is asked

	mu      sync.Mutex
	known   bool // the rest is what the keychain has, or something newer
	stored  bool // the keychain can have an item of this name
	dirty   bool // the keychain does not have the rest yet
	leaving bool // nothing but a sign-out comes any more
	retired bool // the item was deleted for good, and nothing comes after that
	full    bool // the keychain can have more than a sign-out needs
	session cloud.Session
	account account
}

func newSlot(vault Vault, address, id string) *slot {
	return &slot{vault: vault, name: "cloud/" + address + "/" + id, io: make(turn, 1)}
}

// item is how the keychain has it. That of a sign-out that is not finished has only what
// the sign-out needs, and whose it was.
type item struct {
	Version      int       `json:"version"`
	Address      string    `json:"address"`
	PersonID     string    `json:"person_id,omitempty"`
	AccessToken  string    `json:"access_token,omitempty"`
	AccessEnds   time.Time `json:"access_ends,omitzero"`
	RenewalToken string    `json:"renewal_token"`
	Ends         time.Time `json:"ends"`
	Issuer       string    `json:"issuer"`
	ClientID     string    `json:"client_id,omitempty"`
	Domain       string    `json:"domain,omitempty"`
	Subject      string    `json:"subject"`
	Email        string    `json:"email,omitempty"`
	Refresh      string    `json:"refresh,omitempty"`
	Nonce        string    `json:"nonce,omitempty"`
	ClientSecret string    `json:"client_secret,omitempty"`
}

const itemVersion = 1

// peek gives what is known without the keychain.
func (s *slot) peek() (session cloud.Session, who account, known bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.session, s.account, s.known
}

// read gives what is kept, and the zero Session for nobody.
func (s *slot) read(ctx context.Context) (cloud.Session, account, error) {
	if session, who, known := s.peek(); known {
		return session, who, nil
	}
	ctx, cancel := context.WithTimeout(ctx, patience)
	defer cancel()
	if err := s.io.take(ctx); err != nil {
		return cloud.Session{}, account{}, &keychainError{err}
	}
	defer s.io.give()
	if session, who, known := s.peek(); known {
		return session, who, nil
	}
	raw, err := s.vault.Load(ctx, s.name)
	if err != nil {
		return cloud.Session{}, account{}, &keychainError{err}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.known, s.stored, s.full = true, raw != nil, raw != nil
	var it item
	// What cannot be read is of no use to anybody, and goes with the sign-in.
	if raw != nil && json.Unmarshal(raw, &it) == nil && it.Version == itemVersion {
		s.session = cloud.Session{Address: it.Address, PersonID: it.PersonID, AccessToken: it.AccessToken, AccessEnds: it.AccessEnds, RenewalToken: it.RenewalToken, Ends: it.Ends}
		s.account = account{provider: Provider{Issuer: it.Issuer, ClientID: it.ClientID, Domain: it.Domain}, subject: it.Subject, email: it.Email,
			grant: Grant{Renewal: it.Refresh, Nonce: it.Nonce, ClientSecret: it.ClientSecret}}
		s.full = !s.isBare()
	}
	return s.session, s.account, nil
}

// Load implements cloud.Credentials.
func (s *slot) Load(ctx context.Context) (cloud.Session, error) {
	session, who, err := s.read(ctx)
	if reduced(session, who) && !s.left() {
		return cloud.Session{}, err // Only a sign-out may use it.
	}
	return session, err
}

// reduced says that this is what a sign-out left.
func reduced(session cloud.Session, who account) bool {
	return session != (cloud.Session{}) && bare(session, who)
}

func bare(session cloud.Session, who account) bool {
	return session.AccessToken == "" && who.grant == (Grant{})
}

// left says whether a sign-out has begun. That never changes back.
func (s *slot) left() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.leaving
}

// Save implements cloud.Credentials. The tokens of before are used up, so the new ones
// count also when they cannot be kept.
func (s *slot) Save(ctx context.Context, session cloud.Session) error {
	nobody := session == (cloud.Session{})
	if nobody && s.left() {
		return nil // It goes when the Cloud was told, and not before.
	}
	// A sign-out can have come while this waited for its turn, so it is asked for here.
	return s.change(ctx, func() bool {
		if s.retired || nobody && s.leaving {
			return false // A renewal can take longer than the end of the sign-in.
		}
		if s.session = session; s.leaving {
			s.reduce() // A renewal that was under way.
		}
		if nobody {
			s.account = account{}
		}
		return true
	})
}

// regrant keeps what a new proof brought for the same person.
func (s *slot) regrant(ctx context.Context, proof Proof) error {
	return s.change(ctx, func() bool {
		if s.session == (cloud.Session{}) || s.leaving || s.account.grant == proof.Grant && s.account.email == proof.Email {
			return false
		}
		s.account.grant, s.account.email = proof.Grant, proof.Email
		return true
	})
}

// enroll says whose sign-in this will be. Nothing is there yet, and the keychain need not say
// so.
func (s *slot) enroll(who account) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.known, s.account = true, who
}

// leave says that from now on the item is for a sign-out only.
func (s *slot) leave() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.leaving = true
}

// strip leaves only what a sign-out needs, also in an item that was not read yet.
func (s *slot) strip(ctx context.Context) error {
	s.leave()
	if _, _, err := s.read(ctx); err != nil {
		return err
	}
	return s.bare(ctx)
}

// bare takes everything out of the item that a sign-out does not need.
func (s *slot) bare(ctx context.Context) error {
	return s.change(ctx, func() bool {
		if s.session == (cloud.Session{}) || s.isBare() {
			return false
		}
		s.reduce()
		return true
	})
}

func (s *slot) reduce() {
	s.session = cloud.Session{Address: s.session.Address, RenewalToken: s.session.RenewalToken, Ends: s.session.Ends}
	s.account = account{provider: Provider{Issuer: s.account.provider.Issuer}, subject: s.account.subject}
}

func (s *slot) isBare() bool { return bare(s.session, s.account) }

// whole says whether the keychain can still have a sign-in that a sign-out was to take out.
func (s *slot) whole() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.known || s.full
}

// forget deletes the item for good.
func (s *slot) forget(ctx context.Context) error {
	return s.change(ctx, func() bool {
		s.session, s.account, s.retired = cloud.Session{}, account{}, true
		return true
	})
}

// flush writes what could not be written before.
func (s *slot) flush(ctx context.Context) error {
	return s.change(ctx, func() bool { return false })
}

// change changes what is known, and then the keychain. What fails there is still to do. It
// is only used after a read or for a new sign-in.
func (s *slot) change(ctx context.Context, change func() bool) error {
	ctx, cancel := context.WithTimeout(ctx, patience)
	defer cancel()
	if err := s.io.take(ctx); err != nil {
		return &keychainError{err}
	}
	defer s.io.give()
	s.mu.Lock()
	if change() {
		s.known, s.dirty = true, true
	}
	session, who, dirty, stored := s.session, s.account, s.dirty, s.stored
	remains := session != (cloud.Session{})
	full := remains && !s.isBare()
	s.stored = stored || dirty && remains
	s.full = s.full || dirty && full
	s.mu.Unlock()
	if !dirty {
		return nil
	}
	var err error
	switch {
	case remains:
		err = s.write(ctx, session, who)
	case stored:
		err = s.vault.Delete(ctx, s.name)
	}
	if err != nil {
		return &keychainError{err}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dirty, s.stored, s.full = false, remains, full
	return nil
}

func (s *slot) write(ctx context.Context, session cloud.Session, who account) error {
	raw, err := json.Marshal(item{Version: itemVersion, Address: session.Address, PersonID: session.PersonID, AccessToken: session.AccessToken, AccessEnds: session.AccessEnds,
		RenewalToken: session.RenewalToken, Ends: session.Ends, Issuer: who.provider.Issuer, ClientID: who.provider.ClientID, Domain: who.provider.Domain,
		Subject: who.subject, Email: who.email, Refresh: who.grant.Renewal, Nonce: who.grant.Nonce, ClientSecret: who.grant.ClientSecret})
	if err != nil {
		return err
	}
	return s.vault.Save(ctx, s.name, raw)
}
