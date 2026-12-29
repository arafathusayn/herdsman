package cloud

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	cloudv1beta1 "github.com/arafathusayn/herdsman/sdk/cloud/v1beta1"
	"github.com/arafathusayn/herdsman/sdk/rpc"
	"google.golang.org/protobuf/proto"
)

// overlaps has what must hold when one operation stands still at a point, and a second one
// comes and goes as far as it can. A row is a point of the first. A column is the second.
//
// Ann is signed in at first. A sign-in that is the first is Bob's, and one that is the second
// is Carol's. A cell has the result of the first, that of the second, and who is signed in
// afterwards. "no" is NotSignedIn, and then the Cloud was not asked to do it. "?" is either,
// where both go on at once: the call of the renewal has its token and leaves while the
// other gets the turn.
//
// While the first has the turn, the second waits for it. The points at which it has the turn
// are marked with a star. There are no others at which an operation can stand still: each
// is a wait for the turn, for the Cloud, for the keychain or for time.
//
// Three things hold for every pair, and the test looks at each: a request goes out in the
// era of its caller only, a change is made once at most and by the person who asked for
// it, and the only session that lives on at the Cloud is the one in the keychain.
const overlaps = `
first     stands still            | call      | renewal   | extend    | sign-in     | sign-out
call      before its turn         | ok ok ann | ok ok ann | ok ok ann | no ok carol | no ok -
call      with a token            | ok ok ann | ok ok ann | ok ok ann | no ok carol | no ok -
call      without a connection    | ok ok ann | ok ok ann | ok ok ann | no ok carol | no ok -
call      on its way              | ok ok ann | ok ok ann | ok ok ann | ok ok carol | ok ok -
call      waiting to repeat       | ok ok ann | ok ok ann | ok ok ann | no ok carol | no ok -
call      with a refused token    | ok ok ann | ok ok ann | ok ok ann | no ok carol | no ok -
renewal   asking the Cloud *      | ok ok ann | ok ok ann | ok ok ann | ?  ok carol | ?  ok -
renewal   waiting to repeat *     | ok ok ann | ok ok ann | ok ok ann | ?  ok carol | ?  ok -
renewal   writing the keychain *  | ok ok ann | ok ok ann | ok ok ann | ?  ok carol | ?  ok -
extend    before its turn         | ok ok ann | ok ok ann | ok ok ann | no ok carol | no ok -
extend    asking the Cloud *      | ok ok ann | ok ok ann | ok ok ann | ok ok carol | ok ok -
extend    waiting to repeat *     | ok ok ann | ok ok ann | ok ok ann | ok ok carol | ok ok -
extend    writing the keychain *  | ok ok ann | ok ok ann | ok ok ann | ok ok carol | ok ok -
sign-in   before its turn         | ok ok bob | ok ok bob | ok ok bob | ok ok bob   | ok ok bob
sign-in   asking the Cloud *      | ok no bob | ok no bob | ok no bob | ok ok carol | ok no bob
sign-in   waiting to repeat *     | ok no bob | ok no bob | ok no bob | ok ok carol | ok no bob
sign-in   writing the keychain *  | ok no bob | ok no bob | ok no bob | ok ok carol | ok no bob
sign-in   ending Ann's session *  | ok ok bob | ok ok bob | ok ok bob | ok ok carol | ok ok -
sign-out  before its turn         | ok ok -   | ok ok -   | ok ok -   | no ok carol | ok ok -
sign-out  writing the keychain *  | ok no -   | ok no -   | ok no -   | ok ok carol | ok ok -
sign-out  asking the Cloud *      | ok no -   | ok no -   | ok no -   | ok ok carol | ok ok -
sign-out  waiting to repeat *     | ok no -   | ok no -   | ok no -   | ok ok carol | ok ok -
`

// town is a Cloud with several people and sessions, and the keychain of the computer. An
// operation can be made to stand still in it.
type town struct {
	mu       sync.Mutex
	made     int
	person   map[string]string // of each session that lives
	access   map[string]string // the session of an access token
	renewal  map[string]string // the session of a renewal token
	projects []string          // who made which
	wrong    []string
	kept     Session

	at      string // the point at which the next one stands still
	reached bool
	goOn    chan struct{}
	busy    string // the call that gets too_many once
}

