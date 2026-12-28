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

var usageAda = UsagePerson{Issuer: "https://id.example", Subject: "1", Email: "ada@example.com", SignedIn: time.Unix(1000, 0).UTC()}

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
	if err := SetUsagePersonal(c, usageAt.Org, "codex", true); !errors.Is(err, ErrNoUsagePerson) {
		t.Fatalf("a switch without a person: %v", err)
	}
	signIn := func(p UsagePerson, personal string, rows ...string) {
		t.Helper()
		if err := SignInUsage(c, usageAt.Org, p); err != nil {
			t.Fatal(err)
		}
		if got, found, err := ReadUsagePerson(c, usageAt.Org); err != nil || !found || got != p {
			t.Fatalf("person %v %v %v, want %v", got, found, err, p)
		}
		if got, err := UsagePersonal(c, usageAt.Org); err != nil || strings.Join(got, ",") != personal {
			t.Fatalf("personal %v %v, want %s", got, err, personal)
		}
		wantUsageRows(t, c, rows...)
	}
	signIn(usageAda, "")
	for _, service := range []string{"codex", "claude", "codex"} {
		if err := SetUsagePersonal(c, usageAt.Org, service, true); err != nil {
			t.Fatal(err)
		}
	}
	putUsage(t, c, "sent", "1")
	markUsage(t, c, nextUsage(t, c, 1)[0], UsageSent, true)
	putUsage(t, c, "waits", "1")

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
	if err := SetUsagePersonal(c, usageAt.Org, "claude", false); err != nil {
		t.Fatal(err)
	}
	signIn(again, "codex", "sent=1:sent", "waits=1:queued")

	// The same subject at another provider is somebody else.
	bob := UsagePerson{Issuer: "https://other.example", Subject: "1", Email: "bob@example.com", SignedIn: time.Unix(1, 0).UTC()}
	signIn(bob, "", "sent=1:sent")

	putUsage(t, c, "bobs", "1")
	if err := SetUsagePersonal(c, usageAt.Org, "claude", true); err != nil {
		t.Fatal(err)
	}
	if err := SignOutUsage(c, usageAt.Org); err != nil {
		t.Fatal(err)
	}
	if _, found, err := ReadUsagePerson(c, usageAt.Org); err != nil || found {
		t.Fatalf("still signed in: %v %v", found, err)
	}
	if got, err := UsagePersonal(c, usageAt.Org); err != nil || len(got) != 0 {
		t.Fatalf("personal %v %v", got, err)
	}
	wantUsageRows(t, c, "sent=1:sent")

	// What was recorded while nobody was signed in is nobody's.
	putUsage(t, c, "stray", "1")
	signIn(usageAda, "", "sent=1:sent")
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
		if err := errors.Join(SignInUsage(c, org, p), SetUsagePersonal(c, org, "codex", true)); err != nil {
			t.Fatal(err)
		}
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
	personal, _ := UsagePersonal(c, other.Org)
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
			if err := c.Tx(func(tx Conn) error { return PutUsageEventIn(tx, q, q.Org+about, about, []byte("1")) }); err != nil {
				t.Fatal(err)
			}
		}
	}
	events, err := NextUsageEvents(c, gone, 1)
	if err != nil {
		t.Fatal(err)
	}
	markUsage(t, c, events[0], UsageSent, true)
	if err := KeepUsageEvents(c, usageAt.Org, []string{stays.Endpoint, "https://new.example"}, func(about string) bool { return about != "x" }); err != nil {
		t.Fatal(err)
	}
	wantUsageRows(t, c, "acme=1:queued", "acmey=1:queued", "other=1:queued", "otherx=1:queued", "othery=1:queued")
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
