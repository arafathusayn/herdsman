package sqlite

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/adapter/peoplechange"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
	"github.com/arafathusayn/herdsman/internal/cloud/people/peopletest"
)

type admins struct {
	*peoplechange.Admins
	site *signIns
	w    *peopletest.World
}

func newAdmins(t *testing.T) admins {
	t.Helper()
	site := newSignIns(t)
	w := site.world(t)
	a, err := peoplechange.NewAdmins(site, site.port)
	must(t, err)
	return admins{a, site, w}
}

func (a admins) now() []string {
	return a.site.list("SELECT src FROM link WHERE kind = 'platform_admin_of' AND dst = ? AND to_at IS NULL ORDER BY src", home)
}

func (a admins) want(what string, ids ...string) {
	a.w.T.Helper()
	slices.Sort(ids)
	if got := a.now(); !slices.Equal(got, ids) {
		a.w.T.Errorf("%s the admins are %q, want %q", what, got, ids)
	}
}

func (a admins) receipts() int { return len(a.site.list("SELECT number FROM receipt")) }

func TestTheRoleIsGivenAndTaken(t *testing.T) {
	a := newAdmins(t)
	w, ctx := a.w, t.Context()
	first, ann := w.Who(signInFirst(t, w, "first")).Person(), w.Who(w.SignIn("ann")).Person()
	if _, err := a.Revoke(ctx, w.Order(), first); !errors.Is(err, peoplechange.ErrLastAdmin) {
		t.Errorf("the last admin loses the role: %v", err)
	}
	grant := w.Order()
	_, err := a.Grant(ctx, grant, ann)
	w.OK(err)
	a.want("after a grant", first, ann)
	revoke := w.Order()
	_, err = a.Revoke(ctx, revoke, ann)
	w.OK(err)
	a.want("after a revocation", first)
	// Orders that come again, now that the opposite is so.
	if again, err := a.Grant(ctx, grant, ann); err != nil || !again.Repeated {
		t.Errorf("%+v %v", again, err)
	}
	a.want("after an old grant came again", first)
	_, err = a.Grant(ctx, w.Order(), ann)
	w.OK(err)
	if again, err := a.Revoke(ctx, revoke, ann); err != nil || !again.Repeated {
		t.Errorf("%+v %v", again, err)
	}
	a.want("after an old revocation came again", first, ann)

	// What changes nothing has a receipt too, or it would do something later.
	before, empty := a.receipts(), w.Order()
	_, err = a.Grant(ctx, empty, ann)
	w.OK(err)
	bob := w.Who(w.SignIn("bob")).Person()
	idle := w.Order()
	_, err = a.Revoke(ctx, idle, bob)
	w.OK(err)
	if n := a.receipts(); n != before+2 {
		t.Errorf("%d receipts", n-before)
	}
	_, err = a.Revoke(ctx, w.Order(), ann)
	w.OK(err)
	_, err = a.Grant(ctx, empty, ann)
	w.OK(err)
	a.want("after a grant that did nothing came again", first)
	if _, err := a.Revoke(ctx, empty, ann); !errors.Is(err, people.ErrOtherOrder) {
		t.Errorf("one order did two things: %v", err)
	}
	if _, err := a.Grant(ctx, idle, ann); !errors.Is(err, people.ErrOtherOrder) {
		t.Errorf("one order is about two people: %v", err)
	}

	// Nobody who is not here gets the role, and it does not wait for their return.
	w.OK(w.Remove(ctx, bob))
	for _, id := range []string{bob, "person_unknown"} {
		for what, do := range map[string]func(context.Context, people.Order, string) (people.Done, error){"grant": a.Grant, "revoke": a.Revoke} {
			if _, err := do(ctx, w.Order(), id); !errors.Is(err, people.ErrNoPerson) && (what == "grant" || id != bob) {
				t.Errorf("%s for %s: %v", what, id, err)
			}
		}
	}
	w.OK(w.TakeBack(ctx, bob))
	a.want("after a return", first)
}