// pass stands still when this is the point.
func (c *town) pass(ctx context.Context, point string) error {
	c.mu.Lock()
	stop := c.at == point
	if stop {
		c.at, c.reached = "", true
	}
	c.mu.Unlock()
	if !stop {
		return nil
	}
	select {
	case <-c.goOn:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *town) RoundTrip(req *http.Request) (*http.Response, error) {
	call := req.URL.Path[strings.LastIndexByte(req.URL.Path, '/')+1:]
	trace := httptrace.ContextClientTrace(req.Context())
	if trace != nil {
		trace.GetConn("cloud.example:443")
	}
	if err := c.pass(req.Context(), "connect "+call); err != nil {
		return nil, err
	}
	mine, given := req.Context().Value(began{}).(*era)
	if trace != nil {
		trace.GotConn(httptrace.GotConnInfo{})
		// The end of the era and the headers cannot be at the same time. So what was over
		// before has to be stopped now, also where two operations go on at once.
		late := given && req.Header.Get("Authorization") != "" && mine.over()
		trace.WroteHeaders()
		if err := req.Context().Err(); err != nil {
			return nil, err
		}
		if late {
			c.mu.Lock()
			c.wrong = append(c.wrong, call+" went out after its era")
			c.mu.Unlock()
		}
	}
	if err := c.pass(req.Context(), "ask "+call); err != nil {
		return nil, err
	}
	w := httptest.NewRecorder()
	c.mu.Lock()
	if c.busy == call {
		c.busy = ""
		rpc.WriteError(w, Failure(TooMany, "", nil))
	} else {
		c.answer(w, req, call)
	}
	c.mu.Unlock()
	if err := c.pass(req.Context(), "answer "+call); err != nil {
		return nil, err
	}
	return w.Result(), nil
}

func (c *town) answer(w http.ResponseWriter, req *http.Request, call string) {
	var err error
	switch call {
	case "Exchange":
		handle(w, req, func(in *cloudv1beta1.ExchangeRequest) (*cloudv1beta1.ExchangeResponse, error) {
			c.made++
			session := fmt.Sprint("session", c.made)
			c.person[session] = in.GetIdToken()
			return &cloudv1beta1.ExchangeResponse{Tokens: c.tokens(session), Person: &cloudv1beta1.Person{Id: in.GetIdToken()}}, nil
		})
	case "Renew":
		handle(w, req, func(in *cloudv1beta1.RenewRequest) (*cloudv1beta1.RenewResponse, error) {
			session, err := c.use(in.GetRenewalToken())
			if err != nil {
				return nil, err
			}
			return &cloudv1beta1.RenewResponse{Tokens: c.tokens(session)}, nil
		})
	case "Extend":
		handle(w, req, func(in *cloudv1beta1.ExtendRequest) (*cloudv1beta1.ExtendResponse, error) {
			session, err := c.use(in.GetRenewalToken())
			if err == nil && c.person[session] != in.GetIdToken() {
				err = Failure(ProofRefused, "", nil)
			}
			if err != nil {
				return nil, err
			}
			return &cloudv1beta1.ExtendResponse{Tokens: c.tokens(session)}, nil
		})
	case "SignOut":
		handle(w, req, func(in *cloudv1beta1.SignOutRequest) (*cloudv1beta1.SignOutResponse, error) {
			delete(c.person, c.renewal[in.GetRenewalToken()])
			return &cloudv1beta1.SignOutResponse{}, nil
		})
	case "CreateProject":
		person, given := c.person[c.access[strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ")]]
		if !given {
			err = Failure(NotSignedIn, "", nil)
			break
		}
		handle(w, req, func(in *cloudv1beta1.CreateProjectRequest) (*cloudv1beta1.CreateProjectResponse, error) {
			c.projects = append(c.projects, person+" made "+in.GetName())
			return &cloudv1beta1.CreateProjectResponse{Project: &cloudv1beta1.Project{Id: "p1", Name: "n"}, Change: &cloudv1beta1.Change{}}, nil
		})
	default:
		err = errors.New("no such call")
	}
	if err != nil {
		rpc.WriteError(w, err)
	}
}

// handle answers one call in the binding of the contract.
func handle[Req, Res any, PReq interface {
	*Req
	proto.Message
}, PRes interface {
	*Res
	proto.Message
}](w http.ResponseWriter, req *http.Request, answer func(PReq) (PRes, error)) {
	rpc.Unary("service", "method", func(_ context.Context, in PReq) (PRes, error) { return answer(in) }).Handler.ServeHTTP(w, req)
}

// use takes a renewal token, which works once. The second time ends the session.
func (c *town) use(token string) (string, error) {
	session := strings.TrimPrefix(c.renewal[token], "used ")
	if _, lives := c.person[session]; !lives || session != c.renewal[token] {
		delete(c.person, session)
		return "", Failure(NotSignedIn, "", nil)
	}
	c.renewal[token] = "used " + session
	return session, nil
}

func (c *town) tokens(session string) *cloudv1beta1.Tokens {
	c.made++
	access, renewal := fmt.Sprint("access", c.made), fmt.Sprint("renewal", c.made)
	c.access[access], c.renewal[renewal] = session, session
	now := time.Now().UnixMilli()
	return &cloudv1beta1.Tokens{AccessToken: access, RenewalToken: renewal, ServerTimeMs: now, AccessEndsAtMs: now + 300_000, SessionEndsAtMs: now + 86_400_000}
}

func (c *town) Load(context.Context) (Session, error) { return c.kept, nil }

func (c *town) Save(ctx context.Context, s Session) error {
	if err := c.pass(ctx, "save"); err != nil {
		return err
	}
	c.kept = s
	return nil
}

// slow stands still where a method waits for its turn: after it noted its era.
type slow struct {
	context.Context
	town *town
}

func (s slow) Done() <-chan struct{} {
	_ = s.town.pass(s.Context, "turn")
	return s.Context.Done()
}

func TestOverlaps(t *testing.T) {
	rows := strings.Split(strings.TrimSpace(overlaps), "\n")
	seconds := strings.Split(rows[0], "|")[1:]
	for _, row := range rows[1:] {
		cells := strings.Split(row, "|")
		first, point, _ := strings.Cut(strings.TrimSpace(cells[0]), " ")
		point = strings.TrimSpace(point)
		if len(cells) != 6 {
			t.Fatalf("%q", row)
		}
		for i, second := range seconds {
			second = strings.TrimSpace(second)
			t.Run(first+" "+point+", then "+second, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) { overlap(t, first, point, second, strings.Fields(cells[i+1])) })
			})
		}
	}
}

