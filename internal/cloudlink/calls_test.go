package cloudlink

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloudlink/cloudlinktest"
	"github.com/arafathusayn/herdsman/sdk/cloud"
	cloudv1beta1 "github.com/arafathusayn/herdsman/sdk/cloud/v1beta1"
	corev1 "github.com/arafathusayn/herdsman/sdk/core/v1"
	"github.com/arafathusayn/herdsman/sdk/rpc"
)

// Whatever a Cloud or a proxy writes, only our words come out, with the code.
func TestNoWordsOfACloudComeOut(t *testing.T) {
	for code := range cloud.Codes() {
		if words[code] == "" {
			t.Errorf("there are no words for %s", code)
		}
		err := inOurWords(cloud.Failure(code, "PLANTED", &cloudv1beta1.Hint{RetryAfterMs: 1500, Field: "PLANTED"}))
		if cloud.CodeOf(err) != code || !strings.HasSuffix(err.Error(), words[code]) || strings.Contains(fmt.Sprintf("%+v", err), "PLANTED") {
			t.Errorf("%s became %+v", code, err)
		}
		if want := cloud.RetryAfter(cloud.Failure(code, "", &cloudv1beta1.Hint{RetryAfterMs: 1500})); cloud.RetryAfter(err) != want {
			t.Errorf("%s: wait for %v, want %v", code, cloud.RetryAfter(err), want)
		}
	}
	unknown := rpc.Errorf(rpc.Internal, "PLANTED")
	if err := unknown.AddDetail(&corev1.Error{Code: "PLANTED", Message: "PLANTED"}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		err  error
		want rpc.Code
	}{
		{unknown, rpc.Unknown},
		{rpc.Errorf(rpc.Unimplemented, "PLANTED"), rpc.Unimplemented},
		{rpc.Errorf(rpc.PermissionDenied, "PLANTED"), rpc.Unknown}, // A proxy, not the Cloud.
		{fmt.Errorf("PLANTED: %w", context.DeadlineExceeded), rpc.DeadlineExceeded},
		{fmt.Errorf("PLANTED: %w", context.Canceled), rpc.Canceled},
		{errors.New("PLANTED"), rpc.Unavailable},
	} {
		err := inOurWords(c.err)
		failure, ok := errors.AsType[*rpc.Error](err)
		if !ok || failure.Code != c.want || cloud.CodeOf(err) != "" || strings.Contains(fmt.Sprintf("%+v", failure), "PLANTED") {
			t.Errorf("%v became %+v", c.err, err)
		}
	}
}

// peopleWire is the wire of a stage whose Cloud has people.
type peopleWire struct {
	*wire
	people *cloudlinktest.People
}

func (w peopleWire) RoundTrip(req *http.Request) (res *http.Response, err error) {
	at := strings.LastIndexByte(req.URL.Path, '/') + 1
	if !strings.HasSuffix(req.URL.Path[:at], ".PeopleService/") {
		return w.wire.RoundTrip(req)
	}
	err = w.around(req.Context(), req.URL.Path[at:], false, func() error {
		answer := httptest.NewRecorder()
		w.people.ServeHTTP(answer, req)
		res = answer.Result()
		return nil
	})
	if err != nil {
		return nil, err
	}
	return res, nil
}

// While somebody's call runs, they sign out and somebody else signs in. Nobody gets the
// answer, and the order is not given again as the other person.
func TestAnAnswerBelongsToTheSignInThatAsked(t *testing.T) {
	ofPeople := func(s Services) cloudv1beta1.PeopleService { return s.People }
	calls := map[string]func(context.Context, *Link, string) (bool, string, error){
		"ListPeople": func(ctx context.Context, l *Link, name string) (bool, string, error) {
			got, as, err := Ask(ctx, l, name, ofPeople, cloudv1beta1.PeopleService.ListPeople, &cloudv1beta1.ListPeopleRequest{PageSize: 9})
			return got != nil, as, err
		},
		"EndAccess": func(ctx context.Context, l *Link, name string) (bool, string, error) {
			got, as, err := Ask(ctx, l, name, ofPeople, cloudv1beta1.PeopleService.EndAccess, &cloudv1beta1.EndAccessRequest{OperationId: "op_1", PersonId: "person-x"})
			return got != nil, as, err
		},
	}
	for method, ask := range calls {
		for _, point := range []string{"before ", "after "} {
			for _, then := range []string{nobody, ann, bob} {
				synctest.Test(t, func(t *testing.T) {
					s := setting(t, point+method+", then "+then, "the first sign-in")
					people := &cloudlinktest.People{Cloud: s.cloud, Everybody: []*cloudv1beta1.Person{{Id: "person-x"}}}
					s.link.ports.Base = peopleWire{s.wire, people}
					defer func() { s.link.Close() }()
					if got := signsIn(ann).run(t.Context(), s, s.link); got.err != nil {
						s.fatal("%v", got.err)
					}
					// Without anybody in between it gets its answer, which also shows the points.
					_, name, err := calls["ListPeople"](t.Context(), s.link, "")
					if err != nil || name == "" || strings.Contains(name, s.paper.note.Login) {
						s.fatal("the sign-in is called %q, %v", name, err)
					}
					s.points = nil
					if got, as, err := ask(t.Context(), s.link, name); err != nil || !got || as != name {
						s.fatal("%t, %q, %v", got, as, err)
					}
					s.target = len(s.points) + slices.Index(s.points, point+method)
					heard := len(people.Heard)
					type answer struct {
						got bool
						err error
					}
					answers := make(chan answer, 1)
					go func() {
						got, as, err := ask(t.Context(), s.link, name)
						answers <- answer{got || as != "", err}
					}()
					<-s.reached
					began := time.Now()
					if got := signsOut.run(t.Context(), s, s.link); got.err != nil || got.left.Unfinished != nil {
						s.fatal("the sign-out: %+v", got)
					}
					if then != nobody {
						if got := signsIn(then).run(t.Context(), s, s.link); got.err != nil {
							s.fatal("%v", got.err)
						}
					}
					// The call was stopped, and did not wait for the Cloud.
					if a := <-answers; a.got || cloud.CodeOf(a.err) != cloud.NotSignedIn {
						s.fatal("the answer is %t, %v", a.got, a.err)
					}
					if waited := time.Since(began); waited > time.Second {
						s.fatal("the call was stopped after %v", waited)
					}
					if more := len(people.Heard) - heard; more > 1 || more == 1 && point == "before " {
						s.fatal("the order came %d times", more)
					}
					if got, err := s.link.WhoAmI(t.Context()); err != nil || got.Email != then {
						s.fatal("%+v is signed in, %v", got, err)
					}
				})
			}
		}
	}
}

