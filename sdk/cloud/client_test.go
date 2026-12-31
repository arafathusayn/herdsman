package cloud

import (
	"bytes"
	"cmp"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	cloudv1beta1 "github.com/arafathusayn/herdsman/sdk/cloud/v1beta1"
	corev1 "github.com/arafathusayn/herdsman/sdk/core/v1"
	"github.com/arafathusayn/herdsman/sdk/rpc"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
)

const address = "https://cloud.example"

// skew is how far the clock of the fake Cloud is ahead of this computer's.
const skew = 7 * time.Hour

// server is a Cloud in this process, reached without a network. It has one person, and
// its renewal tokens work once. A method that a test does not need is not there.
type server struct {
	cloudv1beta1.DiscoveryService
	cloudv1beta1.SessionService
	cloudv1beta1.ProjectService
	cloudv1beta1.UsageService
	calledBy   []string // the access token of each call that has one
	calls      []string
	advertised string
	named      string   // the client whose secret the last sign-in asked for
	sizes      [][2]int // the records and the bytes of each request with records
	ended      []string // the renewal token of each sign-out
	mu         sync.Mutex
	made       int
	access     string
	accessEnds time.Time
	renewal    string
	mark       time.Time
	operations map[string]int
	// instead has answers in the place of the usual ones, and then nothing is done.
	instead map[string]proto.Message
	// before can fail a request before it arrives, and after when its work is done.
	before, after func(call string) error
}

var (
	errDial = &net.OpError{Op: "dial", Err: errors.New("refused")}
	errRead = &net.OpError{Op: "read", Err: errors.New("reset")}
)

func (s *server) RoundTrip(req *http.Request) (*http.Response, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	call := req.URL.Path[strings.LastIndexByte(req.URL.Path, '/')+1:]
	s.calls = append(s.calls, call)
	if s.before != nil {
		if err := s.before(call); err != nil {
			var failure *rpc.Error
			if !errors.As(err, &failure) {
				return nil, err
			}
			w := httptest.NewRecorder()
			rpc.WriteError(w, failure)
			return w.Result(), nil
		}
	}
	w := httptest.NewRecorder()
	token := req.Header.Get("Authorization")
	if token != "" {
		s.calledBy = append(s.calledBy, token)
	}
	if answer, given := s.instead[call]; given {
		data, _ := proto.Marshal(answer)
		_, _ = w.Write(data)
		return w.Result(), nil
	}
	switch open := slices.Contains([]string{"Describe", "BeginSignIn", "Exchange", "Renew", "Extend", "SignOut"}, call); {
	case open && token != "":
		rpc.WriteError(w, errors.New("this call got an access token"))
	case !open && (token != "Bearer "+s.access || !time.Now().Before(s.accessEnds)):
		rpc.WriteError(w, Failure(NotSignedIn, "", nil))
	case call == "Describe":
		cloudv1beta1.NewDiscoveryServiceHandler(s).ServeHTTP(w, req)
	case strings.Contains(req.URL.Path, "Session"):
		cloudv1beta1.NewSessionServiceHandler(s).ServeHTTP(w, req)
	case strings.Contains(req.URL.Path, "Usage"):
		cloudv1beta1.NewUsageServiceHandler(s).ServeHTTP(w, req)
	default:
		cloudv1beta1.NewProjectServiceHandler(s).ServeHTTP(w, req)
	}
	if s.after != nil {
		if err := s.after(call); err != nil {
			return nil, err
		}
	}
	if err := req.Context().Err(); err != nil {
		return nil, err // Whoever gave up gets no answer.
	}
	return w.Result(), nil
}

func (s *server) tokens() *cloudv1beta1.Tokens {
	s.made++
	s.access, s.renewal = fmt.Sprint("access", s.made), fmt.Sprint("renewal", s.made)
	s.accessEnds = time.Now().Add(5 * time.Minute)
	if s.mark.Before(s.accessEnds) {
		s.accessEnds = s.mark
	}
	ms := func(at time.Time) int64 { return at.Add(skew).UnixMilli() }
	return &cloudv1beta1.Tokens{AccessToken: s.access, AccessEndsAtMs: ms(s.accessEnds), RenewalToken: s.renewal, SessionEndsAtMs: ms(s.mark), ServerTimeMs: ms(time.Now())}
}

func (s *server) Describe(context.Context, *cloudv1beta1.DescribeRequest) (*cloudv1beta1.DescribeResponse, error) {
	return &cloudv1beta1.DescribeResponse{Address: s.advertised, SignIn: &cloudv1beta1.SignInSettings{Issuer: "issuer", ClientId: "client"}}, nil
}

func (s *server) BeginSignIn(_ context.Context, req *cloudv1beta1.BeginSignInRequest) (*cloudv1beta1.BeginSignInResponse, error) {
	res := &cloudv1beta1.BeginSignInResponse{Challenge: "challenge"}
	if s.named = req.GetDesktopClientId(); s.named == "client" {
		res.ClientSecret = "hush"
	}
	return res, nil
}

func (s *server) Exchange(_ context.Context, req *cloudv1beta1.ExchangeRequest) (*cloudv1beta1.ExchangeResponse, error) {
	if req.GetChallenge() != "challenge" || req.GetIdToken() != "proof" || req.GetComputerId() != "computer" {
		return nil, Failure(ProofRefused, "", nil)
	}
	s.mark = time.Now().Add(24 * time.Hour)
	return &cloudv1beta1.ExchangeResponse{Tokens: s.tokens(), Person: &cloudv1beta1.Person{Id: "ann"}}, nil
}

// use takes the renewal token. A second use ends the session.
func (s *server) use(token string) error {
	if token != s.renewal || !time.Now().Before(s.mark) {
		s.access, s.renewal = "", "none"
		return Failure(NotSignedIn, "", nil)
	}
	return nil
}

func (s *server) Renew(_ context.Context, req *cloudv1beta1.RenewRequest) (*cloudv1beta1.RenewResponse, error) {
	if err := s.use(req.GetRenewalToken()); err != nil {
		return nil, err
	}
	return &cloudv1beta1.RenewResponse{Tokens: s.tokens()}, nil
}

func (s *server) Extend(_ context.Context, req *cloudv1beta1.ExtendRequest) (*cloudv1beta1.ExtendResponse, error) {
	if req.GetIdToken() != "proof" {
		return nil, Failure(ProofRefused, "", nil)
	}
	if err := s.use(req.GetRenewalToken()); err != nil {
		return nil, err
	}
	s.mark = time.Now().Add(24 * time.Hour)
	return &cloudv1beta1.ExtendResponse{Tokens: s.tokens()}, nil
}

func (s *server) SignOut(_ context.Context, req *cloudv1beta1.SignOutRequest) (*cloudv1beta1.SignOutResponse, error) {
	s.ended = append(s.ended, req.GetRenewalToken())
	if req.GetRenewalToken() == s.renewal {
		s.access, s.renewal = "", "none"
	}
	return &cloudv1beta1.SignOutResponse{}, nil
}

func (s *server) WhoAmI(context.Context, *cloudv1beta1.WhoAmIRequest) (*cloudv1beta1.WhoAmIResponse, error) {
	return &cloudv1beta1.WhoAmIResponse{Person: &cloudv1beta1.Person{Id: "ann"}, ServerTimeMs: time.Now().Add(skew).UnixMilli(), SessionEndsAtMs: s.mark.Add(skew).UnixMilli()}, nil
}

func (s *server) CreateProject(_ context.Context, req *cloudv1beta1.CreateProjectRequest) (*cloudv1beta1.CreateProjectResponse, error) {
	if s.operations == nil {
		s.operations = map[string]int{}
	}
	s.operations[req.GetOperationId()]++
	return &cloudv1beta1.CreateProjectResponse{Project: &cloudv1beta1.Project{Id: "p1", Name: cmp.Or(req.GetName(), "n")}, Change: &cloudv1beta1.Change{}}, nil
}

// chain is a keychain.
type chain struct {
	kept             Session
	fail, unreadable error
}