func overlap(t *testing.T, first, point, second string, want []string) {
	c := &town{person: map[string]string{}, access: map[string]string{}, renewal: map[string]string{}, goOn: make(chan struct{})}
	client, err := New(Options{Address: address, Credentials: c, Base: c})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.SignIn(t.Context(), "challenge", "ann", "computer"); err != nil {
		t.Fatal(err)
	}
	signer := client.signed.Transport.(*signer)
	next := signer.next
	signer.next = tripper(func(req *http.Request) (*http.Response, error) {
		if err := c.pass(req.Context(), "token"); err != nil {
			return nil, err
		}
		return next.RoundTrip(req)
	})
	client.signed.Transport = tripper(func(req *http.Request) (*http.Response, error) {
		if err := c.pass(req.Context(), "noted"); err != nil {
			return nil, err
		}
		return signer.RoundTrip(req)
	})
	forget := func() {
		c.mu.Lock()
		delete(c.access, c.kept.AccessToken)
		c.mu.Unlock()
	}
	run := func(what, name string) error {
		ctx := slow{t.Context(), c}
		switch what {
		case "renewal":
			forget() // The token is refused, so this call needs a new one.
			fallthrough
		case "call":
			_, err := client.Projects.CreateProject(t.Context(), &cloudv1beta1.CreateProjectRequest{OperationId: name, Name: name})
			return err
		case "extend":
			c.mu.Lock()
			proof := c.kept.PersonID
			c.mu.Unlock()
			return client.Extend(ctx, proof)
		case "sign-in":
			person, err := client.SignIn(ctx, "challenge", name, "computer")
			if err == nil && person.GetId() != name {
				err = fmt.Errorf("%s is signed in as %s", name, person.GetId())
			}
			return err
		case "sign-out":
			return client.SignOut(ctx)
		}
		return errors.New("no such operation")
	}

	wire := map[string]string{"call": "CreateProject", "renewal": "Renew", "extend": "Extend", "sign-in": "Exchange", "sign-out": "SignOut"}[first]
	switch strings.TrimSuffix(point, " *") {
	case "before its turn":
		if c.at = "turn"; first == "call" {
			c.at = "noted"
		}
	case "with a token":
		c.at = "token"
	case "without a connection":
		c.at = "connect " + wire
	case "asking the Cloud":
		c.at = "ask " + wire
	case "on its way":
		c.at = "answer " + wire
	case "with a refused token":
		forget()
		c.at = "answer " + wire
	case "writing the keychain":
		c.at = "save"
	case "ending Ann's session":
		c.at = "ask SignOut"
	case "waiting to repeat":
		c.busy = wire
	default:
		t.Fatalf("no such point: %q", point)
	}
	results := [2]error{}
	var both sync.WaitGroup
	both.Go(func() { results[0] = run(first, "bob") })
	synctest.Wait()
	if !c.reached && (c.busy != "" || c.at != "") {
		t.Fatal("the first did not come to its point")
	}
	if holds := len(client.keeper.turn) == 1; holds != strings.HasSuffix(point, "*") {
		t.Fatalf("the first has the turn: %v", holds)
	}
	both.Go(func() { results[1] = run(second, "carol") })
	synctest.Wait()
	close(c.goOn)
	both.Wait()

	person := c.kept.PersonID
	if person == "" {
		person = "-"
	}
	if person != want[2] {
		t.Errorf("%s is signed in, want %s", person, want[2])
	}
	for i, what := range []string{first, second} {
		got := map[bool]string{true: "ok", false: "no"}[results[i] == nil]
		if results[i] != nil && CodeOf(results[i]) != NotSignedIn || got != want[i] && want[i] != "?" {
			t.Errorf("the %s gives %v, want %s", what, results[i], want[i])
		}
		if what != "call" && what != "renewal" {
			continue
		}
		name, caller, made := []string{"bob", "carol"}[i], "ann", 0
		if i == 1 && strings.HasPrefix(point, "ending") {
			caller = "bob" // He was signed in already when it was called.
		}
		for _, project := range c.projects {
			if strings.HasSuffix(project, " made "+name) {
				if made++; project != caller+" made "+name {
					t.Errorf("%s, and %s asked for it", project, caller)
				}
			}
		}
		if (made == 1) != (got == "ok") || made > 1 {
			t.Errorf("the %s gives %s, and was done %d times", what, got, made)
		}
	}
	if len(c.wrong) > 0 {
		t.Errorf("%q", c.wrong)
	}
	alive := 0
	if c.kept != (Session{}) {
		alive = 1
	}
	if len(c.person) != alive || alive == 1 && c.person[c.renewal[c.kept.RenewalToken]] != c.kept.PersonID {
		t.Errorf("the sessions %v live, and %s has the kept one", c.person, person)
	}
	// Whoever is signed in can go on, and nobody else.
	if err := run("call", "later"); (err == nil) != (alive == 1) || !slices.Contains([]Code{"", NotSignedIn}, CodeOf(err)) {
		t.Errorf("a later call: %v", err)
	}
}

