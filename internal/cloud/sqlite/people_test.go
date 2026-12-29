package sqlite

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/adapter/peoplechange"
	"github.com/arafathusayn/herdsman/internal/cloud/change"
	"github.com/arafathusayn/herdsman/internal/cloud/graph"
	"github.com/arafathusayn/herdsman/internal/cloud/guard"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
	"github.com/arafathusayn/herdsman/internal/cloud/people/peopletest"
	"github.com/arafathusayn/herdsman/internal/cloud/receipt"
	"github.com/arafathusayn/herdsman/internal/cloud/server"
	"github.com/arafathusayn/herdsman/internal/sqlitefile"
)

type cloudKinds struct{}

func (cloudKinds) Node(kind string) bool {
	return kind == "person" || kind == "organisation" || kind == "project"
}

func (cloudKinds) Link(kind string) (graph.Ends, bool) {
	ends, ok := map[string]graph.Ends{
		"platform_admin_of": {From: "person", To: "organisation", OneFrom: true},
		"member_of":         {From: "person", To: "project"},
	}[kind]
	return ends, ok
}

const (
	home = "org_1"
	// line stands for a table of the waiting work, and remark for one of a task tool.
	lineSQL = "CREATE TABLE line (number INTEGER PRIMARY KEY AUTOINCREMENT, text TEXT NOT NULL) STRICT;" +
		"CREATE TABLE remark (tool TEXT NOT NULL, tool_id TEXT NOT NULL, person TEXT NOT NULL, body TEXT NOT NULL) STRICT;"
)

// siteClock is the clock of the store. It stands still until a world brings its own, so
// the contract also runs with a store whose dates have nothing to do with the sign-ins.
type siteClock struct{ now func() time.Time }

func (c *siteClock) Now() time.Time { return c.now() }

func peopleOptions(t testing.TB, clock Clock) Options {
	t.Helper()
	o := Options{Kinds: cloudKinds{}, Actions: peoplechange.Actions(), Clock: clock, ReceiptKey: receiptKey, Program: "v1.0.0", Limit: 10 * smallestReserve, Reserve: smallestReserve}
	o.tables = append(slices.Clone(register), table{name: "line", kept: []string{"number", "text"}},
		table{name: "remark", person: "person", text: []string{"body"}, tool: "tool", toolID: "tool_id"})
	o.schema = withFiles(t.(*testing.T), lineSQL)
	return o
}

// signIns is an installation that can be opened again and again. What was made on it
// before goes on, as with a store in memory.
type signIns struct {
	t     testing.TB
	path  string
	clock *siteClock
	s     *Store
	port  *peoplechange.Port
}

func newSignIns(t testing.TB) *signIns {
	t.Helper()
	c := &signIns{t: t, path: t.TempDir(), clock: &siteClock{func() time.Time { return at(1) }}}
	if _, err := Init(t.Context(), c.path, peopleOptions(t, c.clock)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.close)
	return c
}

func (c *signIns) close() {
	if c.s != nil {
		if err := c.s.Close(); err != nil {
			c.t.Error(err)
		}
	}
}

func (c *signIns) reopen() peopletest.Fixture {
	c.t.Helper()
	c.close()
	var err error
	if c.s, err = Open(c.t.Context(), c.path, peopleOptions(c.t, c.clock)); err != nil {
		c.t.Fatal(err)
	}
	if c.port, err = peoplechange.New(c.s.Joined(), home); err != nil {
		c.t.Fatal(err)
	}
	return peopletest.Fixture{Store: c, Note: c.note, Notes: c.notes, Restore: c.restore, Changes: c, Rights: c.s}
}

func (c *signIns) Read(ctx context.Context, fn func(context.Context, people.View) error) error {
	return c.s.People().Read(ctx, fn)
}

func (c *signIns) Write(ctx context.Context, fn func(context.Context, people.Tx) error) error {
	return c.s.People().Write(ctx, fn)
}

func (c *signIns) Restrict(ctx context.Context, fn func(context.Context, people.Tx) error) error {
	return c.s.People().Restrict(ctx, fn)
}

func (c *signIns) Do(ctx context.Context, o people.Order, e people.Ending) (people.Done, error) {
	return c.port.Do(ctx, o, e)
}

func (c *signIns) note(ctx context.Context, line string) error {
	return c.s.Joined().Look(ctx, func(tx change.Tx) error {
		return tx.(peopleTx).run("INSERT INTO line(text) VALUES (?)", line)
	})
}

// Stop implements people.Waiting.
func (c *signIns) Stop(ctx context.Context, person string) error { return c.note(ctx, "stop "+person) }

func (c *signIns) list(query string, args ...any) (out []string) {
	c.t.Helper()
	if err := c.s.r.Query(query, args, func(r sqlitefile.Row) error { out = append(out, r.Text(0)); return nil }); err != nil {
		c.t.Fatal(err)
	}
	return out
}

func (c *signIns) notes() []string {
	c.t.Helper()
	return c.list("SELECT text FROM line ORDER BY number")
}

// restore starts an epoch, as a restore of a backup does.
func (c *signIns) restore(since time.Time) {
	c.t.Helper()
	if _, err := c.s.w.Exec("UPDATE installation SET epoch = 'epoch_' || lower(hex(randomblob(16))), epoch_at = ?", since.UnixMilli()); err != nil {
		c.t.Fatal(err)
	}
}

// world has the real rights of the first admin and the real receipts.
func (c *signIns) world(t testing.TB) *peopletest.World {
	t.Helper()
	w := peopletest.NewWorld(t, c.reopen())
	c.clock.now = w.Clock.Now
	o := w.Options()
	o.Admins, o.Waiting = c.port, c
	s, err := people.New(o)
	w.OK(err)
	w.Service = s
	return w
}

// signInFirst is a sign-in with the email of the first admin.
func signInFirst(t testing.TB, w *peopletest.World, subject string) people.Tokens {
	t.Helper()
	challenge := w.Challenge()
	proof := w.Proof(subject, w.Home.Nonce(challenge))
	proof.Email = peopletest.FirstEmail
	got, err := w.Exchange(t.Context(), challenge, w.Google.Token(proof))
	w.OK(err)
	return got
}

func TestThePeopleContract(t *testing.T) {
	peopletest.Contract(t, func(t testing.TB) func() peopletest.Fixture { return newSignIns(t).reopen })
}