func (c *chain) Load(context.Context) (Session, error) { return c.kept, c.unreadable }

func (c *chain) Save(_ context.Context, s Session) error {
	if c.fail == nil {
		c.kept = s
	}
	return c.fail
}

// tripper answers in the place of a Cloud.
type tripper func(*http.Request) (*http.Response, error)

func (f tripper) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

type world struct {
	*testing.T
	*server
	*chain
	client *Client
}

func (w *world) who(want Code) {
	w.Helper()
	if _, err := w.client.WhoAmI(w.Context()); CodeOf(err) != want || (err == nil) != (want == "") {
		w.Fatalf("who am I: %v, want %q", err, want)
	}
}

// restart gives the client that a program has when it starts again.
func (w *world) restart(address string, base http.RoundTripper) *Client {
	w.Helper()
	client, err := New(Options{Address: address, Credentials: w.chain, Base: base})
	if err != nil {
		w.Fatal(err)
	}
	return client
}

func (w *world) count(call string) (n int) {
	for _, c := range w.calls {
		if c == call {
			n++
		}
	}
	return n
}

// in runs a test with a clock of its own and a person who is signed in.
func in(t *testing.T, test func(*world)) {
	synctest.Test(t, func(t *testing.T) {
		w := &world{T: t, server: &server{advertised: address}, chain: &chain{}}
		w.client = w.restart(address, w.server)
		w.who(NotSignedIn)
		settings, challenge, err := w.client.BeginSignIn(t.Context())
		if err != nil || settings.GetIssuer() != "issuer" {
			t.Fatal(settings, err)
		}
		if person, err := w.client.SignIn(t.Context(), challenge, "proof", "computer"); err != nil || person.GetId() != "ann" {
			t.Fatal(person, err)
		}
		if w.kept.Address != address || w.kept.PersonID != "ann" || !w.kept.Ends.Equal(time.Now().Add(24*time.Hour)) || !w.kept.AccessEnds.Equal(time.Now().Add(5*time.Minute)) {
			t.Fatalf("kept is %#v, which ends in %v", w.kept, time.Until(w.kept.Ends))
		}
		w.calls, w.calledBy = nil, nil
		test(w)
	})
}

// Only a program that says so gets the secret of the client.
func TestTheClientsSecretIsAskedForOnPurpose(t *testing.T) {
	in(t, func(w *world) {
		if _, challenge, err := w.client.BeginSignIn(w.Context()); err != nil || challenge != "challenge" || w.named != "" {
			w.Errorf("%q, %v, asked for the secret of %q", challenge, err, w.named)
		}
		settings, begun, err := w.client.BeginSignInWithSecret(w.Context())
		if err != nil || settings.GetClientId() != "client" || begun.GetChallenge() != "challenge" || begun.GetClientSecret() != "hush" {
			w.Errorf("%v, %v, %v", settings, begun, err)
		}
		if text := fmt.Sprintf("%v %+v", begun, begun); strings.Contains(text, "hush") {
			w.Error("the secret is printed")
		}
		w.advertised = "https://moved.example"
		if _, begun, err := w.client.BeginSignInWithSecret(w.Context()); !errors.Is(err, ErrOtherAddress) || begun != nil {
			w.Error(begun, err)
		}
	})
}

// herdsman 1.0.0-rc.3 does not know the question for the secret, and answers with the
// challenge alone.
func TestAServerThatIsOlderThanTheClientsSecret(t *testing.T) {
	describe := cloudv1beta1.NewDiscoveryServiceHandler(&server{advertised: address})
	client, err := New(Options{Address: address, Credentials: &chain{}, Base: tripper(func(req *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		if strings.HasSuffix(req.URL.Path, "/Describe") {
			describe.ServeHTTP(w, req)
		} else {
			w.Header().Set("Content-Type", "application/proto")
			_, _ = w.WriteString("\x0a\x09challenge")
		}
		return w.Result(), nil
	})})
	if err != nil {
		t.Fatal(err)
	}
	if _, begun, err := client.BeginSignInWithSecret(t.Context()); err != nil || begun.GetChallenge() != "challenge" || begun.GetClientSecret() != "" {
		t.Errorf("%v, %v", begun, err)
	}
}

func TestADayOfCalls(t *testing.T) {
	in(t, func(w *world) {
		began, asked := time.Now(), 0
		for ; time.Since(began) < 23*time.Hour+50*time.Minute; asked++ {
			w.who("")
			time.Sleep(50 * time.Second)
		}
		if refused := w.count("WhoAmI") - asked; refused != 0 {
			w.Errorf("%d calls more than were asked for, so a token was renewed too late", refused)
		}
		if n := w.count("Renew"); n < 280 || n > 360 {
			w.Errorf("%d renewals", n)
		}
		time.Sleep(9 * time.Minute)
		w.calls = nil
		for range 10 { // Now every new token ends with the session.
			time.Sleep(5 * time.Second)
			w.who("")
		}
		if n := w.count("Renew"); n > 1 {
			w.Errorf("%d renewals in the last minute", n)
		}
		time.Sleep(time.Minute)
		w.calls = nil
		for range 3 {
			w.who(NotSignedIn)
		}
		if got := fmt.Sprint(w.calls); got != "[Renew]" || w.kept != (Session{}) {
			w.Errorf("after the end it asked %s, and kept is %v", got, w.kept)
		}
	})
}

func TestANewProofGivesAnotherDay(t *testing.T) {
	in(t, func(w *world) {
		time.Sleep(20 * time.Hour)
		if err := w.client.Extend(w.Context(), "bad"); CodeOf(err) != ProofRefused {
			w.Fatal(err)
		}
		w.who("")
		if err := w.client.Extend(w.Context(), "proof"); err != nil {
			w.Fatal(err)
		}
		if w.kept.PersonID != "ann" {
			w.Errorf("the person is %q", w.kept.PersonID)
		}
		time.Sleep(23 * time.Hour)
		w.who("")
		time.Sleep(time.Hour)
		w.who(NotSignedIn)
		if err := w.client.Extend(w.Context(), "proof"); CodeOf(err) != NotSignedIn {
			w.Error(err)
		}
	})
}

// A token that ends while the request is on its way would be refused.
func TestATokenIsRenewedBeforeItsEnd(t *testing.T) {
	in(t, func(w *world) {
		time.Sleep(3*time.Minute + 59*time.Second)
		w.who("")
		time.Sleep(2 * time.Second)
		w.who("")
		if got := fmt.Sprint(w.calls); got != "[WhoAmI Renew WhoAmI]" {
			w.Error(got)
		}
	})
}

func TestManyCallsAtOnceRenewOnce(t *testing.T) {
	in(t, func(w *world) {
		time.Sleep(10 * time.Minute)
		var all sync.WaitGroup
		for range 50 {
			all.Go(func() {
				if _, err := w.client.WhoAmI(w.Context()); err != nil {
					w.Error(err)
				}
			})
		}
		all.Wait()
		if n := w.count("Renew"); n != 1 {
			w.Errorf("%d renewals", n)
		}
	})
}

// The Cloud ended the access token before its time. One renewal is tried, not more.
func TestARefusedAccessToken(t *testing.T) {
	in(t, func(w *world) {
		w.access = "another"
		w.who("")
		if got := fmt.Sprint(w.calls); got != "[WhoAmI Renew WhoAmI]" {
			w.Error(got)
		}
		w.calls, w.before = nil, func(call string) error {
			if call == "WhoAmI" {
				return Failure(NotSignedIn, "", nil)
			}
			return nil
		}
		w.who(NotSignedIn)
		if got := fmt.Sprint(w.calls); got != "[WhoAmI Renew WhoAmI]" {
			w.Error(got)
		}
	})
}

func TestAnEndedSessionIsForgotten(t *testing.T) {
	in(t, func(w *world) {
		w.access, w.renewal = "", "none"
		w.who(NotSignedIn)
		if w.kept != (Session{}) {
			w.Error("the dead tokens are still kept")
		}
	})
}

