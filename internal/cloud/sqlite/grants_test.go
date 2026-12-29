package sqlite

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/access"
	"github.com/arafathusayn/herdsman/internal/cloud/audit"
	"github.com/arafathusayn/herdsman/internal/cloud/decision"
	"github.com/arafathusayn/herdsman/internal/cloud/grants"
	"github.com/arafathusayn/herdsman/internal/cloud/guard"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
	"github.com/arafathusayn/herdsman/internal/cloud/people/peopletest"
	"github.com/arafathusayn/herdsman/internal/sqlitefile"
)

// registered says which tools are known. It notes whether it was asked in a transaction.
type registered struct {
	s  *Store
	no error
}

func (r *registered) May(ctx context.Context, client, redirect string) error {
	if client != peopletest.Tool.Client || redirect != peopletest.Tool.Redirect {
		return errors.New("another tool was asked about")
	}
	return errors.Join(r.no, r.s.Joined().Has("person.remove"), r.s.Grants().Joined(ctx, func(grants.View) error { return nil }))
}

func grantsOf(t *testing.T, o *office, clients grants.Clients) *grants.Grants {
	t.Helper()
	rights, err := guard.Table()
	must(t, err)
	g, err := grants.New(rights, o.s.Grants(), o.Service, clients)
	must(t, err)
	return g
}

func newOffice(t *testing.T) *office {
	t.Helper()
	path := t.TempDir()
	_, err := Init(t.Context(), path, officeOptions(&siteClock{func() time.Time { return at(1) }}))
	must(t, err)
	return openOffice(t, path)
}

// entries are those of the audit about grants, the oldest first, without their times.
func (o *office) entries(t *testing.T, about string) (out []audit.Entry) {
	t.Helper()
	must(t, o.s.Read(t.Context(), func(v View) error {
		all, err := v.Audit(1000)
		for _, e := range all {
			if strings.HasPrefix(e.Action, about) {
				e.At = 0
				out = append(out, e)
			}
		}
		return err
	}))
	slices.Reverse(out)
	return out
}

// The query itself finds the grants of one person only. Each row is decided about again after
// it, so nothing else would notice when it finds more.
func TestTheQueryFindsTheGrantsOfOnePerson(t *testing.T) {
	o := newOffice(t)
	ann, bob := o.LetIn("ann"), o.LetIn("bob")
	person := o.WhoOf(ann).Person()
	must(t, o.s.Grants().Read(t.Context(), func(v grants.View) error {
		for name, x := range map[string]struct {
			terms access.Terms
			want  int
		}{
			"their own":     {access.Terms{Type: access.MCPGrant, Owner: person}, 1},
			"of nobody":     {access.Terms{Type: access.MCPGrant, Owner: "person_other"}, 0},
			"without owner": {access.Terms{Type: access.MCPGrant}, 0},
			"of all":        {access.Terms{Type: access.MCPGrant, All: true}, 0},
			"another kind":  {access.Terms{Type: access.MCPClient, Owner: person}, 0},
		} {
			if rows, err := v.Grants(x.terms); len(rows) != x.want || err != nil {
				t.Errorf("%s: %d rows, want %d (%v)", name, len(rows), x.want, err)
			}
		}
		return nil
	}))
	o.WhoOf(bob)
}

var challenge = peopletest.ChallengeOf(peopletest.Verifier)

func TestAYesIsWrittenDownWithItsCode(t *testing.T) {
	o, ctx := newOffice(t), t.Context()
	clients := &registered{s: o.s}
	g := grantsOf(t, o, clients)
	ann := o.InBrowser("ann")
	code, err := g.Agree(ctx, ann, peopletest.Tool, challenge)
	must(t, err)
	id := o.GrantID(people.Tokens{Access: code.Secret})
	made := o.entries(t, "mcp_grant.")
	if len(made) != 1 || made[0].Actor != ann.Person() || made[0].Action != "mcp_grant.make" || made[0].Object != id || made[0].Rule == "" || strings.Contains(made[0].Rule, ":") {
		t.Errorf("%+v", made)
	}
	if _, err := o.Redeem(ctx, code.Secret, peopletest.Tool, peopletest.Verifier); err != nil {
		t.Error(err)
	}

	// A tool that is not registered any more gets nothing, and the audit says so.
	families := func() (n int64) {
		must(t, o.s.w.Query("SELECT COUNT(*) FROM family", nil, func(r sqlitefile.Row) error { n = r.Int64(0); return nil }))
		return n
	}
	before := families()
	clients.no = errors.New("it was removed")
	if code, err := g.Agree(ctx, ann, peopletest.Tool, challenge); !errors.Is(err, clients.no) || code != (people.Code{}) {
		t.Error("a tool that is not registered:", err)
	}
	if last := o.entries(t, "mcp_grant."); len(last) != 2 || !strings.HasPrefix(last[1].Rule, "not-done:") || families() != before {
		t.Errorf("%+v, and %d sign-ins, before %d", last, families(), before)
	}
	clients.no = nil

	// The rights say no to whoever is not in a browser before anybody is asked.
	terminal := o.Who(o.SignIn("ann"))
	if _, err := g.Agree(ctx, terminal, peopletest.Tool, challenge); people.ReasonOf(err) != people.WrongKind {
		t.Error("a terminal:", err)
	}
	if n := len(o.entries(t, "mcp_grant.")); n != 2 {
		t.Error("entries:", n)
	}
}

