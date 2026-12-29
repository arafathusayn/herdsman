package people

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"strings"
	"time"
)

const (
	// codeLife is how long a code waits for its tool.
	codeLife = time.Minute
	// mostCodes is how many codes of one person can wait at a time.
	mostCodes = 5
)

// Tool is an AI tool as its requests name it. The Client was registered, and the Redirect is
// one that was registered for it; whoever takes the requests checks that. Resource is what
// the tokens are to be good for.
type Tool struct{ Client, Redirect, Resource string }

// Grant is that a person lets a tool read for them. The ID is that of the sign-in that comes
// out of it.
type Grant struct {
	ID, Person, Client string
	// Last is when the tool last got something, and Ends when its sign-in ends at the latest.
	// Code is until when the tool can come with its code, and the zero time once it has. All of
	// them are the zero time while the person is asked.
	Last, Ends, Code time.Time
}

// Code is what the browser takes to the tool. The Secret is nowhere else.
type Code struct {
	Secret string
	Ends   time.Time
}

func (Code) String() string               { return "code" }
func (Code) GoString() string             { return "code" }
func (Code) MarshalText() ([]byte, error) { return []byte("code"), nil }

var errNoTool = errors.New("people: a tool has a client, a redirect address, a resource and a challenge of the kind S256")

// IsChallenge checks the form of a challenge of PKCE of the kind S256.
func IsChallenge(text string) bool {
	// The decoder skips line ends, so the length of the text counts too.
	raw, err := base64.RawURLEncoding.Strict().DecodeString(text)
	return err == nil && len(raw) == sha256.Size && len(text) == base64.RawURLEncoding.EncodedLen(sha256.Size)
}

// Grant gives a code for a tool to somebody who said yes in a browser. The challenge is that
// of PKCE, S256. Agreed is called in the transaction, with its context, before anything is
// kept. It decides whether the person may, and writes down that they did.
//
// The tool gets a sign-in of its own. It ends when the word of the provider is a day old
// that the browser's session came from, and not with that session.
func (s *Service) Grant(ctx context.Context, who Subject, t Tool, challenge string, agreed func(context.Context, Grant) error) (Code, error) {
	if !IsChallenge(challenge) || t.Client == "" || t.Redirect == "" || t.Resource == "" {
		return Code{}, errNoTool
	}
	if agreed == nil {
		return Code{}, errors.New("people: nobody says that this grant is allowed")
	}
	if who.kind != Browser {
		return Code{}, refuse(WrongKind)
	}
	var out Code
	err := s.o.Store.Write(ctx, func(ctx context.Context, tx Tx) error {
		if err := s.Confirm(tx, who); err != nil {
			return err
		}
		now, err := s.inTime(who)
		if err != nil {
			return err
		}
		from, _, err := s.standing(tx, who.family, now)
		if err != nil {
			return err
		}
		f := Family{ID: newID("family"), Person: who.person, Computer: newID("tool"), Client: t.Client, Resource: t.Resource, Nonce: t.nonce(challenge) + "." + hashOf(t.Redirect), Issued: from.Issued, Epoch: from.Epoch}
		// A provider whose clock is ahead gives nobody more time, here as in vouch.
		if f.Issued.After(from.Saved) {
			f.Issued = from.Saved
		}
		// Until the code is used, there is no more than the code.
		if f.Mark = now.Add(codeLife); f.Mark.After(f.dayOver()) {
			f.Mark = f.dayOver()
		}
		if waiting, err := tx.WaitingCodes(f.Person, now); err != nil {
			return err
		} else if waiting >= mostCodes {
			return ErrTooManyCodes
		}
		if err := agreed(ctx, Grant{ID: f.ID, Person: f.Person, Client: f.Client}); err != nil {
			return err
		}
		if err := save(tx, f, now); err != nil {
			return err
		}
		out = Code{Secret: newSecret(mcpCodePrefix), Ends: f.Mark}
		return tx.SaveCredential(Credential{Digest: digest(out.Secret), Family: f.ID, Kind: MCPCode, Expires: f.Mark})
	})
	if err != nil {
		return Code{}, err
	}
	return out, nil
}