// unknownCode is a failure of a newer Cloud that says nothing about whether it was done.
func unknownCode() error {
	failure := rpc.Errorf(rpc.Unavailable, "x")
	_ = failure.AddDetail(&corev1.Error{Code: "half_done"})
	return failure
}

func TestTroubleWhileRenewing(t *testing.T) {
	for name, c := range map[string]struct {
		trouble error
		tries   int
	}{
		"nobody there": {errDial, 4},
		"the Cloud":    {Failure(Unavailable, "", nil), 4},
		"full":         {Failure(Full, "", nil), 4},
		"too many":     {Failure(TooMany, "", nil), 4},
		"a proxy":      {rpc.Errorf(rpc.Unavailable, "HTTP 502"), 1}, // The token can be used up.
		"a new code":   {unknownCode(), 1},                           // So it can be here.
	} {
		t.Run(name, func(t *testing.T) {
			in(t, func(w *world) {
				time.Sleep(4*time.Minute + 30*time.Second)
				w.before = func(call string) error {
					if call == "Renew" {
						return c.trouble
					}
					return nil
				}
				w.who("") // The token of now is still good.
				w.who("") // And it does not try again with each call.
				if n := w.count("Renew"); n != c.tries {
					w.Errorf("%d tries", n)
				}
				time.Sleep(5 * time.Minute)
				w.calls = nil
				if _, err := w.client.WhoAmI(w.Context()); err == nil || CodeOf(err) == NotSignedIn {
					w.Errorf("%v", err)
				}
				if w.count("WhoAmI") != 0 {
					w.Error("it went out with a token that had ended")
				}
				w.before = nil
				w.who("") // Nothing was lost.
			})
		})
	}
}

// The answer to a renewal is lost, so nobody knows whether the token was used. The next
// call finds out, and the person signs in again.
func TestALostRenewal(t *testing.T) {
	in(t, func(w *world) {
		time.Sleep(10 * time.Minute)
		w.after = func(string) error { return errRead }
		if _, err := w.client.WhoAmI(w.Context()); err == nil {
			w.Fatal("no error")
		}
		if n := w.count("Renew"); n != 1 {
			w.Errorf("a token that works once went out %d times", n)
		}
		w.after = nil
		w.who(NotSignedIn)
	})
}

func TestARenewalOutlivesItsCaller(t *testing.T) {
	in(t, func(w *world) {
		time.Sleep(10 * time.Minute)
		ctx, cancel := context.WithCancel(w.Context())
		w.after = func(call string) error {
			if call == "Renew" {
				cancel()
			}
			return nil
		}
		_, _ = w.client.WhoAmI(ctx)
		if w.kept.RenewalToken != w.renewal {
			w.Error("the new tokens are lost")
		}
		w.who("")
	})
}

func TestAKeychainThatIsLocked(t *testing.T) {
	in(t, func(w *world) {
		time.Sleep(10 * time.Minute)
		w.fail = errors.New("cannot write " + w.renewal)
		for range 3 {
			if _, err := w.client.WhoAmI(w.Context()); !errors.Is(err, w.fail) || strings.Contains(err.Error(), "renewal") {
				w.Fatal(err)
			}
		}
		w.fail = nil
		w.who("")
		if w.kept.RenewalToken != w.renewal || w.count("Renew") != 1 {
			w.Errorf("%d renewals", w.count("Renew"))
		}
	})
}

func TestSignOut(t *testing.T) {
	for name, c := range map[string]struct {
		trouble error
		tries   int
	}{
		"":                             {nil, 1},
		" without a connection":        {errDial, 4},
		" with a connection that ends": {errRead, 4},
	} {
		t.Run("sign out"+name, func(t *testing.T) {
			in(t, func(w *world) {
				w.before = func(string) error { return c.trouble }
				if err := w.client.SignOut(w.Context()); !errors.Is(err, c.trouble) || w.count("SignOut") != c.tries {
					w.Error(err, w.calls)
				}
				if w.kept != (Session{}) || c.trouble == nil && w.access != "" {
					w.Error("somebody is still signed in")
				}
				w.before, w.calls = nil, nil
				again := "[]"
				if c.trouble != nil { // The Cloud has not heard of it yet.
					again = "[SignOut]"
				}
				for range 2 {
					if err := w.client.SignOut(w.Context()); err != nil || fmt.Sprint(w.calls) != again || w.access != "" {
						w.Error(err, w.calls)
					}
				}
			})
		})
	}
}

// Both a session that is kept and one that the keychain has not taken yet.
func TestSignOutWithALockedKeychain(t *testing.T) {
	for _, renewed := range []bool{false, true} {
		t.Run(fmt.Sprint(renewed), func(t *testing.T) {
			in(t, func(w *world) {
				w.who("")
				w.fail = errors.New("locked")
				if renewed {
					time.Sleep(10 * time.Minute)
					if _, err := w.client.WhoAmI(w.Context()); !errors.Is(err, w.fail) {
						w.Fatal(err)
					}
				}
				if err := w.client.SignOut(w.Context()); !errors.Is(err, w.fail) || w.count("SignOut") != 1 || w.access != "" {
					w.Errorf("%v, and the Cloud heard %q", err, w.calls)
				}
				w.calls = nil
				w.who(NotSignedIn)
				if err := w.client.SignOut(w.Context()); !errors.Is(err, w.fail) {
					w.Errorf("the keychain still has it, and the answer is %v", err)
				}
				w.fail = nil
				time.Sleep(rest)
				w.who(NotSignedIn)
				if w.kept != (Session{}) || len(w.calls) != 0 {
					w.Errorf("%v is kept, and the Cloud heard %q", w.kept, w.calls)
				}
			})
		})
	}
}

// The program has just started, so nobody knows the token. The sign-out is done as soon as
// it can be read.
func TestSignOutWithAKeychainThatCannotBeRead(t *testing.T) {
	in(t, func(w *world) {
		w.client = w.restart(address, w.server)
		w.unreadable = errors.New("cannot read " + w.renewal)
		if err := w.client.SignOut(w.Context()); !errors.Is(err, w.unreadable) || strings.Contains(err.Error(), "renewal") {
			w.Error(err)
		}
		if _, err := w.client.WhoAmI(w.Context()); !errors.Is(err, w.unreadable) {
			w.Error(err)
		}
		w.unreadable = nil
		w.who(NotSignedIn)
		if len(w.calls) != 0 {
			w.Errorf("somebody who has signed out asked %q", w.calls)
		}
		time.Sleep(rest)
		w.who(NotSignedIn)
		if got := fmt.Sprint(w.calls); got != "[SignOut]" || w.kept != (Session{}) {
			w.Errorf("the Cloud heard %s, and kept is %v", got, w.kept)
		}
	})
}

// Ann's sign-out could not read the keychain, or the Cloud was away. Bob does not get in
// before her session has ended.
func TestASignInFinishesTheSignOutBefore(t *testing.T) {
	trouble := errors.New("locked")
	for name, c := range map[string]struct {
		set   func(*world, error)
		calls string
	}{
		"a keychain that cannot be read":    {func(w *world, err error) { w.unreadable = err }, "[SignOut Exchange]"},
		"a keychain that cannot be written": {func(w *world, err error) { w.fail = err }, "[Exchange]"},
		"a Cloud that is away": {func(w *world, err error) {
			w.before = func(call string) error {
				if call == "SignOut" {
					return err
				}
				return nil
			}
		}, "[SignOut Exchange]"},
	} {
		t.Run(name, func(t *testing.T) {
			in(t, func(w *world) {
				w.client = w.restart(address, w.server)
				old := w.renewal
				c.set(w, trouble)
				if err := w.client.SignOut(w.Context()); !errors.Is(err, trouble) {
					w.Error(err)
				}
				for range 2 {
					if _, err := w.client.SignIn(w.Context(), "challenge", "proof", "computer"); !errors.Is(err, trouble) || w.count("Exchange") != 0 {
						w.Errorf("a sign-in before the sign-out is done: %v, %q", err, w.calls)
					}
				}
				w.who(NotSignedIn)
				c.set(w, nil)
				w.calls = nil
				if _, err := w.client.SignIn(w.Context(), "challenge", "proof", "computer"); err != nil {
					w.Fatal(err)
				}
				if got := fmt.Sprint(w.calls); got != c.calls || !slices.Contains(w.ended, old) || w.kept.RenewalToken != w.renewal {
					w.Errorf("the Cloud heard %s and ended %q", got, w.ended)
				}
				w.who("")
			})
		})
	}
}

