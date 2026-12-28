package cloud

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"

	cloudv1beta1 "github.com/arafathusayn/herdsman/sdk/cloud/v1beta1"
)

// Session is what a computer keeps to stay signed in. The zero value is nobody. The times
// are by this computer's clock. Whoever keeps it writes the fields one by one: printed or
// logged, it does not show the tokens.
type Session struct {
	PersonID     string
	AccessToken  string
	AccessEnds   time.Time
	RenewalToken string
	// Ends is when the person has to prove themselves again.
	Ends time.Time
}

// Format keeps the tokens out of everything that fmt writes.
func (s Session) Format(w fmt.State, _ rune) {
	_, _ = io.WriteString(w, "session of "+s.PersonID)
}

// LogValue keeps the tokens out of a log.
func (s Session) LogValue() slog.Value { return slog.StringValue("session of " + s.PersonID) }

// Credentials keeps the session, such as in the keychain of the system. A Client calls it
// from one goroutine at a time. Two Clients cannot share one: a renewal token works once.
type Credentials interface {
	// Load gives the zero Session when there is none.
	Load(context.Context) (Session, error)
	// Save takes the place of what was kept. The zero Session means to forget it.
	Save(context.Context, Session) error
}

const (
	// early is how long before its end an access token is renewed.
	early = time.Minute
	// renewalLimit ends a renewal, which does not end with the call that needed it.
	renewalLimit = 30 * time.Second
)

// keeper has the session for all calls of a Client.
type keeper struct {
	credentials Credentials
	service     cloudv1beta1.SessionService
	turn        chan struct{} // holds one value while somebody uses the rest
	unsaved     *Session      // what Save did not take yet
}

func (k *keeper) lock(ctx context.Context) error {
	select {
	case k.turn <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (k *keeper) unlock() { <-k.turn }

func (k *keeper) load(ctx context.Context) (Session, error) {
	if k.unsaved != nil {
		if err := k.save(ctx, *k.unsaved); err != nil {
			return Session{}, err
		}
	}
	return k.credentials.Load(ctx)
}

// save remembers a session that could not be kept, because the tokens before it are used
// up. The next call tries to keep it again.
func (k *keeper) save(ctx context.Context, s Session) error {
	k.unsaved = &s
	if err := k.credentials.Save(ctx, s); err != nil {
		return fmt.Errorf("the session could not be kept: %w", err)
	}
	k.unsaved = nil
	return nil
}

// access gives a token that is good for the next call. refused is one that the Cloud did
// not take, or empty.
func (k *keeper) access(ctx context.Context, refused string) (string, error) {
	if err := k.lock(ctx); err != nil {
		return "", err
	}
	defer k.unlock()
	s, err := k.load(ctx)
	if err != nil {
		return "", err
	}
	left := time.Until(s.AccessEnds)
	usable := s.AccessToken != "" && s.AccessToken != refused && left > 0
	if usable && left > early {
		return s.AccessToken, nil
	}
	if s.RenewalToken == "" || !time.Now().Before(s.Ends) {
		return "", Failure(NotSignedIn, "sign in to the Cloud first", nil)
	}
	renewed, err := k.replace(ctx, s, func(ctx context.Context) (*cloudv1beta1.Tokens, string, error) {
		res, err := k.service.Renew(ctx, &cloudv1beta1.RenewRequest{RenewalToken: s.RenewalToken})
		return res.GetTokens(), s.PersonID, err
	})
	switch {
	case err == nil:
		return renewed.AccessToken, nil
	case usable && CodeOf(err) != NotSignedIn && k.unsaved == nil:
		return s.AccessToken, nil // The trouble can pass before this one ends.
	}
	return "", err
}

// replace gets new tokens and keeps them. It goes on when the caller gives up, because
// the old renewal token can be used up already and the answer has the only new one.
func (k *keeper) replace(ctx context.Context, old Session, get func(context.Context) (tokens *cloudv1beta1.Tokens, person string, err error)) (Session, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), renewalLimit)
	defer cancel()
	asked := time.Now()
	tokens, person, err := get(ctx)
	if err != nil {
		if CodeOf(err) == NotSignedIn && old != (Session{}) {
			if err := k.save(ctx, Session{}); err != nil {
				return Session{}, err
			}
		}
		return Session{}, err
	}
	// The clock of the server can be another, so only its differences count. They begin
	// before the answer was made, so that no token ends sooner than it says here.
	local := func(ms int64) time.Time {
		return asked.Add(time.Duration(ms-tokens.GetServerTimeMs()) * time.Millisecond)
	}
	s := Session{
		PersonID:     person,
		AccessToken:  tokens.GetAccessToken(),
		AccessEnds:   local(tokens.GetAccessEndsAtMs()),
		RenewalToken: tokens.GetRenewalToken(),
		Ends:         local(tokens.GetSessionEndsAtMs()),
	}
	return s, k.save(ctx, s)
}

// signer puts the access token on every call that needs one.
type signer struct {
	keeper *keeper
	next   http.RoundTripper
}

func (t *signer) RoundTrip(req *http.Request) (*http.Response, error) {
	refused := ""
	for {
		token, err := t.keeper.access(req.Context(), refused)
		if err != nil {
			return nil, err
		}
		out := req.Clone(req.Context())
		out.Header.Set("Authorization", "Bearer "+token)
		res, err := t.next.RoundTrip(out)
		if CodeOf(err) != NotSignedIn || refused != "" {
			return res, err
		}
		refused = token
	}
}
