package store

import (
	"errors"
	"fmt"
	"os"
	osexec "os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

var usageAt = UsageQueue{Org: "acme", Endpoint: "https://a.example"}

var usageAda = UsagePerson{Issuer: "https://id.example", Subject: "1", Email: "ada@example.com", SignIn: "s1", SignedIn: time.Unix(1000, 0).UTC()}

func usageStore(t *testing.T, path string) Conn {
	t.Helper()
	c, err := Open(path, Writer, KindAccount)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// usageRows is the outbox as "id=body:state", in order.
func usageRows(t *testing.T, c Conn) []string {
	t.Helper()
	var out []string
	if err := c.Query("SELECT event_id, body, state FROM usage_outbox ORDER BY seq", nil, func(r Row) error {
		out = append(out, r.Text(0)+"="+string(r.Bytes(1))+":"+r.Text(2))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func wantUsageRows(t *testing.T, c Conn, want ...string) {
	t.Helper()
	if got := usageRows(t, c); !slices.Equal(got, want) {
		t.Fatalf("outbox %v, want %v", got, want)
	}
}

func putUsage(t *testing.T, c Conn, id, body string) {
	t.Helper()
	if err := PutUsageEvent(c, usageAt, id, []byte(body)); err != nil {
		t.Fatal(err)
	}
}

func nextUsage(t *testing.T, c Conn, limit int) []UsageEvent {
	t.Helper()
	events, err := NextUsageEvents(c, usageAt, limit)
	if err != nil {
		t.Fatal(err)
	}
	return events
}

func markUsage(t *testing.T, c Conn, e UsageEvent, state UsageState, want bool) {
	t.Helper()
	if got, err := MarkUsageEvent(c, e.Seq, state, e.Digest); err != nil || got != want {
		t.Fatalf("mark %s %s: %v, %v; want %v", e.ID, state, got, err, want)
	}
}

func TestUsageEventIsQueuedAgainOnlyWithAnotherBody(t *testing.T) {
	c := usageStore(t, filepath.Join(dir(t), "a.db"))
	putUsage(t, c, "a", "1")
	putUsage(t, c, "b", "1")
	putUsage(t, c, "a", "1")
	first := nextUsage(t, c, 10)
	if len(first) != 2 || first[0].ID != "a" || string(first[0].Body) != "1" || len(nextUsage(t, c, 1)) != 1 || nextUsage(t, c, 0) != nil || nextUsage(t, c, -1) != nil {
		t.Fatalf("next: %v", first)
	}
	markUsage(t, c, first[0], UsageSent, true)
	putUsage(t, c, "a", "1")
	wantUsageRows(t, c, "a=1:sent", "b=1:queued")
	markUsage(t, c, first[0], UsageRefused, false) // It has its answer.
	putUsage(t, c, "a", "2")
	wantUsageRows(t, c, "a=2:queued", "b=1:queued")
	markUsage(t, c, first[0], UsageSent, false) // The answer is about the old body.
	wantUsageRows(t, c, "a=2:queued", "b=1:queued")
	markUsage(t, c, first[1], UsageRefused, true)
	markUsage(t, c, UsageEvent{ID: "none", Seq: 99, Digest: first[0].Digest}, UsageSent, false)
	if _, err := MarkUsageEvent(c, first[0].Seq, UsageQueued, first[0].Digest); err == nil {
		t.Error("an event was marked queued")
	}
	wantUsageRows(t, c, "a=2:queued", "b=1:refused")
}

// noRead fails when a body is asked for.
type noRead struct{ Conn }

var errNoRead = errors.New("the disk does not answer")

func (c noRead) Query(query string, args []any, row func(Row) error) error {
	if strings.HasPrefix(query, "SELECT body") {
		return errNoRead
	}
	return c.Conn.Query(query, args, row)
}

func TestUsageEventCanGiveWayToTheOneThatIsThere(t *testing.T) {
	c := usageStore(t, filepath.Join(dir(t), "a.db"))
	put := func(tx Conn, body string, replaces func([]byte) bool) error {
		return PutUsageEventIn(tx, usageAt, NewUsageEvent{ID: "a", Body: []byte(body), Replaces: replaces})
	}
	never := func([]byte) bool { return false }
	for _, step := range []struct {
		body     string
		replaces func([]byte) bool
		want     string
	}{
		{"1", never, "a=1:queued"}, // None is there to ask about.
		{"2", never, "a=1:queued"},
		{"3", func(held []byte) bool { return string(held) == "1" }, "a=3:queued"},
	} {
		if err := c.Tx(func(tx Conn) error { return put(tx, step.body, step.replaces) }); err != nil {
			t.Fatal(err)
		}
		wantUsageRows(t, c, step.want)
	}
	if err := c.Tx(func(tx Conn) error { return put(noRead{tx}, "4", func([]byte) bool { return true }) }); !errors.Is(err, errNoRead) {
		t.Errorf("a body that could not be asked for: %v", err)
	}
	wantUsageRows(t, c, "a=3:queued")
}

// A late answer never meets another event under the number of one that is gone.
func TestUsageAnswerNeverMeetsAnotherEvent(t *testing.T) {
	c := usageStore(t, filepath.Join(dir(t), "a.db"))
	putUsage(t, c, "a", "same")
	old := nextUsage(t, c, 1)[0]
	if err := SignOutUsage(c, usageAt.Org); err != nil {
		t.Fatal(err)
	}
	putUsage(t, c, "b", "same")
	markUsage(t, c, old, UsageSent, false)
	wantUsageRows(t, c, "b=same:queued")
}

func TestUsageSignInAndOut(t *testing.T) {
	c := usageStore(t, filepath.Join(dir(t), "a.db"))
	signIn := func(p UsagePerson, personal string, rows ...string) {
		t.Helper()
		if err := SignInUsage(c, usageAt.Org, p); err != nil {
			t.Fatal(err)
		}
		got, found, err := ReadUsagePerson(c, usageAt.Org)
		if err != nil || !found || got != p {
			t.Fatalf("person %v %v %v, want %v", got, found, err, p)
		}
		wantConsents(t, c, usageAt.Org, personal)
		wantUsageRows(t, c, rows...)
	}
	signIn(usageAda, "")
	for _, service := range []string{"codex", "claude", "codex"} {
		agreeUsage(t, c, usageAt.Org, service)
	}
	wantConsents(t, c, usageAt.Org, "claude,codex")
	putUsage(t, c, "sent", "1")
	markUsage(t, c, nextUsage(t, c, 1)[0], UsageSent, true)
	putUsage(t, c, "waits", "1")
	own := func(service string) {
		t.Helper()
		if err := c.Tx(func(tx Conn) error {
			return PutUsageEventIn(tx, usageAt, NewUsageEvent{ID: "own-" + service, Service: service, Personal: true, Body: []byte("1")})
		}); err != nil {
			t.Fatal(err)
		}
	}
	own("claude") // Another sign-in needs another yes, so this goes with it.

	again := usageAda
	again.Email, again.SignedIn = "ada.l@example.com", time.Unix(2000, 0).UTC()
	signIn(again, "claude,codex", "sent=1:sent", "waits=1:queued")
	if err := EndUsage(c, usageAt.Org); err != nil {
		t.Fatal(err)
	}
	if p, _, err := ReadUsagePerson(c, usageAt.Org); err != nil || !p.Ended {
		t.Fatalf("%+v, %v", p, err)
	}
	again.Client = "another"
	signIn(again, "claude,codex", "sent=1:sent", "waits=1:queued")
	own("claude")
	own("codex")
	if err := DropUsageConsent(c, usageAt.Org, "claude"); err != nil {
		t.Fatal(err)
	}
	wantUsageRows(t, c, "sent=1:sent", "waits=1:queued", "own-codex=1:queued")
	signIn(again, "codex", "sent=1:sent", "waits=1:queued")

	// The same subject at another provider is somebody else.
	bob := UsagePerson{Issuer: "https://other.example", Subject: "1", Email: "bob@example.com", SignedIn: time.Unix(1, 0).UTC()}
	signIn(bob, "")

	putUsage(t, c, "bobs", "1")
	agreeUsage(t, c, usageAt.Org, "claude")
	if err := SignOutUsage(c, usageAt.Org); err != nil {
		t.Fatal(err)
	}
	if _, found, err := ReadUsagePerson(c, usageAt.Org); err != nil || found {
		t.Fatalf("still signed in: %v %v", found, err)
	}
	wantConsents(t, c, usageAt.Org, "")
	wantUsageRows(t, c)

	// What was recorded while nobody was signed in is nobody's.
	putUsage(t, c, "stray", "1")
	signIn(usageAda, "")
}

// What a sign-in deletes is counted by what it is about, over all addresses, and only what
// waits. Another organisation has no part in it.
func TestUsageSignInCountsWhatItDeletes(t *testing.T) {
	c := usageStore(t, filepath.Join(dir(t), "a.db"))
	bob, here, there := usageAda, usageAt.Org, "other"
	bob.Subject = "2"
	put := func(org, endpoint, id string, personal bool) {
		t.Helper()
		if err := c.Tx(func(tx Conn) error {
			return PutUsageEventIn(tx, UsageQueue{org, endpoint}, NewUsageEvent{ID: id, Personal: personal, Body: []byte(id)})
		}); err != nil {
			t.Fatal(err)
		}
	}
	count := func(org string, want UsageWaiting) {
		t.Helper()
		if got, err := CountUsageWaiting(c, org); err != nil || got != want {
			t.Errorf("%s: %+v wait, %v, want %+v", org, got, err, want)
		}
	}
	signIn := func(org string, p UsagePerson, want UsageWaiting) {
		t.Helper()
		if err := c.Tx(func(tx Conn) error {
			got, err := SignInUsageIn(tx, org, p)
			if got != want {
				t.Errorf("%s: %+v deleted, want %+v", org, got, want)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	signIn(here, usageAda, UsageWaiting{})
	signIn(there, usageAda, UsageWaiting{})
	put(here, usageAt.Endpoint, "sent", true)
	markUsage(t, c, nextUsage(t, c, 1)[0], UsageSent, true) // History is nothing that waits.
	for _, endpoint := range []string{usageAt.Endpoint, "https://b.example"} {
		put(here, endpoint, "own", true)
		put(here, endpoint, "day", false)
	}
	put(here, usageAt.Endpoint, "limit", false)
	put(there, usageAt.Endpoint, "own", true)
	count(here, UsageWaiting{Personal: 2, Other: 3})

	signIn(here, usageAda, UsageWaiting{Personal: 2})
	count(here, UsageWaiting{Other: 3})
	put(here, "https://b.example", "own", true)
	signIn(here, bob, UsageWaiting{Personal: 1, Other: 3})
	count(here, UsageWaiting{})
	count(there, UsageWaiting{Personal: 1})

	// Without a commit they are all still there.
	put(here, usageAt.Endpoint, "own", true)
	full := errors.New("the disk is full")
	if err := c.Tx(func(tx Conn) error {
		if got, err := SignInUsageIn(tx, here, bob); err != nil || got.Personal != 1 {
			t.Errorf("%+v, %v", got, err)
		}
		return full
	}); !errors.Is(err, full) {
		t.Fatal(err)
	}
	count(here, UsageWaiting{Personal: 1})
}

func agreeUsage(t *testing.T, c Conn, org, service string) {
	t.Helper()
	if err := c.Tx(func(tx Conn) error {
		return PutUsageConsentIn(tx, org, UsageConsent{Service: service, SignIn: "s", Series: "1", Endpoints: []string{usageAt.Endpoint}})
	}); err != nil {
		t.Fatal(err)
	}
}

func wantConsents(t *testing.T, c Conn, org, want string) {
	t.Helper()
	held, err := UsageConsents(c, org)
	var got []string
	for _, y := range held {
		if y.SignIn != "s" || y.Series != "1" || !slices.Equal(y.Endpoints, []string{usageAt.Endpoint}) {
			t.Errorf("consent %+v", y)
		}
		got = append(got, y.Service)
	}
	if err != nil || strings.Join(got, ",") != want {
		t.Fatalf("consents %v %v, want %s", got, err, want)
	}
}

// The switches of version 9 do not say what they were a yes to.
func TestUsageMigrationKeepsNoOldYes(t *testing.T) {
	path := filepath.Join(dir(t), "a.db")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := openDriver(path, Writer)
	if err != nil {
		t.Fatal(err)
	}
	if err := migrate(c, path, KindAccount, schemaUpTo(t, KindAccount, 9)); err != nil {
		t.Fatal(err)
	}
	mustExec(t, c, "INSERT INTO usage_person(org, issuer, subject, email, client, ended, signed_in, signed_out) VALUES ('acme', 'i', '1', 'e', 'c', 0, 1, 0), ('gone', '', '', '', '', 0, 0, 1)")
	mustExec(t, c, "INSERT INTO usage_personal(org, service) VALUES ('acme', 'claude')")
	mustExec(t, c, `INSERT INTO usage_outbox(org, endpoint, event_id, body, state) VALUES
		('acme', 'https://a.example', 'limit', CAST('{"name":"herdsman.usage.limit","attributes":{"service":"claude"}}' AS BLOB), 'queued'),
		('acme', 'https://a.example', 'own', CAST('{"name":"herdsman.usage.tokens","attributes":{"service":"claude"}}' AS BLOB), 'queued'),
		('acme', 'https://a.example', 'whose', CAST('{"name":"herdsman.usage.limit","attributes":{"service":"claude"}}' AS BLOB), 'sent'),
		('acme', 'https://a.example', 'whose2', CAST('{"name":"herdsman.usage.limit","attributes":{"service":"claude"}}' AS BLOB), 'refused'),
		('acme', 'https://a.example', 'today', CAST('{"name":"herdsman.usage.active"}' AS BLOB), 'sent'),
		('acme', 'https://a.example', 'bad', X'31', 'queued'), ('acme', 'https://a.example', 'worse', X'7B', 'queued')`)
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	c = usageStore(t, path)
	wantConsents(t, c, "acme", "")
	if at, err := UsageWaitingSince(c, usageAt); err != nil || time.Since(at) > time.Hour {
		t.Errorf("the events wait since %v, %v", at, err)
	}
	if p, found, err := ReadUsagePerson(c, "acme"); err != nil || !found || p.SignIn == "" {
		t.Errorf("%+v, %v, %v", p, found, err)
	}
	keepUsage(t, c, "acme", []string{usageAt.Endpoint}, func(string) bool { return true }, func(string) bool { return true })
	wantUsageRows(t, c, `limit={"name":"herdsman.usage.limit","attributes":{"service":"claude"}}:queued`, `today={"name":"herdsman.usage.active"}:sent`, "bad=1:queued", "worse={:queued")
	keepUsage(t, c, "acme", []string{usageAt.Endpoint}, func(string) bool { return true }, func(service string) bool { return service != "claude" })
	wantUsageRows(t, c, `today={"name":"herdsman.usage.active"}:sent`, "bad=1:queued", "worse={:queued")
}

func keepUsage(t *testing.T, c Conn, org string, endpoints []string, keep, reports func(string) bool) {
	t.Helper()
	if err := c.Tx(func(tx Conn) error { return KeepUsageEventsIn(tx, org, endpoints, keep, reports) }); err != nil {
		t.Fatal(err)
	}
}

func TestReadUsageOfServices(t *testing.T) {
	c := usageStore(t, filepath.Join(dir(t), "a.db"))
	second := UsageQueue{Org: usageAt.Org, Endpoint: "https://b.example"}
	if err := c.Tx(func(tx Conn) error {
		for _, e := range []struct {
			q UsageQueue
			NewUsageEvent
		}{
			{usageAt, NewUsageEvent{ID: "a", About: "one", Service: "s", Body: []byte("1")}},
			{second, NewUsageEvent{ID: "a", About: "one", Service: "s", Body: []byte("1")}},
			{second, NewUsageEvent{ID: "b", About: "two", Service: "s", Body: []byte("1")}},
			{second, NewUsageEvent{ID: "c", About: "one", Service: "s", Body: []byte("2")}},
			{usageAt, NewUsageEvent{ID: "d", Body: []byte("no service")}},
			{usageAt, NewUsageEvent{ID: "e", Service: "s", Personal: true, Body: []byte("personal")}},
			{UsageQueue{"other", usageAt.Endpoint}, NewUsageEvent{ID: "f", Service: "s", Body: []byte("other")}},
		} {
			if err := PutUsageEventIn(tx, e.q, e.NewUsageEvent); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	markUsage(t, c, nextUsage(t, c, 1)[0], UsageSent, true)
	var got []string
	if err := ReadUsageOfServices(c, "acme", func(about string, body []byte) error { got = append(got, about+" "+string(body)); return nil }); err != nil {
		t.Fatal(err)
	}
	if slices.Sort(got); !slices.Equal(got, []string{"one 1", "one 2", "two 1"}) {
		t.Errorf("%q", got)
	}
	stop := errors.New("stop")
	if err := ReadUsageOfServices(c, "acme", func(string, []byte) error { return stop }); !errors.Is(err, stop) {
		t.Errorf("an error of the caller: %v", err)
	}
}

func TestUsageOutboxKeepsTheNewestAndWhatWaits(t *testing.T) {
	c := usageStore(t, filepath.Join(dir(t), "a.db"))
	fill := func(prefix, state string, n int) {
		mustExec(t, c, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < ?)
			INSERT INTO usage_outbox(org, endpoint, event_id, body, state) SELECT 'acme', 'https://a.example', ? || i, X'31', ? FROM n`, n, prefix, state)
	}
	count := func(where string) (n int64) {
		if err := c.Query("SELECT count(*) FROM usage_outbox WHERE "+where, nil, func(r Row) error { n = r.Int64(0); return nil }); err != nil {
			t.Fatal(err)
		}
		return n
	}
	fill("old", "queued", 2)
	fill("sent", "sent", 1)
	fill("refused", "refused", 1)
	fill("new", "queued", UsageOutboxRows-4)
	putUsage(t, c, "x1", "1")
	if count("true") != UsageOutboxRows || count("event_id = 'sent1'") != 0 || count("event_id = 'refused1'") != 1 {
		t.Fatal("the oldest answered event was not the first to go")
	}
	putUsage(t, c, "x2", "1")
	if count("event_id = 'refused1'") != 0 || count("state = 'queued'") != UsageOutboxRows {
		t.Fatal("an event that waits went before one that was answered")
	}
	putUsage(t, c, "old2", "2") // Replaces a body, adds no row.
	if count("true") != UsageOutboxRows || count("event_id = 'old1'") != 1 {
		t.Fatal("a replaced body cost a row")
	}
	putUsage(t, c, "x3", "1")
	if count("true") != UsageOutboxRows || count("event_id = 'old1'") != 0 || count("event_id IN ('old2', 'x1', 'x2', 'x3')") != 4 {
		t.Fatal("not the oldest went")
	}
}

const usageKillAt = "HERDSMAN_TEST_USAGE_KILL_AT"

func killMyself() {
	_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
	select {}
}

// TestUsageKilledHelper is the program that TestUsageSurvivesAKill kills.
func TestUsageKilledHelper(t *testing.T) {
	path, point, ok := strings.Cut(os.Getenv(usageKillAt), "|")
	if !ok {
		t.Skip("runs only as a child")
	}
	c := usageStore(t, path)
	putUsage(t, c, "committed", "1")
	switch point {
	case "before the commit":
		_ = c.Tx(func(tx Conn) error {
			mustExec(t, tx, "INSERT INTO usage_outbox(org, endpoint, event_id, body, state) VALUES ('acme', 'https://a.example', 'open', X'31', 'queued')")
			mustExec(t, tx, "UPDATE usage_outbox SET state = 'sent'")
			killMyself()
			return nil
		})
	case "after the commit":
		putUsage(t, c, "second", "1")
	case "between sending and marking":
		if events := nextUsage(t, c, 10); len(events) != 1 {
			t.Fatal(events)
		}
	case "after marking":
		markUsage(t, c, nextUsage(t, c, 1)[0], UsageSent, true)
	case "in a sign-out":
		_ = c.Tx(func(tx Conn) error {
			if err := signOutUsage(tx, usageAt.Org); err != nil {
				return err
			}
			killMyself()
			return nil
		})
	}
	killMyself()
}

func TestUsageSurvivesAKill(t *testing.T) {
	for point, want := range map[string][]string{
		"before the commit":           {"committed=1:queued"},
		"after the commit":            {"committed=1:queued", "second=1:queued"},
		"between sending and marking": {"committed=1:queued"},
		"after marking":               {"committed=1:sent"},
		"in a sign-out":               {"committed=1:queued"},
	} {
		t.Run(point, func(t *testing.T) {
			path := filepath.Join(dir(t), "a.db")
			cmd := osexec.Command(os.Args[0], "-test.run=^TestUsageKilledHelper$", "-test.v")
			cmd.Env = append(os.Environ(), usageKillAt+"="+path+"|"+point)
			out, err := cmd.CombinedOutput()
			var exit *osexec.ExitError
			if !errors.As(err, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
				t.Fatalf("the child was not killed: %v\n%s", err, out)
			}
			wantUsageRows(t, usageStore(t, path), want...)
		})
	}
}

func TestUsageOnAFullDisk(t *testing.T) {
	path := filepath.Join(dir(t), "a.db")
	c := usageStore(t, path)
	putUsage(t, c, "a", "1")
	var pages int64
	if err := c.Query("PRAGMA page_count", nil, func(r Row) error { pages = r.Int64(0); return nil }); err != nil {
		t.Fatal(err)
	}
	// SQLite answers this limit as it does a full disk: with SQLITE_FULL.
	if err := c.Query(fmt.Sprintf("PRAGMA max_page_count = %d", pages), nil, func(Row) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if err := PutUsageEvent(c, usageAt, "big", make([]byte, 1<<20)); err == nil || !strings.Contains(err.Error(), "full") {
		t.Fatalf("a full disk gave %v", err)
	}
	wantUsageRows(t, c, "a=1:queued")
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	c = usageStore(t, path)
	putUsage(t, c, "b", "1")
	wantUsageRows(t, c, "a=1:queued", "b=1:queued")
}

// Two organisations, and two addresses of one, know nothing of each other.
func TestUsageQueuesAreApart(t *testing.T) {
	c := usageStore(t, filepath.Join(dir(t), "a.db"))
	second := UsageQueue{Org: usageAt.Org, Endpoint: "https://b.example"}
	other := UsageQueue{Org: "other", Endpoint: usageAt.Endpoint}
	bob := usageAda
	bob.Subject = "2"
	for org, p := range map[string]UsagePerson{usageAt.Org: usageAda, other.Org: bob} {
		if err := SignInUsage(c, org, p); err != nil {
			t.Fatal(err)
		}
		agreeUsage(t, c, org, "codex")
	}
	next := func(q UsageQueue) []UsageEvent {
		t.Helper()
		events, err := NextUsageEvents(c, q, 10)
		if err != nil {
			t.Fatal(err)
		}
		return events
	}
	for _, q := range []UsageQueue{usageAt, second, other} {
		if err := PutUsageEvent(c, q, "a", []byte("1")); err != nil {
			t.Fatal(err)
		}
	}
	first := next(usageAt)[0]
	if first.Digest == next(second)[0].Digest || first.Digest == next(other)[0].Digest {
		t.Error("an answer of one address would do for another")
	}
	markUsage(t, c, first, UsageSent, true)
	if len(next(usageAt)) != 0 || len(next(second)) != 1 || len(next(other)) != 1 {
		t.Error("one answer counted for more than its own queue")
	}
	if orgs, err := UsageOrgs(c); err != nil || !slices.Equal(orgs, []string{"acme", "other"}) {
		t.Errorf("%v, %v", orgs, err)
	}
	if err := SignOutUsage(c, usageAt.Org); err != nil {
		t.Fatal(err)
	}
	held, found, err := ReadUsagePerson(c, other.Org)
	personal, _ := UsageConsents(c, other.Org)
	if err != nil || !found || held.Subject != "2" || len(personal) != 1 || len(next(second)) != 0 || len(next(other)) != 1 {
		t.Errorf("the sign-out reached the other organisation: %v %v %v", held, personal, err)
	}
}

// Settings that change leave no event for an address that is gone, or about an
// account that went to somebody else.
func TestUsageQueuesFollowTheSettings(t *testing.T) {
	c := usageStore(t, filepath.Join(dir(t), "a.db"))
	stays, gone := usageAt, UsageQueue{Org: usageAt.Org, Endpoint: "https://gone.example"}
	other := UsageQueue{Org: "other", Endpoint: gone.Endpoint}
	for _, q := range []UsageQueue{stays, gone, other} {
		for _, about := range []string{"", "x", "y"} {
			if err := c.Tx(func(tx Conn) error {
				return PutUsageEventIn(tx, q, NewUsageEvent{ID: q.Org + about, About: about, Service: about, Body: []byte("1")})
			}); err != nil {
				t.Fatal(err)
			}
		}
	}
	events, err := NextUsageEvents(c, gone, 1)
	if err != nil {
		t.Fatal(err)
	}
	markUsage(t, c, events[0], UsageSent, true)
	keepUsage(t, c, usageAt.Org, []string{stays.Endpoint, "https://new.example"}, func(about string) bool { return about != "x" }, func(service string) bool { return service != "y" })
	wantUsageRows(t, c, "acme=1:queued", "other=1:queued", "otherx=1:queued", "othery=1:queued")
}

// The keychain is cleaned after a sign-out, also when that takes several starts.
func TestUsageCleanups(t *testing.T) {
	c := usageStore(t, filepath.Join(dir(t), "a.db"))
	want := func(held, left string) {
		t.Helper()
		orgs, err := UsageOrgs(c)
		cleanups, err2 := UsageCleanups(c)
		if err := errors.Join(err, err2); err != nil || strings.Join(orgs, ",") != held || strings.Join(cleanups, ",") != left {
			t.Fatalf("held %v, left %v, %v; want %s and %s", orgs, cleanups, err, held, left)
		}
	}
	if err := errors.Join(SignInUsage(c, "acme", usageAda), SignInUsage(c, "other", usageAda), SignOutUsage(c, "acme"), SignOutUsage(c, "third")); err != nil {
		t.Fatal(err)
	}
	want("other", "acme,third")
	// Nothing of the person is left.
	if err := c.Query("SELECT count(*) FROM usage_person WHERE org = 'acme' AND issuer || subject || email || client = ''", nil, func(r Row) error {
		if r.Int64(0) != 1 {
			t.Error("the row still names somebody")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(SignInUsage(c, "acme", usageAda), UsageCleaned(c, "acme"), UsageCleaned(c, "third")); err != nil {
		t.Fatal(err)
	}
	want("acme,other", "")
}

func TestTheEventThatWaitsLongestCounts(t *testing.T) {
	c := usageStore(t, filepath.Join(dir(t), "a.db"))
	since := func() int64 {
		t.Helper()
		at, err := UsageWaitingSince(c, usageAt)
		if err != nil {
			t.Fatal(err)
		}
		if at.IsZero() {
			return 0
		}
		return at.Unix()
	}
	put := func(id, body string) {
		t.Helper()
		if err := PutUsageEvent(c, usageAt, id, []byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if got := since(); got != 0 {
		t.Errorf("nothing waits, since %d", got)
	}
	before := time.Now().Unix()
	put("a", "1")
	put("b", "1")
	if got := since(); got < before || got > time.Now().Unix() {
		t.Errorf("a new event waits since %d", got)
	}
	mustExec(t, c, "UPDATE usage_outbox SET queued_at = 200 WHERE event_id = 'a'")
	mustExec(t, c, "UPDATE usage_outbox SET queued_at = 100 WHERE event_id = 'b'")
	put("b", "2")
	if got := since(); got != 100 {
		t.Errorf("a later one that waits longer, with a new body: %d", got)
	}
	mustExec(t, c, "UPDATE usage_outbox SET state = 'sent' WHERE event_id = 'b'")
	if got := since(); got != 200 {
		t.Errorf("one was sent: %d", got)
	}
	mustExec(t, c, "DELETE FROM usage_outbox WHERE event_id = 'a'")
	put("b", "3")
	if got := since(); got < before {
		t.Errorf("it waits again, since %d", got)
	}
}