// What the Cloud refuses for good is not asked for ever, or nobody could sign in again.
func TestASignOutThatTheCloudRefuses(t *testing.T) {
	in(t, func(w *world) {
		w.before = func(call string) error {
			if call == "SignOut" {
				return Failure(Invalid, "", nil)
			}
			return nil
		}
		if err := w.client.SignOut(w.Context()); CodeOf(err) != Invalid {
			w.Error(err)
		}
		// Asking again is of no use, so only the first call says it.
		if err := w.client.SignOut(w.Context()); err != nil || w.count("SignOut") != 1 {
			w.Errorf("%v, and the Cloud heard %q", err, w.calls)
		}
		if _, err := w.client.SignIn(w.Context(), "challenge", "proof", "computer"); err != nil {
			w.Error(err)
		}
	})
}

// Bob's session cannot be kept. Ann stays signed in, also when the keychain opens later, and
// Bob's session does not live on at the Cloud.
func TestASignInThatCannotBeKeptChangesNothing(t *testing.T) {
	in(t, func(w *world) {
		w.who("")
		kept, renewal, access, ends := w.kept, w.renewal, w.access, w.accessEnds
		w.fail = errors.New("cannot write hush")
		person, err := w.client.SignIn(w.Context(), "challenge", "proof", "computer")
		if !errors.Is(err, w.fail) || strings.Contains(err.Error(), "hush") || person != nil {
			w.Error(person, err)
		}
		if got := fmt.Sprint(w.ended); got != "[renewal2]" {
			w.Errorf("the Cloud ended %s", got)
		}
		w.renewal, w.access, w.accessEnds = renewal, access, ends // This fake has one session only.
		w.fail, w.calledBy = nil, nil
		w.who("")
		if got := fmt.Sprint(w.calledBy); got != "[Bearer access1]" || w.kept != kept {
			w.Errorf("the next call goes out as %s", got)
		}
	})
}

// The settings name another Cloud now, and the keychain still has the session of this one.
func TestASessionBelongsToItsAddress(t *testing.T) {
	in(t, func(w *world) {
		sent, kept := 0, w.kept
		other := w.restart("https://other.example", tripper(func(*http.Request) (*http.Response, error) {
			sent++
			return nil, errDial
		}))
		for name, call := range map[string]func() error{
			"who am I": func() error { _, err := other.WhoAmI(w.Context()); return err },
			"extend":   func() error { return other.Extend(w.Context(), "proof") },
		} {
			if err := call(); CodeOf(err) != NotSignedIn {
				w.Errorf("%s: %v", name, err)
			}
		}
		if err := other.SignOut(w.Context()); err != nil {
			w.Error(err)
		}
		if sent != 0 || w.kept != kept {
			w.Errorf("%d requests went to the other Cloud, and kept is %v", sent, w.kept)
		}
		w.client = w.restart("HTTPS://Cloud.example:443/", w.server)
		w.who("")
		w.advertised = "https://other.example"
		if _, challenge, err := w.client.BeginSignIn(w.Context()); !errors.Is(err, ErrOtherAddress) || challenge != "" || w.count("BeginSignIn") != 0 {
			w.Errorf("a sign-in at a Cloud with another address: %v", err)
		}
	})
}

// Ann's token is refused while she signs out and Bob signs in. Her call must not go on as
// Bob, whether it has gone out already or still waits.
func TestACallBelongsToItsSignIn(t *testing.T) {
	in(t, func(w *world) {
		change := func() {
			if err := w.client.SignOut(w.Context()); err != nil {
				w.Error(err)
			}
			if _, err := w.client.SignIn(w.Context(), "challenge", "proof", "computer"); err != nil {
				w.Error(err)
			}
		}
		first := true
		w.client = w.restart(address, tripper(func(req *http.Request) (*http.Response, error) {
			if first && strings.HasSuffix(req.URL.Path, "CreateProject") {
				first = false
				change()
			}
			return w.server.RoundTrip(req)
		}))
		_, err := w.client.Projects.CreateProject(w.Context(), &cloudv1beta1.CreateProjectRequest{OperationId: "x"})
		if CodeOf(err) != NotSignedIn || len(w.operations) != 0 || fmt.Sprint(w.calledBy) != "[Bearer access1]" {
			w.Errorf("%v, as %q", err, w.calledBy)
		}
		w.who("") // Bob's own calls go out.
	})
}

// Bob signs in after a method was called and before its request is on the way, which is
// while the request is encoded. This goes over all methods that the contract has.
func TestEveryMethodNotesItsSignInFirst(t *testing.T) {
	open := []string{"BeginSignIn", "Exchange", "Renew", "Extend", "SignOut"} // They take the proof itself.
	seen := 0
	for _, file := range []protoreflect.FileDescriptor{
		cloudv1beta1.File_herdsman_cloud_v1beta1_session_proto, cloudv1beta1.File_herdsman_cloud_v1beta1_people_proto,
		cloudv1beta1.File_herdsman_cloud_v1beta1_projects_proto, cloudv1beta1.File_herdsman_cloud_v1beta1_usage_proto, cloudv1beta1.File_herdsman_cloud_v1beta1_mcp_proto,
	} {
		service := file.Services().Get(0)
		for i := range service.Methods().Len() {
			name := string(service.Methods().Get(i).Name())
			if service.Name() == "SessionService" && slices.Contains(open, name) {
				continue
			}
			seen++
			t.Run(name, func(t *testing.T) {
				in(t, func(w *world) {
					on := reflect.ValueOf(w.client)
					if service.Name() != "SessionService" {
						on = reflect.Value{}
						for field, value := range reflect.ValueOf(w.client).Elem().Fields() {
							if field.Type.Name() == string(service.Name()) {
								on = value
							}
						}
						if !on.IsValid() {
							w.Fatalf("a Client has no %s", service.Name())
						}
					}
					method := on.MethodByName(name)
					in := []reflect.Value{reflect.ValueOf(w.Context())}
					if method.Type().NumIn() == 2 {
						in = append(in, reflect.New(method.Type().In(1).Elem()))
					}
					w.instead = map[string]proto.Message{name: &cloudv1beta1.Change{}}
					method.Call(in)
					if got := fmt.Sprint(w.calledBy); got != "[Bearer access1]" {
						w.Errorf("without another sign-in it goes out as %s", got)
					}
					w.calledBy = nil
					signer := w.client.signed.Transport
					w.client.signed.Transport = tripper(func(req *http.Request) (*http.Response, error) {
						if _, err := w.client.SignIn(w.Context(), "challenge", "proof", "computer"); err != nil {
							w.Fatal(err)
						}
						return signer.RoundTrip(req)
					})
					out := method.Call(in)
					err, _ := out[1].Interface().(error)
					if CodeOf(err) != NotSignedIn || len(w.calledBy) != 0 || w.count("Exchange") != 1 {
						w.Errorf("%v, and it went out as %q", err, w.calledBy)
					}
				})
			})
		}
	}
	// A new file of the contract has to be in the list above.
	services := 0
	protoregistry.GlobalFiles.RangeFilesByPackage("herdsman.cloud.v1beta1", func(file protoreflect.FileDescriptor) bool {
		services += file.Services().Len()
		return true
	})
	if services != 6 || seen < 20 {
		t.Errorf("%d methods of %d services", seen, services)
	}
	in(t, func(w *world) {
		service := cloudv1beta1.NewProjectServiceClient(w.client.signed, address)
		if _, err := service.ListProjects(w.Context(), &cloudv1beta1.ListProjectsRequest{}); CodeOf(err) != NotSignedIn || len(w.calls) != 0 {
			w.Errorf("a call that did not note its sign-in: %v", err)
		}
	})
}