// Every step of SQLite fails once: the rows of the sign-ins, the links, the audit, the
// receipt and what the ports write come and go together.
func TestAStoppedEndChangesNothing(t *testing.T) {
	type doer func(*testing.T, *peopletest.World, string) func() error
	order := func(end func(*people.Service, context.Context, people.Order, string) (people.Done, error)) doer {
		return func(t *testing.T, w *peopletest.World, id string) func() error {
			o := w.Order()
			return func() error { _, err := end(w.Service, t.Context(), o, id); return err }
		}
	}
	remove := func(t *testing.T, w *peopletest.World, id string) { w.OK(w.Remove(t.Context(), id)) }
	for name, c := range map[string]struct {
		before func(*testing.T, *peopletest.World, string)
		do     doer
		action string
		lines  int
	}{
		"end access": {nil, order((*people.Service).EndAccess), "person.end_access", 1},
		"remove":     {nil, order((*people.Service).Remove), "person.remove", 1},
		"take back":  {remove, order((*people.Service).TakeBack), "person.restore", 1},
		"purge":      {remove, order((*people.Service).Purge), "person.purge", 1},
		"first admin": {nil, func(t *testing.T, w *peopletest.World, _ string) func() error {
			challenge := w.Challenge()
			proof := w.Proof("carol", w.Home.Nonce(challenge))
			proof.Email = peopletest.FirstEmail
			token := w.Google.Token(proof)
			return func() error { _, err := w.Exchange(t.Context(), challenge, token); return err }
		}, "person.first_admin", 0},
	} {
		t.Run(name, func(t *testing.T) {
			site := newSignIns(t)
			w := site.world(t)
			id := w.Who(w.SignIn("ann")).Person()
			w.OK(site.s.Write(t.Context(), func(tx Tx) error {
				return errors.Join(tx.AddNode(graph.Node{ID: "orchard", Kind: "project"}),
					changeTx{tx}.AddLink("l1", graph.Pair{Kind: "member_of", From: id, To: "orchard"}))
			}))
			if c.before != nil {
				c.before(t, w, id)
			}
			count := func() (n [3]int) {
				for i, q := range []string{"SELECT number FROM audit", "SELECT number FROM receipt", "SELECT number FROM line"} {
					n[i] = len(site.list(q))
				}
				return n
			}
			before := count()
			steps := stopEverywhere(t, site.s, c.do(t, w, id))
			t.Logf("stopped at %d steps", steps)
			if after := count(); steps < 12 || after != [3]int{before[0] + 1, before[1] + 1, before[2] + c.lines} {
				t.Errorf("%d steps, rows of audit, receipts and waiting work: %v, before %v", steps, after, before)
			}
			if got := site.list("SELECT action FROM audit ORDER BY number DESC LIMIT 1"); !slices.Equal(got, []string{c.action}) {
				t.Errorf("the audit says %q", got)
			}
		})
	}
	// The changes of a sign-in itself, which have no receipt.
	noTokens := func(_ people.Tokens, err error) error { return err }
	for name, prepare := range map[string]func(*testing.T, *peopletest.World) func() error{
		"sign out": func(t *testing.T, w *peopletest.World) func() error {
			have := w.SignIn("ann")
			return func() error { return w.SignOut(t.Context(), have.Renewal) }
		},
		"sign-in of somebody new": func(t *testing.T, w *peopletest.World) func() error {
			challenge, token := w.Begin("ann")
			return func() error { return noTokens(w.Exchange(t.Context(), challenge, token)) }
		},
		"sign-in of somebody known": func(t *testing.T, w *peopletest.World) func() error {
			w.SignIn("ann")
			w.Clock.Add(time.Minute)
			challenge, token := w.Begin("ann")
			return func() error { return noTokens(w.Exchange(t.Context(), challenge, token)) }
		},
		// Their row is there, so that a family that is written outside would hold.
		"first admin whose usage came before": func(t *testing.T, w *peopletest.World) func() error {
			_, err := w.AuthenticateUsage(t.Context(), w.Google.Token(w.Proof("carol", "")))
			w.OK(err)
			w.Clock.Add(time.Minute)
			challenge := w.Challenge()
			proof := w.Proof("carol", w.Home.Nonce(challenge))
			proof.Email = peopletest.FirstEmail
			token := w.Google.Token(proof)
			return func() error { return noTokens(w.Exchange(t.Context(), challenge, token)) }
		},
		"usage of somebody new": func(t *testing.T, w *peopletest.World) func() error {
			token := w.Google.Token(w.Proof("ann", ""))
			return func() error { _, err := w.AuthenticateUsage(t.Context(), token); return err }
		},
		"renewal": func(t *testing.T, w *peopletest.World) func() error {
			have := w.SignIn("ann")
			return func() error { return noTokens(w.Renew(t.Context(), have.Renewal)) }
		},
		"extension": func(t *testing.T, w *peopletest.World) func() error {
			have := w.SignIn("ann")
			w.Clock.Add(time.Minute)
			token := w.Google.Token(w.Proof("ann", ""))
			return func() error { return noTokens(w.Extend(t.Context(), have.Renewal, token)) }
		},
	} {
		t.Run(name, func(t *testing.T) {
			site := newSignIns(t)
			do := prepare(t, site.world(t))
			t.Logf("stopped at %d steps", stopEverywhere(t, site.s, do))
		})
	}
}

// SQLite fails once at each step in turn while a used token comes again. Until the token is
// found nothing changes. After that a second write ends the sign-in, and it goes completely.
func TestOneFaultDoesNotSaveAStolenSignIn(t *testing.T) {
	repaired := 0
	for try := 2; ; try++ {
		site := newSignIns(t)
		w := site.world(t)
		used := w.SignIn("ann")
		_, err := w.Renew(t.Context(), used.Renewal)
		w.OK(err)
		disk, before := site.s.w, dump(t, site.s.w)
		step, count := try/2, 0
		site.s.w = flaky{Conn: disk, at: step, count: &count, gone: try%2 == 1}
		_, err = w.Renew(t.Context(), used.Renewal)
		site.s.w = disk
		left := len(site.list("SELECT id FROM family")) + len(site.list("SELECT family FROM credential"))
		switch {
		case people.ReasonOf(err) == people.Reused && left == 0:
			if count < step {
				if step < 8 || repaired < 2 {
					t.Errorf("%d steps, and %d faults were repaired", step-1, repaired)
				}
				return
			}
			repaired++
		case !errors.Is(err, errFault) || dump(t, disk) != before || repaired > 0:
			t.Fatalf("step %d: %v, and %d rows are left", step, err, left)
		}
	}
}

// dead is a disk that takes nothing.
type dead struct{ sqlitefile.Conn }

func (dead) Tx(func(sqlitefile.Conn) error) error { return errDisk }

var errDisk = errors.New("the disk takes nothing")

// lost is a disk that lets every statement run and then reports that nothing was kept.
type lost struct{ sqlitefile.Conn }

func (l lost) Tx(fn func(sqlitefile.Conn) error) error {
	return l.Conn.Tx(func(c sqlitefile.Conn) error { return errors.Join(fn(c), errDisk) })
}

// The disk fails while a used token comes again, and works later. Of two sign-ins of the
// same person only the stolen one ends, and it stays ended after a restart.
func TestAStolenSignInEndsWhenTheDiskWorksAgain(t *testing.T) {
	for name, again := range map[string]func(*peopletest.World){
		"the server goes on": func(w *peopletest.World) { w.Clock.Add(time.Minute) },
		"the server stops":   func(w *peopletest.World) { w.OK(w.Close()) },
	} {
		t.Run(name, func(t *testing.T) {
			site := newSignIns(t)
			w := site.world(t)
			used, second := w.SignIn("ann"), w.SignIn("ann")
			next, err := w.Renew(t.Context(), used.Renewal)
			w.OK(err)
			disk := site.s.w
			site.s.w = lost{disk}
			if _, err := w.Renew(t.Context(), used.Renewal); !errors.Is(err, errDisk) {
				t.Errorf("the used token: %v", err)
			}
			site.s.w = dead{disk}
			w.Clock.Add(3 * time.Second)
			check := func(when string, families int) {
				t.Helper()
				if _, err := w.Authenticate(t.Context(), next.Access); people.ReasonOf(err) != people.NoToken {
					t.Errorf("%s, the stolen sign-in: %v", when, err)
				}
				if _, err := w.Authenticate(t.Context(), second.Access); err != nil {
					t.Errorf("%s, the other one: %v", when, err)
				}
				if got := site.list("SELECT id FROM family"); len(got) != families {
					t.Errorf("%s, %d sign-ins are stored", when, len(got))
				}
			}
			check("while the disk fails", 2)
			site.s.w = disk
			again(w)
			check("when the disk works", 1)
			w.Restart(site.reopen())
			check("after a restart", 1)
		})
	}
}

// meanwhile runs something before a write is stored, and something else between the moment
// from which a read sees the store and the read itself.
type meanwhile struct {
	*signIns
	written, read func()
}