// Ann's call waits to be repeated when she signs out, and the Cloud does not hear of it
// before the time for the sign-out is over. Her token is still good there.
func TestNoRepeatAfterASignOutThatTheCloudDidNotHear(t *testing.T) {
	in(t, func(w *world) {
		w.before = func(call string) error {
			if call == "SignOut" {
				return errDial
			}
			return Failure(TooMany, "", &cloudv1beta1.Hint{RetryAfterMs: 5000})
		}
		called := make(chan error)
		go func() {
			_, err := w.client.Projects.CreateProject(w.Context(), &cloudv1beta1.CreateProjectRequest{OperationId: "x"})
			called <- err
		}()
		synctest.Wait()
		ctx, cancel := context.WithTimeout(w.Context(), 100*time.Millisecond)
		defer cancel()
		if err := w.client.SignOut(ctx); err == nil || w.access == "" {
			w.Fatal(err)
		}
		w.mu.Lock()
		w.before = nil
		w.mu.Unlock()
		if err := <-called; CodeOf(err) != NotSignedIn || w.count("CreateProject") != 1 || len(w.operations) != 0 {
			w.Errorf("%v, and the Cloud heard %q", err, w.calls)
		}
	})
}

// Bob signs in between two requests of one call, and what Ann measured is not his.
func TestTheRestOfManyRecords(t *testing.T) {
	in(t, func(w *world) {
		w.client = w.restart(address, tripper(func(req *http.Request) (*http.Response, error) {
			res, err := w.server.RoundTrip(req)
			if strings.HasSuffix(req.URL.Path, "SendProjectRecords") {
				if _, err := w.client.SignIn(w.Context(), "challenge", "proof", "computer"); err != nil {
					w.Error(err)
				}
			}
			return res, err
		}))
		records := make([]*cloudv1beta1.ProjectRecord, maxRecords+1)
		_, err := w.client.Usage.SendProjectRecords(w.Context(), &cloudv1beta1.SendProjectRecordsRequest{Records: records})
		if CodeOf(err) != NotSignedIn || w.count("SendProjectRecords") != 1 {
			w.Errorf("%v, and the Cloud heard %q", err, w.calls)
		}
	})
}

