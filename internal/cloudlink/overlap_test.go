package cloudlink

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloudlink/cloudlinktest"
	"github.com/arafathusayn/herdsman/sdk/cloud"
)

// This file runs everything that the link does against everything else. Each operation is
// stopped at each point where it asks something outside: the keychain, the note, the
// provider or the Cloud, before and after that has done its part. There it waits, or it
// fails, or the daemon dies. Meanwhile, or after that, comes another operation. What has to
// be true at the end is in stage.check, for all of them.

var errDead = errors.New("the daemon is dead")

const (
	ann = "ann@example.org"
	bob = "bob@example.org"
	// nobody has signed out, and gone has to sign in again.
	nobody = ""
	gone   = "ended"
)

// wire is everything outside of one daemon.
type wire struct {
	s    *stage
	mu   sync.Mutex
	dead bool
}

// stage is one run.
type stage struct {
	*testing.T
	name  string
	cloud *cloudlinktest.Cloud
	chain *chain
	paper *paper
	link  *Link
	wire  *wire

	mu      sync.Mutex
	persons map[string]string // by their nonces
	log     []string
	points  []string
	target  int // the point that something happens at, or -1
	mode    string
	reached chan struct{}
	release chan struct{}
	begun   chan struct{} // the other operation is under way, and whoever leaves has left
}

type personKey struct{}