func (m *meanwhile) Write(ctx context.Context, fn func(context.Context, people.Tx) error) error {
	return m.signIns.Write(ctx, func(ctx context.Context, tx people.Tx) error { defer m.written(); return fn(ctx, tx) })
}

func (m *meanwhile) Read(ctx context.Context, fn func(context.Context, people.View) error) error {
	return m.signIns.Read(ctx, func(ctx context.Context, v people.View) error {
		if _, err := v.Installation(); err != nil { // From here on it sees no later write.
			return err
		}
		m.read()
		return fn(ctx, v)
	})
}

// An answer begins after the open ones were cut, and it still sees the stolen sign-in in
// the store when that has ended already.
func TestAnAnswerThatBeganDuringATheftIsCutToo(t *testing.T) {
	site := newSignIns(t)
	w := site.world(t)
	used := w.SignIn("ann")
	next, err := w.Renew(t.Context(), used.Renewal)
	w.OK(err)
	who, nothing := w.Who(next), func() {}
	store := &meanwhile{signIns: site, written: nothing, read: nothing}
	on := w.Fixture
	on.Store = store
	w.Restart(on)
	reads, ended, over := make(chan struct{}), make(chan struct{}), make(chan struct{})
	store.read = func() { close(reads); <-ended }
	store.written = func() {
		go func() {
			defer close(over)
			answer, err := w.Service.Follow(t.Context(), who)
			if err != nil {
				return // Refused is as good.
			}
			defer answer.Close()
			if answer.Context.Err() == nil {
				t.Error("the answer goes on")
			}
		}()
		<-reads
	}
	_, err = w.Renew(t.Context(), used.Renewal)
	w.Refused(err, people.Reused)
	close(ended)
	<-over
}

// once is a disk that reports one time that nothing was kept.
type once struct {
	sqlitefile.Conn
	failed *atomic.Bool
}

func (o once) Tx(fn func(sqlitefile.Conn) error) error {
	if o.failed.Swap(true) {
		return o.Conn.Tx(fn)
	}
	return lost{o.Conn}.Tx(fn)
}

// held is a store in which a write waits at the beginning of its transaction.
type held struct {
	*signIns
	begun, goOn chan struct{}
}

func (h *held) Write(ctx context.Context, fn func(context.Context, people.Tx) error) error {
	return h.signIns.Write(ctx, func(ctx context.Context, tx people.Tx) error {
		close(h.begun)
		<-h.goOn
		return fn(ctx, tx)
	})
}

// A request with a used token is in its transaction when the server stops, and stays there
// for longer than the server waits for requests. It finds the theft only after that, and then
// the disk fails once. A stop that reports no trouble has ended the sign-in in the store.
func TestTheServerStopsWhileATheftIsBeingFound(t *testing.T) {
	site := newSignIns(t)
	w := site.world(t)
	used := w.SignIn("ann")
	next, err := w.Renew(t.Context(), used.Renewal)
	w.OK(err)
	store := &held{signIns: site, begun: make(chan struct{}), goOn: make(chan struct{})}
	on := w.Fixture
	on.Store = store
	w.Restart(on)
	site.s.w = once{site.s.w, new(atomic.Bool)}

	quiet := slog.New(slog.DiscardHandler)
	health := server.NewHealth(func(context.Context) error { return nil }, quiet)
	g, err := guard.New(guard.Options{Log: quiet}, guard.Route{Method: "GET", Path: "/renew", Rule: guard.Open("a test"),
		Handler: func(_ http.ResponseWriter, r *http.Request, _ people.Subject) {
			_, _ = w.Renew(r.Context(), used.Renewal)
		}})
	w.OK(err)
	ln, err := server.Listen("127.0.0.1:0", false)
	w.OK(err)
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	served := make(chan error, 1)
	go func() { served <- server.Run(ctx, ln, g, health, quiet) }()
	go func() {
		if answer, err := http.Get("http://" + ln.Addr().String() + "/renew"); err == nil {
			_ = answer.Body.Close()
		}
	}()
	<-store.begun
	stop()
	w.OK(<-served) // The request is still there.

	// This is the order in which herdsman cloud serve stops.
	closed := make(chan error, 1)
	go func() { closed <- errors.Join(w.Close(), site.s.Close()) }()
	time.Sleep(300 * time.Millisecond) // Whoever does not wait is through by now.
	close(store.goOn)
	w.OK(<-closed)
	w.Restart(site.reopen())
	if _, err := w.Authenticate(t.Context(), next.Access); people.ReasonOf(err) != people.NoToken {
		t.Errorf("the stop reported no trouble, and the stolen sign-in counts: %v", err)
	}
}

// killer stops the whole process at a step.
type killer struct {
	sqlitefile.Conn
	left *int
}

func (k killer) step() {
	if *k.left--; *k.left == 0 {
		stopHard()
	}
}

func (k killer) Exec(q string, args ...any) (int64, error) {
	k.step()
	return k.Conn.Exec(q, args...)
}

func (k killer) Query(q string, args []any, fn func(sqlitefile.Row) error) error {
	k.step()
	return k.Conn.Query(q, args, fn)
}

func (k killer) Tx(fn func(sqlitefile.Conn) error) error {
	err := k.Conn.Tx(func(c sqlitefile.Conn) error {
		err := fn(killer{c, k.left})
		k.step()
		return err
	})
	k.step() // It is committed, and nobody has heard of it.
	return err
}

// peopleChild removes a person in a process of its own, which is killed at a step.
func peopleChild(path, person string, step int) *exec.Cmd {
	c := exec.Command(os.Args[0], "-test.run=^TestPeopleChild$", "-test.v")
	c.Env = append(os.Environ(), "HERDSMAN_PEOPLE_CHILD="+path, "HERDSMAN_PEOPLE_PERSON="+person, "HERDSMAN_PEOPLE_STEP="+strconv.Itoa(step))
	return c
}

func TestPeopleChild(t *testing.T) {
	path, person := os.Getenv("HERDSMAN_PEOPLE_CHILD"), os.Getenv("HERDSMAN_PEOPLE_PERSON")
	if path == "" {
		t.Skip("only other tests run it")
	}
	if person == "" {
		_, err := Open(t.Context(), path, peopleOptions(t, clockAt(day)))
		fmt.Println("refused:", errors.Is(err, ErrInUse))
		return
	}
	stolen := os.Getenv("HERDSMAN_PEOPLE_STOLEN") != ""
	step, err := strconv.Atoi(os.Getenv("HERDSMAN_PEOPLE_STEP"))
	must(t, err)
	site := &signIns{t: t, path: path, clock: &siteClock{func() time.Time { return at(1) }}}
	w := site.world(t)
	real := site.s.w
	site.s.w = killer{real, &step}
	if stolen { // person is a renewal token that was used before
		_, err := w.Renew(t.Context(), person)
		site.s.w = real
		fmt.Println("reason:", people.ReasonOf(err))
		site.close()
		return
	}
	done, err := w.Service.Remove(t.Context(), w.Order(), person)
	site.s.w = real
	w.OK(err)
	fmt.Println("removed, repeated:", done.Repeated)
	site.close()
}

func TestTwoProcessesOnThePeople(t *testing.T) {
	site := newSignIns(t)
	w := site.world(t)
	have := w.SignIn("ann")
	out, err := peopleChild(site.path, "", 0).CombinedOutput()
	if err != nil || !strings.Contains(string(out), "refused: true") {
		t.Fatalf("%v\n%s", err, out)
	}
	w.Who(have)
	w.SignIn("bob")
}

