package sqlite

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/adapter/peoplechange"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
	"github.com/arafathusayn/herdsman/internal/cloud/people/peopletest"
	"github.com/arafathusayn/herdsman/internal/sqlitefile"
)

// Whoever is signed in at a terminal stays so when the server gets the version that knows
// browsers.
func TestTheSignInsOfAnOlderFileGoOn(t *testing.T) {
	clock := &siteClock{func() time.Time { return at(1) }}
	now := Options{Kinds: cloudKinds{}, Actions: peoplechange.Actions(), Clock: clock, ReceiptKey: receiptKey, Program: "v1.0.0", Limit: 10 * smallestReserve, Reserve: smallestReserve, schema: withFiles(t, "")}
	older := now
	files := maps.Clone(now.schema.Files.(fstest.MapFS))
	names := slices.Sorted(maps.Keys(files))
	first := slices.IndexFunc(names, func(name string) bool { return strings.HasSuffix(name, "_browser.sql") })
	if first < 1 {
		t.Fatal("no file for browsers in", names)
	}
	for _, name := range names[first:] {
		delete(files, name)
	}
	older.schema = &sqlitefile.Schema{Files: files}

	path := t.TempDir()
	_, err := Init(t.Context(), path, older)
	must(t, err)
	open := func(o Options) (*Store, peopletest.Fixture) {
		s, err := Open(t.Context(), path, o)
		must(t, err)
		port, err := peoplechange.New(s.Joined(), home)
		must(t, err)
		return s, peopletest.Fixture{Store: s.People(), Changes: port, Rights: s,
			Note: func(context.Context, string) error { return nil }, Notes: func() []string { return nil }}
	}
	s, on := open(older)
	w := peopletest.NewWorld(t, on)
	clock.now = w.Clock.Now
	ann, bob := w.SignIn("ann"), w.SignIn("bob")
	if _, err := w.FinishBrowser(t.Context(), "", people.Back{}); people.ReasonOf(err) != people.BadChallenge {
		t.Error(err)
	}
	v := w.Visit("ann")
	if _, err := w.FinishBrowser(t.Context(), v.Secret, v.Back); err == nil {
		t.Error("the older file takes the session of a browser, so this shows nothing")
	}
	must(t, s.Close())

	s, on = open(now)
	defer func() { must(t, s.Close()) }()
	w.Restart(on)
	who := w.Who(ann)
	next, err := w.Renew(t.Context(), ann.Renewal)
	w.OK(err)
	w.Who(next)
	v = w.Visit("ann")
	session, err := w.FinishBrowser(t.Context(), v.Secret, v.Back)
	w.OK(err)
	if _, err := w.AuthenticateBrowser(t.Context(), session.Secret); err != nil {
		t.Error(err)
	}
	_, err = w.Service.EndAccess(t.Context(), w.Order(), who.Person())
	w.OK(err)
	_, err = w.AuthenticateBrowser(t.Context(), session.Secret)
	_, err2 := w.Authenticate(t.Context(), next.Access)
	if people.ReasonOf(err) != people.NoToken || people.ReasonOf(err2) != people.NoToken {
		t.Error(errors.Join(err, err2))
	}
	w.Who(bob)
}