// at is a point. held says that a lock of the link is held, and that nobody who waits for it
// lets the clock of the test go on.
func (w *wire) at(ctx context.Context, point string, held bool) error {
	w.mu.Lock()
	dead := w.dead
	w.mu.Unlock()
	if dead {
		return errDead
	}
	s := w.s
	s.mu.Lock()
	here := len(s.points)
	s.points = append(s.points, point)
	hit := here == s.target
	s.mu.Unlock()
	if !hit {
		return nil
	}
	defer close(s.reached)
	switch {
	case s.mode == "dies":
		w.mu.Lock()
		w.dead = true
		w.mu.Unlock()
		return errDead
	case s.mode == "fails":
		return errFault
	}
	s.reached <- struct{}{}
	if held {
		<-s.begun
		for range 1000 {
			runtime.Gosched() // The others come as far as they can.
		}
		return nil
	}
	select {
	case <-s.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (w *wire) Load(ctx context.Context, name string) (raw []byte, err error) {
	if err = w.at(ctx, "keychain load", false); err == nil {
		raw, err = w.s.chain.Load(ctx, name)
	}
	return raw, err
}

func (w *wire) Save(ctx context.Context, name string, secret []byte) error {
	return w.around(ctx, "keychain save", false, func() error { return w.s.chain.Save(ctx, name, secret) })
}

func (w *wire) Delete(ctx context.Context, name string) error {
	return w.around(ctx, "keychain delete", false, func() error { return w.s.chain.Delete(ctx, name) })
}

func (w *wire) Write(ctx context.Context, note Note) error {
	return w.around(context.Background(), "note", true, func() error { return w.s.paper.Write(ctx, note) })
}

func (w *wire) Read() (Note, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.dead {
		return Note{}, errDead
	}
	return w.s.paper.Read()
}

func (w *wire) around(ctx context.Context, point string, held bool, do func() error) error {
	if err := w.at(ctx, "before "+point, held); err != nil {
		return err
	}
	if err := do(); err != nil {
		return err
	}
	return w.at(ctx, "after "+point, held)
}

func (w *wire) RoundTrip(req *http.Request) (res *http.Response, err error) {
	err = w.around(req.Context(), req.URL.Path[strings.LastIndexByte(req.URL.Path, '/')+1:], false, func() error {
		res, err = w.s.cloud.RoundTrip(req)
		return err
	})
	if err != nil {
		return nil, err
	}
	return res, nil
}

func (w *wire) Prove(ctx context.Context, _ Provider, nonce string, with Dialog) (Proof, error) {
	with.Show("https://id.example/authorize")
	if err := w.at(ctx, "sign-in at the provider", false); err != nil {
		return Proof{}, err
	}
	w.s.mu.Lock()
	defer w.s.mu.Unlock()
	person := w.s.persons[nonce]
	return Proof{Subject: person, Email: person, IDToken: cloudlinktest.Token(person, nonce, time.Now()), Grant: Grant{Renewal: "google-refresh " + person, Nonce: nonce}}, nil
}

func (w *wire) Renew(ctx context.Context, _ Provider, grant Grant) (Proof, error) {
	if err := w.at(ctx, "renewal at the provider", false); err != nil {
		return Proof{}, err
	}
	person := strings.TrimPrefix(grant.Renewal, "google-refresh ")
	return Proof{Subject: person, Email: person, IDToken: cloudlinktest.Token(person, "", time.Now()), Grant: grant}, nil
}

func (s *stage) start() {
	s.wire = &wire{s: s}
	s.link = New(Ports{Prover: s.wire, Vault: s.wire, Notes: s.wire, Issuer: issuer, Now: time.Now, Base: s.wire, Log: func(format string, args ...any) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.log = append(s.log, fmt.Sprintf(format, args...))
	}})
}

func (s *stage) restart() {
	s.link.Close()
	s.start()
}

// outcome is how an operation ended.
type outcome struct {
	err  error
	who  Who
	left Left
}

// operation is one thing that a person or the scheduler does. after says who is signed in
// when it has worked.
type operation struct {
	run   func(context.Context, *stage, *Link) outcome
	after func(before string) string
}

func signsIn(person string) operation {
	return operation{func(ctx context.Context, s *stage, l *Link) outcome {
		ctx = context.WithValue(ctx, personKey{}, person)
		began, err := l.Begin(ctx, here, "")
		if err != nil {
			return outcome{err: err}
		}
		got, err := l.Finish(ctx, began.Attempt, "")
		return outcome{err: err, who: got.Who}
	}, func(string) string { return person }}
}

var (
	same     = func(before string) string { return before }
	signsOut = operation{func(ctx context.Context, _ *stage, l *Link) outcome {
		left, err := l.Logout(ctx)
		return outcome{err: err, left: left}
	}, func(string) string { return nobody }}
	asks = operation{func(ctx context.Context, _ *stage, l *Link) outcome {
		got, err := l.WhoAmI(ctx)
		return outcome{err: err, who: got}
	}, same}
	ticks = operation{func(_ context.Context, _ *stage, l *Link) outcome {
		l.Tick()
		for working := true; working; {
			time.Sleep(time.Second)
			l.mu.Lock()
			working = l.working
			l.mu.Unlock()
		}
		return outcome{}
	}, same}
	waits = operation{func(context.Context, *stage, *Link) outcome { return outcome{} }, same}
)

// firsts are the operations that are stopped, each with what was there before.
var firsts = map[string]struct {
	before string
	since  func(*stage)
	op     operation
}{
	"the first sign-in":              {nobody, func(*stage) {}, signsIn(ann)},
	"a sign-in over their own":       {ann, func(*stage) {}, signsIn(ann)},
	"a sign-in over one that ended":  {gone, func(*stage) { time.Sleep(25 * time.Hour) }, signsIn(bob)},
	"a sign-in that is not allowed":  {ann, func(*stage) {}, signsIn(bob)},
	"a sign-out":                     {ann, func(*stage) {}, signsOut},
	"a question":                     {ann, func(*stage) { time.Sleep(time.Hour) }, asks},
	"another day":                    {ann, func(*stage) { time.Sleep(13 * time.Hour) }, ticks},
	"the end of a session":           {gone, func(*stage) { time.Sleep(25 * time.Hour) }, ticks},
	"the end of an earlier sign-out": {nobody, (*stage).signedOutOffline, ticks},
	"a sign-in beside a sign-out":    {nobody, (*stage).signedOutOffline, signsIn(ann)},
}

func (s *stage) signedOutOffline() {
	s.cloud.Down(true)
	if left, err := s.link.Logout(s.Context()); err != nil || left.Unfinished == nil {
		s.fatal("sign out offline: %+v, %v", left, err)
	}
	s.cloud.Down(false)
}

func (s *stage) fatal(format string, args ...any) {
	s.Helper()
	s.T.Fatalf("%s: %s\nlog %q", s.name, fmt.Sprintf(format, args...), s.log)
}

// setting puts a stage up with somebody signed in, or nobody.
func setting(t *testing.T, name, first string) *stage {
	s := &stage{T: t, name: name, target: -1, chain: &chain{items: map[string][]byte{}}, paper: &paper{}, persons: map[string]string{},
		reached: make(chan struct{}), release: make(chan struct{}), begun: make(chan struct{})}
	s.cloud = &cloudlinktest.Cloud{Address: here, Now: time.Now, SignInSettings: cloudlinktest.SignInSettings{Issuer: issuer, ClientID: "client", Domain: "example.org"}}
	s.cloud.Challenged = func(ctx context.Context, challenge string) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.persons[cloud.Nonce(here, challenge)], _ = ctx.Value(personKey{}).(string)
	}
	s.start()
	if first != "the first sign-in" {
		if got := signsIn(ann).run(t.Context(), s, s.link); got.err != nil {
			s.fatal("the sign-in of before: %v", got.err)
		}
	}
	synctest.Wait()
	firsts[first].since(s)
	synctest.Wait()
	s.points = nil
	return s
}

