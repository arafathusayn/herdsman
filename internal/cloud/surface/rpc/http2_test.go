package rpc_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"path"
	"sync"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/people"
	"github.com/arafathusayn/herdsman/internal/cloud/people/peopletest"
	"github.com/arafathusayn/herdsman/sdk/cloud"
	cloudv1beta1 "github.com/arafathusayn/herdsman/sdk/cloud/v1beta1"
)

// Go's transport sends a request again by itself, up to seconds later, when an HTTP/2 server
// refuses its stream. These tests make that wait happen between the client of the SDK and
// the real routes, and let the person change in it.

// refusals is how many streams are refused. The transport sends the first one again at
// once, and waits a second before it does so with the next.
const refusals = 2

// refusing speaks just enough HTTP/2 to refuse the streams of one connection, and then says
// that it goes away. It reads no header.
func refusing(conn net.Conn, refused chan<- struct{}) {
	defer conn.Close()
	const data, settings, reset, goAway, refusedStream = 0, 4, 3, 7, 7
	frame := func(kind, flags byte, stream uint32, body ...byte) {
		head := binary.BigEndian.AppendUint32(nil, uint32(len(body))<<8|uint32(kind))
		_, _ = conn.Write(append(binary.BigEndian.AppendUint32(append(head, flags), stream), body...))
	}
	frame(settings, 0, 0)
	if _, err := io.ReadFull(conn, make([]byte, len("PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n"))); err != nil {
		return
	}
	for seen := 0; ; {
		head := make([]byte, 9)
		if _, err := io.ReadFull(conn, head); err != nil {
			return
		}
		size := int64(binary.BigEndian.Uint32(head) >> 8)
		if _, err := io.CopyN(io.Discard, conn, size); err != nil {
			return
		}
		switch kind, stream := head[3], binary.BigEndian.Uint32(head[5:]); {
		case kind == settings && head[4] == 0:
			frame(settings, 1, 0)
		case kind == 1: // the headers of a request
			frame(reset, 0, stream, 0, 0, 0, refusedStream)
			if seen++; seen == refusals {
				frame(goAway, 0, 0, append(binary.BigEndian.AppendUint32(nil, stream), 0, 0, 0, data)...)
				refused <- struct{}{}
			}
		}
	}
}

// arrival is a request as the server saw it.
type arrival struct {
	method string
	whole  bool
	major  int
}

// line is the way between a client and the routes, over TLS and HTTP/2.
type line struct {
	s       *site
	address string
	base    *http.Transport
	refused chan struct{}
	// answered runs when an answer is made and before it goes out.
	answered func(method string)

	mu       sync.Mutex
	arrivals []arrival
}

func (l *line) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	l.mu.Lock()
	l.arrivals = append(l.arrivals, arrival{path.Base(r.URL.Path), err == nil, r.ProtoMajor})
	l.mu.Unlock()
	if err != nil {
		return
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	answer := httptest.NewRecorder()
	l.s.guard.ServeHTTP(answer, r)
	if l.answered != nil {
		l.answered(path.Base(r.URL.Path))
	}
	maps.Copy(w.Header(), answer.Header())
	w.WriteHeader(answer.Code)
	_, _ = w.Write(answer.Body.Bytes())
}

// count says how many requests for a method came as a whole, and how many only began.
func (l *line) count(method string) (whole, begun int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, a := range l.arrivals {
		switch {
		case a.major != 2:
			l.s.t.Errorf("%s came over HTTP/%d", a.method, a.major)
		case a.method == method && a.whole:
			whole++
		case a.method == method:
			begun++
		}
	}
	return whole, begun
}

// newLine refuses the streams of the first connection when refuse says so. Every other
// connection goes to the server as it is.
func newLine(s *site, refuse bool) *line {
	l := &line{s: s, refused: make(chan struct{}, 1)}
	server := httptest.NewUnstartedServer(l)
	server.EnableHTTP2 = true
	server.StartTLS()
	s.t.Cleanup(server.Close)
	l.base = server.Client().Transport.(*http.Transport).Clone()
	l.base.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return new(net.Dialer).DialContext(ctx, network, server.Listener.Addr().String())
	}
	s.t.Cleanup(l.base.CloseIdleConnections)
	l.address = server.URL
	if !refuse {
		return l
	}
	front, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: server.TLS.Certificates, NextProtos: []string{"h2"}})
	noError(s.t, err)
	s.t.Cleanup(func() { _ = front.Close() })
	go func() {
		if conn, err := front.Accept(); err == nil {
			refusing(conn, l.refused)
		}
	}()
	var once sync.Once
	direct := l.base.DialContext
	l.base.DialContext = func(ctx context.Context, network, address string) (conn net.Conn, err error) {
		once.Do(func() { conn, err = new(net.Dialer).DialContext(ctx, network, front.Addr().String()) })
		if conn != nil || err != nil {
			return conn, err
		}
		return direct(ctx, network, address)
	}
	return l
}