func TestTheRoleNeedsAnAllowedOrder(t *testing.T) {
	a := newAdmins(t)
	w := a.w
	first, ann := w.Who(signInFirst(t, w, "first")).Person(), w.Who(w.SignIn("ann")).Person()
	before, no := a.receipts(), errors.New("no")
	for _, allowed := range []func(context.Context) (string, error){nil, func(context.Context) (string, error) { return "", no }} {
		o := w.Order()
		o.Allowed = allowed
		_, one := a.Grant(t.Context(), o, ann)
		_, two := a.Revoke(t.Context(), o, first)
		if one == nil || two == nil || allowed != nil && (!errors.Is(one, no) || !errors.Is(two, no)) {
			t.Errorf("%v, %v", one, two)
		}
	}
	if a.want("without an allowed order", first); a.receipts() != before {
		t.Error("a refusal has a receipt")
	}
	if _, err := peoplechange.NewAdmins(nil, a.site.port); err == nil {
		t.Error("no store")
	}
	if _, err := peoplechange.NewAdmins(a.site, nil); err == nil {
		t.Error("no port")
	}
}

func TestTwoAdminsWhoRevokeEachOther(t *testing.T) {
	a := newAdmins(t)
	w := a.w
	first, second := w.Who(signInFirst(t, w, "first")).Person(), w.Who(w.SignIn("second")).Person()
	for range 10 {
		for _, id := range []string{first, second} {
			_, err := a.Grant(t.Context(), w.Order(), id)
			w.OK(err)
		}
		errs, all, begin := make([]error, 2), sync.WaitGroup{}, make(chan struct{})
		for i, id := range []string{first, second} {
			o := w.Order()
			all.Go(func() { <-begin; _, errs[i] = a.Revoke(t.Context(), o, id) })
		}
		close(begin)
		all.Wait()
		if (errs[0] == nil) == (errs[1] == nil) || !errors.Is(errors.Join(errs...), peoplechange.ErrLastAdmin) || len(a.now()) != 1 {
			t.Fatalf("both or none: %v, admins %q", errs, a.now())
		}
		// Whoever lost the role can be the only one who has it for the next round.
	}
}

// A full disk takes a role away and gives none.
func TestARoleOnAFullDisk(t *testing.T) {
	full := realFull(t)
	a := newAdmins(t)
	w, s := a.w, a.site.s
	first, ann, bob := w.Who(signInFirst(t, w, "first")).Person(), w.Who(w.SignIn("ann")).Person(), w.Who(w.SignIn("bob")).Person()
	_, err := a.Grant(t.Context(), w.Order(), ann)
	w.OK(err)
	real := s.w
	s.w = fullUntilReserveIsGone{Conn: real, reserve: s.folder.reserve(), err: full, writesOnly: true}
	defer func() { s.w = real }()
	if _, err := a.Grant(t.Context(), w.Order(), bob); !errors.Is(err, ErrFull) {
		t.Errorf("a grant: %v", err)
	}
	_, err = a.Revoke(t.Context(), w.Order(), ann)
	w.OK(err)
	a.want("on a full disk", first)
}

func TestAStoppedRoleChangesNothing(t *testing.T) {
	for _, action := range []string{"platform_admin.grant", "platform_admin.revoke"} {
		a := newAdmins(t)
		w := a.w
		first, ann := w.Who(signInFirst(t, w, "first")).Person(), w.Who(w.SignIn("ann")).Person()
		do, want := a.Grant, []string{first, ann}
		if strings.HasSuffix(action, "revoke") {
			_, err := a.Grant(t.Context(), w.Order(), ann)
			w.OK(err)
			do, want = a.Revoke, []string{first}
		}
		before, o := a.receipts(), w.Order()
		steps := stopEverywhere(t, a.site.s, func() error { _, err := do(t.Context(), o, ann); return err })
		if a.want("after "+action, want...); a.receipts() != before+1 || steps < 8 {
			t.Errorf("%s: %d receipts in %d steps", action, a.receipts()-before, steps)
		}
		if got := a.site.list("SELECT action || '|' || object FROM audit ORDER BY number DESC LIMIT 1"); !slices.Equal(got, []string{action + "|" + ann}) {
			t.Errorf("the audit says %q", got)
		}
		w.Clock.Add(time.Second)
	}
}