// is sees that the stop is where it was meant to be.
func (s *stage) is(point string) {
	s.Helper()
	s.mu.Lock()
	at := s.points[s.target]
	s.mu.Unlock()
	if at != point {
		s.fatal("this is %s", at)
	}
}

// check says what has to be true after everything: who may be signed in, and that this is
// so here, at the Cloud, in the keychain and in the note, now and after a restart. lost is
// for a session that the Cloud made and whose answer never came.
func (s *stage) check(may []string, lost bool) {
	s.Helper()
	state := func(when string) string {
		s.Helper()
		got, err := s.link.WhoAmI(s.Context())
		is := map[State]string{SignedOut: nobody, SignedIn: got.Email, Ended: gone}[got.State]
		if left := time.Until(got.Ends); err != nil || got.State == SignedIn && (got.Email == "" || got.Doubt != nil || left <= 0 || left > 24*time.Hour) {
			s.fatal("%s: %+v, %v", when, got, err)
		}
		return is
	}
	is := state("at once")
	if !slices.Contains(may, is) {
		s.fatal("%q is signed in, and not one of %q", is, may)
	}
	settled := func(when string) {
		s.Helper()
		var want []string
		items := 0
		if is != nobody && is != gone {
			want, items = []string{is}, 1
		}
		open := s.cloud.Open()
		if lost && len(open) == len(want)+1 {
			open = slices.DeleteFunc(open, func(who string) bool { return !slices.Contains(want, who) })
			open = open[:min(len(open), len(want))]
		}
		if !slices.Equal(open, want) {
			s.fatal("%s: %q are open at the Cloud, not %q", when, open, want)
		}
		note := s.paper.note
		if len(s.chain.items) != items || len(note.Over) != 0 || (note.Login != "") != (is != nobody) {
			s.fatal("%s: %d items in the keychain, not %d, and the note is %+v", when, len(s.chain.items), items, note)
		}
		if items == 1 && s.chain.items["cloud/"+here+"/"+note.Login] == nil {
			s.fatal("%s: the item is not the one of the note", when)
		}
	}
	later := func(long time.Duration) {
		for end := time.Now().Add(long); time.Now().Before(end); {
			s.link.Tick()
			time.Sleep(time.Minute)
		}
		synctest.Wait()
	}
	later(20 * time.Minute)
	settled("after a while")
	s.restart()
	if now := state("after a restart"); now != is {
		s.fatal("after a restart it is %q and not %q", now, is)
	}
	time.Sleep(12 * time.Hour)
	later(5 * time.Minute)
	if now := state("on the next day"); now != is {
		s.fatal("on the next day it is %q and not %q", now, is)
	}
	settled("on the next day")
	for _, secret := range append(s.cloud.Secrets(), "google-refresh") {
		if strings.Contains(strings.Join(s.log, "\n"), secret) {
			s.fatal("a secret is in the log")
		}
	}
}

// after says who is signed in after an operation.
func (o operation) result(before string, got outcome) string {
	if got.err != nil {
		return before
	}
	return o.after(before)
}

func orGone(also bool, may ...string) []string {
	if also && slices.ContainsFunc(may, func(who string) bool { return who != nobody }) {
		return append(may, gone)
	}
	return may
}