func TestExtendBelongsToItsSignIn(t *testing.T) {
	in(t, func(w *world) {
		_ = w.client.keeper.lock(w.Context())
		extended := make(chan error)
		go func() { extended <- w.client.Extend(w.Context(), "proof") }()
		synctest.Wait()
		w.client.keeper.turnOver() // as SignIn does while it has the lock
		w.client.keeper.unlock()
		if err := <-extended; CodeOf(err) != NotSignedIn || len(w.calls) != 0 {
			w.Errorf("%v, and the Cloud heard %q", err, w.calls)
		}
	})
}

// The access token has ended and the Cloud is away. The calls that wait share one try.
func TestManyCallsShareAFailure(t *testing.T) {
	in(t, func(w *world) {
		time.Sleep(10 * time.Minute)
		w.before = func(string) error { return errDial }
		began := time.Now()
		var all sync.WaitGroup
		for range 50 {
			all.Go(func() {
				if _, err := w.client.WhoAmI(w.Context()); !errors.Is(err, errDial) {
					w.Error(err)
				}
			})
		}
		all.Wait()
		if n := w.count("Renew"); n != 4 || time.Since(began) > 4*time.Second {
			w.Errorf("%d tries in %v", n, time.Since(began))
		}
		w.before = nil
		w.who("") // A new call begins its own.
	})
}

func (s *server) SendProjectRecords(_ context.Context, req *cloudv1beta1.SendProjectRecordsRequest) (*cloudv1beta1.SendProjectRecordsResponse, error) {
	s.sizes = append(s.sizes, [2]int{len(req.GetRecords()), proto.Size(req)})
	res := &cloudv1beta1.SendProjectRecordsResponse{}
	for _, record := range req.GetRecords() {
		res.Verdicts = append(res.Verdicts, cloudv1beta1.RecordVerdict(record.GetFirstWorkMs()))
	}
	return res, nil
}

// The limits are in the contract, and the answer is as if there were none.
func TestManyRecordsGoInSeveralRequests(t *testing.T) {
	for name, c := range map[string]struct{ records, size, requests int }{
		"none":           {0, 10, 1},
		"as many as go":  {1000, 10, 1},
		"one more":       {1001, 10, 2},
		"large ones":     {1000, 1200, 2},
		"a larger one":   {1, 2 << 20, 1}, // for the Cloud to refuse
		"many large":     {3000, 1200, 4},
		"two very large": {2, 2 << 20, 2},
	} {
		t.Run(name, func(t *testing.T) {
			in(t, func(w *world) {
				req := &cloudv1beta1.SendProjectRecordsRequest{}
				for i := range c.records {
					req.Records = append(req.Records, &cloudv1beta1.ProjectRecord{SessionId: strings.Repeat("s", c.size), FirstWorkMs: int64(i%6 + 1)})
				}
				res, err := w.client.Usage.SendProjectRecords(w.Context(), req)
				if err != nil || len(res.GetVerdicts()) != c.records || len(w.sizes) != c.requests {
					w.Fatalf("%d verdicts, %v, requests %v", len(res.GetVerdicts()), err, w.sizes)
				}
				for i, verdict := range res.GetVerdicts() {
					if int(verdict) != i%6+1 {
						w.Fatalf("verdict %d is %v", i, verdict)
					}
				}
				for _, size := range w.sizes {
					if size[0] > 1000 || size[1] > 1<<20 && size[0] > 1 {
						w.Errorf("a request with %d records and %d bytes", size[0], size[1])
					}
				}
				w.instead = map[string]proto.Message{"SendProjectRecords": &cloudv1beta1.SendProjectRecordsResponse{Verdicts: make([]cloudv1beta1.RecordVerdict, 7)}}
				if _, err := w.client.Usage.SendProjectRecords(w.Context(), req); err == nil {
					w.Error("verdicts for other records")
				}
			})
		})
	}
}

// After such an answer everything is as it was, and the call fails.
func TestAnAnswerThatIsNotWhole(t *testing.T) {
	const day = 24 * 60 * 60 * 1000
	good := func() *cloudv1beta1.Tokens {
		return &cloudv1beta1.Tokens{AccessToken: "a", AccessEndsAtMs: 2000, RenewalToken: "r", SessionEndsAtMs: 3000, ServerTimeMs: 1000}
	}
	if !whole(good()) {
		t.Fatal("a good answer is refused")
	}
	answers := map[string]*cloudv1beta1.Tokens{"nothing": nil, "an empty one": {}}
	for name, change := range map[string]func(*cloudv1beta1.Tokens){
		"no access token":                func(t *cloudv1beta1.Tokens) { t.AccessToken = "" },
		"no renewal token":               func(t *cloudv1beta1.Tokens) { t.RenewalToken = "" },
		"no time":                        func(t *cloudv1beta1.Tokens) { t.ServerTimeMs = 0 },
		"a time before all":              func(t *cloudv1beta1.Tokens) { t.ServerTimeMs = -1 << 63 },
		"a token that has ended":         func(t *cloudv1beta1.Tokens) { t.AccessEndsAtMs = 1000 },
		"a token that outlives all":      func(t *cloudv1beta1.Tokens) { t.AccessEndsAtMs = 3001 },
		"a session without an end":       func(t *cloudv1beta1.Tokens) { t.SessionEndsAtMs = 1<<63 - 1 },
		"a session of more than a month": func(t *cloudv1beta1.Tokens) { t.SessionEndsAtMs = 1001 + 31*day },
		"a second header":                func(t *cloudv1beta1.Tokens) { t.AccessToken = "a\r\nX-B: c" },
		"a very long token":              func(t *cloudv1beta1.Tokens) { t.RenewalToken = strings.Repeat("r", longestToken+1) },
	} {
		answers[name] = good()
		change(answers[name])
	}
	ann := &cloudv1beta1.Person{Id: "ann"}
	for name, tokens := range answers {
		t.Run(name, func(t *testing.T) {
			in(t, func(w *world) {
				w.instead = map[string]proto.Message{
					"Exchange": &cloudv1beta1.ExchangeResponse{Tokens: tokens, Person: ann},
					"Renew":    &cloudv1beta1.RenewResponse{Tokens: tokens},
					"Extend":   &cloudv1beta1.ExtendResponse{Tokens: tokens},
				}
				kept := w.kept
				if person, err := w.client.SignIn(w.Context(), "challenge", "proof", "computer"); err == nil || person != nil {
					w.Error("a sign-in", person)
				}
				if err := w.client.Extend(w.Context(), "proof"); err == nil {
					w.Error("an extension")
				}
				time.Sleep(4*time.Minute + 30*time.Second)
				w.who("") // with the token that is still good
				time.Sleep(time.Minute)
				if _, err := w.client.WhoAmI(w.Context()); err == nil || CodeOf(err) != "" {
					w.Error("a renewal", err)
				}
				if w.kept != kept {
					w.Error("it took the place of the session")
				}
				w.instead = nil
				w.who("")
			})
		})
	}
	in(t, func(w *world) {
		w.instead = map[string]proto.Message{
			"Exchange":    &cloudv1beta1.ExchangeResponse{Tokens: good()},
			"BeginSignIn": &cloudv1beta1.BeginSignInResponse{},
		}
		if _, err := w.client.SignIn(w.Context(), "challenge", "proof", "computer"); err == nil {
			w.Error("a sign-in of nobody")
		}
		if _, _, err := w.client.BeginSignIn(w.Context()); err == nil {
			w.Error("no challenge")
		}
		for name, change := range map[string]func(*cloudv1beta1.WhoAmIResponse){
			"nobody":      func(r *cloudv1beta1.WhoAmIResponse) { r.Person = nil },
			"no time":     func(r *cloudv1beta1.WhoAmIResponse) { r.ServerTimeMs = 0 },
			"no end":      func(r *cloudv1beta1.WhoAmIResponse) { r.SessionEndsAtMs = 0 },
			"an end past": func(r *cloudv1beta1.WhoAmIResponse) { r.SessionEndsAtMs = 1000 },
		} {
			answer := &cloudv1beta1.WhoAmIResponse{Person: ann, ServerTimeMs: 1000, SessionEndsAtMs: 1001}
			w.instead["WhoAmI"] = answer
			w.who("")
			change(answer)
			if _, err := w.client.WhoAmI(w.Context()); err == nil {
				w.Error(name)
			}
		}
		w.instead = map[string]proto.Message{"Describe": &cloudv1beta1.DescribeResponse{Address: address}}
		if _, _, err := w.client.BeginSignIn(w.Context()); err == nil {
			w.Error("no provider")
		}
	})
}

