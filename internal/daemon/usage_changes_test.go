package daemon

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/identity/oidctest"
	"github.com/arafathusayn/herdsman/internal/usage"
)

// The status is paused where it has the turn at the database, while a heartbeat
// wants it too.
func TestTheStatusAndTheHeartbeatDoNotWaitForEachOther(t *testing.T) {
	s, p := newAuthHarness(t)
	s.d.cfg.HoldUsage = true
	s.mustLogIn(p, "acme")
	paused, goOn := make(chan struct{}), make(chan struct{})
	pause := sync.OnceFunc(func() { close(paused); <-goOn })
	first := make(chan struct{}, 1)
	first <- struct{}{}
	s.telling.Store(new(func() {
		select {
		case <-first:
			pause()
		default:
		}
	}))
	both := make(chan string, 2)
	go func() { s.usage("acme"); both <- "the status" }()
	<-paused
	go func() { s.d.tidySignIns(); both <- "the heartbeat" }()
	// It waits for the database now, and must not keep the sign-ins from others.
	for until := time.Now().Add(300 * time.Millisecond); time.Now().Before(until); time.Sleep(time.Millisecond) {
		if !s.d.auth.mu.TryLock() {
			break
		}
		s.d.auth.mu.Unlock()
	}
	close(goOn)
	for range 2 {
		select {
		case <-both:
		case <-time.After(20 * time.Second):
			panic("the daemon hangs") // The end of the test would hang too.
		}
	}
}

// The person that a question names is the one whose revision it carries, however
// often somebody else signs in meanwhile.
func TestTheStatusIsOfOneSignIn(t *testing.T) {
	s, p := newAuthHarness(t)
	s.d.cfg.HoldUsage = true
	s.mustLogIn(p, "acme")
	client := func() (client string) {
		held, _, err := peopleStore{s.d, "acme"}.Read()
		if err != nil {
			t.Fatal(err)
		}
		return held.Client
	}()
	var whose sync.Map // the email of each revision
	note := func(c store.Conn) error {
		held, _, err := store.ReadUsagePerson(c, "acme")
		whose.Store(usage.Revision(held.SignIn, s.settings.Load().GetOrgs()["acme"].GetEndpoints()), held.Email)
		return err
	}
	if err := s.d.ops.Read(note); err != nil {
		t.Fatal(err)
	}
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			who := []string{"ada@example.org", "bob@example.org"}[i%2]
			if err := s.d.ops.Read(func(c store.Conn) error {
				if err := store.SignInUsage(c, "acme", store.UsagePerson{Issuer: p.URL, Subject: who, Email: who, Client: client, SignedIn: time.Unix(1, 0)}); err != nil {
					return err
				}
				return note(c)
			}); err != nil {
				t.Error(err)
				return
			}
		}
	}()
	for range 1500 {
		org := s.usage("acme").GetOrgs()[0]
		if email, _ := whose.Load(org.GetRevision()); email != org.GetEmail() {
			t.Errorf("the question names %s with a revision of %v", org.GetEmail(), email)
			break
		}
	}
	close(stop)
	<-done
}

// stuck is an address that takes a request and never answers it.
func stuck(t *testing.T) (address string, begun, over chan struct{}) {
	t.Helper()
	begun, over = make(chan struct{}, 99), make(chan struct{}, 99)
	sink := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		begun <- struct{}{}
		<-r.Context().Done()
		over <- struct{}{}
	}))
	t.Cleanup(func() { sink.CloseClientConnections(); sink.Close() })
	return sink.URL, begun, over
}

// stuckKeychain does not answer when something has to go.
type stuckKeychain struct {
	*oidctest.Keychain
	end chan struct{}
}

func (k stuckKeychain) Delete(ctx context.Context, name string) error {
	<-k.end
	return k.Keychain.Delete(ctx, name)
}

// What was read before the sign-in changed goes nowhere after it, also while the
// keychain is still being cleaned.
func TestARequestEndsWithItsSignIn(t *testing.T) {
	for name, change := range map[string]func(s *authHarness, p *oidctest.Provider){
		"the same person again": func(s *authHarness, p *oidctest.Provider) { s.mustLogIn(p, "acme") },
		"signed out":            func(s *authHarness, _ *oidctest.Provider) { _, _ = s.Logout(context.Background(), nil) },
		"the sign-in ended": func(s *authHarness, p *oidctest.Provider) {
			s.inner.clock.Add(2 * time.Hour)
			p.End()
			_, _, _ = s.d.account("acme").Token(context.Background(), "")
		},
	} {
		t.Run(name, func(t *testing.T) {
			s, p := newAuthHarness(t)
			address, begun, over := stuck(t)
			s.reportsTo(address)
			s.mustLogIn(p, "acme")
			first := s.waits.next(t)
			end := make(chan struct{})
			s.d.account("acme").Secrets = stuckKeychain{s.keychain, end}
			agreeFor(t, s.d, "acme", "claude", address)
			s.report("acme", usage.Event{ID: "own", Name: usage.EventTokens, Service: "claude", Personal: true})
			first.over <- time.Time{}
			<-begun
			changed := make(chan struct{})
			go func() { defer close(changed); change(s, p) }()
			select {
			case <-over:
			case <-time.After(5 * time.Second):
				t.Error("the request goes on")
			}
			close(end)
			<-changed
			if n := s.waiting("acme"); n != 0 && name != "the sign-in ended" {
				t.Errorf("%d wait", n)
			}
		})
	}
}