// Redeem takes a code for the tokens of the tool, if everything about the tool is as it was
// when the person said yes, and the verifier is that of the challenge. The address can be
// missing, because OAuth 2.1 leaves it out here, but it cannot be another one. Any other request
// changes nothing, so a guess signs nobody out. A code that was used ends the sign-in when it
// comes again, whoever sends it.
func (s *Service) Redeem(ctx context.Context, code string, t Tool, verifier string) (Tokens, error) {
	sum := sha256.Sum256([]byte(verifier))
	nonce := t.nonce(base64.RawURLEncoding.EncodeToString(sum[:]))
	return s.rotate(ctx, code, MCPCode, func(_ Tx, h *held, _ time.Time) error {
		asked, address, _ := strings.Cut(h.family.Nonce, ".")
		right := subtle.ConstantTimeCompare([]byte(nonce), []byte(asked))
		if t.Redirect != "" {
			right &= subtle.ConstantTimeCompare([]byte(hashOf(t.Redirect)), []byte(address))
		}
		if right != 1 || !isVerifier(verifier) {
			return refuse(OtherTool)
		}
		h.family.Mark = h.family.dayOver()
		h.credential.Expires = h.family.Mark // It is known until then, so that a second use is noticed.
		return nil
	})
}

// RenewMCP takes a tool's renewal token for a new pair. The mark stays. One that was used
// before ends the sign-in, whoever sends it. Another client or resource changes nothing.
func (s *Service) RenewMCP(ctx context.Context, renewal, client, resource string) (Tokens, error) {
	return s.rotate(ctx, renewal, MCPRenewal, func(_ Tx, h *held, _ time.Time) error {
		if h.family.Client != client || h.family.Resource != resource {
			return refuse(OtherTool)
		}
		return nil
	})
}

// AuthenticateMCP says for whom a tool with this access token reads at this resource.
func (s *Service) AuthenticateMCP(ctx context.Context, access, resource string) (Subject, error) {
	return s.authenticate(ctx, access, MCPAccess, resource)
}

// GrantOf gives the grant behind the sign-in of a tool, and false for one that does not count
// now.
func (s *Service) GrantOf(v View, family string) (Grant, bool, error) {
	now, err := s.clock.now()
	if err != nil {
		return Grant{}, false, err
	}
	f, _, err := s.standing(v, family, now)
	if ReasonOf(err) != "" {
		return Grant{}, false, nil
	}
	if err != nil || f.Resource == "" {
		return Grant{}, false, err
	}
	g := Grant{ID: f.ID, Person: f.Person, Client: f.Client, Last: f.Saved, Ends: f.dayOver()}
	if f.Mark.Before(g.Ends) { // Only a code ends earlier than the day.
		g.Code = f.Mark
	}
	return g, true, nil
}

// EndGrant ends the sign-in of one tool, with its code, its tokens and its open answers.
// Allowed is called in the transaction, with its context. It decides whether that may be, and
// writes it down. For an id that is no grant it gets one without a person. Like every end, it
// works in a full store and whatever the clock does.
func (s *Service) EndGrant(ctx context.Context, id string, allowed func(context.Context, Grant) error) error {
	if allowed == nil {
		return errors.New("people: nobody says that this end is allowed")
	}
	err := s.o.Store.Restrict(ctx, func(ctx context.Context, tx Tx) error {
		g := Grant{ID: id}
		if f, ok, err := tx.Family(id); err != nil {
			return err
		} else if ok && f.Resource != "" {
			g.Person, g.Client = f.Person, f.Client
		}
		if err := allowed(ctx, g); err != nil {
			return err
		}
		if g.Person == "" {
			return errors.New("people: the end of a grant that is not there was allowed")
		}
		return tx.EndFamily(id)
	})
	if err == nil {
		s.cutFamily(id)
	}
	return err
}

// dayOver is when the word of the provider is too old.
func (f Family) dayOver() time.Time { return f.Issued.Add(markAfter) }

// nonce is one text for the tool, without its address, and the challenge.
func (t Tool) nonce(challenge string) string { return hashOf(t.Client, t.Resource, challenge) }

// hashOf is one text for all the parts. No other parts give the same.
func hashOf(parts ...string) string {
	h := sha256.New()
	for _, part := range parts {
		h.Write(binary.BigEndian.AppendUint64(nil, uint64(len(part))))
		h.Write([]byte(part))
	}
	return base64.RawURLEncoding.EncodeToString(h.Sum(nil))
}

// isVerifier checks the form that RFC 7636 gives a verifier.
func isVerifier(v string) bool {
	return len(v) >= 43 && len(v) <= 128 && !strings.ContainsFunc(v, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && !strings.ContainsRune("-._~", r)
	})
}
