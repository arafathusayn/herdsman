package cloud

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	cloudv1beta1 "github.com/arafathusayn/herdsman/sdk/cloud/v1beta1"
)

// Session is what a computer keeps to stay signed in. The zero value is nobody. The times
// are by this computer's clock. Whoever keeps it writes the fields one by one: printed,
// logged or encoded as a whole, it does not show the tokens. Only in a field that is not
// exported can fmt not see that, so do not put one there and print what is around it.
type Session struct {
	// Address is the Cloud that gave the tokens, as CanonicalAddress spells it. They are
	// sent to no other.
	Address      string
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

// MarshalJSON always fails. It keeps the tokens out of a log that writes JSON, and nobody
// can store a session that way and get an empty one back.
func (s Session) MarshalJSON() ([]byte, error) {
	return nil, errors.New("a session is kept field by field")
}

// Credentials keeps the session, such as in the keychain of the system. A Client calls it
// from one goroutine at a time.
//
// One Client in one process owns the session of an address, because a renewal token works
// once: two would use up each other's, and one could bring back what the other has signed
// out. With Herdsman that is the daemon, and every other program asks the daemon. Keep the
// session of each Client.Address in a place of its own. A session of another address is
// not used, and a sign-in puts the new one in its place.
type Credentials interface {
	// Load gives the zero Session when there is none. A Client calls it until it works
	// once.
	Load(context.Context) (Session, error)
	// Save takes the place of what was kept. The zero Session means to forget it. When it
	// fails, what was kept stays.
	Save(context.Context, Session) error
}

const (
	// early is how long before its end an access token is renewed.
	early = time.Minute
	// rest is how long no early renewal is tried after one that failed.
	rest = 10 * time.Second
	// renewalLimit ends a renewal, which does not end with the call that needed it.
	renewalLimit = 30 * time.Second
	// longestSession is the most that a session can last. It is 24 hours now.
	longestSession = 31 * 24 * time.Hour
	// longestToken is the most bytes of a token.
	longestToken = 8 << 10
)

// errAnswer is an answer without what it has to have, such as one of a proxy.
var errAnswer = errors.New("the answer is not one that a Cloud gives")

// storeError keeps the words of a keychain out of the text, because they can repeat what
// was to be kept. errors.Is and errors.As still find it.
type storeError struct {
	text  string
	cause error
}

func (e *storeError) Error() string { return e.text }
func (e *storeError) Unwrap() error { return e.cause }

// keeper has the session for all calls of a Client.
type keeper struct {
	address     string
	credentials Credentials
	service     cloudv1beta1.SessionService
	// signIns counts the sign-ins. A call belongs to the one with which it began, so no
	// repeat of it goes out as somebody else.
	signIns atomic.Int64

	// failures counts the renewals that failed.
	failures atomic.Int64

	turn     chan struct{} // holds one value while somebody uses the rest
	session  *Session      // nil until it was loaded
	unsaved  bool          // Save did not take the session yet
	leaving  bool          // somebody wants to sign out, and the session could not be read
	owed     string        // a renewal token that the Cloud has to end for a sign-out
	failure  error         // of the last renewal that failed
	notAgain time.Time     // nothing that can wait is tried before this
}

// began is the key of a context for the sign-in that a call belongs to.
type began struct{}

// enter notes the sign-in of now. Each method that needs a person calls it first, before
// anything is encoded or waits.
func (k *keeper) enter(ctx context.Context) context.Context {
	return context.WithValue(ctx, began{}, k.signIns.Load())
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

func nobody() error { return Failure(NotSignedIn, "sign in to the Cloud first", nil) }

// read gives the session of this address. One of another address is nobody here, and stays
// where it is.
func (k *keeper) read(ctx context.Context) (Session, error) {
	if k.session == nil {
		s, err := k.credentials.Load(ctx)
		if err != nil {
			return Session{}, &storeError{"the session could not be read", err}
		}
		if s.Address != k.address {
			s = Session{}
		}
		k.session = &s
	}
	return *k.session, nil
}

// load gives the session for a call whose context comes from enter. What could not be kept
// or ended before is done first.
func (k *keeper) load(ctx context.Context) (Session, error) {
	if k.owes() && !time.Now().Before(k.notAgain) {
		if err := k.finish(ctx); err != nil {
			k.notAgain = time.Now().Add(rest)
			return Session{}, errors.Join(nobody(), err)
		}
	}
	if signIn, given := ctx.Value(began{}).(int64); k.leaving || !given || signIn != k.signIns.Load() {
		return Session{}, nobody()
	}
	s, err := k.read(ctx)
	if err != nil {
		return Session{}, err
	}
	if k.unsaved && s != (Session{}) {
		err = k.save(ctx, s)
	}
	if s.RenewalToken == "" {
		return Session{}, nobody()
	}
	return s, err
}

// save remembers a session that could not be kept, because the tokens before it are used
// up. The next call tries to keep it again.
func (k *keeper) save(ctx context.Context, s Session) error {
	k.session, k.unsaved = &s, true
	if err := k.credentials.Save(ctx, s); err != nil {
		return &storeError{"the session could not be kept", err}
	}
	k.unsaved = false
	return nil
}

// owes says whether a sign-out, or the end of a session, is not finished.
func (k *keeper) owes() bool {
	return k.leaving || k.owed != "" || k.unsaved && *k.session == (Session{})
}

// finish deletes the session of somebody who has signed out and tells the Cloud, the one
// also when the other fails. What failed is still owed.
func (k *keeper) finish(ctx context.Context) error {
	if k.leaving {
		s, err := k.read(ctx)
		if err != nil {
			return err
		}
		k.leaving = false
		if s != (Session{}) {
			k.session, k.unsaved, k.owed = &Session{}, true, s.RenewalToken
		}
	}
	var deleted, told error
	if k.unsaved && *k.session == (Session{}) {
		deleted = k.save(ctx, Session{})
	}
	if k.owed != "" {
		_, told = k.service.SignOut(ctx, &cloudv1beta1.SignOutRequest{RenewalToken: k.owed})
		// After a no for good, asking again is of no use.
		if code := CodeOf(told); told == nil || code != "" && !slices.Contains(nothingDone, code) {
			k.owed = ""
		}
	}
	return errors.Join(deleted, told)
}

// access gives a token that is good for the next call. refused is one that the Cloud did
// not take, or empty.
func (k *keeper) access(ctx context.Context, refused string) (string, error) {
	failures := k.failures.Load()
	if err := k.lock(ctx); err != nil {
		return "", err
	}
	defer k.unlock()
	s, err := k.load(ctx)
	if err != nil {
		return "", err
	}
	left := time.Until(s.AccessEnds)
	usable := s.AccessToken != refused && left > 0
	// A token that ends with the session cannot be had for longer.
	if usable && (left > early || !s.AccessEnds.Before(s.Ends) || time.Now().Before(k.notAgain)) {
		return s.AccessToken, nil
	}
	// A renewal that failed while this call waited has failed for it too. Each would
	// otherwise begin its own tries, one after the other.
	if !usable && failures != k.failures.Load() {
		return "", k.failure
	}
	// Whether the session has ended is for the Cloud to say, because the clock here can
	// have been set. It says so once, and then nothing is kept any more.
	renewed, err := k.rotate(ctx, func(ctx context.Context) (*cloudv1beta1.Tokens, string, error) {
		res, err := k.service.Renew(ctx, &cloudv1beta1.RenewRequest{RenewalToken: s.RenewalToken})
		return res.GetTokens(), s.PersonID, err
	})
	if err != nil {
		k.failure = err
		k.failures.Add(1)
	}
	switch {
	case err == nil:
		return renewed.AccessToken, nil
	case usable && CodeOf(err) != NotSignedIn && !k.unsaved:
		k.notAgain = time.Now().Add(rest)
		return s.AccessToken, nil // The trouble can pass before this one ends.
	}
	return "", err
}

// rotate gets new tokens for the session and keeps them. It goes on when the caller gives
// up, because the old renewal token can be used up already and the answer has the only new
// one. After an answer that is not whole, everything stays as it was.
func (k *keeper) rotate(ctx context.Context, get func(context.Context) (tokens *cloudv1beta1.Tokens, person string, err error)) (Session, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), renewalLimit)
	defer cancel()
	s, err := k.fresh(ctx, get)
	if CodeOf(err) == NotSignedIn {
		return Session{}, errors.Join(err, k.save(ctx, Session{}))
	}
	if err != nil {
		return Session{}, err
	}
	return s, k.save(ctx, s)
}

