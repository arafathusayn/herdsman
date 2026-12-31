package daemon

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/identity"
	"github.com/arafathusayn/herdsman/internal/identity/oidctest"
	"github.com/arafathusayn/herdsman/internal/usage"
	"github.com/arafathusayn/herdsman/internal/usage/tools"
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
				if err := store.SignInUsage(c, "acme", store.UsagePerson{Issuer: p.URL, Subject: who, Email: who, Client: client, SignIn: rand.Text(), SignedIn: time.Unix(1, 0)}); err != nil {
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

// waitingOutbox answers no look at the sign-in until end.
type waitingOutbox struct {
	usage.Outbox
	asked, end chan struct{}
}

func (o waitingOutbox) Binding(usage.Rules, string) (usage.Binding, error) {
	close(o.asked)
	<-o.end
	return usage.Binding{}, usage.ErrNoSignIn
}

// What was read before the sign-in changed goes nowhere after it, also while the
// keychain is still being cleaned, and while a message holds up the memory.
func TestARequestEndsWithItsSignIn(t *testing.T) {
	for name, change := range map[string]func(s *authHarness, p *oidctest.Provider){
		"the same person again": func(s *authHarness, p *oidctest.Provider) { s.mustLogIn(p, "acme") },
		"another person": func(s *authHarness, p *oidctest.Provider) {
			p.Be("bob@example.org", "example.org")
			s.mustLogIn(p, "acme")
		},
		"signed out": func(s *authHarness, _ *oidctest.Provider) { _, _ = s.Logout(context.Background(), nil) },
		"the sign-in ended": func(s *authHarness, p *oidctest.Provider) {
			s.inner.clock.Add(2 * time.Hour)
			p.End()
			_, _, _ = s.d.account("acme").Token(context.Background(), "")
		},
		"the sign-in ended and the database refuses it": func(s *authHarness, p *oidctest.Provider) {
			if err := s.d.ops.Read(func(c store.Conn) error {
				_, err := c.Exec("CREATE TRIGGER refuse BEFORE UPDATE OF ended ON usage_person BEGIN SELECT RAISE(ABORT, 'refused'); END")
				return err
			}); err != nil {
				t.Error(err)
			}
			s.inner.clock.Add(2 * time.Hour)
			p.End()
			if _, _, err := s.d.account("acme").Token(context.Background(), ""); err == nil || !strings.Contains(err.Error(), "refused") {
				t.Errorf("the error of the database is lost: %v", err)
			}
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
			asked := make(chan struct{})
			s.d.usage.group.Put("acme", usage.New(waitingOutbox{nil, asked, end}, usage.InRAM(), tools.All(), usage.Rules{Services: []string{"claude"}}, s.d.now))
			go func() { _, _ = s.d.usage.group.Reserve("claude") }()
			<-asked
			changed := make(chan struct{})
			go func() { defer close(changed); change(s, p) }()
			select {
			case <-over:
			case <-time.After(5 * time.Second):
				t.Error("the request goes on")
			}
			close(end)
			<-changed
			if n := s.waiting("acme"); n != 0 && !strings.HasPrefix(name, "the sign-in ended") {
				t.Errorf("%d wait", n)
			}
		})
	}
}

// crashed is a keychain that takes one more item, and then the daemon is gone.
type crashed struct {
	*oidctest.Keychain
	gone bool
}

func (k *crashed) Save(ctx context.Context, name string, secret []byte) error {
	if k.gone {
		return errors.New("the daemon is gone")
	}
	k.gone = true
	return k.Keychain.Save(ctx, name, secret)
}

// noDatabase is one that a sign-in does not reach any more.
type noDatabase struct{ peopleStore }

func (noDatabase) SignIn(context.Context, identity.Record) (identity.Deleted, error) {
	return identity.Deleted{}, errors.New("the daemon is gone")
}