// The clock of this computer was set forward, so all that is kept seems to have ended.
func TestAClockThatWasSet(t *testing.T) {
	in(t, func(w *world) {
		w.kept.AccessEnds, w.kept.Ends = time.Now().Add(-time.Hour), time.Now().Add(-time.Minute)
		w.client = w.restart(address, w.server)
		w.who("")
		w.who("")
		if n := w.count("Renew"); n != 1 {
			w.Errorf("%d renewals", n)
		}
	})
}

func TestAnOperationKeepsItsIdWhenItIsRepeated(t *testing.T) {
	in(t, func(w *world) {
		w.after = func(string) error {
			if w.count("CreateProject") < 3 {
				return errRead
			}
			return nil
		}
		id := NewOperation()
		res, err := w.client.Projects.CreateProject(w.Context(), &cloudv1beta1.CreateProjectRequest{OperationId: id, Name: "p"})
		if err != nil || res.GetProject().GetName() != "p" {
			w.Fatal(res, err)
		}
		if len(w.operations) != 1 || w.operations[id] != 3 {
			w.Errorf("the Cloud saw %v", w.operations)
		}
		if NewOperation() == id {
			w.Error("two operations have one id")
		}
	})
}

func TestWhatIsTriedAgain(t *testing.T) {
	wait := func(d time.Duration) *cloudv1beta1.Hint {
		return &cloudv1beta1.Hint{RetryAfterMs: d.Milliseconds()}
	}
	for _, c := range []struct {
		name  string
		err   error
		tries int
		least time.Duration
	}{
		{"nobody there", errDial, 4, 1750 * time.Millisecond},
		{"a connection that breaks", errRead, 4, 1750 * time.Millisecond},
		{"unavailable", Failure(Unavailable, "", nil), 4, 1750 * time.Millisecond},
		{"unavailable for 5 seconds", Failure(Unavailable, "", wait(5*time.Second)), 4, 15 * time.Second},
		{"unavailable for an hour", Failure(Unavailable, "", wait(time.Hour)), 1, 0},
		{"a proxy that says 502", rpc.Errorf(rpc.Unavailable, "HTTP 502"), 4, 1750 * time.Millisecond},
		{"too many", Failure(TooMany, "", wait(time.Second)), 4, 3 * time.Second},
		{"a request that is too large", rpc.Errorf(rpc.ResourceExhausted, "too large"), 1, 0},
		{"denied", Failure(Denied, "", nil), 1, 0},
		{"reused", Failure(OperationReused, "", nil), 1, 0},
		{"a list that changed", Failure(ListChanged, "", nil), 1, 0},
		{"internal", rpc.Errorf(rpc.Internal, "x"), 1, 0},
		{"canceled", context.Canceled, 1, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			in(t, func(w *world) {
				w.before = func(string) error { return c.err }
				began := time.Now()
				if _, err := w.client.WhoAmI(w.Context()); err == nil || CodeOf(err) != CodeOf(c.err) {
					w.Errorf("%v", err)
				}
				if took := time.Since(began); len(w.calls) != c.tries || took < c.least || took > c.least*2+time.Millisecond {
					w.Errorf("%d tries in %v", len(w.calls), took)
				}
			})
		})
	}
}

func TestNoTryWithoutTimeForIt(t *testing.T) {
	in(t, func(w *world) {
		w.before = func(string) error { return Failure(Unavailable, "", &cloudv1beta1.Hint{RetryAfterMs: 3000}) }
		began := time.Now()
		ctx, cancel := context.WithTimeout(w.Context(), 2*time.Second)
		defer cancel()
		if _, err := w.client.WhoAmI(ctx); CodeOf(err) != Unavailable || time.Since(began) != 0 {
			w.Errorf("%v after %v", err, time.Since(began))
		}
	})
}

// Real servers. The first gets the token and points to the second, which must not get it.
func TestARedirectIsNotFollowed(t *testing.T) {
	var here, there []string
	note := func(at *[]string, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		*at = append(*at, r.Header.Get("Authorization")+string(body))
	}
	for _, status := range []int{301, 302, 303, 307, 308} {
		here, there = nil, nil
		other := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { note(&there, r) }))
		first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			note(&here, r)
			http.Redirect(w, r, other.URL, status)
		}))
		keep := &chain{kept: Session{Address: first.URL, AccessToken: "hush", RenewalToken: "r", AccessEnds: time.Now().Add(time.Hour), Ends: time.Now().Add(2 * time.Hour)}}
		client, err := New(Options{Address: first.URL, Credentials: keep})
		if err != nil {
			t.Fatal(err)
		}
		_, signed := client.WhoAmI(t.Context())
		_, open := client.SignIn(t.Context(), "challenge", "proof", "computer")
		for _, err := range []error{signed, open} {
			if failure := (*rpc.Error)(nil); !errors.As(err, &failure) {
				t.Errorf("%d: %v", status, err)
			}
		}
		if len(here) != 2 || here[0] != "Bearer hush" || !strings.Contains(here[1], "proof") || len(there) != 0 {
			t.Errorf("%d: the first server got %q, the other %q", status, here, there)
		}
		first.Close()
		other.Close()
	}
}

func TestACertificateThatIsNotGoodIsNotTriedAgain(t *testing.T) {
	server := httptest.NewUnstartedServer(http.NotFoundHandler())
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	server.StartTLS()
	defer server.Close()
	client, err := New(Options{Address: server.URL, Credentials: &chain{}})
	if err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	var certificate *tls.CertificateVerificationError
	if _, err := client.Discovery.Describe(t.Context(), &cloudv1beta1.DescribeRequest{}); !errors.As(err, &certificate) || time.Since(began) > firstWait/2 {
		t.Errorf("%v after %v", err, time.Since(began))
	}
}

func TestAClientNeedsCredentials(t *testing.T) {
	if _, err := New(Options{Address: address}); !errors.Is(err, ErrCredentials) {
		t.Error(err)
	}
}

// The Cloud computes the same. Computers with an older version have to get the same too.
func TestNonce(t *testing.T) {
	if got := Nonce("https://cloud.example.org", "challenge"); got != "swAmBA0glN-80ZPFe8B-MwHEyl1us40qUT3NeXqL1AQ" {
		t.Error(got)
	}
	if Nonce("https://a.example", "c") == Nonce("https://b.example", "c") || Nonce("https://a.example", "c") == Nonce("https://a.example", "d") {
		t.Error("it does not depend on both")
	}
}

