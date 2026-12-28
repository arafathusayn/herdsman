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

// joining is the key of a context for the account of a sign-in, so that its session is
// kept with it. A renewal that runs beside it goes on with the account of before.
type joining struct{}

// slot is the place of one Cloud in the keychain. The session and the provider's grant
// are one item, so there is never the session of one person with the grant of another.
type slot struct {
	vault Vault
	name  string

	mu      sync.Mutex
	known   bool // session and account are what the keychain has, or something newer
	session cloud.Session
	account account
}

// item is how the keychain has it.
type item struct {
	Version      int       `json:"version"`
	Address      string    `json:"address"`
	PersonID     string    `json:"person_id"`
	AccessToken  string    `json:"access_token"`
	AccessEnds   time.Time `json:"access_ends"`
	RenewalToken string    `json:"renewal_token"`
	Ends         time.Time `json:"ends"`
	Issuer       string    `json:"issuer"`
	ClientID     string    `json:"client_id"`
	Domain       string    `json:"domain"`
	Subject      string    `json:"subject"`
	Email        string    `json:"email"`
	Refresh      string    `json:"refresh"`
	Nonce        string    `json:"nonce"`
	ClientSecret string    `json:"client_secret,omitempty"`
}

const itemVersion = 1

// read gives what is kept, and the zero Session for nobody.
func (s *slot) read(ctx context.Context) (cloud.Session, account, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.known {
		return s.session, s.account, nil
	}
	ctx, cancel := context.WithTimeout(ctx, patience)
	defer cancel()
	raw, err := s.vault.Load(ctx, s.name)
	if err != nil {
		return cloud.Session{}, account{}, err
	}
	var it item
	// What cannot be read is of no use to anybody, and a sign-in puts another in its place.
	if raw != nil && json.Unmarshal(raw, &it) == nil && it.Version == itemVersion {
		s.session = cloud.Session{Address: it.Address, PersonID: it.PersonID, AccessToken: it.AccessToken, AccessEnds: it.AccessEnds, RenewalToken: it.RenewalToken, Ends: it.Ends}
		s.account = account{provider: Provider{Issuer: it.Issuer, ClientID: it.ClientID, Domain: it.Domain}, subject: it.Subject, email: it.Email,
			grant: Grant{Renewal: it.Refresh, Nonce: it.Nonce, ClientSecret: it.ClientSecret}}
	}
	s.known = true
	return s.session, s.account, nil
}

// peek gives what is known without the keychain.
func (s *slot) peek() (session cloud.Session, who account, known bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.session, s.account, s.known
}

// Load implements cloud.Credentials.
func (s *slot) Load(ctx context.Context) (cloud.Session, error) {
	session, _, err := s.read(ctx)
	return session, err
}

// Save implements cloud.Credentials.
func (s *slot) Save(ctx context.Context, session cloud.Session) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, patience)
	defer cancel()
	if session == (cloud.Session{}) {
		if err := s.vault.Delete(ctx, s.name); err != nil {
			return err
		}
		s.session, s.account, s.known = cloud.Session{}, account{}, true
		return nil
	}
	who, joins := ctx.Value(joining{}).(account)
	if !joins {
		// The tokens of before are used up, so these count also when they cannot be kept.
		s.session = session
		return s.write(ctx, session, s.account)
	}
	if err := s.write(ctx, session, who); err != nil {
		return err
	}
	s.session, s.account, s.known = session, who, true
	return nil
}

// regrant keeps a new grant of the same person.
func (s *slot) regrant(ctx context.Context, grant Grant) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.session == (cloud.Session{}) {
		return nil
	}
	s.account.grant = grant // The next Save has it, if this one fails.
	ctx, cancel := context.WithTimeout(ctx, patience)
	defer cancel()
	return s.write(ctx, s.session, s.account)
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
