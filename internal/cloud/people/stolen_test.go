package people_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/people"
	"github.com/arafathusayn/herdsman/internal/cloud/people/peopletest"
)

// stuck is a store that takes a write back, and in which an end waits for as long as its
// context lets it.
type stuck struct {
	people.Store
	free   bool
	tries  int             // How often an end was asked for.
	during func(people.Tx) // Runs before the write is taken back.
}

func (s *stuck) Write(ctx context.Context, fn func(context.Context, people.Tx) error) error {
	if s.free {
		return s.Store.Write(ctx, fn)
	}
	return s.Store.Write(ctx, func(ctx context.Context, tx people.Tx) error {
		err := fn(ctx, tx)
		if s.during != nil {
			s.during(tx)
		}
		return errors.Join(err, people.ErrUnavailable)
	})
}

func (s *stuck) Restrict(ctx context.Context, fn func(context.Context, people.Tx) error) error {
	s.tries++
	if s.free {
		return s.Store.Restrict(ctx, fn)
	}
	<-ctx.Done()
	return ctx.Err()
}

// theft is a sign-in of ann whose used token has come again, while the store could not end
// it. She has another sign-in, which nobody stole.
type theft struct {
	*peopletest.World
	store              *stuck
	used, next, second people.Tokens
	stream             context.Context
}

// steal runs the test in a bubble, because the store waits for real there.
func steal(t *testing.T, test func(*testing.T, *theft)) {
	synctest.Test(t, func(t *testing.T) {
		w, _ := world(t)
		h := &theft{World: w, used: w.SignIn("ann"), second: w.SignIn("ann")}
		var err error
		h.next, err = w.Renew(t.Context(), h.used.Renewal)
		w.OK(err)
		on := w.Fixture
		h.store = &stuck{Store: on.Store}
		on.Store = h.store
		w.Restart(on)
		who := w.Who(h.next)
		stream, done, err := w.Follow(t.Context(), who)
		w.OK(err)
		defer done()
		h.stream = stream
		h.store.during = func(tx people.Tx) {
			if err := w.Service.Confirm(tx, who); people.ReasonOf(err) != people.NoToken || stream.Err() == nil {
				t.Errorf("before the store has answered: %v, and the open answer: %v", err, stream.Err())
			}
		}
		asked, leave := context.WithCancel(t.Context())
		leave() // The caller does not decide about it.
		began := time.Now()
		// It is not their own time that was over.
		if _, err = w.Renew(asked, h.used.Renewal); !errors.Is(err, people.ErrUnavailable) || errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("whoever came with the used token hears %v", err)
		}
		if took := time.Since(began); took <= 0 || took > 5*time.Second {
			t.Errorf("the caller waited %v", took)
		}
		h.store.during = nil
		h.gone(t, "at once")
		test(t, h)
	})
}

// gone checks that the stolen sign-in counts for nothing, and that the other one does.
func (h *theft) gone(t *testing.T, when string) {
	t.Helper()
	for _, token := range []string{h.next.Renewal, h.used.Renewal} {
		if _, err := h.Renew(t.Context(), token); people.ReasonOf(err) != people.NoToken {
			t.Errorf("%s, a renewal: %v", when, err)
		}
	}
	if _, err := h.Authenticate(t.Context(), h.next.Access); people.ReasonOf(err) != people.NoToken {
		t.Errorf("%s, a request: %v", when, err)
	}
	if h.stream.Err() == nil {
		t.Errorf("%s, the open answer goes on", when)
	}
	if _, err := h.Authenticate(t.Context(), h.second.Access); err != nil {
		t.Errorf("%s, the other sign-in: %v", when, err)
	}
}

// restart is a new process on the same store, which works again.
func (h *theft) restart() {
	on := h.Fixture
	on.Store = h.store.Store
	h.Restart(on)
}