// Here the other person is signed in already when the call ends, and it ends well.
func TestACallIsNotRepeatedAsSomebodyElse(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := setting(t, "bob takes over", "a question")
		defer func() { s.link.Close() }()
		calls := 0
		got, as, err := Ask(t.Context(), s.link, "", func(Services) *stage { return s }, func(s *stage, _ context.Context, asked string) (string, error) {
			if calls++; calls == 1 {
				if out, in := signsOut.run(t.Context(), s, s.link), signsIn(bob).run(t.Context(), s, s.link); out.err != nil || in.err != nil {
					s.fatal("%v, %v", out.err, in.err)
				}
			}
			return "for " + asked, nil
		}, ann)
		if got != "" || as != "" || cloud.CodeOf(err) != cloud.NotSignedIn || calls != 1 {
			s.fatal("%q, %v after %d calls", got, err, calls)
		}
	})
}

// Who names a sign-in gets no answer of another one, and an order names one.
func TestACallNamesItsSignIn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := setting(t, "names", "a question")
		defer func() { s.link.Close() }()
		sent := 0
		ask := func(name string, req any) (string, error) {
			_, as, err := Ask(t.Context(), s.link, name, func(Services) int { return 0 }, func(int, context.Context, any) (any, error) { sent++; return nil, nil }, req)
			return as, err
		}
		read, order := &cloudv1beta1.ListPeopleRequest{}, &cloudv1beta1.EndAccessRequest{}
		refused := func(what, name string, req any, wantAs string) {
			t.Helper()
			before := sent
			as, err := ask(name, req)
			failure, ok := errors.AsType[*rpc.Error](err)
			if !ok || failure.Code != rpc.FailedPrecondition || cloud.CodeOf(err) != "" || as != wantAs || sent != before {
				s.fatal("%s: %q, %v, sent %d", what, as, err, sent-before)
			}
		}
		anns, err := ask("", read)
		if err != nil {
			s.fatal("%v", err)
		}
		refused("an order without a name", "", order, anns)
		refused("a wrong name", "x", read, "")
		if as, err := ask(anns, order); err != nil || as != anns {
			s.fatal("%q, %v", as, err)
		}
		s.restart()
		if as, err := ask(anns, order); err != nil || as != anns {
			s.fatal("after a restart of the daemon: %q, %v", as, err)
		}
		if got := signsOut.run(t.Context(), s, s.link); got.err != nil {
			s.fatal("%v", got.err)
		}
		refused("after the sign-out", anns, order, "")
		if got := signsIn(ann).run(t.Context(), s, s.link); got.err != nil {
			s.fatal("%v", got.err)
		}
		refused("the same person anew", anns, order, "")
		if as, err := ask("", read); err != nil || as == anns {
			s.fatal("%q, %v", as, err)
		}
	})
}

// What a sign-out has left in the keychain is nobody, also when an old note names it.
func TestNobodyCallsWithWhatASignOutLeft(t *testing.T) {
	in(t, func(w *world) {
		w.mustLogin(ann)
		sent := 0
		ask := func(name string) (string, error) {
			_, as, err := Ask(w.Context(), w.Link, name, func(Services) int { return 0 }, func(int, context.Context, int) (int, error) { sent++; return 0, nil }, 0)
			return as, err
		}
		name, err := ask("")
		if err != nil || sent != 1 {
			t.Fatal(name, err)
		}
		old := w.paper.note
		w.cloud.Down(true)
		if _, err := w.Logout(w.Context()); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"", name} {
			w.paper.note = old
			w.restart()
			as, err := ask(name)
			if named := cloud.CodeOf(err) == ""; err == nil || as != "" || sent != 1 || named != (name != "") {
				t.Errorf("as %q: %q, %v after %d calls", name, as, err, sent)
			}
		}
	})
}
