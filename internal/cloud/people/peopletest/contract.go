package peopletest

import (
	"context"
	"crypto/sha256"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/people"
)

// Open makes an empty store. The function that it gives opens the same store once more,
// as after a restart.
type Open func(testing.TB) func() Fixture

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
	ann := people.Person{ID: "p1", Identity: people.Identity{Issuer: "i", Subject: "ann"}, Email: "a@x", Added: at.Add(-time.Hour), EmailFrom: at.Add(-time.Minute), State: people.Active}
	bob := people.Person{ID: "p2", Identity: people.Identity{Issuer: "i", Subject: "bob"}, Email: "b@x", Added: at, State: people.Removed, Ended: at, Undated: true, Generation: 7}
	family := func(id, person string, mark time.Time) people.Family {
		return people.Family{ID: id, Person: person, Computer: "computer of " + id, Client: "c", Nonce: "n", Issued: at.Add(-time.Hour), Mark: mark, Saved: at.Add(-time.Second), Epoch: "e"}
	}
	token := func(n byte, of string, kind people.Kind, expires time.Time) people.Credential {
		return people.Credential{Digest: people.Digest{n, 0, 255}, Family: of, Kind: kind, Expires: expires}
	}
	code := token(5, "f1", people.MCPCode, at.Add(time.Hour))
	fill := func(tx people.Tx) error {
		return errors.Join(tx.SavePerson(ann), tx.SavePerson(bob),
			tx.SaveFamily(family("f1", "p1", at.Add(time.Hour))), tx.SaveFamily(family("f2", "p1", at)), tx.SaveFamily(family("f3", "p2", at.Add(time.Hour))),
			tx.SaveCredential(token(1, "f1", people.Access, at)), tx.SaveCredential(token(2, "f1", people.Renewal, at.Add(time.Hour))),
			tx.SaveCredential(token(3, "f2", people.Renewal, at.Add(time.Hour))), tx.SaveCredential(token(4, "f3", people.Browser, at.Add(time.Millisecond))), tx.SaveCredential(code))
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
		reopen := open(t)
		var since time.Time
		read(t, reopen().Store, func(v people.View) {
			i, _ := v.Installation()
			since = i.Since
		})
		read(t, reopen().Store, func(v people.View) {
			i, err := v.Installation()
			_, p, err1 := v.Person("p1")
			_, by, err2 := v.PersonBy(ann.Identity)
			_, f, err3 := v.Family("f1")
			_, c, err4 := v.Credential(people.Digest{})
			if !i.Since.Equal(since) || i.Since.IsZero() != since.IsZero() || i.Epoch == "" || i.FirstAdmin != "" || p || by || f || c || errors.Join(err, err1, err2, err3, err4) != nil {
				t.Error(i, p, by, f, c, err, err1, err2, err3, err4)
			}
		})
	})
	t.Run("somebody new gets the same id each time, and nobody else gets it", func(t *testing.T) {
		reopen := open(t)
		ids := map[string]people.Identity{}
		of := func(who people.Identity) (id string) {
			write(t, reopen().Store, func(tx people.Tx) error { id = tx.NewPersonID(who); return nil })
			return id
		}
		for _, who := range []people.Identity{{Issuer: "i", Subject: "ann"}, {Issuer: "i", Subject: "bob"}, {Issuer: "j", Subject: "ann"}, {Issuer: "ia", Subject: "nn"}} {
			id := of(who)
			if other, taken := ids[id]; taken || id == "" || id != of(who) {
				t.Errorf("%v got %q, which %v has", who, id, other)
			}
			ids[id] = who
		}
	})
	t.Run("the sign-ins of tools", func(t *testing.T) {
		reopen := open(t)
		var epoch string
		read(t, reopen().Store, func(v people.View) {
			i, err := v.Installation()
			if epoch = i.Epoch; err != nil {
				t.Error(err)
			}
		})
		tool := func(id, person, client string) people.Family {
			f := family(id, person, at.Add(time.Hour))
			f.Client, f.Resource, f.Epoch = client, "https://x/mcp", epoch
			return f
		}
		write(t, reopen().Store, func(tx people.Tx) error {
			// The second code expires now, the third was used, and the fourth is another person's.
			spent := token(3, "f3", people.MCPCode, at.Add(time.Hour))
			spent.Used = true
			// The sixth is from before a restore.
			old := tool("f6", "p1", "d")
			old.Epoch = "before " + epoch
			return errors.Join(tx.SavePerson(ann), tx.SaveFamily(old), tx.SaveCredential(token(6, "f6", people.MCPCode, at.Add(time.Hour))),
				tx.SavePerson(ann), tx.SavePerson(bob), tx.SaveFamily(family("f0", "p1", at.Add(time.Hour))),
				tx.SaveFamily(tool("f1", "p1", "c")), tx.SaveFamily(tool("f2", "p1", "d")), tx.SaveFamily(tool("f3", "p1", "c")), tx.SaveFamily(tool("f4", "p2", "c")),
				tx.SaveCredential(token(1, "f1", people.MCPCode, at.Add(time.Millisecond))), tx.SaveCredential(token(2, "f2", people.MCPCode, at)),
				tx.SaveCredential(spent), tx.SaveCredential(token(4, "f4", people.MCPCode, at.Add(time.Hour))), tx.SaveCredential(token(5, "f1", people.MCPRenewal, at.Add(time.Hour))))
		})
		read(t, reopen().Store, func(v people.View) {
			for person, want := range map[string]int{"p1": 1, "p2": 1, "p3": 0} {
				if n, err := v.WaitingCodes(person, at); n != want || err != nil {
					t.Errorf("%d codes wait for %s, want %d (%v)", n, person, want, err)
				}
			}
			if f, _, err := v.Family("f2"); err != nil || f.Resource != "https://x/mcp" {
				t.Errorf("%+v, %v", f, err)
			}
		})
		// The client of a computer can have the same name.
		write(t, reopen().Store, func(tx people.Tx) error { return tx.EndTools("c") })
		read(t, reopen().Store, func(v people.View) {
			for id, want := range map[string]bool{"f0": true, "f1": false, "f2": true, "f3": false, "f4": false} {
				if _, ok, err := v.Family(id); ok != want || err != nil {
					t.Errorf("%s is there: %v (%v)", id, ok, err)
				}
			}
			if _, ok, err := v.Credential(people.Digest{5, 0, 255}); ok || err != nil {
				t.Error("a token is left", err)
			}
		})
	})
	t.Run("rows come back as they were, also after a restart", func(t *testing.T) {
		reopen := open(t)
		reopen().Restore(at)
		var inst people.Installation
		read(t, reopen().Store, func(v people.View) { inst, _ = v.Installation() })
		if !inst.Since.Equal(at) {
			t.Errorf("the epoch began at %v", inst.Since)
		}
		inst.Since, inst.FirstAdmin = at, "p1"
		write(t, reopen().Store, func(tx people.Tx) error { return errors.Join(tx.SetFirstAdmin("p1"), fill(tx)) })
		used := token(2, "f1", people.Renewal, at.Add(time.Hour))
		used.Used = true
		changed := ann
		changed.Email, changed.EmailFrom, changed.Generation = "new@x", at, 1
		later := family("f1", "p1", at.Add(2*time.Hour))
		later.Issued, later.Saved = at, at
		write(t, reopen().Store, func(tx people.Tx) error {
			spent := code
			spent.Used, spent.Expires = true, at.Add(2*time.Hour)
			return errors.Join(tx.SaveCredential(used), tx.SavePerson(changed), tx.SaveFamily(later), tx.SaveCredential(spent),
				tx.SaveCredential(token(6, "f1", people.MCPAccess, at)), tx.SaveCredential(token(7, "f1", people.MCPRenewal, at)))
		})
		read(t, reopen().Store, func(v people.View) {
			i, _ := v.Installation()
			a, _, _ := v.Person("p1")
			b, _, _ := v.PersonBy(bob.Identity)
			f, _, _ := v.Family("f1")
			c, _, _ := v.Credential(used.Digest)
			if b, ok, err := v.Credential(people.Digest{4, 0, 255}); !ok || err != nil || b.Kind != people.Browser || b.Family != "f3" {
				t.Errorf("the session of a browser: %+v, %v, %v", b, ok, err)
			}
			for _, want := range []people.Credential{code, token(6, "f1", people.MCPAccess, at), token(7, "f1", people.MCPRenewal, at)} {
				got, ok, err := v.Credential(want.Digest)
				got.Expires = got.Expires.UTC()
				if want.Kind == people.MCPCode {
					want.Used, want.Expires = true, at.Add(2*time.Hour)
				}
				if !ok || err != nil || got != want {
					t.Errorf("a token of a tool: %+v, %v, %v, want %+v", got, ok, err, want)
				}
			}
			for _, p := range []*time.Time{&i.Since, &a.Added, &a.EmailFrom, &b.Added, &b.Ended, &f.Issued, &f.Mark, &f.Saved, &c.Expires} {
				*p = p.UTC()
			}
			if i != inst || a != changed || !a.Ended.IsZero() || !b.EmailFrom.IsZero() || b != bob || f != later || c != used {
				t.Errorf("%+v\n%+v\n%+v\n%+v\n%+v", i, a, b, f, c)
			}
		})
		dated := bob
		dated.Undated = false
		write(t, reopen().Store, func(tx people.Tx) error { return tx.SavePerson(dated) })
		read(t, reopen().Store, func(v people.View) {
			if b, ok, err := v.Person("p2"); b.Undated || !ok || err != nil {
				t.Errorf("the end stays without a date: %+v, %v, %v", b, ok, err)
			}
		})
	})
	t.Run("a transaction sees its own changes, and an error keeps none", func(t *testing.T) {
		on := open(t)()
		s := on.Store
		err := s.Write(ctx, func(ctx context.Context, tx people.Tx) error {
			if err := errors.Join(fill(tx), on.Note(ctx, "a")); err != nil {
				t.Error(err)
				return err
			}
			if fresh, err := tx.Spend(people.Digest{9}, at); !fresh || err != nil {
				t.Error(fresh, err)
			}
			if _, ok, _ := tx.PersonBy(ann.Identity); !ok {
				t.Error("the change is not seen inside")
			}
			return errors.Join(errStop, tx.SetFirstAdmin("p1"))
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
			if i.FirstAdmin != "" || ok || !fresh {
				t.Error("kept", i, ok, fresh)
			}
			return err
		})
	})
	t.Run("the context of a write is its transaction, for others too", func(t *testing.T) {
		reopen := open(t)
		on := reopen()
		if on.Note(ctx, "outside") == nil {
			t.Error("a line without a transaction is taken")
		}
		note := func(line string, end error) {
			t.Helper()
			err := on.Store.Write(ctx, func(ctx context.Context, _ people.Tx) error { return errors.Join(on.Note(ctx, line), end) })
			if !errors.Is(err, end) || end == nil && err != nil {
				t.Error(err)
			}
		}
		note("a", errStop)
		note("b", nil)
		note("c", errStop)
		note("d", nil)
		if got := reopen().Notes(); !slices.Equal(got, []string{"b", "d"}) {
			t.Errorf("kept %q", got)
		}
	})
	t.Run("each restore starts an epoch that never was, and keeps the rest", func(t *testing.T) {
		reopen := open(t)
		write(t, reopen().Store, func(tx people.Tx) error { return errors.Join(tx.SetFirstAdmin("p1"), fill(tx)) })
		seen := map[string]bool{}
		for n := 1; n <= 4; n++ {
			read(t, reopen().Store, func(v people.View) {
				i, err := v.Installation()
				if seen[i.Epoch] = true; err != nil || i.Epoch == "" || len(seen) != n || i.FirstAdmin != "p1" {
					t.Error(i, err, seen)
				}
			})
			reopen().Restore(at) // Each at the same time.
		}
	})
	t.Run("one person for an identity", func(t *testing.T) {
		s := open(t)().Store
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
		"end what is not here": {func(tx people.Tx) error { return errors.Join(tx.EndFamily("x"), tx.EndFamilies("x")) }, "f1 f2 f3 1 2 3 4 "},
		"forget":               {func(tx people.Tx) error { return tx.Forget(at) }, "f1 f3 2 4 "},
	} {
		t.Run(name, func(t *testing.T) {
			s := open(t)().Store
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
			write(t, reopen().Store, func(tx people.Tx) error {
				if fresh, err := tx.Spend(people.Digest{9}, at.Add(time.Second)); fresh != want || err != nil {
					t.Error(fresh, err)
				}
				return nil
			})
		}
		spend(true)
		spend(false)
		write(t, reopen().Store, func(tx people.Tx) error { return tx.Forget(at.Add(time.Second - time.Millisecond)) })
		spend(false)
		write(t, reopen().Store, func(tx people.Tx) error { return tx.Forget(at.Add(time.Second)) })
		spend(true)
	})
	t.Run("an order is done once, whole, and only in a transaction", func(t *testing.T) {
		reopen := open(t)
		write(t, reopen().Store, fill)
		order := people.Order{Actor: "admin", Computer: Computer, ID: "order-1", Rule: "test"}
		remove := people.Ending{Action: people.DoRemove, Person: "p1", Identity: ann.Identity, At: at}
		if _, err := reopen().Changes.Do(ctx, order, remove); err == nil {
			t.Error("it is done without a transaction")
		}
		do := func(o people.Order, e people.Ending, end error) (done people.Done, err error) {
			on := reopen()
			err = on.Store.Restrict(ctx, func(ctx context.Context, _ people.Tx) (err error) {
				done, err = on.Changes.Do(ctx, o, e)
				return errors.Join(err, end)
			})
			return done, err
		}
		person := func() (p people.Person) {
			read(t, reopen().Store, func(v people.View) { p, _, _ = v.Person("p1") })
			return p
		}
		if _, err := do(order, remove, errStop); !errors.Is(err, errStop) || person().State != people.Active || left(t, reopen().Store) != "f1 f2 f3 1 2 3 4 " {
			t.Error("a part of it is kept", err)
		}
		first, err := do(order, remove, nil)
		if err != nil || first.Repeated || first.Number < 1 || person().State != people.Removed || person().Generation != 1 || left(t, reopen().Store) != "f3 4 " {
			t.Error(first, err, person())
		}
		again, err := do(order, remove, nil)
		if err != nil || !again.Repeated || again.Number != first.Number || person().Generation != 1 {
			t.Error("the same order was done twice", again, err, person())
		}
		// The same id for something else is a mistake, and nobody may take it for done.
		other, whom := remove, remove
		other.Action = people.DoEndAccess
		whom.Person, whom.Identity = bob.ID, bob.Identity
		for _, e := range []people.Ending{other, whom} {
			if done, err := do(order, e, nil); !errors.Is(err, people.ErrOtherOrder) || done != (people.Done{}) || person().Generation != 1 || left(t, reopen().Store) != "f3 4 " {
				t.Errorf("%s of %s with a used id: %+v, %v", e.Action, e.Person, done, err)
			}
		}
		order.ID = "order-2"
		back := remove
		back.Action = people.DoTakeBack
		purge := remove
		purge.Action = people.DoPurge
		if _, err := do(order, purge, nil); err != nil || person().Email != "" || !person().EmailFrom.IsZero() || person().State != people.Removed {
			t.Error("purged", err, person())
		}
		order.ID = "order-2b"
		if next, err := do(order, back, nil); err != nil || next.Repeated || next.Number <= first.Number || person().State != people.Active {
			t.Error(next, err, person())
		}
		for _, e := range []people.Ending{back, purge} {
			order.ID = "order-" + string(e.Action)
			if _, err := do(order, e, nil); !errors.Is(err, people.ErrNotRemoved) || person().State != people.Active {
				t.Errorf("%s of somebody who was not removed: %v", e.Action, err)
			}
		}
		// Somebody who is newer than a restored copy: their removal has to hold there.
		order.ID = "order-3"
		eve := people.Ending{Action: people.DoRemove, Person: "p5", Identity: people.Identity{Issuer: "i", Subject: "eve"}, At: at}
		if _, err := do(order, eve, nil); err != nil {
			t.Error(err)
		}
		read(t, reopen().Store, func(v people.View) {
			if p, ok, err := v.PersonBy(eve.Identity); !ok || err != nil || p.ID != "p5" || p.State != people.Removed {
				t.Error("the identity is not refused", p, ok, err)
			}
		})
	})
	t.Run("writes follow each other", func(t *testing.T) {
		s := open(t)().Store
		write(t, s, fill)
		together(20, func(int) {
			if err := s.Write(ctx, func(_ context.Context, tx people.Tx) error {
				p, _, err := tx.Person("p1")
				p.Generation++
				return errors.Join(err, tx.SavePerson(p))
			}); err != nil {
				t.Error(err)
			}
		})
		read(t, s, func(v people.View) {
			if p, _, _ := v.Person("p1"); p.Generation != 20 {
				t.Errorf("%d of 20 writes are kept", p.Generation)
			}
		})
	})
	t.Run("days on one sign-in, with a restart after each step", func(t *testing.T) { days(t, open) })
	t.Run("races", func(t *testing.T) { races(t, open) })
	t.Run("a fault at any step keeps nothing", func(t *testing.T) { faults(t, open) })
}