func TestAKilledRemovalIsWholeOrNothing(t *testing.T) {
	site := newSignIns(t)
	w := site.world(t)
	signInFirst(t, w, "first")
	person := w.Who(w.SignIn("ann")).Person()
	state := func() string {
		site.reopen()
		return dump(t, site.s.w)
	}
	before, after, kills, late := state(), "", 0, 0
	for step := 1; ; step++ {
		site.close()
		site.s = nil
		out, err := peopleChild(site.path, person, step).CombinedOutput()
		now := state()
		if after == "" && now != before {
			after = now
			for _, want := range []string{"person.remove", `line|"1"|"stop ` + person, "blocked|"} {
				if !strings.Contains(after, want) {
					t.Fatalf("step %d: a removal without %q:\n%s", step, want, after)
				}
			}
			if len(site.list("SELECT id FROM family WHERE person = ?", person)) > 0 {
				t.Fatalf("step %d: the sign-in goes on", step)
			}
		}
		if now != before && now != after {
			t.Fatalf("step %d left a part:\n%s", step, now)
		}
		if err == nil {
			// The order of a killed process is known, so this one is a repeat.
			if !strings.Contains(string(out), "repeated: true") {
				t.Errorf("%s", out)
			}
			break
		}
		if !killed(err) || step > 500 {
			t.Fatalf("step %d: %v\n%s", step, err, out)
		}
		if kills++; now == after {
			late++
		}
	}
	t.Logf("killed at %d steps, %d of them behind the commit", kills, late)
	if kills < 12 || late == 0 {
		t.Errorf("killed at %d steps, %d of them behind the commit", kills, late)
	}
}

func TestAKilledRenewalOfAStolenTokenEndsTheSignInWithItsDecision(t *testing.T) {
	site := newSignIns(t)
	w := site.world(t)
	start := w.SignIn("ann")
	_, err := w.Renew(t.Context(), start.Renewal)
	w.OK(err)
	state := func() string {
		site.reopen()
		return dump(t, site.s.w)
	}
	before, late := state(), 0
	for step := 1; step < 100; step++ {
		site.close()
		site.s = nil
		c := peopleChild(site.path, start.Renewal, step)
		c.Env = append(c.Env, "HERDSMAN_PEOPLE_STOLEN=yes")
		out, err := c.CombinedOutput()
		if now := state(); now != before {
			late++
			if families := site.list("SELECT id FROM family"); len(families) != 0 {
				t.Fatalf("step %d: something was written, and the sign-in goes on", step)
			}
		}
		if err == nil {
			// The token is gone with its sign-in, which an earlier process has ended.
			if !strings.Contains(string(out), "reason: "+string(people.NoToken)) || late < 2 {
				t.Errorf("%d times behind the commit\n%s", late, out)
			}
			return
		}
		if !killed(err) {
			t.Fatalf("step %d: %v\n%s", step, err, out)
		}
	}
	t.Error("it never ended")
}

// The receipts alone bring an empty installation to the same people, blocks, rights and
// first admin. That is what a restore of an older copy needs.
func TestTheReceiptsAreEnoughToDoItAgain(t *testing.T) {
	site := newSignIns(t)
	w := site.world(t)
	signInFirst(t, w, "first")
	ids := map[string]string{}
	for _, name := range []string{"ann", "bob", "eve", "dan"} {
		ids[name] = w.Who(w.SignIn(name)).Person()
	}
	w.OK(w.EndAccess(t.Context(), ids["ann"]))
	w.Clock.Add(time.Minute)
	w.OK(w.Remove(t.Context(), ids["bob"]))
	w.OK(w.Remove(t.Context(), ids["eve"]))
	w.OK(w.Remove(t.Context(), ids["dan"]))
	w.Clock.Add(time.Minute)
	w.OK(w.TakeBack(t.Context(), ids["bob"]))
	w.OK(w.Purge(t.Context(), ids["eve"]))
	w.Clock.Correct(time.Hour)
	w.OK(w.EndAccess(t.Context(), ids["bob"]))
	w.Clock.Correct(-time.Hour)
	role, err := peoplechange.NewAdmins(site, site.port)
	w.OK(err)
	for name, do := range map[string]func(context.Context, people.Order, string) (people.Done, error){"ann": role.Grant, "bob": role.Revoke} {
		_, err := role.Grant(t.Context(), w.Order(), ids[name])
		w.OK(err)
		_, err = do(t.Context(), w.Order(), ids[name])
		w.OK(err)
	}

	var rs []receipt.Receipt
	must(t, site.s.Read(t.Context(), func(v View) (err error) { rs, err = v.receipts("WHERE number > 1 ORDER BY number"); return err }))
	copied := newSignIns(t)
	copied.reopen()
	// A restored copy is the same installation, so it has the same keys.
	copied.s.personKey, copied.s.requestKey = site.s.personKey, site.s.requestKey
	must(t, copied.s.write(t.Context(), true, func(tx changeTx) error {
		all := map[string]change.Action{}
		for _, a := range peoplechange.Actions() {
			all[a.Name] = a
		}
		for _, r := range rs {
			c := r.Change
			if err := all[c.Action].Apply(peopleTx{tx}, &c); err != nil {
				return fmt.Errorf("%s: %w", c.Action, err)
			}
			if err := tx.keepRequest(*c.Request, []string{fmt.Sprint(r.Number)}); err != nil {
				return err
			}
		}
		return nil
	}))
	for _, q := range []string{
		"SELECT id || '|' || issuer || '|' || subject || '|' || COALESCE(ended_at, 'never') || '|' || undated || '|' || generation FROM person ORDER BY id",
		"SELECT issuer || '|' || subject FROM blocked ORDER BY subject", "SELECT person FROM first_admin",
		"SELECT person || '|' || computer || '|' || id || '|' || hex(digest) || '|' || results FROM operation ORDER BY person, computer, id",
		"SELECT id || '|' || kind || '|' || src || '|' || dst || '|' || (to_at IS NULL) FROM link ORDER BY id",
	} {
		if was, is := site.list(q), copied.list(q); len(was) == 0 || !slices.Equal(was, is) {
			t.Errorf("%s\nbefore %q\n again %q", q, was, is)
		}
	}
	// An order whose answer was lost, and that comes again after the restore, does nothing.
	order := people.Order{Actor: "admin", Computer: peopletest.Computer, ID: "order-5", Allowed: func(context.Context) (string, error) { return "test", nil }}
	again := copied.world(t)
	copied.s.personKey, copied.s.requestKey = site.s.personKey, site.s.requestKey
	if done, err := again.Service.TakeBack(t.Context(), order, ids["bob"]); err != nil || !done.Repeated {
		t.Errorf("%+v, %v", done, err)
	}
	// Those who were removed are refused in the copy too, and everybody keeps their id.
	next := copied.world(t)
	next.Clock.Add(time.Hour)
	for name, want := range map[string]people.Reason{"ann": "", "eve": people.PersonRemoved, "dan": people.PersonRemoved, "bob": people.EndUndated} {
		who, err := next.AuthenticateUsage(t.Context(), next.Google.Token(next.Proof(name, "")))
		if next.Refused(err, want); err == nil && who.Person() != ids[name] {
			t.Errorf("%s is %s now, and was %s", name, who.Person(), ids[name])
		}
	}
}