func TestCanonicalRepository(t *testing.T) {
	for remote, want := range map[string]string{
		"https://github.com/Example/API.git":               "github.com/example/api",
		"https://github.com/example/api/":                  "github.com/example/api",
		"https://ann:hush@GitHub.com/example/api":          "github.com/example/api",
		"git@github.com:example/api.git":                   "github.com/example/api",
		"github.com:/example/api":                          "github.com/example/api",
		"ssh://git@git.example.org:2222/team/sub/api.git/": "git.example.org/team/sub/api",
		"https://git.example.org:8443/team/sub/api":        "git.example.org/team/sub/api",
		"https://dev.example.org/a%20B/_git/c":             "dev.example.org/a%20b/_git/c",
		"ssh://git.example.org/~ann/api":                   "git.example.org/~ann/api",
		"git@git.example.org:a@b/api":                      "git.example.org/a@b/api",
		"https://git.example.org/api.git.git":              "git.example.org/api",
		"git@git.example.org:team/100%done.git":            "git.example.org/team/100%25done",
		"https://git.example.org/team/100%25done.git":      "git.example.org/team/100%25done",
		"git@git.example.org:it's(1)!/\u00c9":              "git.example.org/it%27s%281%29%21/%c3%89",
		"https://git.example.org/it's(1)!/%C3%89":          "git.example.org/it%27s%281%29%21/%c3%89",
		"https://git.example.org/%41-_.~$&+,:;=@/b":        "git.example.org/a-_.~$&+,:;=@/b",
		"https://git.example.org/*":                        "git.example.org/%2a",
		"git@git.example.org:a?b#c":                        "",
		"https://git.example.org/a%2Fb":                    "",
		"https://git.example.org/\u00e9/a%2Fb":             "",
		"https://git.example.org/a b/c%2fd":                "",
		"./cache@git.example:team/my repo.git":             "",
		"cache/git.example:team/api":                       "",
		"https://git.example.org/a%5Cb":                    "",
		"https://git.example.org/a%00b":                    "",
		"https://git.example.org/a%FFb":                    "",
		"https://git.example.org/a%2e%2E/b/%2E%2e":         "",
		"https://git.example.org/a%zz":                     "",
		"":                                                 "",
		"/home/ann/api":                                    "",
		"../api":                                           "",
		"file:///home/ann/api":                             "",
		"work:team/api":                                    "",
		"git@work:team/api":                                "work/team/api",
		"ssh://git@git.example.org:2222/a@b/api":           "",
		"https://git.example.org/a@b/api":                  "git.example.org/a@b/api",
		"C:/work/api":                                      "",
		"github.com/example/api":                           "",
		"https://github.com":                               "",
		"https://github.com/.git":                          "",
		"https://github.com/a//b":                          "",
		"https://github.com/a/../b":                        "",
		"https://github.com/a/b?token=hush":                "",
		"https://github.com/a/b#c":                         "",
		"https://github.com/\u00e9/b":                      "github.com/%c3%a9/b",
		"git@github.com:a b/c":                             "github.com/a%20b/c",
		"git@b\u00fccher.example:a/b":                      "",
		"ext::sh -c x% y":                                  "",
		"ssh://-oProxyCommand=x/example/api":               "",
	} {
		got, err := CanonicalRepository(remote)
		if got != want || (err == nil) != (want != "") {
			t.Errorf("%q is %q, %v; want %q", remote, got, err, want)
		}
		if err == nil {
			if again, _ := CanonicalRepository("https://" + got); again != got {
				t.Errorf("%q becomes %q", got, again)
			}
		}
	}
}

func TestCanonicalAddress(t *testing.T) {
	for raw, want := range map[string]string{
		"https://Cloud.Example":            "https://cloud.example",
		"https://cloud.example/":           "https://cloud.example",
		"https://cloud.example:443":        "https://cloud.example",
		"https://cloud.example:08443":      "https://cloud.example:8443",
		"https://[2001:DB8::0:1]:444":      "https://[2001:db8::1]:444",
		"http://localhost:80":              "http://localhost",
		"http://127.0.0.1:9000":            "http://127.0.0.1:9000",
		"http://[::1]":                     "http://[::1]",
		"http://cloud.example":             "",
		"http://127.0.0.1.cloud.example":   "",
		"http://localhost.cloud.example":   "",
		"http://10.0.0.1":                  "",
		"https://":                         "",
		"https://user@cloud.example":       "",
		"https://cloud.example/path":       "",
		"https://cloud.example?":           "",
		"https://cloud.example#":           "",
		"https://cloud.example:":           "",
		"https://cloud.example:0":          "",
		"https://cloud.example:65536":      "",
		"https://cloud..example":           "",
		"https://clöud.example":            "",
		"https://[fe80::1%25en0]":          "",
		"https:cloud.example":              "",
		"ftp://cloud.example":              "",
		"cloud.example":                    "",
		"":                                 "",
		"https://cloud.example\\@evil.com": "",
	} {
		got, err := CanonicalAddress(raw)
		if got != want || (err == nil) != (want != "") {
			t.Errorf("%q is %q, %v; want %q", raw, got, err, want)
		}
		if err == nil {
			if again, _ := CanonicalAddress(got); again != got {
				t.Errorf("%q becomes %q", got, again)
			}
		} else if _, err := New(Options{Address: raw, Credentials: &chain{}}); !errors.Is(err, ErrAddress) {
			t.Errorf("a client for %q: %v", raw, err)
		}
	}
}

func TestEveryCodeSurvivesTheWire(t *testing.T) {
	for code, on := range Codes() {
		w := httptest.NewRecorder()
		rpc.WriteError(w, Failure(code, "words", &cloudv1beta1.Hint{RetryAfterMs: 1500, Field: "name"}))
		err := fmt.Errorf("call: %w", rpc.ParseError(w.Code, w.Body.Bytes()))
		if CodeOf(err) != code || (RetryAfter(err) != 1500*time.Millisecond) != (code == Denied) || w.Code != on.HTTPStatus() || w.Code == http.StatusInternalServerError {
			t.Errorf("%s: %v with status %d", code, err, w.Code)
		}
	}
	for _, ms := range []int64{-5, 1 << 62} {
		if got := RetryAfter(Failure(Full, "", &cloudv1beta1.Hint{RetryAfterMs: ms})); got < 0 || got > 24*time.Hour {
			t.Errorf("%d is %v", ms, got)
		}
	}
	if CodeOf(errDial) != "" || CodeOf(nil) != "" || RetryAfter(nil) != 0 {
		t.Error("something that no Cloud said has a code")
	}
}

func TestTheReadmeHasEveryCode(t *testing.T) {
	text, err := os.ReadFile("../../proto/herdsman/cloud/v1beta1/README.md")
	if err != nil {
		t.Fatal(err)
	}
	listed := map[Code]rpc.Code{}
	for _, row := range regexp.MustCompile("(?m)^\\| `(\\w+)` \\| `(\\w+)` \\|").FindAllStringSubmatch(string(text), -1) {
		listed[Code(row[1])] = rpc.Code(row[2])
	}
	if !maps.Equal(listed, Codes()) {
		t.Errorf("the README has %v, the SDK %v", listed, Codes())
	}
}

// A name, a password or a token that stands before the host never comes out, however the
// address is mistyped, and no error repeats it.
func TestARepositoryKeepsNoSecret(t *testing.T) {
	const secret = "planted"
	for _, remote := range []string{
		"SECRET@h.example/a/b", "u:SECRET@h.example/a/b", "u:SECRET@h.example:a/b", "x-access-token:SECRET@h.example/a/b.git",
		"https:/SECRET@h.example/a/b", "https:/u:SECRET@h.example/a/b", "https:u:SECRET@h.example/a/b", "https:SECRET@h.example/a/b",
		"http:/u:SECRET@h.example/a", "ssh:/u:SECRET@h.example/a", "git:/u:SECRET@h.example/a", "HTTPS:/u:SECRET@h.example/a",
		"u:x/SECRET@h.example/a", "u:SECRET/x@h.example/a", "me@corp.example:SECRET@h.example/a/b", "me@corp.example:x/SECRET@h.example/a",
		"https://u:1/SECRET@h.example/a", "https://u/SECRET@h.example/a", "https://u:x@y/SECRET@h.example/a", "https://u.v:1/SECRET@h.example/a",
		"https://u:SECRET@h.example/a", "https://SECRET@h.example/a", "ssh://u:SECRET@h.example:22/a", "https://u:x%40SECRET@h.example/a",
		"https://u/SECRET%40h.example/a", "https:\\\\u:SECRET@h.example\\a", "//u:SECRET@h.example/a", "https:///u:SECRET@h.example/a",
		" https://u:SECRET@h.example/a", "https//u:SECRET@h.example/a", "https:/SECRET/a", "git@u:SECRET@h.example/a",
		"https://u:SECRET@h.example/a?token=SECRET", "https://h.example/a?access_token=SECRET", "https://h.example/a#SECRET", "git@h.example:a?token=SECRET", "x-access-token:SECRET", "ann:SECRET/a",
	} {
		got, err := CanonicalRepository(strings.ReplaceAll(remote, "SECRET", secret))
		if strings.Contains(got, secret) || err != nil && (got != "" || strings.Contains(err.Error(), secret)) {
			t.Errorf("%s gives %q, %v", remote, got, err)
		}
	}
}