// Bob's sign-in fails while a call of Ann waits to be repeated. That call goes on.
func TestAFailedSignInStopsNoCall(t *testing.T) {
	in(t, func(w *world) {
		w.before = func(call string) error { return Failure(TooMany, "", &cloudv1beta1.Hint{RetryAfterMs: 5000}) }
		called := make(chan error)
		go func() {
			_, err := w.client.Projects.CreateProject(w.Context(), &cloudv1beta1.CreateProjectRequest{OperationId: "x"})
			called <- err
		}()
		synctest.Wait()
		w.mu.Lock()
		w.before = nil
		w.mu.Unlock()
		if _, err := w.client.SignIn(w.Context(), "challenge", "wrong", "computer"); CodeOf(err) != ProofRefused {
			w.Error(err)
		}
		if err := <-called; err != nil || w.operations["x"] != 1 {
			w.Error(err, w.calls)
		}
	})
}

// The Cloud does not end the session before. Whoever signs in now is no worse off.
func TestTheSessionBeforeCannotBeEnded(t *testing.T) {
	in(t, func(w *world) {
		w.before = func(call string) error {
			if call == "SignOut" {
				return errDial
			}
			return nil
		}
		if _, err := w.client.SignIn(w.Context(), "challenge", "proof", "computer"); err != nil || w.count("SignOut") != tries {
			w.Error(err, w.calls)
		}
		w.calls = nil
		w.who("")
		if w.count("SignOut") != 0 {
			w.Errorf("%q", w.calls)
		}
	})
}

// The transport sends a request again by itself, after its era. It reads the body anew, or
// for the first time when nothing had gone out.
func TestATransportThatSendsAgain(t *testing.T) {
	for _, read := range []bool{false, true} {
		in(t, func(w *world) {
			var request context.Context
			w.client = w.restart(address, tripper(func(req *http.Request) (*http.Response, error) {
				if !strings.HasSuffix(req.URL.Path, "CreateProject") {
					return w.server.RoundTrip(req)
				}
				request = req.Context()
				if read {
					if data, err := io.ReadAll(req.Body); err != nil || len(data) == 0 {
						w.Errorf("%q, %v", data, err)
					}
				}
				w.client.keeper.turnOver()
				body := req.Body
				if read {
					body, _ = req.GetBody()
				}
				if data, err := io.ReadAll(body); err == nil || len(data) != 0 {
					w.Errorf("read %v: it could be sent again", read)
				}
				return nil, errRead
			}))
			_, err := w.client.Projects.CreateProject(w.Context(), &cloudv1beta1.CreateProjectRequest{OperationId: "x"})
			if CodeOf(err) != NotSignedIn || request.Err() == nil {
				w.Errorf("%v, and the request is over: %v", err, request.Err())
			}
		})
	}
}