// memory keeps the session of one client.
type memory struct {
	mu sync.Mutex
	s  cloud.Session
}

func (m *memory) Load(context.Context) (cloud.Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.s, nil
}

func (m *memory) Save(_ context.Context, s cloud.Session) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.s = s
	return nil
}

// client is one of the SDK in which the admin is signed in.
func (l *line) client() *cloud.Client {
	l.s.t.Helper()
	tokens, now := l.s.tokens["admin"], time.Now()
	c, err := cloud.New(cloud.Options{Address: l.address, Base: l.base, Credentials: &memory{s: cloud.Session{
		Address: l.address, PersonID: l.s.ids["admin"], AccessToken: tokens.Access, RenewalToken: tokens.Renewal,
		AccessEnds: now.Add(time.Hour), Ends: now.Add(24 * time.Hour),
	}}})
	noError(l.s.t, err)
	return c
}

// remove starts the removal of the target, and gives its result.
func (l *line) remove(c *cloud.Client) <-chan error {
	done := make(chan error, 1)
	go func() {
		_, err := c.People.RemovePerson(l.s.t.Context(), &cloudv1beta1.RemovePersonRequest{OperationId: cloud.NewOperation(), PersonId: l.s.ids["target"]})
		done <- err
	}()
	return done
}

func (l *line) wait(what string, on <-chan struct{}) {
	l.s.t.Helper()
	select {
	case <-on:
	case <-time.After(20 * time.Second):
		l.s.t.Fatal("no", what)
	}
}

// removals is how often the audit says that somebody removed the target.
func (s *site) removals() (n int) {
	for _, e := range s.audit() {
		if e.Action == "person.remove" && e.Object == s.ids["target"] {
			n++
		}
	}
	return n
}

func (s *site) stillSignedIn(name string) bool {
	_, err := s.Authenticate(s.t.Context(), s.tokens[name].Access)
	if err != nil && !errors.Is(err, people.ErrNotSignedIn) {
		s.t.Error(err)
	}
	return err == nil
}

func TestARefusedStreamIsSentAgain(t *testing.T) {
	s := full(t)
	l := newLine(s, true)
	noError(t, <-l.remove(l.client()))
	l.wait("refusal", l.refused)
	if whole, begun := l.count("RemovePerson"); whole != 1 || begun != 0 || s.removals() != 1 {
		t.Errorf("%d whole and %d begun requests, %d removals", whole, begun, s.removals())
	}
}

func TestNothingIsSentAgainForSomebodyWhoLeft(t *testing.T) {
	for name, leave := range map[string]func(*site, *cloud.Client) error{
		"a sign-out": func(s *site, c *cloud.Client) error { return c.SignOut(s.t.Context()) },
		"somebody else signs in": func(s *site, c *cloud.Client) error {
			challenge := s.Challenge()
			who, err := c.SignIn(s.t.Context(), challenge, s.Google.Token(s.Proof("bob", s.Home.Nonce(challenge))), peopletest.Computer)
			if err == nil && who.GetId() == s.ids["admin"] {
				err = errors.New("bob is the admin")
			}
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := full(t)
			l := newLine(s, true)
			c := l.client()
			done := l.remove(c)
			l.wait("refusal", l.refused)
			noError(t, leave(s, c))
			select {
			case err := <-done:
				wantCode(t, "the call of before", err, cloud.NotSignedIn)
			case <-time.After(20 * time.Second):
				t.Fatal("the call of before has no end")
			}
			time.Sleep(2 * time.Second) // longer than the transport waits
			whole, begun := l.count("RemovePerson")
			t.Logf("requests that only began: %d", begun)
			if whole != 0 || s.removals() != 0 {
				t.Errorf("%d whole requests, %d removals", whole, s.removals())
			}
			if out, _ := l.count("SignOut"); out != 1 || s.stillSignedIn("admin") {
				t.Errorf("%d sign-outs came, and the session that was left goes on: %v", out, s.stillSignedIn("admin"))
			}
		})
	}
}

// What the server has decided gets through, also when the person leaves in the meantime.
func TestACallThatArrivedGetsItsAnswer(t *testing.T) {
	s := full(t)
	l := newLine(s, false)
	begun, goOn := make(chan struct{}), make(chan struct{})
	l.answered = func(method string) {
		if method == "ListPeople" {
			close(begun)
			<-goOn
		}
	}
	c, done := l.client(), make(chan error, 1)
	go func() {
		res, err := c.People.ListPeople(t.Context(), &cloudv1beta1.ListPeopleRequest{PageSize: 1})
		if err == nil && len(res.GetPeople()) != 1 {
			err = errors.New("the answer is empty")
		}
		done <- err
	}()
	l.wait("request", begun)
	noError(t, c.SignOut(t.Context()))
	close(goOn)
	noError(t, <-done)
	l.count("ListPeople")
}