// The block is about a sign-in and not about a kind of token, so it holds for a session in a
// browser too, and it leaves the other sign-ins of the person alone.
func TestTheBlockOfAStolenSignInHoldsInABrowser(t *testing.T) {
	steal(t, func(t *testing.T, h *theft) {
		h.store.free = true
		other, err := begin(h.World, "ann").finish()
		h.OK(err)
		h.store.free = false
		const secret = "a session of the stolen sign-in"
		h.OK(h.store.Store.Write(t.Context(), func(_ context.Context, tx people.Tx) error {
			c, _, err := tx.Credential(sha256.Sum256([]byte(h.next.Access)))
			if err != nil {
				return err
			}
			c.Digest, c.Kind = sha256.Sum256([]byte(secret)), people.Browser
			return tx.SaveCredential(c)
		}))
		if _, err := h.AuthenticateBrowser(t.Context(), secret); people.ReasonOf(err) != people.NoToken {
			t.Errorf("the stolen sign-in in a browser: %v", err)
		}
		if _, err := h.AuthenticateBrowser(t.Context(), other.Secret); err != nil {
			t.Errorf("another session of ann: %v", err)
		}
		h.restart() // Without the block it would count, so this shows something.
		if _, err := h.AuthenticateBrowser(t.Context(), secret); err != nil {
			t.Errorf("without the block: %v", err)
		}
	})
}

func TestAStolenSignInCountsForNothingUntilTheStoreCanEndIt(t *testing.T) {
	steal(t, func(t *testing.T, h *theft) {
		// Nobody asks for anything, and the server tries again after 1, 2 and 4 seconds.
		tries := h.store.tries
		for i, step := range []struct {
			pass  time.Duration
			tries int
		}{{time.Second - 1, 0}, {1, 1}, {2*time.Second - 1, 1}, {1, 2}, {4*time.Second - 1, 2}, {1, 3}} {
			h.Clock.Add(step.pass)
			if got := h.store.tries - tries; got != step.tries {
				t.Errorf("step %d: %d tries", i, got)
			}
		}
		h.Clock.Add(2 * time.Minute) // After 8, 16, 32 and 60 seconds.
		if got := h.store.tries - tries; got != 7 {
			t.Errorf("%d tries", got)
		}
		h.gone(t, "while the store is stuck")
		h.store.free = true
		h.Clock.Add(time.Minute)
		h.gone(t, "when the store works again")
		h.restart()
		h.gone(t, "after a restart")
		h.Clock.Add(time.Hour)
		if got := h.store.tries - tries; got != 8 {
			t.Errorf("%d tries, and not 8 with the one that worked", got)
		}
	})
}

func TestTheServerStopsWithAStolenSignIn(t *testing.T) {
	steal(t, func(t *testing.T, h *theft) {
		h.store.free = true
		h.OK(h.Close())
		h.restart()
		h.gone(t, "after a stop and a start")
	})
	steal(t, func(t *testing.T, h *theft) {
		timers, tries, began := h.Clock.Waiting(), h.store.tries, time.Now()
		if err := h.Close(); !errors.Is(err, people.ErrUnended) || !errors.Is(err, people.ErrUnavailable) {
			t.Errorf("the stop says %v", err)
		}
		if took := time.Since(began); took <= 0 || took > 5*time.Second || h.store.tries != tries+1 {
			t.Errorf("the stop took %v and %d tries", took, h.store.tries-tries)
		}
		if got := h.Clock.Waiting(); got != timers-1 {
			t.Errorf("%d timers after the stop, and not %d", got, timers-1)
		}
	})
	steal(t, func(t *testing.T, h *theft) {
		// A try is on its way when the server stops. No other one follows it.
		h.Clock.AddBusy(time.Second)
		synctest.Wait()
		err := h.Close()
		if tries := h.store.tries; !errors.Is(err, people.ErrUnended) || tries != 3 {
			t.Errorf("the stop says %v after %d tries", err, tries)
		}
		synctest.Wait()
		h.Clock.Add(5 * time.Minute)
		if h.store.tries != 3 {
			t.Errorf("%d tries after the stop", h.store.tries)
		}
	})
}

// This is what the server cannot prevent: it died before the end was stored.
func TestADeadServerForgetsAStolenSignInUntilTheUsedTokenComesAgain(t *testing.T) {
	steal(t, func(t *testing.T, h *theft) {
		h.restart()
		if _, err := h.Authenticate(t.Context(), h.next.Access); err != nil {
			t.Errorf("the newest token after the restart: %v", err)
		}
		_, err := h.Renew(t.Context(), h.used.Renewal)
		h.Refused(err, people.Reused)
		h.gone(t, "after the used token")
		h.restart()
		h.gone(t, "after another restart")
	})
}