// The sign-out comes between the check and the body. What the Cloud makes of a request
// without its body is not the result of the call.
func TestARequestWithoutItsBody(t *testing.T) {
	in(t, func(w *world) {
		tries := 0
		w.client = w.restart(address, tripper(func(req *http.Request) (*http.Response, error) {
			tries++
			w.client.keeper.turnOver()
			return w.server.RoundTrip(req)
		}))
		if _, err := w.client.Projects.CreateProject(w.Context(), &cloudv1beta1.CreateProjectRequest{OperationId: "x"}); CodeOf(err) != NotSignedIn || tries != 1 || len(w.operations) != 0 {
			w.Errorf("%v after %d tries", err, tries)
		}
	})
}

// A sign-out while the body goes out does not break the request off in the middle.
func TestABodyGoesOutAsAWhole(t *testing.T) {
	in(t, func(w *world) {
		w.client = w.restart(address, tripper(func(req *http.Request) (*http.Response, error) {
			if _, err := io.ReadFull(req.Body, make([]byte, 1)); err != nil {
				w.Error(err)
			}
			w.client.keeper.turnOver()
			if rest, err := io.ReadAll(req.Body); err != nil || len(rest) == 0 {
				w.Errorf("%q, %v", rest, err)
			}
			whole, _ := proto.Marshal(&cloudv1beta1.CreateProjectResponse{Project: &cloudv1beta1.Project{Id: "p1", Name: "n"}, Change: &cloudv1beta1.Change{}})
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {rpc.ContentTypeProto}}, Body: io.NopCloser(bytes.NewReader(whole))}, nil
		}))
		if _, err := w.client.Projects.CreateProject(w.Context(), &cloudv1beta1.CreateProjectRequest{OperationId: "x"}); err != nil {
			w.Error(err)
		}
	})
}

func TestARequestIsLetGoAfterItsAnswer(t *testing.T) {
	in(t, func(w *world) {
		var request context.Context
		w.client = w.restart(address, tripper(func(req *http.Request) (*http.Response, error) {
			request = req.Context()
			return w.server.RoundTrip(req)
		}))
		if w.who(""); request.Err() == nil {
			w.Error("what belongs to the request stays for as long as the program runs")
		}
	})
}

// The program has just started, and the keychain has Ann. It cannot be read once, and that
// does not mean that nobody is there.
func TestASignInWithAKeychainThatCannotBeRead(t *testing.T) {
	in(t, func(w *world) {
		w.client = w.restart(address, w.server)
		ann := w.kept
		w.unreadable = errors.New("cannot read hush")
		if _, err := w.client.SignIn(w.Context(), "challenge", "proof", "computer"); !errors.Is(err, w.unreadable) || strings.Contains(err.Error(), "hush") {
			w.Error(err)
		}
		if err := w.client.Extend(w.Context(), "proof"); !errors.Is(err, w.unreadable) {
			w.Error(err)
		}
		if _, err := w.client.WhoAmI(w.Context()); !errors.Is(err, w.unreadable) {
			w.Error(err)
		}
		if w.kept != ann || len(w.calls) != 0 {
			w.Errorf("%v is kept, and the Cloud heard %q", w.kept, w.calls)
		}
		w.unreadable = nil
		if _, err := w.client.SignIn(w.Context(), "challenge", "proof", "computer"); err != nil {
			w.Fatal(err)
		}
		if got := fmt.Sprint(w.calls); got != "[Exchange SignOut]" || !slices.Equal(w.ended, []string{ann.RenewalToken}) {
			w.Errorf("the Cloud heard %s and ended %q", got, w.ended)
		}
	})
}