// The store may date a change later than it was, so that its dates never go back. The
// sign-ins go by their own time, or somebody would be locked out until then.
func TestALaterDateOfAChangeLocksNobodyOut(t *testing.T) {
	site := newSignIns(t)
	w := site.world(t)
	id := w.Who(w.SignIn("ann")).Person()
	// Somebody set the clock of the store a year ahead for one write, and then right again.
	site.clock.now = func() time.Time { return w.Clock.Now().Add(365 * 24 * time.Hour) }
	mark := site.clock.now().UnixMilli()
	w.OK(site.s.Write(t.Context(), func(tx Tx) error { return tx.AddNode(graph.Node{ID: "orchard", Kind: "project"}) }))
	site.clock.now = w.Clock.Now
	w.OK(w.EndAccess(t.Context(), id))
	w.Clock.Add(time.Second)
	w.SignIn("ann")
	w.OK(w.Remove(t.Context(), id))
	_, err := w.AuthenticateUsage(t.Context(), w.Google.Token(w.Proof("ann", "")))
	w.Refused(err, people.PersonRemoved)
	w.OK(w.TakeBack(t.Context(), id))
	w.Clock.Add(time.Second)
	w.SignIn("ann")
	// Everything beside the sign-ins has the date of the change.
	w.OK(w.Remove(t.Context(), id))
	bob := w.Who(w.SignIn("bob")).Person()
	last := site.list("SELECT at FROM audit ORDER BY number DESC LIMIT 1")
	if got := site.list("SELECT at FROM blocked"); !slices.Equal(got, last) {
		t.Errorf("blocked at %q, removed at %q", got, last)
	}
	if got := site.list("SELECT count(*) FROM node WHERE id = ? AND added_at > ?", bob, mark); !slices.Equal(got, []string{"1"}) {
		t.Error("a person's node has another date")
	}
	if got := site.list("SELECT count(*) FROM audit WHERE at > ?", mark); !slices.Equal(got, []string{"4"}) {
		t.Errorf("%q entries are behind the mark, want 4", got)
	}
}

// The clock is behind what is written, also behind the start of the links that have to end.
func TestAClockThatIsBehindBlocksNoEnd(t *testing.T) {
	for name, end := range map[string]func(*peopletest.World, context.Context, string) error{
		"end access": (*peopletest.World).EndAccess, "remove": (*peopletest.World).Remove,
	} {
		t.Run(name, func(t *testing.T) {
			site := newSignIns(t)
			w := site.world(t)
			signInFirst(t, w, "first")
			have := w.SignIn("ann")
			id := w.Who(have).Person()
			w.OK(site.s.Write(t.Context(), func(tx Tx) error {
				return errors.Join(tx.AddNode(graph.Node{ID: "orchard", Kind: "project"}),
					changeTx{tx}.AddLink("l1", graph.Pair{Kind: "member_of", From: id, To: "orchard"}))
			}))
			w.Clock.Correct(-48 * time.Hour)
			w.OK(end(w, t.Context(), id))
			w.Clock.Correct(48 * time.Hour)
			_, err := w.Authenticate(t.Context(), have.Access)
			w.Refused(err, people.NoToken)
			if got := site.list("SELECT id FROM link WHERE src = ? AND to_at IS NULL", id); name == "remove" && len(got) != 0 {
				t.Errorf("links go on: %q", got)
			}
		})
	}
}

// Nobody can forget the changes of people: the store does not open on their receipts, and
// where there are none yet, nothing of people starts.
func TestAStoreWithoutTheChangesOfPeople(t *testing.T) {
	site := newSignIns(t)
	without := peopleOptions(t, site.clock)
	without.Actions = nil
	s, err := Open(t.Context(), site.path, without)
	must(t, err)
	if _, err := peoplechange.New(s.Joined(), home); !errors.Is(err, change.ErrUnknownAction) {
		t.Errorf("no receipt yet: %v", err)
	}
	must(t, s.Close())
	if _, err := peoplechange.New(change.Joined{}, home); err == nil {
		t.Error("a port without a store")
	}

	w := site.world(t)
	w.OK(w.EndAccess(t.Context(), w.Who(signInFirst(t, w, "first")).Person()))
	w.OK(w.Remove(t.Context(), w.Who(w.SignIn("ann")).Person()))
	before := dump(t, site.s.w)
	site.close()
	site.s = nil
	// Also with a newer schema at hand: what is refused is not migrated.
	newer := func(o Options) Options {
		o.schema = withFiles(t, lineSQL)
		o.schema.Files.(fstest.MapFS)[fmt.Sprintf("schema/cloud/%04d_more.sql", ownFiles(t)+2)] = &fstest.MapFile{Data: []byte("CREATE TABLE more (x TEXT) STRICT;")}
		o.tables = append(slices.Clone(o.tables), table{name: "more", kept: []string{"x"}})
		return o
	}
	for i, missing := range peoplechange.Actions() {
		o := peopleOptions(t, site.clock)
		o.Actions = slices.Delete(slices.Clone(o.Actions), i, i+1)
		used := missing.Name == "person.end_access" || missing.Name == "person.remove" || missing.Name == "person.first_admin"
		tries := []Options{o}
		if used {
			tries = append(tries, newer(o))
		}
		for _, o := range tries {
			s, err := Open(t.Context(), site.path, o)
			if err == nil {
				must(t, s.Close())
			}
			if used != errors.Is(err, change.ErrUnknownAction) || !used && err != nil {
				t.Errorf("without %s: %v", missing.Name, err)
			}
			if used && !strings.Contains(err.Error(), missing.Name) {
				t.Errorf("the error does not name %s: %v", missing.Name, err)
			}
		}
	}
	site.reopen()
	if dump(t, site.s.w) != before {
		t.Error("a refusal changed the file")
	}
	twice := peopleOptions(t, site.clock)
	twice.Actions = append(twice.Actions, twice.Actions[0])
	if _, err := Open(t.Context(), t.TempDir(), twice); err == nil || !strings.Contains(err.Error(), "exists") {
		t.Errorf("two actions of one name: %v", err)
	}
}

func TestTheFirstAdminAndTheLast(t *testing.T) {
	site := newSignIns(t)
	w := site.world(t)
	first := w.Who(signInFirst(t, w, "first")).Person()
	second := w.Who(signInFirst(t, w, "second")).Person() // The email alone makes no other one.
	admins := func() []string {
		return site.list("SELECT src FROM link WHERE kind = 'platform_admin_of' AND dst = ? AND to_at IS NULL", home)
	}
	if got := admins(); !slices.Equal(got, []string{first}) || !slices.Equal(site.list("SELECT person FROM first_admin"), got) {
		t.Fatalf("admins: %q", got)
	}
	if err := w.Remove(t.Context(), first); !errors.Is(err, peoplechange.ErrLastAdmin) {
		t.Errorf("the last admin goes: %v", err)
	}
	w.OK(w.EndAccess(t.Context(), first))
	w.OK(site.s.Write(t.Context(), func(tx Tx) error {
		return changeTx{tx}.AddLink("l2", graph.Pair{Kind: "platform_admin_of", From: second, To: home})
	}))
	w.OK(w.Remove(t.Context(), first))
	if got := admins(); !slices.Equal(got, []string{second}) {
		t.Errorf("admins: %q", got)
	}
	if err := w.Remove(t.Context(), second); !errors.Is(err, peoplechange.ErrLastAdmin) {
		t.Errorf("the last admin goes: %v", err)
	}
	// A right that somebody gave to the removed one by mistake makes no admin.
	w.OK(site.s.Write(t.Context(), func(tx Tx) error {
		return changeTx{tx}.AddLink("l3", graph.Pair{Kind: "platform_admin_of", From: first, To: home})
	}))
	if err := w.Remove(t.Context(), second); !errors.Is(err, peoplechange.ErrLastAdmin) {
		t.Errorf("only a removed admin would stay: %v", err)
	}
	w.OK(site.s.write(t.Context(), true, func(tx changeTx) error {
		return tx.EndLink(graph.Pair{Kind: "platform_admin_of", From: first, To: home})
	}))
	// The role does not come back with the person, and nobody becomes the first one again.
	w.OK(w.Purge(t.Context(), first))
	if got := site.list("SELECT person FROM first_admin"); !slices.Equal(got, []string{first}) {
		t.Errorf("the first admin is forgotten: %q", got)
	}
	w.OK(w.TakeBack(t.Context(), first))
	w.Clock.Add(time.Second)
	signInFirst(t, w, "first")
	if got := admins(); !slices.Equal(got, []string{second}) {
		t.Errorf("admins: %q", got)
	}
}

