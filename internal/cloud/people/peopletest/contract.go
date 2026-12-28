package peopletest

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/people"
)

// Open makes an empty store. The function that it gives opens the same store once more,
// as after a restart.
type Open func(testing.TB) func() people.Store

var errStop = errors.New("stop")

// Contract tests a store. Every implementation has to pass it, with -race too.
func Contract(t *testing.T, open Open) {
	at := time.Date(2030, 1, 2, 3, 4, 5, 678_000_000, time.UTC)
	ctx := context.Background()
	write := func(t *testing.T, s people.Store, fn func(people.Tx) error) {
		t.Helper()
		if err := s.Write(ctx, func(_ context.Context, tx people.Tx) error { return fn(tx) }); err != nil {
			t.Fatal(err)
		}
	}
	read := func(t *testing.T, s people.Store, fn func(people.View)) {
		t.Helper()
		if err := s.Read(ctx, func(_ context.Context, v people.View) error { fn(v); return nil }); err != nil {
			t.Fatal(err)
		}
	}
	ann := people.Person{ID: "p1", Identity: people.Identity{Issuer: "i", Subject: "ann"}, Email: "a@x", State: people.Active}
	bob := people.Person{ID: "p2", Identity: people.Identity{Issuer: "i", Subject: "bob"}, Email: "b@x", State: people.Removed, Ended: at, Generation: 7}
	family := func(id, person string, mark time.Time) people.Family {
		return people.Family{ID: id, Person: person, Client: "c", Nonce: "n", Issued: at.Add(-time.Hour), Mark: mark, Epoch: 3}
	}
	token := func(n byte, of string, kind people.Kind, expires time.Time) people.Credential {
		return people.Credential{Digest: people.Digest{n, 0, 255}, Family: of, Kind: kind, Expires: expires}
	}
	fill := func(tx people.Tx) error {
		return errors.Join(tx.SavePerson(ann), tx.SavePerson(bob),
			tx.SaveFamily(family("f1", "p1", at.Add(time.Hour))), tx.SaveFamily(family("f2", "p1", at)), tx.SaveFamily(family("f3", "p2", at.Add(time.Hour))),
			tx.SaveCredential(token(1, "f1", people.Access, at)), tx.SaveCredential(token(2, "f1", people.Renewal, at.Add(time.Hour))),
			tx.SaveCredential(token(3, "f2", people.Renewal, at.Add(time.Hour))), tx.SaveCredential(token(4, "f3", people.Access, at.Add(time.Millisecond))))
	}
	// left is the numbers of the families and tokens that are still there.
	left := func(t *testing.T, s people.Store) (out string) {
		t.Helper()
		read(t, s, func(v people.View) {
			for _, id := range []string{"f1", "f2", "f3"} {
				if _, ok, err := v.Family(id); err != nil {
					t.Fatal(err)
				} else if ok {
					out += id + " "
				}
			}
			for n := byte(1); n <= 4; n++ {
				if _, ok, err := v.Credential(people.Digest{n, 0, 255}); err != nil {
					t.Fatal(err)
				} else if ok {
					out += string('0'+n) + " "
				}
			}
		})
		return out
	}

	t.Run("an empty store has nothing", func(t *testing.T) {
		read(t, open(t)(), func(v people.View) {
			i, err := v.Installation()
			_, p, err1 := v.Person("p1")
			_, by, err2 := v.PersonBy(ann.Identity)
			_, f, err3 := v.Family("f1")
			_, c, err4 := v.Credential(people.Digest{})
			if i != (people.Installation{}) || p || by || f || c || errors.Join(err, err1, err2, err3, err4) != nil {
				t.Error(i, p, by, f, c, err, err1, err2, err3, err4)
			}
		})
	})
	t.Run("rows come back as they were, also after a restart", func(t *testing.T) {
		reopen := open(t)
		inst := people.Installation{Epoch: 3, Since: at, FirstAdmin: "p1"}
		write(t, reopen(), func(tx people.Tx) error { return errors.Join(tx.SetInstallation(inst), fill(tx)) })
		used := token(2, "f1", people.Renewal, at.Add(time.Hour))
		used.Used = true
		changed := ann
		changed.Email, changed.Generation = "new@x", 1
		write(t, reopen(), func(tx people.Tx) error { return errors.Join(tx.SaveCredential(used), tx.SavePerson(changed)) })
		read(t, reopen(), func(v people.View) {
			i, _ := v.Installation()
			a, _, _ := v.Person("p1")
			b, _, _ := v.PersonBy(bob.Identity)
			f, _, _ := v.Family("f1")
			c, _, _ := v.Credential(used.Digest)
			for _, p := range []*time.Time{&i.Since, &b.Ended, &f.Issued, &f.Mark, &c.Expires} {
				*p = p.UTC()
			}
			if i != inst || a != changed || !a.Ended.IsZero() || b != bob || f != family("f1", "p1", at.Add(time.Hour)) || c != used {
				t.Errorf("%+v\n%+v\n%+v\n%+v\n%+v", i, a, b, f, c)
			}
		})
	})
	t.Run("a transaction sees its own changes, and an error keeps none", func(t *testing.T) {
		s := open(t)()
		err := s.Write(ctx, func(_ context.Context, tx people.Tx) error {
			if err := fill(tx); err != nil {
				return err
			}
			if fresh, err := tx.Spend(people.Digest{9}, at); !fresh || err != nil {
				t.Error(fresh, err)
			}
			if _, ok, _ := tx.PersonBy(ann.Identity); !ok {
				t.Error("the change is not seen inside")
			}
			return errors.Join(errStop, tx.SetInstallation(people.Installation{Epoch: 9}))
		})
		if !errors.Is(err, errStop) {
			t.Fatalf("the error is lost: %v", err)
		}
		if got := left(t, s); got != "" {
			t.Error("kept", got)
		}
		write(t, s, func(tx people.Tx) error {
			i, _ := tx.Installation()
			_, ok, _ := tx.Person("p1")
			fresh, err := tx.Spend(people.Digest{9}, at)
			if i.Epoch != 0 || ok || !fresh {
				t.Error("kept", i, ok, fresh)
			}
			return err
		})
	})
	t.Run("one person for an identity", func(t *testing.T) {
		s := open(t)()
		write(t, s, fill)
		twin := ann
		twin.ID = "p9"
		if s.Write(ctx, func(_ context.Context, tx people.Tx) error { return tx.SavePerson(twin) }) == nil {
			t.Error("two people have one identity")
		}
		// Upper and lower case are two subjects, and the issuer counts as well.
		other, elsewhere := ann, ann
		other.ID, other.Subject = "p7", "ANN"
		elsewhere.ID, elsewhere.Issuer = "p8", "I"
		write(t, s, func(tx people.Tx) error { return errors.Join(tx.SavePerson(other), tx.SavePerson(elsewhere)) })
	})
	for name, c := range map[string]struct {
		do   func(people.Tx) error
		want string
	}{
		"end one family":       {func(tx people.Tx) error { return tx.EndFamily("f1") }, "f2 f3 3 4 "},
		"end a person's":       {func(tx people.Tx) error { return tx.EndFamilies("p1") }, "f3 4 "},
		"end everybody's":      {func(tx people.Tx) error { return tx.EndEverybody() }, ""},
		"end what is not here": {func(tx people.Tx) error { return errors.Join(tx.EndFamily("x"), tx.EndFamilies("x")) }, "f1 f2 f3 1 2 3 4 "},
		"forget":               {func(tx people.Tx) error { return tx.Forget(at) }, "f1 f3 2 4 "},
	} {
		t.Run(name, func(t *testing.T) {
			s := open(t)()
			write(t, s, fill)
			write(t, s, c.do)
			if got := left(t, s); got != c.want {
				t.Errorf("left %q, want %q", got, c.want)
			}
		})
	}
	t.Run("a challenge is spent once", func(t *testing.T) {
		reopen := open(t)
		spend := func(want bool) {
			t.Helper()
			write(t, reopen(), func(tx people.Tx) error {
				if fresh, err := tx.Spend(people.Digest{9}, at.Add(time.Second)); fresh != want || err != nil {
					t.Error(fresh, err)
				}
				return nil
			})
		}
		spend(true)
		spend(false)
		write(t, reopen(), func(tx people.Tx) error { return tx.Forget(at) })
		spend(false)
		write(t, reopen(), func(tx people.Tx) error { return tx.Forget(at.Add(time.Second)) })
		spend(true)
	})
	t.Run("writes follow each other", func(t *testing.T) {
		s := open(t)()
		together(20, func(int) {
			if err := s.Write(ctx, func(_ context.Context, tx people.Tx) error {
				i, err := tx.Installation()
				i.Epoch++
				return errors.Join(err, tx.SetInstallation(i))
			}); err != nil {
				t.Error(err)
			}
		})
		read(t, s, func(v people.View) {
			if i, _ := v.Installation(); i.Epoch != 20 {
				t.Errorf("%d of 20 writes are kept", i.Epoch)
			}
		})
	})
	t.Run("races", func(t *testing.T) { races(t, open) })
	t.Run("a fault at any step keeps nothing", func(t *testing.T) { faults(t, open) })
}