func days(t *testing.T, open Open) {
	ctx := context.Background()
	reopen := open(t)
	w := NewWorld(t, reopen())
	got := w.SignIn("ann")
	who := w.Who(got).Person()
	issued := w.Clock.Now().Truncate(time.Second)
	check := func() {
		t.Helper()
		w.Restart(reopen())
		w.OK(w.Fixture.Store.Read(ctx, func(_ context.Context, v people.View) error {
			c, ok, err := v.Credential(sha256.Sum256([]byte(got.Renewal)))
			if err != nil || !ok {
				t.Fatal("the renewal token is not there", err)
			}
			f, _, err := v.Family(c.Family)
			if mark := issued.Add(24 * time.Hour); !f.Issued.Equal(issued) || !f.Mark.Equal(mark) || !got.Mark.Equal(mark) || !c.Expires.Equal(mark) ||
				!f.Saved.Equal(w.Clock.Now().Truncate(time.Millisecond)) {
				t.Errorf("issued %v, want %v\n%+v\n%+v", got.Mark, issued, f, c)
			}
			return err
		}))
		if now := w.Who(got); now.Person() != who || now.Computer() != Computer {
			t.Error("it is somebody else, or another computer", now.Computer())
		}
	}
	check()
	for range 6 {
		var err error
		w.Clock.Add(6 * time.Hour)
		got, err = w.Renew(ctx, got.Renewal)
		w.OK(err)
		check()
		w.Clock.Add(6 * time.Hour)
		issued = w.Clock.Now().Truncate(time.Second)
		got, err = w.Extend(ctx, got.Renewal, w.Google.Token(w.Proof("ann", "")))
		w.OK(err)
		check()
	}
	w.Clock.Add(got.Mark.Sub(w.Clock.Now()))
	_, err := w.Renew(ctx, got.Renewal)
	w.Refused(err, people.PastMark)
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
	t.Run("a tool's code and its renewal token, many times at once", func(t *testing.T) {
		w := NewWorld(t, open(t)())
		code, tool := w.Agree(w.InBrowser("ann")), w.LetIn("ann")
		for name, use := range map[string]func() (people.Tokens, error){
			"code":    func() (people.Tokens, error) { return w.Redeem(ctx, code.Secret, Tool, Verifier) },
			"renewal": func() (people.Tokens, error) { return w.RenewMCP(ctx, tool.Renewal, Tool.Client, Tool.Resource) },
		} {
			got, errs := make([]people.Tokens, 8), make([]error, 8)
			together(len(errs), func(i int) { got[i], errs[i] = use() })
			n := 0
			for i, err := range errs {
				switch {
				case err == nil:
					n++
					_, err := w.AuthenticateMCP(ctx, got[i].Access, Tool.Resource)
					w.Refused(err, people.NoToken)
				case people.ReasonOf(err) != people.Reused && people.ReasonOf(err) != people.NoToken:
					t.Error(name, err)
				}
			}
			if n != 1 {
				t.Errorf("%s: %d worked", name, n)
			}
		}
	})
	t.Run("an end of the access while a tool is let in", func(t *testing.T) {
		for range 20 {
			w := NewWorld(t, open(t)())
			who, old := w.InBrowser("ann"), w.LetIn("ann")
			code := w.Agree(who)
			late, got, errs := people.Code{}, []people.Tokens{old, {}, {}}, make([]error, 4)
			together(4, func(i int) {
				switch i {
				case 0:
					errs[i] = w.EndAccess(ctx, who.Person())
				case 1:
					got[i], errs[i] = w.Redeem(ctx, code.Secret, Tool, Verifier)
				case 2:
					got[i], errs[i] = w.RenewMCP(ctx, old.Renewal, Tool.Client, Tool.Resource)
				case 3:
					late, errs[i] = w.Grant(ctx, who, Tool, ChallengeOf(Verifier), w.Agreed)
				}
			})
			w.OK(errs[0])
			for _, tokens := range got {
				if _, err := w.AuthenticateMCP(ctx, tokens.Access, Tool.Resource); err == nil {
					t.Fatal("a tool reads on after the end")
				}
			}
			if _, err := w.Redeem(ctx, late.Secret, Tool, Verifier); err == nil {
				t.Fatal("a code lives on after the end")
			}
		}
	})
	t.Run("the end of a grant while its tool renews", func(t *testing.T) {
		for range 20 {
			w := NewWorld(t, open(t)())
			old, other := w.LetIn("ann"), w.LetIn("ann")
			id := w.GrantID(old)
			got, errs := []people.Tokens{old, {}}, make([]error, 2)
			together(2, func(i int) {
				if i == 0 {
					errs[i] = w.EndGrant(ctx, id, w.Agreed)
				} else {
					got[i], errs[i] = w.RenewMCP(ctx, old.Renewal, Tool.Client, Tool.Resource)
				}
			})
			w.OK(errs[0])
			for _, tokens := range got {
				if _, err := w.AuthenticateMCP(ctx, tokens.Access, Tool.Resource); err == nil {
					t.Fatal("the tool reads on after its end")
				}
			}
			w.WhoOf(other)
		}
	})
	t.Run("many codes at once", func(t *testing.T) {
		w := NewWorld(t, open(t)())
		who := w.InBrowser("ann")
		errs := make([]error, 12)
		together(len(errs), func(i int) { _, errs[i] = w.Grant(ctx, who, Tool, ChallengeOf(Verifier), w.Agreed) })
		n := 0
		for _, err := range errs {
			if err == nil {
				n++
			} else if !errors.Is(err, people.ErrTooManyCodes) {
				t.Error(err)
			}
		}
		if n != 5 {
			t.Errorf("%d codes wait, want 5", n)
		}
	})
	t.Run("a sign-out during a renewal and an extension", func(t *testing.T) {
		for range 20 {
			w := NewWorld(t, open(t)())
			old := w.SignIn("ann")
			w.Clock.Add(time.Minute)
			token := w.Google.Token(w.Proof("ann", ""))
			got, errs := make([]people.Tokens, 4), make([]error, 4)
			together(4, func(i int) {
				switch i {
				case 0:
					got[i], errs[i] = w.Renew(ctx, old.Renewal)
				case 1:
					got[i], errs[i] = w.Extend(ctx, old.Renewal, token)
				default:
					errs[i] = w.SignOut(ctx, old.Renewal)
				}
			})
			w.OK(errors.Join(errs[2], errs[3]))
			for _, tokens := range append(got, old) {
				if _, err := w.Authenticate(ctx, tokens.Access); err == nil {
					t.Fatal("a token lives on after the sign-out")
				}
			}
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
		if n := succeeded(w, errs, ""); n != len(errs) || len(w.Around.Admins()) != 1 {
			t.Errorf("%d came in, admins: %v", n, w.Around.Admins())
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
// The same request has to work afterwards as if nothing had been. What others wrote in the
// transaction has to go and to come with it.
func faults(t *testing.T, open Open) {
	ctx := context.Background()
	for name, c := range map[string]struct {
		steps   int      // At least this many.
		notes   []string // What the request leaves once, before the name of the person.
		prepare func(*World) (do func() error, after func())
	}{
		"exchange": {8, []string{adminNote}, func(w *World) (func() error, func()) {
			challenge := w.Challenge()
			proof := w.Proof("ann", w.Home.Nonce(challenge))
			proof.Email = FirstEmail
			token := w.Google.Token(proof)
			return func() error { return noTokens(w.Exchange(ctx, challenge, token)) }, func() {}
		}},
		"renew": {8, nil, func(w *World) (func() error, func()) {
			start := w.SignIn("ann")
			return func() error { return noTokens(w.Renew(ctx, start.Renewal)) }, func() { w.Who(start) }
		}},
		// Only what is read before can stop it. When the end itself fails, a second write makes it.
		"a renewal token used twice": {4, nil, func(w *World) (func() error, func()) {
			start := w.SignIn("ann")
			next, err := w.Renew(ctx, start.Renewal)
			w.OK(err)
			return func() error {
				err := noTokens(w.Renew(ctx, start.Renewal))
				if people.ReasonOf(err) != people.Reused {
					return errors.Join(err, wantReused(err))
				}
				if _, err := w.Authenticate(ctx, next.Access); err == nil {
					t.Error("the sign-in goes on")
				}
				return nil
			}, func() { w.Who(next) }
		}},
		"extend": {8, nil, func(w *World) (func() error, func()) {
			start := w.SignIn("ann")
			w.Clock.Add(time.Hour)
			token := w.Google.Token(w.Proof("ann", ""))
			return func() error { return noTokens(w.Extend(ctx, start.Renewal, token)) }, func() {}
		}},
		"let a tool in": {8, []string{grantNote}, func(w *World) (func() error, func()) {
			who := w.InBrowser("ann")
			return func() error {
				code, err := w.Grant(ctx, who, Tool, ChallengeOf(Verifier), w.Agreed)
				if err != nil && code != (people.Code{}) {
					return errors.New("a code came with an error")
				}
				return err
			}, func() { w.OK(w.Confirm(who)) }
		}},
		"redeem a code": {8, nil, func(w *World) (func() error, func()) {
			code := w.Agree(w.InBrowser("ann"))
			return func() error { return noTokens(w.Redeem(ctx, code.Secret, Tool, Verifier)) }, func() {}
		}},
		"a code used twice": {4, nil, func(w *World) (func() error, func()) {
			code := w.Agree(w.InBrowser("ann"))
			got, err := w.Redeem(ctx, code.Secret, Tool, Verifier)
			w.OK(err)
			return func() error {
				err := noTokens(w.Redeem(ctx, code.Secret, Tool, Verifier))
				if people.ReasonOf(err) != people.Reused {
					return errors.Join(err, wantReused(err))
				}
				if _, err := w.AuthenticateMCP(ctx, got.Access, Tool.Resource); err == nil {
					t.Error("the tool reads on")
				}
				return nil
			}, func() { w.WhoOf(got) }
		}},
		"end a grant": {3, []string{grantNote}, func(w *World) (func() error, func()) {
			tool, other := w.LetIn("ann"), w.LetIn("bob")
			id := w.GrantID(tool)
			return func() error {
				err := w.EndGrant(ctx, id, w.Agreed)
				if _, no := w.AuthenticateMCP(ctx, tool.Access, Tool.Resource); err == nil && no == nil {
					t.Error("the tool reads on")
				}
				return err
			}, func() { w.WhoOf(other) }
		}},
		"renew for a tool": {8, nil, func(w *World) (func() error, func()) {
			start := w.LetIn("ann")
			return func() error { return noTokens(w.RenewMCP(ctx, start.Renewal, Tool.Client, Tool.Resource)) }, func() { w.WhoOf(start) }
		}},
		"authenticate": {4, nil, func(w *World) (func() error, func()) {
			start := w.SignIn("ann")
			return func() error { return noSubject(w.Authenticate(ctx, start.Access)) }, func() {}
		}},
		"usage of somebody known": {3, nil, func(w *World) (func() error, func()) {
			token := w.Google.Token(w.Proof("ann", ""))
			w.OK(noSubject(w.AuthenticateUsage(ctx, token)))
			return func() error { return noSubject(w.AuthenticateUsage(ctx, token)) }, func() {}
		}},
		"usage of somebody new": {7, nil, func(w *World) (func() error, func()) {
			token := w.Google.Token(w.Proof("ann", ""))
			return func() error { return noSubject(w.AuthenticateUsage(ctx, token)) }, func() {}
		}},
		"sign out": {4, nil, func(w *World) (func() error, func()) {
			start := w.SignIn("ann")
			return func() error {
				err := w.SignOut(ctx, start.Renewal)
				if err == nil {
					if _, err := w.Authenticate(ctx, start.Access); err == nil {
						t.Error("the sign-in goes on")
					}
				}
				return err
			}, func() { w.Who(start) }
		}},
		"end access": {4, []string{stopNote}, ending((*World).EndAccess)},
		"remove":     {4, []string{stopNote}, ending((*World).Remove)},
		"take back":  {4, []string{stopNote}, endingRemoved((*World).TakeBack)},
		"purge":      {4, []string{stopNote}, endingRemoved((*World).Purge)},
	} {
		t.Run(name, func(t *testing.T) {
			steps := 0
			for step := 1; ; step++ {
				reopen := open(t)
				on := reopen()
				broken := &faulty{Store: on.Store}
				on.Store, on.Changes = broken, faultyChanges{on.Changes, broken}
				w := NewWorld(t, on)
				do, after := c.prepare(w)
				before := on.Notes()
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
				if got := reopen().Notes(); !slices.Equal(got, before) {
					t.Fatalf("step %d: notes %q are kept, before it was %q", step, got, before)
				}
				after()
				if err := do(); err != nil {
					t.Fatalf("step %d left something: %v (%s)", step, err, people.ReasonOf(err))
				}
				added := reopen().Notes()[len(before):]
				if len(added) != len(c.notes) {
					t.Fatalf("step %d: %q is noted", step, added)
				}
				for i, line := range added {
					if !strings.HasPrefix(line, c.notes[i]) || line == c.notes[i] {
						t.Errorf("step %d: %q is noted", step, line)
					}
				}
			}
			if steps < c.steps {
				t.Errorf("only %d steps were stopped", steps)
			}
		})
	}
}

// endingRemoved ends what only somebody who was removed can get.
func endingRemoved(end func(*World, context.Context, string) error) func(*World) (func() error, func()) {
	return func(w *World) (func() error, func()) {
		id := w.Who(w.SignIn("ann")).Person()
		w.OK(w.Remove(context.Background(), id))
		return func() error { return end(w, context.Background(), id) }, func() {
			_, err := w.AuthenticateUsage(context.Background(), w.Google.Token(w.Proof("ann", "")))
			w.Refused(err, people.PersonRemoved)
		}
	}
}

func ending(end func(*World, context.Context, string) error) func(*World) (func() error, func()) {
	return func(w *World) (func() error, func()) {
		start := w.SignIn("ann")
		id := w.Who(start).Person()
		done := false
		return func() error {
			err := end(w, context.Background(), id)
			if done = err == nil; done {
				if _, err := w.Authenticate(context.Background(), start.Access); err == nil {
					w.T.Error("the access goes on after the end")
				}
			}
			return err
		}, func() { w.Who(start) }
	}
}

func noSubject(got people.Subject, err error) error {
	if err != nil && got != (people.Subject{}) {
		return errors.New("a subject came with an error")
	}
	return err
}

// wantReused is an error where a second use was let through.
func wantReused(err error) error {
	if err == nil {
		return errors.New("a token for one use worked twice")
	}
	return nil
}

func noTokens(got people.Tokens, err error) error {
	if err != nil && got != (people.Tokens{}) {
		return errors.New("tokens came with an error")
	}
	return err
}

// faulty stops a transaction at a step. The last step is its end.
type faulty struct {
	people.Store
	at, seen int
}

// faultyChanges stops after an order was done, so that it has to be taken back.
type faultyChanges struct {
	people.Changes
	f *faulty
}

func (c faultyChanges) Do(ctx context.Context, o people.Order, e people.Ending) (people.Done, error) {
	done, err := c.Changes.Do(ctx, o, e)
	return done, errors.Join(err, c.f.step())
}

func (f *faulty) step() error {
	if f.seen++; f.seen == f.at {
		return errStop
	}
	return nil
}

func (f *faulty) Write(ctx context.Context, fn func(context.Context, people.Tx) error) error {
	return f.write(ctx, f.Store.Write, fn)
}

func (f *faulty) Restrict(ctx context.Context, fn func(context.Context, people.Tx) error) error {
	return f.write(ctx, f.Store.Restrict, fn)
}

type write func(context.Context, func(context.Context, people.Tx) error) error

func (f *faulty) write(ctx context.Context, by write, fn func(context.Context, people.Tx) error) error {
	return by(ctx, func(ctx context.Context, tx people.Tx) error {
		if err := fn(ctx, faultyTx{tx, f}); err != nil {
			return err
		}
		return f.step()
	})
}

func (f *faulty) Read(ctx context.Context, fn func(context.Context, people.View) error) error {
	if err := f.Store.Read(ctx, func(ctx context.Context, v people.View) error { return fn(ctx, faultyTx{reader{View: v}, f}) }); err != nil {
		return err
	}
	return f.step()
}

// reader is a Tx that only reads.
type reader struct {
	people.View
	people.Tx
}

func (r reader) Installation() (people.Installation, error)    { return r.View.Installation() }
func (r reader) Person(id string) (people.Person, bool, error) { return r.View.Person(id) }
func (r reader) Family(id string) (people.Family, bool, error) { return r.View.Family(id) }
func (r reader) PersonBy(who people.Identity) (people.Person, bool, error) {
	return r.View.PersonBy(who)
}
func (r reader) Credential(d people.Digest) (people.Credential, bool, error) {
	return r.View.Credential(d)
}

func (r reader) WaitingCodes(person string, now time.Time) (int, error) {
	return r.View.WaitingCodes(person, now)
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

func (x faultyTx) WaitingCodes(person string, now time.Time) (int, error) {
	if err := x.f.step(); err != nil {
		return 0, err
	}
	return x.Tx.WaitingCodes(person, now)
}

func (x faultyTx) Spend(d people.Digest, until time.Time) (bool, error) {
	if err := x.f.step(); err != nil {
		return false, err
	}
	return x.Tx.Spend(d, until)
}

// after does the change and then fails, so that the change has to be taken back.
func (x faultyTx) after(err error) error { return errors.Join(err, x.f.step()) }

func (x faultyTx) SetFirstAdmin(person string) error        { return x.after(x.Tx.SetFirstAdmin(person)) }
func (x faultyTx) SavePerson(p people.Person) error         { return x.after(x.Tx.SavePerson(p)) }
func (x faultyTx) SaveFamily(f people.Family) error         { return x.after(x.Tx.SaveFamily(f)) }
func (x faultyTx) SaveCredential(c people.Credential) error { return x.after(x.Tx.SaveCredential(c)) }
func (x faultyTx) EndFamily(id string) error                { return x.after(x.Tx.EndFamily(id)) }
func (x faultyTx) EndFamilies(person string) error          { return x.after(x.Tx.EndFamilies(person)) }
func (x faultyTx) EndTools(client string) error             { return x.after(x.Tx.EndTools(client)) }
func (x faultyTx) Forget(now time.Time) error               { return x.after(x.Tx.Forget(now)) }
