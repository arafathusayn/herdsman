package people

import (
	"context"
	"crypto/subtle"
	"errors"
	"strings"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/origin"
)

// browserLife is the longest life of a session in a browser. Nothing makes it longer.
const browserLife = 8 * time.Hour

// Site is the provider for sign-ins in a browser. It has a client of its own there, and it
// verifies the tokens for that client alone.
type Site interface {
	Verifier
	// Address is where the browser goes to sign in.
	Address(Question) string
	// Redeem takes what the browser came back with for a token. It refuses the word of
	// another provider before it sends the code anywhere.
	Redeem(ctx context.Context, back Back, verifier string) (token string, err error)
}

// Question is what one attempt sends to the provider. The provider may see only the
// SHA-256 of the Verifier before the code comes back.
type Question struct{ State, Nonce, Verifier string }

// Back is what the browser brings back from the provider.
type Back struct {
	State, Issuer, Code string
	// Trouble says that the provider could not do it now. There is no code then.
	Trouble bool
}

// Begun is a sign-in that a browser has begun. The browser alone keeps the Secret, and goes
// to the Address.
type Begun struct{ Secret, Address string }

// BrowserSession is what a browser gets. The Secret is nowhere else.
type BrowserSession struct {
	Secret string
	// Given is the time here when it was made.
	Given, Ends time.Time
}

// These keep secrets out of a log.

func (Back) String() string                         { return "back" }
func (Back) GoString() string                       { return "back" }
func (Back) MarshalText() ([]byte, error)           { return []byte("back"), nil }
func (Begun) String() string                        { return "begun" }
func (Begun) GoString() string                      { return "begun" }
func (Begun) MarshalText() ([]byte, error)          { return []byte("begun"), nil }
func (BrowserSession) String() string               { return "session" }
func (BrowserSession) GoString() string             { return "session" }
func (BrowserSession) MarshalText() ([]byte, error) { return []byte("session"), nil }

var (
	// ErrBrowserAddress says where a browser can sign in.
	ErrBrowserAddress = errors.New("people can sign in with a browser only at an https:// address, or at http://127.0.0.1 for a try on one computer")

	errNoBrowser = errors.New("people: there is no sign-in with a browser here")
)

// forBrowser says whether the cookie of a browser is safe at an address.
func forBrowser(a origin.Address) bool {
	host, plain := strings.CutPrefix(a.String(), "http://")
	return !plain || host == "127.0.0.1" || strings.HasPrefix(host, "127.0.0.1:")
}

// question derives everything about an attempt from its secret. So only the browser that
// began can finish, and nothing is stored before the provider has vouched for somebody.
func (s *Service) question(secret string) Question {
	return Question{State: s.attempts.derive("state", secret), Nonce: s.o.Address.Nonce(secret), Verifier: s.attempts.derive("verifier", secret)}
}

// BeginBrowser begins a sign-in in a browser.
func (s *Service) BeginBrowser() (Begun, error) {
	if s.o.Browser == nil {
		return Begun{}, errNoBrowser
	}
	now, err := s.clock.now()
	if err != nil {
		return Begun{}, err
	}
	secret := s.attempts.make(now)
	return Begun{Secret: secret, Address: s.o.Browser.Address(s.question(secret))}, nil
}

// FinishBrowser makes a session of what a browser came back with, if it is the browser that
// has the secret of the attempt. It uses the attempt up in the same transaction.
func (s *Service) FinishBrowser(ctx context.Context, secret string, back Back) (BrowserSession, error) {
	if s.o.Browser == nil {
		return BrowserSession{}, errNoBrowser
	}
	out, err := s.finishBrowser(ctx, secret, back)
	return out, ofProof(err)
}

func (s *Service) finishBrowser(ctx context.Context, secret string, back Back) (BrowserSession, error) {
	made, err := s.opened(s.attempts, secret)
	if err != nil {
		return BrowserSession{}, err
	}
	asked := s.question(secret)
	if subtle.ConstantTimeCompare([]byte(back.State), []byte(asked.State)) != 1 {
		return BrowserSession{}, refuse(BadState)
	}
	if back.Trouble {
		return BrowserSession{}, ErrUnavailable
	}
	token, err := s.o.Browser.Redeem(ctx, back, asked.Verifier)
	if err != nil {
		return BrowserSession{}, err
	}
	e, err := s.prove(ctx, s.o.Browser, secret, made, token)
	if err != nil {
		return BrowserSession{}, err
	}
	var out BrowserSession
	// A browser has no id of its own, so each session gets a new one.
	err = s.enter(ctx, e, newID("browser"), func(tx Tx, f Family, now time.Time) (err error) {
		out, err = giveBrowser(tx, f, now)
		return err
	})
	if err != nil {
		return BrowserSession{}, err
	}
	return out, nil
}

// giveBrowser saves the family and makes its one session. The end of the session is the mark
// of the family, so all that looks at the mark looks at it.
func giveBrowser(tx Tx, f Family, now time.Time) (BrowserSession, error) {
	if end := now.Add(browserLife); end.Before(f.Mark) {
		f.Mark = end
	}
	if err := save(tx, f, now); err != nil {
		return BrowserSession{}, err
	}
	out := BrowserSession{Secret: newSecret(browserPrefix), Given: now, Ends: f.Mark}
	return out, tx.SaveCredential(Credential{Digest: digest(out.Secret), Family: f.ID, Kind: Browser, Expires: f.Mark})
}

// AuthenticateBrowser says who a session in a browser belongs to.
func (s *Service) AuthenticateBrowser(ctx context.Context, secret string) (Subject, error) {
	return s.authenticate(ctx, secret, Browser, "")
}