func together(n int, fn func(int)) {
	var all sync.WaitGroup
	begin := make(chan struct{})
	for i := range n {
		all.Go(func() { <-begin; fn(i) })
	}
	close(begin)
	all.Wait()
}

func races(t *testing.T, open Open) {
	ctx := context.Background()
	t.Run("V8 two exchanges with one challenge", func(t *testing.T) {
		w := NewWorld(t, open(t)())
		challenge, token := w.Begin("ann")
		errs := make([]error, 8)
		together(len(errs), func(i int) { _, errs[i] = w.Exchange(ctx, challenge, token) })
		if n := succeeded(w, errs, people.BadChallenge); n != 1 {
			t.Errorf("%d exchanges worked", n)
		}
	})
	t.Run("two renewals with one token", func(t *testing.T) {
		w := NewWorld(t, open(t)())
		start := w.SignIn("ann")
		got, errs := make([]people.Tokens, 8), make([]error, 8)
		together(len(errs), func(i int) { got[i], errs[i] = w.Renew(ctx, start.Renewal) })
		n := 0
		for i, err := range errs {
			switch {
			case err == nil:
				n++
				_, err := w.Authenticate(ctx, got[i].Access)
				w.Refused(err, people.NoToken)
			case people.ReasonOf(err) != people.Reused && people.ReasonOf(err) != people.NoToken:
				t.Error(err)
			}
		}
		if n != 1 {
			t.Errorf("%d renewals worked", n)
		}
	})
	t.Run("two first admins", func(t *testing.T) {
		w := NewWorld(t, open(t)())
		errs := make([]error, 6)
		together(len(errs), func(i int) {
			challenge := w.Challenge()
			proof := w.Proof(string(rune('a'+i)), w.Home.Nonce(challenge))
			proof.Email = FirstEmail
			_, errs[i] = w.Exchange(ctx, challenge, w.Google.Token(proof))
		})
		if n := succeeded(w, errs, ""); n != len(errs) || len(w.Around.Admin) != 1 {
			t.Errorf("%d came in, admins: %v", n, w.Around.Admin)
		}
	})
	t.Run("the first request of somebody new, many times at once", func(t *testing.T) {
		w := NewWorld(t, open(t)())
		token := w.Google.Token(w.Proof("ann", ""))
		ids, errs := make([]string, 8), make([]error, 8)
		together(len(ids), func(i int) {
			who, err := w.AuthenticateUsage(ctx, token)
			ids[i], errs[i] = who.Person(), err
		})
		for i := range ids {
			if errs[i] != nil || ids[i] == "" || ids[i] != ids[0] {
				t.Errorf("%v %v", ids, errs)
			}
		}
	})
	t.Run("R3 an end of the access during exchanges and renewals", func(t *testing.T) {
		for range 20 {
			w := NewWorld(t, open(t)())
			old := w.SignIn("ann")
			id := w.Who(old).Person()
			challenge, token := w.Begin("ann")
			got, errs := make([]people.Tokens, 3), make([]error, 3)
			together(3, func(i int) {
				switch i {
				case 0:
					got[i], errs[i] = w.Exchange(ctx, challenge, token)
				case 1:
					got[i], errs[i] = w.Renew(ctx, old.Renewal)
				case 2:
					errs[i] = w.EndAccess(ctx, id)
				}
			})
			w.OK(errs[2])
			for _, tokens := range append(got, old) {
				if _, err := w.Authenticate(ctx, tokens.Access); err == nil {
					t.Fatal("a token lives on after the end")
				}
			}
		}
	})
}