func TestTwoAdminsWhoRemoveEachOther(t *testing.T) {
	for range 10 {
		site := newSignIns(t)
		w := site.world(t)
		ids := []string{w.Who(signInFirst(t, w, "first")).Person(), w.Who(w.SignIn("second")).Person()}
		w.OK(site.s.Write(t.Context(), func(tx Tx) error {
			return changeTx{tx}.AddLink("l2", graph.Pair{Kind: "platform_admin_of", From: ids[1], To: home})
		}))
		asked := make(chan struct{}, 2)
		var inside atomic.Int32
		errs, all := make([]error, 2), sync.WaitGroup{}
		for i := range errs {
			order := w.Order()
			order.Allowed = func(context.Context) (string, error) {
				if inside.Add(1) == 1 {
					// The other one has asked too, and waits for the end of this one.
					<-asked
					<-asked
					time.Sleep(5 * time.Millisecond)
				}
				return "test", nil
			}
			all.Go(func() {
				asked <- struct{}{}
				_, errs[i] = w.Service.Remove(t.Context(), order, ids[i])
			})
		}
		all.Wait()
		if (errs[0] == nil) == (errs[1] == nil) || !errors.Is(errors.Join(errs...), peoplechange.ErrLastAdmin) {
			t.Fatalf("both or none: %v", errs)
		}
		stays := ids[0]
		if errs[0] == nil {
			stays = ids[1]
		}
		if got := site.list("SELECT src FROM link WHERE kind = 'platform_admin_of' AND to_at IS NULL"); !slices.Equal(got, []string{stays}) {
			t.Fatalf("admins %q, want %s", got, stays)
		}
		if got := site.list("SELECT id FROM person p WHERE NOT EXISTS (SELECT 1 FROM blocked b WHERE b.subject = p.subject)"); !slices.Equal(got, []string{stays}) {
			t.Fatalf("active %q, want %s", got, stays)
		}
	}
}

func TestManyFirstAdminsAtOnce(t *testing.T) {
	site := newSignIns(t)
	w := site.world(t)
	errs, all, begin := make([]error, 6), sync.WaitGroup{}, make(chan struct{})
	for i := range errs {
		challenge := w.Challenge()
		proof := w.Proof(fmt.Sprint("admin", i), w.Home.Nonce(challenge))
		proof.Email = peopletest.FirstEmail
		token := w.Google.Token(proof)
		all.Go(func() { <-begin; _, errs[i] = w.Exchange(t.Context(), challenge, token) })
	}
	close(begin)
	all.Wait()
	w.OK(errors.Join(errs...))
	first := site.list("SELECT person FROM first_admin")
	if len(first) != 1 || len(site.list("SELECT id FROM person")) != len(errs) {
		t.Errorf("first admin %q", first)
	}
	for _, q := range []string{"SELECT src FROM link WHERE kind = 'platform_admin_of'", "SELECT actor FROM audit WHERE action = 'person.first_admin'"} {
		if got := site.list(q); !slices.Equal(got, first) {
			t.Errorf("%s: %q, want %q", q, got, first)
		}
	}
}

// Who else is an admin costs one question, however many there are.
func TestARemovalDoesNotReadAllAdmins(t *testing.T) {
	site := newSignIns(t)
	w := site.world(t)
	admin := w.Who(signInFirst(t, w, "first")).Person()
	member := w.Who(w.SignIn("member")).Person()
	steps := func(person string) (n int) {
		real := site.s.w
		site.s.w = flaky{Conn: real, count: &n}
		defer func() { site.s.w = real }()
		err := site.Write(t.Context(), func(ctx context.Context, _ people.Tx) error { return site.port.MayGo(ctx, person) })
		if err != nil && (person == member || !errors.Is(err, peoplechange.ErrLastAdmin)) {
			t.Error(err)
		}
		return n
	}
	add := func(n int) {
		for range n {
			id := w.Who(w.SignIn(fmt.Sprint("a", w.Order().ID))).Person()
			w.OK(site.s.Write(t.Context(), func(tx Tx) error {
				return changeTx{tx}.AddLink("l"+id, graph.Pair{Kind: "platform_admin_of", From: id, To: home})
			}))
		}
	}
	one := steps(member)
	add(1)
	two := steps(admin)
	add(30)
	if many := steps(member); many != one {
		t.Errorf("a member: %d steps with one admin, %d with many", one, many)
	}
	if many := steps(admin); many != two {
		t.Errorf("an admin: %d steps with two admins, %d with many", two, many)
	}
}

// The file was made by the store before it had people, with a link that holds, one that
// ended, and the receipt of a removal.
func TestAFileFromBeforeThePeople(t *testing.T) {
	const installation = "cloud_tcypc7tbecp4mc32hl6grgcoby"
	packed, err := os.Open("testdata/cloud-v1.db.gz")
	must(t, err)
	defer packed.Close()
	unpacked, err := gzip.NewReader(packed)
	must(t, err)
	old, err := io.ReadAll(unpacked)
	must(t, err)
	site := &signIns{t: t, path: t.TempDir(), clock: &siteClock{func() time.Time { return at(5) }}}
	f := folder(site.path)
	must(t, os.Mkdir(filepath.Dir(f.db()), 0o700))
	must(t, os.WriteFile(f.db(), old, 0o600))
	must(t, f.writeMarker(installation))

	without := peopleOptions(t, site.clock)
	without.Actions = nil
	if _, err := Open(t.Context(), site.path, without); !errors.Is(err, change.ErrUnknownAction) {
		t.Errorf("without the actions of people: %v", err)
	}
	if now, err := os.ReadFile(f.db()); err != nil || !bytes.Equal(now, old) {
		t.Errorf("a refusal changed the file (%v)", err)
	}
	w := site.world(t)
	t.Cleanup(site.close)
	if got := site.list("SELECT src FROM link WHERE to_at IS NULL"); !slices.Equal(got, []string{"bob"}) {
		t.Errorf("links of %q", got)
	}
	plan := func(s *Store) (steps string) {
		must(t, s.w.Query("EXPLAIN QUERY PLAN "+qActions, nil, func(r sqlitefile.Row) error { steps += r.Text(3) + "\n"; return nil }))
		return steps
	}
	fresh := newSignIns(t)
	fresh.reopen()
	if got := plan(site.s); got != plan(fresh.s) || strings.Count(got, "receipt_action") != 2 {
		t.Errorf("the plan in an older file:\n%s", got)
	}
	schema := "SELECT COALESCE(sql, name) FROM sqlite_schema ORDER BY type, name"
	if got, want := site.list(schema), fresh.list(schema); !slices.Equal(got, want) {
		t.Errorf("the older file has another schema:\n%q\n%q", got, want)
	}
	signInFirst(t, w, "first")
	// The id comes from the key, the installation and the identity. When the way to it
	// changes, a restored copy gives people other ids than its receipts have.
	ann := w.Who(w.SignIn("ann")).Person()
	if ann != "person_LnEKjU0Nic-mc928Txqr_A" {
		t.Errorf("ann is %s now", ann)
	}
	order := w.Order()
	_, err = w.Service.Remove(t.Context(), order, ann)
	w.OK(err)
	// The same holds for the digest: with another one, a request that comes again after a
	// restore is refused.
	if got := site.list("SELECT lower(hex(digest)) FROM operation WHERE id = ?", order.ID); !slices.Equal(got, []string{"a4d231a70590553ed3f2db4edca8ebb5075ab5cbbaf1e53a572745fcc457c2a0"}) {
		t.Errorf("the digest is %q now", got)
	}
}