// What a person said yes to in one sign-in does not go out under the next one, and
// not after a crash in the middle of it either.
func TestACrashDuringASignInSendsNothingOfBefore(t *testing.T) {
	for name, c := range map[string]struct {
		crash  func(a *identity.Account, k *oidctest.Keychain)
		state  string
		logsIn bool
	}{
		"after the keychain": {func(a *identity.Account, k *oidctest.Keychain) {
			a.Secrets, a.People = &crashed{Keychain: k}, noDatabase{a.People.(peopleStore)}
		}, "acme ended ada@example.org", false},
		"after the database": {func(*identity.Account, *oidctest.Keychain) {}, "acme signed_in ada@example.org", true},
	} {
		t.Run(name, func(t *testing.T) {
			s, p := newAuthHarness(t)
			sink := startReportSink(t, nil)
			s.reportsTo(sink.URL)
			s.d.cfg.HoldUsage = true // Only this daemon; the one after the crash sends.
			s.mustLogIn(p, "acme")
			agreeFor(t, s.d, "acme", "claude", sink.URL)
			s.report("acme", usage.Event{ID: "own", Name: usage.EventTokens, Service: "claude", Personal: true})
			c.crash(s.d.account("acme"), s.keychain)
			if _, err := s.logIn(p, "acme", ""); (err == nil) != c.logsIn {
				t.Fatal(err)
			}
			s.restart()
			if got := s.state(); got != c.state || s.open() != c.logsIn {
				t.Errorf("%s, open: %v", got, s.open())
			}
			if c.logsIn {
				s.waits.next(t) // The sender has looked.
			} else {
				s.mustLogIn(p, "acme")
				s.waits.next(t)
			}
			sink.mu.Lock()
			defer sink.mu.Unlock()
			if len(sink.reports) != 0 || s.waiting("acme") != 0 {
				t.Errorf("sent %q, %d wait", sink.reports, s.waiting("acme"))
			}
			if org := s.usage("acme").GetOrgs()[0]; len(org.GetPersonal()) != 0 {
				t.Errorf("a yes of before counts: %v", org.GetPersonal())
			}
		})
	}
}

func TestASignInWakesASenderThatStopped(t *testing.T) {
	s, p := newAuthHarness(t)
	var open atomic.Bool
	sink := startReportSink(t, func(w http.ResponseWriter) bool {
		if !open.Load() {
			w.WriteHeader(http.StatusForbidden)
		}
		return open.Load()
	})
	s.reportsTo(sink.URL)
	s.mustLogIn(p, "acme")
	first := s.waits.next(t)
	s.report("acme", usage.Event{ID: "1"})
	first.over <- time.Time{}
	s.waits.next(t) // It has stopped.
	open.Store(true)
	s.mustLogIn(p, "acme")
	s.waits.next(t)
	if n := s.waiting("acme"); n != 0 {
		t.Errorf("%d wait", n)
	}
}

// loads counts how often the keychain is read.
type loads struct {
	*oidctest.Keychain
	n atomic.Int64
}

func (k *loads) Load(ctx context.Context, name string) ([]byte, error) {
	k.n.Add(1)
	return k.Keychain.Load(ctx, name)
}

// A sender that finds the end of its sign-in itself waits after that, also when the
// database does not take the end and the next look would find it again.
func TestASenderThatCannotNoteTheEndOfItsSignInWaits(t *testing.T) {
	s, p := newAuthHarness(t)
	sink := startReportSink(t, nil)
	s.reportsTo(sink.URL+"/a", sink.URL+"/b")
	s.mustLogIn(p, "acme")
	first, second := s.waits.next(t), s.waits.next(t)
	keychain := &loads{Keychain: s.keychain}
	s.d.account("acme").Secrets = keychain
	s.report("acme", usage.Event{ID: "1"})
	if err := s.d.ops.Read(func(c store.Conn) error {
		_, err := c.Exec("CREATE TRIGGER refuse BEFORE UPDATE OF ended ON usage_person BEGIN SELECT RAISE(ABORT, 'refused'); END")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	s.inner.clock.Add(2 * time.Hour)
	p.End()
	first.over <- time.Time{}
	second.over <- time.Time{}
	for range 2 {
		if wait := s.waits.next(t); wait.long < time.Hour {
			t.Errorf("it waits %v only", wait.long)
		}
	}
	before := keychain.n.Load()
	select {
	case <-s.waits.begun:
		t.Error("a sender goes on")
	case <-time.After(300 * time.Millisecond):
	}
	if n := keychain.n.Load(); n != before || n > 4 {
		t.Errorf("the keychain was read %d times, then %d", before, n)
	}
	if n := s.waiting("acme"); n != 2 || s.keychain.Len() != 0 {
		t.Errorf("%d wait, %d items", n, s.keychain.Len())
	}
}
