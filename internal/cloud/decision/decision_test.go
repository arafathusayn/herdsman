package decision_test

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/access"
	"github.com/arafathusayn/herdsman/internal/cloud/adapter/kinds"
	"github.com/arafathusayn/herdsman/internal/cloud/adapter/peoplechange"
	"github.com/arafathusayn/herdsman/internal/cloud/decision"
	"github.com/arafathusayn/herdsman/internal/cloud/directory"
	"github.com/arafathusayn/herdsman/internal/cloud/guard"
	"github.com/arafathusayn/herdsman/internal/cloud/ontology"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
	"github.com/arafathusayn/herdsman/internal/cloud/people/peopletest"
	"github.com/arafathusayn/herdsman/internal/cloud/sqlite"
)

type lateClock struct{ *peopletest.World }

func (c *lateClock) Now() time.Time {
	if c.World == nil {
		return time.Date(2030, 1, 2, 3, 0, 0, 0, time.UTC)
	}
	return c.Clock.Now()
}

func ok(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// The same person asks for the same things at a terminal and in a browser. What the table
// gives to a terminal alone stays closed in a browser.
func TestABrowserMayDoNoMoreThanTheTableSays(t *testing.T) {
	folder, clock := t.TempDir(), &lateClock{}
	o := sqlite.Options{Kinds: kinds.Of(ontology.Builtin()), Actions: peoplechange.Actions(), Clock: clock, ReceiptKey: bytes.Repeat([]byte{7}, 32), Program: "v1", Limit: 64 << 20, Reserve: 16 << 20}
	_, err := sqlite.Init(t.Context(), folder, o)
	ok(t, err)
	store, err := sqlite.Open(t.Context(), folder, o)
	ok(t, err)
	defer func() { ok(t, store.Close()) }()
	ok(t, store.MakeOrganisation(t.Context()))
	organisation, err := store.Organisation(t.Context())
	ok(t, err)
	changes, err := peoplechange.New(store.Joined(), organisation)
	ok(t, err)
	w := peopletest.NewWorld(t, peopletest.Fixture{Store: store.People(), Changes: changes, Rights: store,
		Note: func(context.Context, string) error { return nil }, Notes: func() []string { return nil }})
	clock.World = w
	rights, err := guard.Table()
	ok(t, err)
	desk, err := decision.New(rights, store.Directory(), w.Service)
	ok(t, err)

	terminal := w.Who(w.SignIn("ann"))
	v := w.Visit("ann")
	session, err := w.FinishBrowser(t.Context(), v.Secret, v.Back)
	ok(t, err)
	browser, err := w.AuthenticateBrowser(t.Context(), session.Secret)
	ok(t, err)
	if terminal.Person() != browser.Person() {
		t.Fatal("these are two people")
	}
	own := access.UsageResource("usage_1", terminal.Person(), "", clock.Now().UnixMilli())
	for name, x := range map[string]struct {
		who  people.Subject
		ask  func(decision.Request[directory.View]) error
		want error
	}{
		"a terminal sends usage": {terminal, func(r decision.Request[directory.View]) error { _, err := r.Permit(access.UsageSend, own); return err }, nil},
		"a browser sends usage":  {browser, func(r decision.Request[directory.View]) error { _, err := r.Permit(access.UsageSend, own); return err }, access.ErrDenied},
		"a terminal reads":       {terminal, readMe(terminal), nil},
		"a browser reads":        {browser, readMe(browser), nil},
	} {
		if err := desk.Read(t.Context(), x.who, x.ask); !errors.Is(err, x.want) || x.want == nil && err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func readMe(who people.Subject) func(decision.Request[directory.View]) error {
	return func(r decision.Request[directory.View]) error {
		res, err := access.PersonResource(r.View, who.Person())
		if err == nil {
			_, err = access.Open(r.Guard, access.PersonRead, access.Seal(0, res))
		}
		return err
	}
}