func TestAPersonSeesAndEndsTheirOwnToolsOnly(t *testing.T) {
	o, ctx := newOffice(t), t.Context()
	admin := o.Who(signInFirst(t, o.World, "first"))
	g := grantsOf(t, o, &registered{s: o.s})
	one, two, bobs := o.LetIn("ann"), o.LetIn("ann"), o.LetIn("bob")
	ann, annAtHome, bob := o.InBrowser("ann"), o.Who(o.SignIn("ann")), o.InBrowser("bob")
	waiting, err := g.Agree(ctx, ann, peopletest.Tool, challenge)
	must(t, err)
	id := func(tokens people.Tokens) string { return o.GrantID(tokens) }
	list := func(who people.Subject, want ...string) {
		t.Helper()
		got, err := g.List(ctx, who)
		must(t, err)
		var ids []string
		for _, one := range got {
			if ids = append(ids, one.ID); one.Person != who.Person() || one.Client != peopletest.Tool.Client || one.Ends.IsZero() || one.Last.IsZero() {
				t.Errorf("%+v", one)
			}
		}
		slices.Sort(ids)
		slices.Sort(want)
		if !slices.Equal(ids, want) {
			t.Errorf("%v, want %v", ids, want)
		}
	}
	codes := id(people.Tokens{Access: waiting.Secret})
	list(ann, id(one), id(two), codes)
	list(annAtHome, id(one), id(two), codes)
	list(bob, id(bobs))
	list(admin) // A Platform Admin does not learn who uses which tool.

	// Somebody else's, one that is not there, and what is no tool: the same answer.
	for name, x := range map[string]struct {
		who people.Subject
		id  string
	}{
		"another person's": {bob, id(one)}, "an admin": {admin, id(one)}, "not there": {ann, "family_x"},
		"a terminal's": {ann, id(o.SignIn("ann"))}, "a tool about itself": {o.WhoOf(one), id(one)},
	} {
		if err := g.End(ctx, x.who, x.id); err == nil || err.Error() != access.ErrDenied.Error() || !errors.Is(err, decision.ErrDenied) {
			t.Errorf("%s: %v", name, err)
		}
		last := o.entries(t, "mcp_grant.end")
		if e := last[len(last)-1]; e.Actor != x.who.Person() || e.Object != x.id || !strings.HasPrefix(e.Rule, "refused:") {
			t.Errorf("%s: %+v", name, e)
		}
	}
	if err := g.End(ctx, ann, "a text"); !errors.As(err, new(decision.FieldError)) {
		t.Error(err)
	}
	if _, err := g.List(ctx, o.WhoOf(one)); err == nil {
		if got, _ := g.List(ctx, o.WhoOf(one)); len(got) > 0 {
			t.Error("a tool sees the grants")
		}
	}
	list(ann, id(one), id(two), codes)

	stream, done, err := o.Follow(ctx, o.WhoOf(one))
	must(t, err)
	defer done()
	first := id(one)
	must(t, g.End(ctx, annAtHome, first))
	if stream.Err() == nil {
		t.Error("the open answer goes on")
	}
	ends := o.entries(t, "mcp_grant.end")
	if e := ends[len(ends)-1]; e.Actor != ann.Person() || e.Object != first || strings.Contains(e.Rule, ":") {
		t.Errorf("%+v", e)
	}
	must(t, g.End(ctx, ann, codes))
	list(ann, id(two))

	// It holds after a restart, and the others go on.
	clock := o.Clock
	must(t, o.s.Close())
	o = openOffice(t, o.path)
	o.Clock.Add(clock.Now().Sub(o.Clock.Now()))
	g = grantsOf(t, o, &registered{s: o.s})
	_, err = o.RenewMCP(ctx, one.Renewal, peopletest.Tool.Client, peopletest.Tool.Resource)
	o.Refused(err, people.NoToken)
	_, err = o.Redeem(ctx, waiting.Secret, peopletest.Tool, peopletest.Verifier)
	o.Refused(err, people.NoToken)
	o.WhoOf(two)
	o.WhoOf(bobs)

	// What does not count is not in the list, also while its row is still there.
	who := o.InBrowser("ann")
	late, err := g.Agree(ctx, who, peopletest.Tool, challenge)
	must(t, err)
	list(who, id(two), id(people.Tokens{Access: late.Secret}))
	o.Clock.Add(time.Minute)
	list(who, id(two))
}

// The store itself tells of the sign-ins that went, whoever took them away.
func TestTheEndOfAllSignInsOfATool(t *testing.T) {
	o, ctx := newOffice(t), t.Context()
	ann, bob, terminal := o.LetIn("ann"), o.LetIn("bob"), o.SignIn("ann")
	var streams []context.Context
	for _, tokens := range []people.Tokens{ann, bob} {
		stream, done, err := o.Follow(ctx, o.WhoOf(tokens))
		must(t, err)
		defer done()
		streams = append(streams, stream)
	}
	must(t, o.s.People().Restrict(ctx, func(_ context.Context, tx people.Tx) error { return tx.EndTools(peopletest.Tool.Client) }))
	for i, tokens := range []people.Tokens{ann, bob} {
		if streams[i].Err() == nil {
			t.Error("an open answer goes on")
		}
		_, err := o.AuthenticateMCP(ctx, tokens.Access, peopletest.Tool.Resource)
		o.Refused(err, people.NoToken)
	}
	o.Who(terminal)
}