// A call has its connection and waits there, and it has no body that could stop it. This is
// real HTTP/2. The hook of the caller holds the request where the transport waits for its
// turn to write the headers.
func TestACallWithoutABodyThatWaitsOnItsConnection(t *testing.T) {
	heard := make(chan string, 9)
	cloud := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		heard <- fmt.Sprint(req.ProtoMajor, " ", req.URL.Path[strings.LastIndexByte(req.URL.Path, '/')+1:])
	}))
	cloud.EnableHTTP2 = true
	cloud.StartTLS()
	defer cloud.Close()
	at, err := CanonicalAddress(cloud.URL)
	if err != nil {
		t.Fatal(err)
	}
	kept := Session{Address: at, PersonID: "ann", AccessToken: "access", AccessEnds: time.Now().Add(time.Hour), RenewalToken: "renewal", Ends: time.Now().Add(time.Hour)}
	for _, over := range []bool{false, true} {
		client, err := New(Options{Address: at, Credentials: &chain{kept: kept}, Base: cloud.Client().Transport})
		if err != nil {
			t.Fatal(err)
		}
		ctx := httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) {
			if over {
				client.keeper.turnOver()
			}
		}})
		_, err = client.Projects.ListProjects(ctx, &cloudv1beta1.ListProjectsRequest{})
		if !over {
			if len(heard) != 1 { // The call is over, so nothing comes any more.
				t.Fatalf("the call did not reach the Cloud: %v", err)
			}
			if got := <-heard; got != "2 ListProjects" {
				t.Fatalf("the Cloud heard %q, and the call gave %v", got, err)
			}
			continue
		}
		if CodeOf(err) != NotSignedIn {
			t.Error(err)
		}
	}
	cloud.Close()
	if len(heard) != 0 {
		t.Errorf("the Cloud heard %q", <-heard)
	}
}

// The transport comes back with a request that had left, after the end of its era.
func TestARequestThatComesBack(t *testing.T) {
	in(t, func(w *world) {
		w.client = w.restart(address, tripper(func(req *http.Request) (*http.Response, error) {
			trace := httptrace.ContextClientTrace(req.Context())
			trace.GetConn("cloud.example:443")
			trace.GotConn(httptrace.GotConnInfo{})
			trace.WroteHeaders()
			w.client.keeper.turnOver()
			if err := req.Context().Err(); err != nil {
				w.Errorf("what is on its way is stopped: %v", err)
			}
			trace.GetConn("cloud.example:443")
			if req.Context().Err() == nil {
				w.Error("it can go out again")
			}
			return nil, req.Context().Err()
		}))
		if _, err := w.client.WhoAmI(w.Context()); CodeOf(err) != NotSignedIn {
			w.Error(err)
		}
	})
}

// The same with the transport of net/http: the connection is still being made.
func TestARequestThatWaitsForAConnection(t *testing.T) {
	heard := make(chan string, 9)
	tokens := &server{}
	cloud := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if strings.HasSuffix(req.URL.Path, "Exchange") {
			tokens.mark = time.Now().Add(time.Hour)
			handle(w, req, func(*cloudv1beta1.ExchangeRequest) (*cloudv1beta1.ExchangeResponse, error) {
				return &cloudv1beta1.ExchangeResponse{Tokens: tokens.tokens(), Person: &cloudv1beta1.Person{Id: "ann"}}, nil
			})
			return
		}
		heard <- req.URL.Path
		_, _ = io.Copy(io.Discard, req.Body)
	}))
	defer cloud.Close()
	dialing, dial := make(chan struct{}, 9), make(chan struct{}, 9)
	dial <- struct{}{}
	dial <- struct{}{}
	base := &http.Transport{DisableKeepAlives: true}
	base.DialContext = func(_ context.Context, network, at string) (net.Conn, error) {
		dialing <- struct{}{}
		<-dial
		return net.Dial(network, at)
	}
	client, err := New(Options{Address: cloud.URL, Credentials: &chain{}, Base: base})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.SignIn(t.Context(), "challenge", "proof", "computer"); err != nil {
		t.Fatal(err)
	}
	<-dialing
	if _, err := client.Projects.ListProjects(t.Context(), &cloudv1beta1.ListProjectsRequest{}); err != nil || len(heard) != 1 {
		t.Fatalf("a call without a pause: %v", err)
	}
	<-heard
	<-dialing
	called := make(chan error)
	go func() {
		_, err := client.Projects.CreateProject(t.Context(), &cloudv1beta1.CreateProjectRequest{OperationId: "x"})
		called <- err
	}()
	<-dialing
	client.keeper.turnOver()
	if err := <-called; CodeOf(err) != NotSignedIn {
		t.Error(err)
	}
	dial <- struct{}{}
	base.CloseIdleConnections()
	cloud.Close()
	if len(heard) != 0 {
		t.Errorf("the Cloud heard %s", <-heard)
	}
}