func TestEveryOperationBesideEveryOther(t *testing.T) {
	seconds := map[string]operation{
		"Ann signs in": signsIn(ann), "Bob signs in": signsIn(bob), "a sign-out": signsOut, "a question": asks, "the scheduler": ticks,
		"the daemon stops": waits, "the caller goes away": waits,
	}
	afterwards := map[string]operation{"nothing": waits, "Ann signs in": signsIn(ann), "Bob signs in": signsIn(bob), "a sign-out": signsOut}
	for first, f := range firsts {
		t.Run(first, func(t *testing.T) {
			// Without a stop this finds the points, and shows that it works.
			var points []string
			synctest.Test(t, func(t *testing.T) {
				s := setting(t, first, first)
				got := f.op.run(t.Context(), s, s.link)
				if allowed := first != "a sign-in that is not allowed"; allowed != (got.err == nil) {
					s.fatal("%v", got.err)
				}
				synctest.Wait() // What comes after a sign-in has points too.
				points = slices.Clone(s.points)
				s.check([]string{f.op.result(f.before, got)}, false)
				s.link.Close()
			})
			if len(points) < 2 {
				t.Fatalf("points %q", points)
			}
			t.Logf("%d points: %s", len(points), strings.Join(points, ", "))
			// Up to this point, others stop a sign-in. It is the last write of the note.
			commit := slices.Index(points, "after keychain save") + 1
			for target, point := range points {
				// Two things cannot be repaired. Both are about tokens that nobody has kept: the
				// answer with them did not come, or the daemon ended before they were in the
				// keychain. A new session of that kind stays open at the Cloud until it ends by
				// itself. In one that was only prolonged, the person has to sign in again, because
				// the Cloud ends a session whose used up token comes once more.
				begins, unkept := strings.Contains(first, "sign-in"), point == "before keychain save"
				lost := point == "after Exchange"
				spent := point == "after Renew" || point == "after Extend"
				for second, op := range seconds {
					for mode, long := range map[string]time.Duration{"waits": 5 * time.Second, "hangs": 3 * time.Minute} {
						note := strings.HasSuffix(point, "note")
						if note && mode == "hangs" {
							continue
						}
						synctest.Test(t, func(t *testing.T) {
							s := setting(t, fmt.Sprintf("%s %s %s (%d), and %s", first, mode, point, target, second), first)
							s.target, s.mode = target, mode
							ctx, cancel := context.WithCancel(t.Context())
							defer cancel()
							one, two := make(chan outcome, 1), make(chan outcome, 1)
							link := s.link
							go func() { one <- f.op.run(ctx, s, link) }()
							<-s.reached
							s.is(point)
							go func() {
								stops := second == "the daemon stops"
								if stops || second == "the caller goes away" {
									cancel()
								}
								close(s.begun)
								if stops {
									link.Close()
								}
								two <- op.run(t.Context(), s, link)
							}()
							if !note {
								time.Sleep(long)
							}
							close(s.release)
							got, other := <-one, <-two
							if second == "the daemon stops" {
								s.start()
							}
							if begins && !note && target < commit && slices.Contains([]string{"Ann signs in", "Bob signs in", "a sign-out", "the daemon stops", "the caller goes away"}, second) && got.err == nil {
								s.fatal("it was not stopped")
							}
							// Whoever leaves at the last write of the note is heard before that, and not after.
							if leaves := second == "the daemon stops" || second == "the caller goes away"; begins && leaves && note && target >= commit && target <= commit+1 && first != "a sign-in that is not allowed" && (got.err == nil) != (target > commit) {
								s.fatal("the answer is %v", got.err)
							}
							if first == "a question" && second == "a sign-out" && got.who.State == SignedIn {
								s.fatal("after the sign-out the answer is %+v", got.who)
							}
							// What is asked for the person stops, so the sign-out need not wait for it. Only a
							// change of the tokens goes on for a while.
							if (first == "a question" || first == "another day") && (mode == "waits" || point == "renewal at the provider") && other.left.Unfinished != nil {
								s.fatal("the sign-out is not finished: %v", other.left.Unfinished)
							}
							for _, who := range []Who{got.who, other.who} {
								if who.State == SignedIn && (who.Email != ann && who.Email != bob || who.Ends.IsZero()) {
									s.fatal("an answer is %+v", who)
								}
							}
							s.check(orGone(mode == "hangs" && (spent || unkept && !begins && second == "the daemon stops"), op.result(f.op.result(f.before, got), other)), lost && mode == "hangs")
							s.link.Close()
						})
					}
				}
				for second, op := range afterwards {
					for _, mode := range []string{"fails", "dies"} {
						synctest.Test(t, func(t *testing.T) {
							s := setting(t, fmt.Sprintf("%s %s %s (%d), and then %s", first, mode, point, target, second), first)
							s.target, s.mode = target, mode
							got := f.op.run(t.Context(), s, s.link)
							<-s.reached
							s.is(point)
							may := []string{f.op.result(f.before, got)}
							if mode == "dies" {
								// Nobody got an answer, so both are right.
								may = []string{f.before, f.op.after(f.before)}
								if first == "a sign-in that is not allowed" {
									may = may[:1]
								}
								s.restart()
							}
							other := op.run(t.Context(), s, s.link)
							for i, before := range may {
								may[i] = op.result(before, other)
							}
							unkept := unkept && mode == "dies"
							s.check(orGone(spent || unkept && !begins, may...), lost || unkept && begins)
							s.link.Close()
						})
					}
				}
				if t.Failed() {
					return
				}
			}
		})
	}
}