// Somebody who came after a backup is the same person in the restored copy, with whatever
// was written about their id in between.
func TestAPersonHasOneIDInEveryCopyOfTheInstallation(t *testing.T) {
	site := newSignIns(t)
	site.reopen()
	site.close()
	site.s = nil
	copied := &signIns{t: t, path: t.TempDir(), clock: site.clock}
	must(t, os.CopyFS(copied.path, os.DirFS(site.path)))
	must(t, filepath.WalkDir(copied.path, func(path string, d os.DirEntry, err error) error {
		mode := os.FileMode(0o600)
		if err == nil && d.IsDir() {
			mode = 0o700
		}
		return errors.Join(err, os.Chmod(path, mode))
	}))
	t.Cleanup(copied.close)
	other := newSignIns(t)

	w, next, elsewhere := site.world(t), copied.world(t), other.world(t)
	fay := w.Who(w.SignIn("fay")).Person()
	next.SignIn("gus") // Who came in between does not matter.
	if got := next.Who(next.SignIn("fay")).Person(); got != fay {
		t.Errorf("fay was %s and is %s in the copy", fay, got)
	}
	if got := elsewhere.Who(elsewhere.SignIn("fay")).Person(); got == fay {
		t.Error("two installations give the same id, so somebody can compare their people")
	}
	// Also when all that is known of them was purged.
	w.OK(w.Remove(t.Context(), fay))
	w.OK(w.Purge(t.Context(), fay))
	w.OK(w.TakeBack(t.Context(), fay))
	w.Clock.Add(time.Second)
	if got := w.Who(w.SignIn("fay")).Person(); got != fay {
		t.Errorf("fay was %s and came back as %s", fay, got)
	}
}

// Who has an id keeps it, however it was made.
func TestAPersonKeepsAnIDOfAnotherKind(t *testing.T) {
	site := newSignIns(t)
	w := site.world(t)
	ann := people.Identity{Issuer: peopletest.Issuer, Subject: "ann"}
	w.OK(site.Write(t.Context(), func(_ context.Context, tx people.Tx) error {
		return tx.SavePerson(people.Person{ID: "person_from_before", Identity: ann, State: people.Active, Added: at(1)})
	}))
	if got := w.Who(w.SignIn("ann")).Person(); got != "person_from_before" {
		t.Errorf("ann is %s now", got)
	}
}

// An older program must say that it is too old, and not that the key is wrong.
func TestAStoreWithAReceiptOfANewerProgram(t *testing.T) {
	site := newSignIns(t)
	site.reopen()
	if _, err := site.s.w.Exec("UPDATE receipt SET body = CAST(json_set(CAST(body AS TEXT), '$.version', 2) AS BLOB)"); err != nil {
		t.Fatal(err)
	}
	site.close()
	site.s = nil
	if _, err := Open(t.Context(), site.path, peopleOptions(t, site.clock)); !errors.Is(err, receipt.ErrNewer) || strings.Contains(err.Error(), "key") {
		t.Error(err)
	}
}

func TestARepeatedOrderEndsNothingNew(t *testing.T) {
	site := newSignIns(t)
	w := site.world(t)
	id := w.Who(w.SignIn("ann")).Person()
	order := w.Order()
	first, err := w.Service.EndAccess(t.Context(), order, id)
	w.OK(err)
	w.Clock.Add(time.Second)
	have := w.SignIn("ann")
	again, err := w.Service.EndAccess(t.Context(), order, id)
	w.OK(err)
	if again.Number != first.Number || !again.Repeated || first.Repeated || len(site.notes()) != 1 {
		t.Errorf("%+v, %+v, %q", first, again, site.notes())
	}
	w.Who(have)
	if _, err := w.Service.Remove(t.Context(), order, id); !errors.Is(err, people.ErrOtherOrder) {
		t.Error("one order did two things")
	}
	no := errors.New("not allowed")
	order = w.Order()
	order.Allowed = func(context.Context) (string, error) { return "", no }
	if _, err := w.Service.EndAccess(t.Context(), order, id); !errors.Is(err, no) {
		t.Error(err)
	}
	order.Allowed = nil
	if _, err := w.Service.EndAccess(t.Context(), order, id); err == nil {
		t.Error("nobody said that it is allowed")
	}
	w.Who(have)
}

func TestAFullDiskStillEndsAccess(t *testing.T) {
	full := realFull(t)
	site := newSignIns(t)
	w := site.world(t)
	ann, bob, id := w.SignIn("ann"), w.SignIn("bob"), ""
	id = w.Who(ann).Person()
	stolen := w.SignIn("eve")
	fresh, err := w.Renew(t.Context(), stolen.Renewal)
	w.OK(err)
	real := site.s.w
	site.s.w = fullUntilReserveIsGone{Conn: real, reserve: site.s.folder.reserve(), err: full, writesOnly: true}
	defer func() { site.s.w = real }()
	challenge, token := w.Begin("carol")
	if _, err := w.Exchange(t.Context(), challenge, token); !errors.Is(err, people.ErrUnavailable) || !errors.Is(err, ErrFull) {
		t.Errorf("a sign-in: %v", err)
	}
	order, asked := w.Order(), 0
	order.Allowed = func(context.Context) (string, error) { asked++; return "test", nil }
	_, err = w.Service.Remove(t.Context(), order, id)
	w.OK(err)
	if asked != 2 || len(site.notes()) != 1 {
		t.Errorf("asked %d times, waiting work %q", asked, site.notes())
	}
	_, err = w.Authenticate(t.Context(), ann.Access)
	w.Refused(err, people.NoToken)
	w.OK(w.SignOut(t.Context(), bob.Renewal))
	_, err = w.Authenticate(t.Context(), bob.Access)
	w.Refused(err, people.NoToken)
	_, err = w.Renew(t.Context(), stolen.Renewal)
	w.Refused(err, people.Reused)
	_, err = w.Authenticate(t.Context(), fresh.Access)
	w.Refused(err, people.NoToken)
}

func TestAJoinedChangeIsPartOfItsTransaction(t *testing.T) {
	site := newSignIns(t)
	site.reopen()
	node := func(id string) func(change.Tx) error {
		return func(tx change.Tx) error { return tx.(peopleTx).AddNode(graph.Node{ID: id, Kind: "project"}) }
	}
	join := joined{site.s}
	if err := join.Change(t.Context(), false, node("p1")); !errors.Is(err, ErrOutside) {
		t.Errorf("outside: %v", err)
	}
	var kept context.Context
	must(t, site.Write(t.Context(), func(ctx context.Context, _ people.Tx) error { kept = ctx; return join.Change(ctx, false, node("p2")) }))
	if err := join.Change(kept, false, node("p3")); !errors.Is(err, ErrOutside) {
		t.Errorf("behind its end: %v", err)
	}
	if err := site.Write(t.Context(), func(ctx context.Context, _ people.Tx) error { return join.Change(ctx, true, node("p4")) }); err == nil {
		t.Error("a restriction in a transaction that cannot use the reserve")
	}
	must(t, site.Restrict(t.Context(), func(ctx context.Context, _ people.Tx) error { return join.Change(ctx, true, node("p5")) }))
	// An error that somebody passes over takes everything back.
	stop := errors.New("stop")
	if err := site.Write(t.Context(), func(ctx context.Context, _ people.Tx) error {
		_ = join.Change(ctx, false, func(tx change.Tx) error { return errors.Join(node("p6")(tx), stop) })
		return nil
	}); !errors.Is(err, stop) {
		t.Errorf("half a change is kept: %v", err)
	}
	if got := site.list("SELECT id FROM node ORDER BY id"); !slices.Equal(got, []string{"p2", "p5"}) {
		t.Errorf("kept %q", got)
	}
}