// fresh makes a session of new tokens, and keeps it nowhere.
func (k *keeper) fresh(ctx context.Context, get func(context.Context) (tokens *cloudv1beta1.Tokens, person string, err error)) (Session, error) {
	asked := time.Now()
	tokens, person, err := get(ctx)
	if err != nil {
		return Session{}, err
	}
	if person == "" || !whole(tokens) {
		return Session{}, errAnswer
	}
	// The clock of the server can be another, so only its differences count. They begin
	// before the answer was made, so that no token ends later than it says here.
	local := func(ms int64) time.Time {
		return asked.Add(time.Duration(ms-tokens.GetServerTimeMs()) * time.Millisecond)
	}
	return Session{
		Address:      k.address,
		PersonID:     person,
		AccessToken:  tokens.GetAccessToken(),
		AccessEnds:   local(tokens.GetAccessEndsAtMs()),
		RenewalToken: tokens.GetRenewalToken(),
		Ends:         local(tokens.GetSessionEndsAtMs()),
	}, nil
}

// whole says whether the tokens can be used and their times can be right.
func whole(t *cloudv1beta1.Tokens) bool {
	now, access, session := t.GetServerTimeMs(), t.GetAccessEndsAtMs(), t.GetSessionEndsAtMs()
	return isToken(t.GetAccessToken()) && isToken(t.GetRenewalToken()) &&
		0 < now && now < access && access <= session && session-now <= longestSession.Milliseconds()
}

// isToken takes what can stand in a header.
func isToken(text string) bool {
	return text != "" && len(text) <= longestToken && !strings.ContainsFunc(text, func(r rune) bool { return r <= ' ' || r > '~' })
}

// signer puts the access token on every call that needs one. The context of the request has
// to come from keeper.enter. Without that nobody is signed in.
type signer struct {
	keeper *keeper
	next   http.RoundTripper
}

func (t *signer) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Body != nil {
		defer req.Body.Close()
	}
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