func TestALongAddressOfARepository(t *testing.T) {
	const host = "h.example/"
	for size, good := range map[int]bool{longestRepository: true, longestRepository + 1: false} {
		if _, err := CanonicalRepository("https://" + host + strings.Repeat("a", size-len(host))); (err == nil) != good {
			t.Errorf("%d bytes: %v", size, err)
		}
	}
	if _, err := CanonicalRepository("git@h.example:" + strings.Repeat("%", 400)); err == nil {
		t.Error("the escaped address counts")
	}
}

func FuzzCanonicalRepository(f *testing.F) {
	for _, remote := range []string{"https://ann:hush@github.com/Example/API.git", "git@git.example.org:team/100%done.git", "ssh://git@h.example:22/~a/b", "a.b:c%2fd", "a:b", "https://a/%25%32%35", "https://a/\u00e9/b%2Fc", "https://a/b c%2fd", "./x@a.b:c", "ssh://u@[::1]:2/a%2eb/", "u:planted@h.example/a", "https:/u:planted@h.example/a", "me@corp.example:planted@h.example/a", "https://u:1/planted@h.example/a"} {
		f.Add(remote)
	}
	f.Fuzz(func(t *testing.T, remote string) {
		address, err := CanonicalRepository(remote)
		if err != nil {
			return
		}
		if again, err := CanonicalRepository("https://" + address); again != address {
			t.Errorf("%q is %q, and that is %q, %v", remote, address, again, err)
		}
		if len(address) > longestRepository || strings.ContainsFunc(address, func(r rune) bool { return r <= ' ' || r > '~' || 'A' <= r && r <= 'Z' }) {
			t.Errorf("%q is %q", remote, address)
		}
		// What stands before an "@" of the host part is a name or a secret, and stays here. A
		// path has one only behind a whole host that Git alone can mean.
		if _, path, _ := strings.Cut(address, "/"); strings.Contains(path, "@") {
			_, rest, given := strings.Cut(remote, "://")
			before, _, _ := strings.Cut(rest, "/")
			if !given && !strings.HasPrefix(remote, "git@") || given && strings.ContainsAny(before, "@:") || !strings.Contains(address[:len(address)-len(path)], ".") {
				t.Errorf("%q is %q", remote, address)
			}
		}
		// The names in the path, taken apart before anything is decoded, are those of the
		// address. So two remotes with different names never have one address.
		if got, want := namesOf("https://"+address), namesOf(remote); !slices.Equal(got, want) {
			t.Errorf("%q has the names %q, and %q has %q", remote, want, address, got)
		}
	})
}

// namesOf gives the host of a remote and the names in its path, decoded one by one. It is
// written without what CanonicalRepository uses.
func namesOf(remote string) []string {
	_, rest, given := strings.Cut(remote, "://")
	decode := func(name string) string { return name }
	if given {
		decode = func(name string) string {
			name, err := url.PathUnescape(name)
			if err != nil {
				return "?"
			}
			return name
		}
	} else {
		left, path, _ := strings.Cut(remote, ":")
		if strings.Contains(left, "/") {
			return []string{"a folder"}
		}
		rest = left + "/" + path
	}
	host, path, _ := strings.Cut(rest, "/")
	host = host[strings.LastIndex(host, "@")+1:]
	if given {
		host = regexp.MustCompile(":[0-9]*$").ReplaceAllString(host, "")
	}
	small := func(text string) string {
		return regexp.MustCompile("[A-Z]").ReplaceAllStringFunc(text, strings.ToLower)
	}
	names := []string{small(host)}
	for _, name := range strings.Split(strings.Trim(path, "/"), "/") {
		names = append(names, small(decode(name)))
	}
	last := &names[len(names)-1]
	*last = regexp.MustCompile(`(\.git)+$`).ReplaceAllString(*last, "")
	return names
}

// Nobody learns from the answer which of the two it is.
func TestADenialSaysTheSameEachTime(t *testing.T) {
	seen := map[string]bool{}
	for _, failure := range []*rpc.Error{Failure(Denied, "", nil), Failure(Denied, "project p is not yours", &cloudv1beta1.Hint{Field: "project_id"})} {
		w := httptest.NewRecorder()
		rpc.WriteError(w, failure)
		seen[w.Body.String()] = true
	}
	if len(seen) != 1 {
		t.Errorf("the answers are %q", slices.Collect(maps.Keys(seen)))
	}
}

func TestACallThatIsGivenUpWhileItWaits(t *testing.T) {
	in(t, func(w *world) {
		w.before = func(string) error { return errRead }
		ctx, cancel := context.WithCancel(w.Context())
		time.AfterFunc(100*time.Millisecond, cancel)
		if _, err := w.client.WhoAmI(ctx); !errors.Is(err, context.Canceled) || len(w.calls) != 1 {
			w.Error(err, w.calls)
		}
	})
}

func TestASessionIsNotPrinted(t *testing.T) {
	s := Session{PersonID: "ann", AccessToken: "hush1", RenewalToken: "hush2"}
	for _, text := range []string{fmt.Sprint(s), fmt.Sprintf("%v %+v %#v %q", s, &s, s, s), fmt.Sprintf("%+v", struct{ S Session }{s}), s.LogValue().String()} {
		if strings.Contains(text, "hush") || !strings.Contains(text, "ann") {
			t.Error(text)
		}
	}
	var out bytes.Buffer
	for _, handler := range []slog.Handler{slog.NewJSONHandler(&out, nil), slog.NewTextHandler(&out, nil)} {
		slog.New(handler).Info("x", "in", struct{ S Session }{s}, "many", []*Session{&s}, "one", s)
	}
	if data, err := json.Marshal(s); err == nil || strings.Contains(out.String()+string(data), "hush") {
		t.Errorf("%s, %s", data, out.String())
	}
}

// Go's monotonic clock can stand still while a computer sleeps, and an end that had a
// reading of it would come too late.
func TestTheEndsAreByTheClockOnTheWall(t *testing.T) {
	if now := time.Now(); now == now.Round(0) {
		t.Fatal("there is no monotonic clock here, so this looks at nothing")
	}
	s, err := (&keeper{address: address}).fresh(t.Context(), func(context.Context) (*cloudv1beta1.Tokens, string, error) {
		return &cloudv1beta1.Tokens{AccessToken: "a", RenewalToken: "r", ServerTimeMs: 1, AccessEndsAtMs: 2, SessionEndsAtMs: 3}, "ann", nil
	})
	if err != nil || s.Ends != s.Ends.Round(0) || s.AccessEnds != s.AccessEnds.Round(0) {
		t.Errorf("%v, %v, %v", s.Ends, s.AccessEnds, err)
	}
}

// Whoever has given up already does not get the turn, also not by chance.
func TestACallThatWasGivenUpDoesNotBegin(t *testing.T) {
	k := &keeper{turn: make(chan struct{}, 1)}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for range 100 {
		if err := k.lock(ctx); !errors.Is(err, context.Canceled) || len(k.turn) != 0 {
			t.Fatal(err, len(k.turn))
		}
	}
}

// hanging is a keychain that never answers.
type hanging struct{ chain }

func (h *hanging) Save(ctx context.Context, _ Session) error {
	<-ctx.Done()
	return ctx.Err()
}

func TestASignInWhoseKeychainHangsIsEnded(t *testing.T) {
	in(t, func(w *world) {
		client, err := New(Options{Address: address, Credentials: &hanging{}, Base: w.server})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := client.SignIn(w.Context(), "challenge", "proof", "computer"); err == nil {
			t.Fatal("it was not kept")
		}
		if got := fmt.Sprint(w.ended); got != "[renewal2]" {
			w.Errorf("the Cloud ended %s", got)
		}
	})
}