func TestTheTriesForAStolenSignInEndWithItsTime(t *testing.T) {
	steal(t, func(t *testing.T, h *theft) {
		h.Clock.Add(h.next.Mark.Sub(h.Clock.Now()) - time.Second)
		if _, err := h.Renew(t.Context(), h.next.Renewal); people.ReasonOf(err) != people.NoToken {
			t.Errorf("a second before the mark: %v", err)
		}
		h.Clock.Add(2 * time.Minute)
		tries := h.store.tries
		h.Clock.Add(time.Hour)
		if h.store.tries != tries {
			t.Errorf("%d tries after the mark", h.store.tries-tries)
		}
		h.store.free = true
		if _, err := h.Renew(t.Context(), h.next.Renewal); people.ReasonOf(err) != people.PastMark && people.ReasonOf(err) != people.Expired {
			t.Errorf("after the mark: %v", err)
		}
		h.OK(h.Close())
	})
	steal(t, func(t *testing.T, h *theft) {
		// The machine slept past the mark, and the timers stood still. Nothing is left to end.
		tries := h.store.tries
		h.Clock.Sleep(24 * time.Hour)
		if err := h.Close(); err != nil || h.store.tries != tries {
			t.Errorf("the stop says %v after %d tries", err, h.store.tries-tries)
		}
	})
}

// slow is a store in which a write waits, within its transaction, until it may go on.
type slow struct {
	people.Store
	begun, goOn chan struct{}
}

func (s *slow) Write(ctx context.Context, fn func(context.Context, people.Tx) error) error {
	return s.Store.Write(ctx, func(ctx context.Context, tx people.Tx) error {
		s.begun <- struct{}{}
		<-s.goOn
		return fn(ctx, tx)
	})
}

// No renewal begins after the server has begun to stop, and one that does not end in time is
// reported, because nobody knows what it finds.
func TestTheStopWaitsForARenewalOnlySoLong(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w, _ := world(t)
		have, other := w.SignIn("ann"), w.SignIn("bob")
		on := w.Fixture
		store := &slow{Store: on.Store, begun: make(chan struct{}, 1), goOn: make(chan struct{})}
		on.Store = store
		w.Restart(on)
		renewed := make(chan error)
		go func() { _, err := w.Renew(t.Context(), have.Renewal); renewed <- err }()
		<-store.begun
		began := time.Now()
		if err := w.Close(); !errors.Is(err, people.ErrUnended) || time.Since(began) != 5*time.Second {
			t.Errorf("the stop says %v after %v", err, time.Since(began))
		}
		if _, err := w.Renew(t.Context(), other.Renewal); !errors.Is(err, people.ErrUnavailable) || len(store.begun) > 0 {
			t.Errorf("a renewal after the stop: %v", err)
		}
		close(store.goOn)
		w.OK(<-renewed)
		w.OK(w.Close())
	})
}

// failing is a store that takes a write back, and the first end after it.
type failing struct {
	*slow
	ends int
}

func (f *failing) Write(ctx context.Context, fn func(context.Context, people.Tx) error) error {
	return f.slow.Write(ctx, func(ctx context.Context, tx people.Tx) error {
		return errors.Join(fn(ctx, tx), people.ErrUnavailable)
	})
}

func (f *failing) Restrict(ctx context.Context, fn func(context.Context, people.Tx) error) error {
	if f.ends++; f.ends == 1 {
		return people.ErrUnavailable
	}
	return f.Store.Restrict(ctx, fn)
}

// A renewal finds a stolen sign-in after the stop has begun, and cannot end it. The last try
// of the stop has to know of it.
func TestTheLastTryKnowsWhatARunningRenewalFound(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w, _ := world(t)
		used := w.SignIn("ann")
		next, err := w.Renew(t.Context(), used.Renewal)
		w.OK(err)
		good := w.Fixture
		on := good
		store := &failing{slow: &slow{Store: on.Store, begun: make(chan struct{}, 1), goOn: make(chan struct{})}}
		on.Store = store
		w.Restart(on)
		renewed, closed := make(chan error, 1), make(chan error, 1)
		go func() { _, err := w.Renew(t.Context(), used.Renewal); renewed <- err }()
		<-store.begun
		go func() { closed <- w.Close() }()
		synctest.Wait()
		close(store.goOn)
		if err := <-renewed; !errors.Is(err, people.ErrUnavailable) {
			t.Errorf("the used token: %v", err)
		}
		w.OK(<-closed)
		w.Restart(good)
		if _, err := w.Authenticate(t.Context(), next.Access); people.ReasonOf(err) != people.NoToken || store.ends != 2 {
			t.Errorf("after %d tries the stolen sign-in counts: %v", store.ends, err)
		}
	})
}

// bad is a store that cannot end one family.
type bad struct {
	people.Store
	family string
	first  bool // It fails with the first one that comes.
}