// succeeded counts those that worked. All others have to be refused for this reason.
func succeeded(w *World, errs []error, reason people.Reason) (n int) {
	w.T.Helper()
	for _, err := range errs {
		if err == nil {
			n++
		} else {
			w.Refused(err, reason)
		}
	}
	return n
}

// faults stops every use case at each of its steps, and at the end of its transaction.
// The same request has to work afterwards as if nothing had been.
func faults(t *testing.T, open Open) {
	ctx := context.Background()
	for name, prepare := range map[string]func(*World) (do func() error, after func()){
		"exchange": func(w *World) (func() error, func()) {
			challenge := w.Challenge()
			proof := w.Proof("ann", w.Home.Nonce(challenge))
			proof.Email = FirstEmail
			token := w.Google.Token(proof)
			return func() error { return noTokens(w.Exchange(ctx, challenge, token)) }, func() {}
		},
		"renew": func(w *World) (func() error, func()) {
			start := w.SignIn("ann")
			return func() error { return noTokens(w.Renew(ctx, start.Renewal)) }, func() { w.Who(start) }
		},
		"extend": func(w *World) (func() error, func()) {
			start := w.SignIn("ann")
			w.Clock.Add(time.Hour)
			token := w.Google.Token(w.Proof("ann", ""))
			return func() error { return noTokens(w.Extend(ctx, start.Renewal, token)) }, func() {}
		},
		"usage of somebody new": func(w *World) (func() error, func()) {
			token := w.Google.Token(w.Proof("ann", ""))
			return func() error {
				who, err := w.AuthenticateUsage(ctx, token)
				if err != nil && who != (people.Subject{}) {
					t.Error("a subject came with the error")
				}
				return err
			}, func() {}
		},
		"end access": ending((*people.Service).EndAccess),
		"remove":     ending((*people.Service).Remove),
		"epoch":      ending(func(s *people.Service, ctx context.Context, _ string) error { return s.StartEpoch(ctx) }),
	} {
		t.Run(name, func(t *testing.T) {
			steps := 0
			for step := 1; ; step++ {
				broken := &faulty{Store: open(t)()}
				w := NewWorld(t, broken)
				do, after := prepare(w)
				broken.at, broken.seen = step, 0
				err := do()
				broken.at = 0
				if err == nil {
					steps = step - 1
					break
				}
				if !errors.Is(err, errStop) {
					t.Fatalf("step %d: %v", step, err)
				}
				after()
				if err := do(); err != nil {
					t.Fatalf("step %d left something: %v (%s)", step, err, people.ReasonOf(err))
				}
			}
			if steps < 3 {
				t.Errorf("only %d steps were stopped", steps)
			}
		})
	}
}

