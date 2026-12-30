package storequeue

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/usage"
	"github.com/arafathusayn/herdsman/internal/usage/outbox"
	"github.com/arafathusayn/herdsman/internal/usage/send"
	"github.com/arafathusayn/herdsman/internal/usage/usagetest"
)

var at = send.Name{Org: "acme", Endpoint: "https://collector.example.org"}

func signedIn(t *testing.T) store.Conn {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(filepath.Join(dir, "a.db"), store.Writer, store.KindAccount)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := store.SignInUsage(db, at.Org, store.UsagePerson{Issuer: "https://id.example.org", Subject: "ada"}); err != nil {
		t.Fatal(err)
	}
	return db
}

func TestAnEventComesBackAsItWasDelivered(t *testing.T) {
	db := signedIn(t)
	want := usage.Event{ID: "a", Name: usage.EventLimit, Time: time.Unix(5, 0).UTC(), Attributes: map[string]any{
		"event.id": "a", "limit.used_percent": 42.0, "limit.window_seconds": int64(18000), "tokens.total": int64(1<<53 + 1), "tokens.complete": true,
	}}
	if err := usagetest.Queue(outbox.New(db, at.Org), usage.Rules{Endpoints: []string{at.Endpoint}}, "claude", want); err != nil {
		t.Fatal(err)
	}
	batch, err := New(db, at).Next(10)
	if err != nil || len(batch.Items) != 1 || !reflect.DeepEqual(batch.Items[0].Event, want) {
		t.Fatalf("%+v, %v", batch, err)
	}
	if who := (usage.Person{Issuer: "https://id.example.org", Subject: "ada"}); batch.Person != who {
		t.Errorf("person %v", batch.Person)
	}
}

func TestAnEventThatCannotBeReadHoldsUpNoOther(t *testing.T) {
	db, q := signedIn(t), store.UsageQueue{Org: at.Org, Endpoint: at.Endpoint}
	for id, body := range map[string]string{"bad": "no json", "good": `{"name":"n"}`} {
		if err := store.PutUsageEvent(db, q, id, []byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	queue := New(db, at)
	for _, limit := range []int{1, 2} {
		if batch, err := queue.Next(limit); err != nil || len(batch.Items) != 1 || batch.Items[0].Event.ID != "good" {
			t.Fatalf("%+v, %v", batch, err)
		}
	}
	if n, err := queue.Waiting(); n != 1 || err != nil {
		t.Errorf("%d wait, %v", n, err)
	}
}

func TestAnEventThatChangedSinceItWasReadGoesOnWaiting(t *testing.T) {
	db, q := signedIn(t), store.UsageQueue{Org: at.Org, Endpoint: at.Endpoint}
	queue := New(db, at)
	put := func(body string) {
		if err := store.PutUsageEvent(db, q, "a", []byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	put(`{"name":"one"}`)
	batch, err := queue.Next(1)
	if err != nil {
		t.Fatal(err)
	}
	put(`{"name":"two"}`)
	if err := queue.Mark(batch.Items, false); err != nil {
		t.Fatal(err)
	}
	if again, err := queue.Next(1); err != nil || len(again.Items) != 1 || again.Items[0].Event.Name != "two" {
		t.Errorf("%+v, %v", again, err)
	}
}

func TestNobodySignedInHasNothingToSend(t *testing.T) {
	db := signedIn(t)
	if err := store.PutUsageEvent(db, store.UsageQueue{Org: "other", Endpoint: at.Endpoint}, "a", []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	if batch, err := New(db, send.Name{Org: "other", Endpoint: at.Endpoint}).Next(1); err != nil || len(batch.Items) != 0 {
		t.Errorf("%+v, %v", batch, err)
	}
}

// Another address can have its token already when the sign-in ends.
func TestAnEndedSignInGivesNoBatchAndKeepsItsRows(t *testing.T) {
	db := signedIn(t)
	if err := store.PutUsageEvent(db, store.UsageQueue(at), "a", []byte(`{"name":"n"}`)); err != nil {
		t.Fatal(err)
	}
	if err := store.EndUsage(db, at.Org); err != nil {
		t.Fatal(err)
	}
	queue := New(db, at)
	if batch, err := queue.Next(10); err != nil || len(batch.Items) != 0 {
		t.Errorf("%+v, %v", batch, err)
	}
	if n, err := queue.Waiting(); n != 1 || err != nil {
		t.Errorf("%d wait, %v", n, err)
	}
	if err := store.SignInUsage(db, at.Org, store.UsagePerson{Issuer: "https://id.example.org", Subject: "ada"}); err != nil {
		t.Fatal(err)
	}
	if batch, err := queue.Next(10); err != nil || len(batch.Items) != 1 {
		t.Errorf("after the next sign-in: %+v, %v", batch, err)
	}
}