func TestWhatThePeopleRefuse(t *testing.T) {
	site := newSignIns(t)
	w := site.world(t)
	id := w.Who(w.SignIn("ann")).Person()
	try := func(fn func(people.Tx) error) error {
		return site.Write(t.Context(), func(_ context.Context, tx people.Tx) error { return fn(tx) })
	}
	eve := people.Person{ID: "p9", Identity: people.Identity{Issuer: "i", Subject: "eve"}, State: people.Active, Added: at(2)}
	must(t, site.s.write(t.Context(), true, func(tx changeTx) error { return tx.Block("i", "eve") }))
	if err := try(func(tx people.Tx) error { return tx.SavePerson(eve) }); !errors.Is(err, graph.ErrNotAllowed) {
		t.Errorf("a blocked identity comes in as a new person: %v", err)
	}
	if err := try(func(tx people.Tx) error {
		p, _, err := tx.Person(id)
		p.Subject = "somebody"
		return errors.Join(err, tx.SavePerson(p))
	}); err == nil {
		t.Error("a person gets another identity")
	}
	if err := try(func(tx people.Tx) error {
		return tx.SaveCredential(people.Credential{Family: "none", Kind: people.Access})
	}); !errors.Is(err, graph.ErrUnknown) {
		t.Errorf("a token without a sign-in: %v", err)
	}
	if try(func(tx people.Tx) error { return errors.Join(tx.SetFirstAdmin(id), tx.SetFirstAdmin(id)) }) == nil {
		t.Error("the first admin is made twice")
	}
	if try(func(tx people.Tx) error { return tx.SetFirstAdmin("nobody") }) == nil {
		t.Error("nobody is the first admin")
	}
}

// Tokens are nowhere, and an email only in its own column until it is purged.
func TestNoTokenAndOneEmailInTheFile(t *testing.T) {
	site := newSignIns(t)
	w := site.world(t)
	have := signInFirst(t, w, "first")
	ann := w.SignIn("ann")
	id := w.Who(ann).Person()
	next, err := w.Renew(t.Context(), ann.Renewal)
	w.OK(err)
	rows := dump(t, site.s.w)
	for _, token := range []string{have.Access, have.Renewal, ann.Access, ann.Renewal, next.Access, next.Renewal} {
		if _, body, _ := strings.Cut(token, "_"); strings.Contains(rows, token) || strings.Contains(rows, body) {
			t.Error("a token is in the file")
		}
	}
	emails := func() (n int) {
		for _, row := range strings.Split(dump(t, site.s.w), "\n") {
			if strings.Contains(row, "@example.org") {
				n++
				if !strings.HasPrefix(row, "person|") || strings.Count(row, "@example.org") != 1 {
					t.Errorf("an email elsewhere: %s", row)
				}
			}
		}
		return n
	}
	if n := emails(); n != 2 {
		t.Errorf("%d emails", n)
	}
	w.OK(site.s.Write(t.Context(), func(tx Tx) error { return tx.run("INSERT INTO remark VALUES ('clickup', 'c1', ?, 'hello')", id) }))
	w.OK(w.Remove(t.Context(), id))
	w.OK(w.Purge(t.Context(), id))
	if got := site.list("SELECT tool || id || '|' || at FROM mark"); !slices.Equal(got, site.list("SELECT 'clickupc1|' || at FROM audit ORDER BY number DESC LIMIT 1")) {
		t.Errorf("the purge marks %q", got)
	}
	if n := emails(); n != 1 {
		t.Errorf("%d emails after the purge", n)
	}
	path := site.path
	must(t, site.s.Close())
	site.s = nil
	for _, name := range []string{folder(path).db(), folder(path).db() + "-wal"} {
		if b, err := os.ReadFile(name); err != nil && !errors.Is(err, os.ErrNotExist) || strings.Contains(string(b), "ann@example.org") {
			t.Errorf("%s has the purged email (%v)", name, err)
		}
	}
	// What the register alone does, for the rows that a purge has to find by the person.
	w = site.world(t)
	bob := w.Who(w.SignIn("bob")).Person()
	w.OK(site.s.write(t.Context(), true, func(tx changeTx) error { _, err := tx.Purge(bob); return err }))
	for _, table := range []string{"family", "credential"} {
		if got := site.list("SELECT person FROM "+table+" WHERE person = ?", bob); len(got) != 0 {
			t.Errorf("%s keeps %d rows", table, len(got))
		}
	}
}

// No question reads a whole table, also not behind a foreign key or for a purge.
func TestEveryQuestionHasAnIndex(t *testing.T) {
	site := newSignIns(t)
	site.reopen()
	queries := map[string]string{
		"qInstallation": qInstallation, "qPersonByID": qPersonByID, "qPersonByIdentity": qPersonByIdentity, "qHasLink": qHasLink, "qOtherActive": qOtherActive,
		"qFamilyByID": qFamilyByID, "qToolsOf": qToolsOf, "qWaitingCodes": qWaitingCodes, "qCredential": qCredential, "qAddNode": qAddNode, "qSavePerson": qSavePerson, "qUnblock": qUnblock,
		"qSetFirstAdmin": qSetFirstAdmin, "qSaveFamily": qSaveFamily, "qSaveCredential": qSaveCredential, "qEndFamily": qEndFamily,
		"qEndFamilies": qEndFamilies, "qSpend": qSpend, "qForgetFamilies": qForgetFamilies, "qForgetCredentials": qForgetCredentials,
		"qForgetChallenges": qForgetChallenges, "qActiveAdmin": qActiveAdmin, "qAnyAdmin": qAnyAdmin,
	}
	source, err := os.ReadFile("people.go")
	must(t, err)
	for _, m := range regexp.MustCompile(`(?m)^\t(q[A-Z]\w*) +=`).FindAllStringSubmatch(string(source), -1) {
		if _, ok := queries[m[1]]; !ok && m[1] != "qPerson" && m[1] != "qFamily" {
			t.Errorf("%s is not checked", m[1])
		}
	}
	queries["qActions"], queries["qGrants"] = qActions, qGrants
	queries["cascade"] = "DELETE FROM credential WHERE family = ? AND person = ?"
	for _, table := range register {
		if table.person != "" {
			queries["purge of "+table.name] = "DELETE FROM " + table.name + " WHERE " + table.person + " = ?"
		}
	}
	searches := 0
	for name, q := range queries {
		must(t, site.s.w.Query("EXPLAIN QUERY PLAN "+q, slices.Repeat([]any{nil}, strings.Count(q, "?")), func(r sqlitefile.Row) error {
			step := r.Text(3)
			if strings.HasPrefix(step, "SEARCH") {
				searches++
			}
			if step == "SCAN known" {
				return nil // the short list that qActions makes itself
			}
			if strings.Contains(step, "SCAN") || strings.Contains(step, "TEMP B-TREE") || strings.Contains(step, "AUTOMATIC") {
				t.Errorf("%s: %s", name, step)
			}
			return nil
		}))
	}
	if searches < 15 {
		t.Errorf("only %d searches were seen", searches)
	}
}