func ending(end func(*people.Service, context.Context, string) error) func(*World) (func() error, func()) {
	return func(w *World) (func() error, func()) {
		start := w.SignIn("ann")
		id := w.Who(start).Person()
		done := false
		return func() error {
			err := end(w.Service, context.Background(), id)
			if done = err == nil; done {
				if _, err := w.Authenticate(context.Background(), start.Access); err == nil {
					w.T.Error("the access goes on after the end")
				}
			}
			return err
		}, func() { w.Who(start) }
	}
}

func noTokens(got people.Tokens, err error) error {
	if err != nil && got != (people.Tokens{}) {
		return errors.New("tokens came with an error")
	}
	return err
}

// faulty stops the write at a step. The last step is the end of the transaction.
type faulty struct {
	people.Store
	at, seen int
}

func (f *faulty) step() error {
	if f.seen++; f.seen == f.at {
		return errStop
	}
	return nil
}

func (f *faulty) Write(ctx context.Context, fn func(context.Context, people.Tx) error) error {
	return f.Store.Write(ctx, func(ctx context.Context, tx people.Tx) error {
		if err := fn(ctx, faultyTx{tx, f}); err != nil {
			return err
		}
		return f.step()
	})
}

type faultyTx struct {
	people.Tx
	f *faulty
}

func (x faultyTx) Installation() (people.Installation, error) {
	if err := x.f.step(); err != nil {
		return people.Installation{}, err
	}
	return x.Tx.Installation()
}

func (x faultyTx) Person(id string) (people.Person, bool, error) {
	if err := x.f.step(); err != nil {
		return people.Person{}, false, err
	}
	return x.Tx.Person(id)
}

func (x faultyTx) PersonBy(who people.Identity) (people.Person, bool, error) {
	if err := x.f.step(); err != nil {
		return people.Person{}, false, err
	}
	return x.Tx.PersonBy(who)
}

func (x faultyTx) Family(id string) (people.Family, bool, error) {
	if err := x.f.step(); err != nil {
		return people.Family{}, false, err
	}
	return x.Tx.Family(id)
}

func (x faultyTx) Credential(d people.Digest) (people.Credential, bool, error) {
	if err := x.f.step(); err != nil {
		return people.Credential{}, false, err
	}
	return x.Tx.Credential(d)
}

func (x faultyTx) Spend(d people.Digest, until time.Time) (bool, error) {
	if err := x.f.step(); err != nil {
		return false, err
	}
	return x.Tx.Spend(d, until)
}

// after does the change and then fails, so that the change has to be taken back.
func (x faultyTx) after(err error) error { return errors.Join(err, x.f.step()) }

func (x faultyTx) SetInstallation(i people.Installation) error {
	return x.after(x.Tx.SetInstallation(i))
}
func (x faultyTx) SavePerson(p people.Person) error         { return x.after(x.Tx.SavePerson(p)) }
func (x faultyTx) SaveFamily(f people.Family) error         { return x.after(x.Tx.SaveFamily(f)) }
func (x faultyTx) SaveCredential(c people.Credential) error { return x.after(x.Tx.SaveCredential(c)) }
func (x faultyTx) EndFamily(id string) error                { return x.after(x.Tx.EndFamily(id)) }
func (x faultyTx) EndFamilies(person string) error          { return x.after(x.Tx.EndFamilies(person)) }
func (x faultyTx) EndEverybody() error                      { return x.after(x.Tx.EndEverybody()) }
func (x faultyTx) Forget(now time.Time) error               { return x.after(x.Tx.Forget(now)) }