func (b *bad) Write(ctx context.Context, fn func(context.Context, people.Tx) error) error {
	return b.Store.Write(ctx, func(ctx context.Context, tx people.Tx) error {
		return errors.Join(fn(ctx, tx), people.ErrUnavailable)
	})
}

func (b *bad) Restrict(ctx context.Context, fn func(context.Context, people.Tx) error) error {
	return b.Store.Restrict(ctx, func(ctx context.Context, tx people.Tx) error { return fn(ctx, badTx{tx, b}) })
}

type badTx struct {
	people.Tx
	b *bad
}

func (t badTx) EndFamily(id string) error {
	if t.b.first && t.b.family == "" {
		t.b.family = id
	}
	if !t.b.first || t.b.family == id {
		return people.ErrUnavailable
	}
	return t.Tx.EndFamily(id)
}

// The stop goes on to the next stolen sign-in when it cannot end one.
func TestTheStopTriesEveryStolenSignIn(t *testing.T) {
	w, _ := world(t)
	on := w.Fixture
	store := &bad{Store: on.Store}
	var next []people.Tokens
	var used []string
	for _, name := range []string{"ann", "bob", "carol"} {
		have := w.SignIn(name)
		got, err := w.Renew(t.Context(), have.Renewal)
		w.OK(err)
		next, used = append(next, got), append(used, have.Renewal)
	}
	good := on
	on.Store = store
	w.Restart(on)
	for _, token := range used {
		if _, err := w.Renew(t.Context(), token); !errors.Is(err, people.ErrUnavailable) {
			t.Errorf("a used token: %v", err)
		}
	}
	store.first = true
	if err := w.Close(); !errors.Is(err, people.ErrUnended) {
		t.Errorf("the stop says %v", err)
	}
	w.Restart(good)
	left := 0
	for _, tokens := range next {
		if _, err := w.Authenticate(t.Context(), tokens.Access); err == nil {
			left++
		}
	}
	if left != 1 {
		t.Errorf("%d stolen sign-ins are left, and only one could not be ended", left)
	}
}

// What holds for the renewal token of a computer holds for both things of a tool that count
// once.
func TestAStolenToolCountsForNothingUntilTheStoreCanEndIt(t *testing.T) {
	for name, again := range map[string]func(w *peopletest.World, code string, first people.Tokens) error{
		"its code": func(w *peopletest.World, code string, _ people.Tokens) error { return second(redeem(w, code)) },
		"its renewal token": func(w *peopletest.World, _ string, first people.Tokens) error {
			return second(w.RenewMCP(t.Context(), first.Renewal, "another", ""))
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				w, _ := world(t)
				code, other := w.Agree(w.InBrowser("ann")), w.LetIn("ann")
				first, err := redeem(w, code.Secret)
				w.OK(err)
				next, err := w.RenewMCP(t.Context(), first.Renewal, "tool-1", peopletest.Tool.Resource)
				w.OK(err)
				working, broken := w.Fixture, w.Fixture
				store := &stuck{Store: working.Store}
				broken.Store = store
				w.Restart(broken)
				stream, done, err := w.Follow(t.Context(), w.WhoOf(next))
				w.OK(err)
				defer done()
				if err := again(w, code.Secret, first); !errors.Is(err, people.ErrUnavailable) {
					t.Error("whoever came with it hears", err)
				}
				gone := func(when string) {
					t.Helper()
					_, err := w.AuthenticateMCP(t.Context(), next.Access, peopletest.Tool.Resource)
					_, err2 := w.RenewMCP(t.Context(), next.Renewal, "tool-1", peopletest.Tool.Resource)
					if people.ReasonOf(err) != people.NoToken || people.ReasonOf(err2) != people.NoToken {
						t.Errorf("%s: %v, %v", when, err, err2)
					}
				}
				if gone("at once"); stream.Err() == nil {
					t.Error("the open answer goes on")
				}
				w.WhoOf(other)
				// Without a try that works, the end of the program says so.
				if err := w.Close(); !errors.Is(err, people.ErrUnended) {
					t.Error("the server stops with", err)
				}
				w.Restart(working)
				w.WhoOf(next) // That is the limit: the store never heard of it.
				w.Restart(broken)
				if err := again(w, code.Secret, first); !errors.Is(err, people.ErrUnavailable) {
					t.Error(err)
				}
				store.free = true
				w.Clock.Add(time.Second)
				w.Restart(working)
				gone("after a try that worked, and a restart")
				w.WhoOf(other)
			})
		})
	}
}
