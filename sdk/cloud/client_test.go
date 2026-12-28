package cloud

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	cloudv1beta1 "github.com/arafathusayn/herdsman/sdk/cloud/v1beta1"
	"github.com/arafathusayn/herdsman/sdk/rpc"
)

const address = "https://cloud.example"

// skew is how far the clock of the fake Cloud is ahead of this computer's.
const skew = 7 * time.Hour

// server is a Cloud in this process, reached without a network. It has one person, and
// its renewal tokens work once. A method that a test does not need is not there.
type server struct {
	cloudv1beta1.SessionService
	cloudv1beta1.ProjectService
	mu         sync.Mutex
	made       int
	access     string
	accessEnds time.Time
	renewal    string
	mark       time.Time
	calls      []string
	operations map[string]int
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
	switch open := slices.Contains([]string{"BeginSignIn", "Exchange", "Renew", "Extend", "SignOut"}, call); {
	case open && token != "":
		rpc.WriteError(w, errors.New("this call got an access token"))
	case !open && (token != "Bearer "+s.access || !time.Now().Before(s.accessEnds)):
		rpc.WriteError(w, Failure(NotSignedIn, "", nil))
	case strings.Contains(req.URL.Path, "Session"):
		cloudv1beta1.NewSessionServiceHandler(s).ServeHTTP(w, req)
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

func (s *server) BeginSignIn(context.Context, *cloudv1beta1.BeginSignInRequest) (*cloudv1beta1.BeginSignInResponse, error) {
	return &cloudv1beta1.BeginSignInResponse{Challenge: "challenge"}, nil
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
	if req.GetRenewalToken() == s.renewal {
		s.access, s.renewal = "", "none"
	}
	return &cloudv1beta1.SignOutResponse{}, nil
}

func (s *server) WhoAmI(context.Context, *cloudv1beta1.WhoAmIRequest) (*cloudv1beta1.WhoAmIResponse, error) {
	return &cloudv1beta1.WhoAmIResponse{Person: &cloudv1beta1.Person{Id: "ann"}}, nil
}

func (s *server) CreateProject(_ context.Context, req *cloudv1beta1.CreateProjectRequest) (*cloudv1beta1.CreateProjectResponse, error) {
	if s.operations == nil {
		s.operations = map[string]int{}
	}
	s.operations[req.GetOperationId()]++
	return &cloudv1beta1.CreateProjectResponse{Project: &cloudv1beta1.Project{Name: req.GetName()}}, nil
}

// chain is a keychain.
type chain struct {
	kept Session
	fail error
}

func (c *chain) Load(context.Context) (Session, error) { return c.kept, nil }

func (c *chain) Save(_ context.Context, s Session) error {
	if c.fail == nil {
		c.kept = s
	}
	return c.fail
}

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
		w := &world{T: t, server: &server{}, chain: &chain{}}
		client, err := New(Options{Address: address, Credentials: w.chain, Base: w.server})
		if err != nil {
			t.Fatal(err)
		}
		w.client = client
		w.who(NotSignedIn)
		challenge, err := client.BeginSignIn(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if person, err := client.SignIn(t.Context(), challenge, "proof", "computer"); err != nil || person.GetId() != "ann" {
			t.Fatal(person, err)
		}
		if w.kept.PersonID != "ann" || !w.kept.Ends.Equal(time.Now().Add(24*time.Hour)) || !w.kept.AccessEnds.Equal(time.Now().Add(5*time.Minute)) {
			t.Fatalf("kept is %#v, which ends in %v", w.kept, time.Until(w.kept.Ends))
		}
		w.calls = nil
		test(w)
	})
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
		time.Sleep(10 * time.Minute)
		w.calls = nil
		w.who(NotSignedIn)
		if len(w.calls) != 0 {
			w.Errorf("after the end it still asked %q", w.calls)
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

func TestTroubleWhileRenewing(t *testing.T) {
	for name, c := range map[string]struct {
		trouble error
		tries   int
	}{
		"nobody there": {errDial, 4},
		"the Cloud":    {Failure(Unavailable, "", nil), 4},
		"a proxy":      {rpc.Errorf(rpc.Unavailable, "HTTP 502"), 1}, // The token can be used up.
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
		w.fail = errors.New("locked")
		for range 3 {
			if _, err := w.client.WhoAmI(w.Context()); !errors.Is(err, w.fail) {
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
	for name, trouble := range map[string]error{"": nil, " without a connection": errDial} {
		t.Run("sign out"+name, func(t *testing.T) {
			in(t, func(w *world) {
				w.before = func(string) error { return trouble }
				if err := w.client.SignOut(w.Context()); !errors.Is(err, trouble) {
					w.Error(err)
				}
				if w.kept != (Session{}) || trouble == nil && w.access != "" {
					w.Error("somebody is still signed in")
				}
				w.before, w.calls = nil, nil
				if err := w.client.SignOut(w.Context()); err != nil || len(w.calls) != 0 {
					w.Error(err, w.calls)
				}
			})
		})
	}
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

// A real server that points somewhere else. The token must not go there.
func TestARedirectIsNotFollowed(t *testing.T) {
	reached := false
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))
	defer other.Close()
	first := httptest.NewServer(http.RedirectHandler(other.URL, http.StatusTemporaryRedirect))
	defer first.Close()
	keep := &chain{kept: Session{AccessToken: "a", RenewalToken: "r", AccessEnds: time.Now().Add(time.Hour), Ends: time.Now().Add(time.Hour)}}
	client, err := New(Options{Address: first.URL, Credentials: keep})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.WhoAmI(t.Context()); err == nil || reached {
		t.Errorf("%v, and the other server was reached: %v", err, reached)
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
	if _, err := client.BeginSignIn(t.Context()); err == nil || time.Since(began) > firstWait/2 {
		t.Errorf("%v after %v", err, time.Since(began))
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
		} else if _, err := New(Options{Address: raw}); !errors.Is(err, ErrAddress) {
			t.Errorf("a client for %q: %v", raw, err)
		}
	}
}

func TestEveryCodeSurvivesTheWire(t *testing.T) {
	for code, on := range Codes() {
		w := httptest.NewRecorder()
		rpc.WriteError(w, Failure(code, "words", &cloudv1beta1.Hint{RetryAfterMs: 1500, Field: "name"}))
		err := fmt.Errorf("call: %w", rpc.ParseError(w.Code, w.Body.Bytes()))
		if CodeOf(err) != code || RetryAfter(err) != 1500*time.Millisecond || w.Code != on.HTTPStatus() || w.Code == http.StatusInternalServerError {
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

func TestASessionIsNotPrinted(t *testing.T) {
	s := Session{PersonID: "ann", AccessToken: "hush1", RenewalToken: "hush2"}
	for _, text := range []string{fmt.Sprint(s), fmt.Sprintf("%v %+v %#v %q", s, &s, s, s), fmt.Sprintf("%+v", struct{ S Session }{s}), s.LogValue().String()} {
		if strings.Contains(text, "hush") || !strings.Contains(text, "ann") {
			t.Error(text)
		}
	}
}
