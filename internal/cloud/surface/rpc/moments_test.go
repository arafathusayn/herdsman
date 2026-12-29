package rpc_test

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/graph"
	"github.com/arafathusayn/herdsman/internal/cloud/ontology"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
	"github.com/arafathusayn/herdsman/internal/cloud/people/peopletest"
	"github.com/arafathusayn/herdsman/internal/cloud/sqlite"
	"github.com/arafathusayn/herdsman/sdk/cloud"
	cloudv1beta1 "github.com/arafathusayn/herdsman/sdk/cloud/v1beta1"
)

// The moments of a call at which something else can happen.
const (
	beforeUse   = "before the use case"
	beforeAudit = "before its audit"
	beforeOut   = "at the end of the handler"
	beforeSend  = "between the handler and the last look"
)

// kind is a kind of call. Do makes it, and says whether data about people came.
type kind struct {
	prepare func(*site)
	do      func(*site) (data bool, err error)
	// caller is whoever makes it. Without one it is whoever the call signs in.
	caller string
	// made says whether what it changes has happened.
	made func(*site) bool
	// ended has the codes for the end of the caller's access at each moment, and lost those
	// for the loss of one of their rights.
	ended, lost map[string]cloud.Code
	// noAudit has the code when the audit fails, and noRoom when it is full.
	noAudit, noRoom cloud.Code
}

const order = "op_the_same_order"

func change(who, method, person string) func(*site) (bool, error) {
	return func(s *site) (bool, error) {
		code, _ := s.change(who, method, order, s.ids[person])
		if code != "" {
			return false, cloud.Failure(code, "", nil)
		}
		return false, nil
	}
}

func removed(name string) func(*site) bool {
	return func(s *site) bool {
		var out bool
		noError(s.t, s.store.Read(s.t.Context(), func(v sqlite.View) error {
			n, _, err := v.Node(s.ids[name])
			for key := range n.Attrs {
				out = out || strings.Contains(key, "removed")
			}
			return err
		}))
		return out
	}
}

func isAdmin(name string) func(*site) bool {
	return func(s *site) bool {
		var out bool
		noError(s.t, s.store.Read(s.t.Context(), func(v sqlite.View) error {
			links, err := v.LinksFrom(s.ids[name])
			out = slices.ContainsFunc(links, func(l ontology.Link) bool { return l.Kind == ontology.PlatformAdmin })
			return err
		}))
		return out
	}
}

const no, again, sent = cloud.NotSignedIn, cloud.Unavailable, cloud.Code("")

var calls = map[string]kind{
	"who am I": {caller: "member", lost: map[string]cloud.Code{beforeUse: again, beforeAudit: again, beforeOut: again, beforeSend: again}, ended: map[string]cloud.Code{beforeUse: no, beforeAudit: no, beforeOut: no, beforeSend: no}, noAudit: cloud.Unavailable, noRoom: cloud.Full,
		do: func(s *site) (bool, error) {
			me, err := s.sessions("member").WhoAmI(s.t.Context(), &cloudv1beta1.WhoAmIRequest{})
			return me != nil, err
		}},
	"a list": {caller: "admin", lost: map[string]cloud.Code{beforeUse: again, beforeAudit: again, beforeOut: again, beforeSend: again}, ended: map[string]cloud.Code{beforeUse: no, beforeAudit: no, beforeOut: no, beforeSend: no}, noAudit: cloud.Unavailable, noRoom: cloud.Full,
		do: func(s *site) (bool, error) { page, err := s.page("admin", 0, ""); return page != nil, err }},
	// The entry of a change is written with the change, so nothing comes between.
	"a removal": {caller: "admin", lost: map[string]cloud.Code{beforeUse: again, beforeAudit: sent, beforeOut: sent, beforeSend: sent}, ended: map[string]cloud.Code{beforeUse: no, beforeAudit: sent, beforeOut: sent, beforeSend: sent},
		do: change("admin", "RemovePerson", "target"), made: removed("target")},
	"a taking back": {caller: "admin", lost: map[string]cloud.Code{beforeUse: again, beforeAudit: sent, beforeOut: sent, beforeSend: sent}, ended: map[string]cloud.Code{beforeUse: no, beforeAudit: sent, beforeOut: sent, beforeSend: sent},
		prepare: func(s *site) { noError(s.t, s.Remove(s.t.Context(), s.ids["target"])) },
		do:      change("admin", "TakeBackPerson", "target"), made: func(s *site) bool { return !removed("target")(s) }},
	"a grant": {caller: "admin", lost: map[string]cloud.Code{beforeUse: again, beforeAudit: sent, beforeOut: sent, beforeSend: sent}, ended: map[string]cloud.Code{beforeUse: no, beforeAudit: sent, beforeOut: sent, beforeSend: sent},
		do: change("admin", "GrantPlatformAdmin", "target"), made: isAdmin("target")},
	"a revocation": {caller: "admin", lost: map[string]cloud.Code{beforeUse: again, beforeAudit: sent, beforeOut: sent, beforeSend: sent}, ended: map[string]cloud.Code{beforeUse: no, beforeAudit: sent, beforeOut: sent, beforeSend: sent},
		prepare: func(s *site) { s.makeAdmin("target") },
		do:      change("admin", "RevokePlatformAdmin", "target"), made: func(s *site) bool { return !isAdmin("target")(s) }},
	"a repeated removal": {caller: "admin", lost: map[string]cloud.Code{beforeUse: again, beforeAudit: sent, beforeOut: sent, beforeSend: sent}, ended: map[string]cloud.Code{beforeUse: no, beforeAudit: no, beforeOut: sent, beforeSend: sent}, noAudit: cloud.Unavailable, noRoom: cloud.Full,
		prepare: func(s *site) { _, err := change("admin", "RemovePerson", "target")(s); noError(s.t, err) },
		do:      change("admin", "RemovePerson", "target")},
	"a refused removal": {caller: "member", lost: map[string]cloud.Code{beforeUse: again, beforeAudit: again, beforeOut: again, beforeSend: again}, ended: map[string]cloud.Code{beforeUse: no, beforeAudit: no, beforeOut: no, beforeSend: no}, noAudit: cloud.Unavailable, noRoom: cloud.Full,
		do: change("member", "RemovePerson", "target"), made: removed("target")},
	// The challenge is used up, so nothing may say that the same request works later.
	"a sign-in": {ended: map[string]cloud.Code{beforeUse: no, beforeAudit: no, beforeOut: no, beforeSend: no}, noAudit: no, noRoom: no,
		prepare: func(s *site) {
			challenge := s.Challenge()
			s.exchange = &cloudv1beta1.ExchangeRequest{Challenge: challenge, IdToken: s.Google.Token(s.Proof("new", s.Home.Nonce(challenge))), ComputerId: peopletest.Computer}
		},
		do: func(s *site) (bool, error) {
			in, err := s.sessions("nobody").Exchange(s.t.Context(), s.exchange)
			return in != nil, err
		}},
	// These give tokens and nothing about anybody. After an end the tokens open nothing.
	"a renewal": {caller: "member", lost: map[string]cloud.Code{beforeUse: sent, beforeOut: sent, beforeSend: sent}, ended: map[string]cloud.Code{beforeUse: no, beforeOut: sent, beforeSend: sent},
		do: func(s *site) (bool, error) {
			_, err := s.sessions("nobody").Renew(s.t.Context(), &cloudv1beta1.RenewRequest{RenewalToken: s.tokens["member"].Renewal})
			return false, err
		}},
	"another day": {caller: "member", lost: map[string]cloud.Code{beforeUse: sent, beforeOut: sent, beforeSend: sent}, ended: map[string]cloud.Code{beforeUse: no, beforeOut: sent, beforeSend: sent},
		prepare: func(s *site) { s.Clock.Add(time.Minute) },
		do: func(s *site) (bool, error) {
			_, err := s.sessions("nobody").Extend(s.t.Context(), &cloudv1beta1.ExtendRequest{RenewalToken: s.tokens["member"].Renewal, IdToken: s.Google.Token(s.Proof("member", ""))})
			return false, err
		}},
}

// together runs subtests at the same time. They mostly wait for the disk, so there are more
// of them than t.Parallel would allow on a computer with few processors.
func together(t *testing.T) (run func(string, func(*testing.T)), wait func()) {
	var all sync.WaitGroup
	places := make(chan struct{}, 12)
	return func(name string, fn func(*testing.T)) {
		places <- struct{}{}
		all.Go(func() {
			defer func() { <-places }()
			t.Run(name, fn)
		})
	}, all.Wait
}

// at lets one thing happen at one moment, once.
func (s *site) at(moment string, fn func()) {
	open := true
	once := func() {
		if open {
			open = false
			fn()
		}
	}
	switch moment {
	case beforeUse:
		s.before = once
	case beforeOut:
		s.after = once
	case beforeSend:
		s.handled = once
	case beforeAudit:
		s.serve(s.Service, trouble{Store: s.store.Directory(), before: once})
	}
}

// twoAdmins lets the first one be removed.
var twoAdmins = &model{build: func(t *testing.T) *site {
	s := full(t)
	s.enter("second")
	s.makeAdmin("second")
	return s
}}

func (s *site) makeAdmin(name string) {
	s.t.Helper()
	if code, _ := s.change("admin", "GrantPlatformAdmin", cloud.NewOperation(), s.ids[name]); code != "" {
		s.t.Fatal(code)
	}
}

// demote takes the role of the admin, or the membership of anybody else.
func (s *site) demote(name string) {
	s.t.Helper()
	if name == "admin" {
		_, err := s.admins.Revoke(s.t.Context(), s.Order(), s.ids[name])
		noError(s.t, err)
		return
	}
	s.unlink("member_of", name, "orchard")
}

// callerOf is known only within the call when that is a sign-in.
func (s *site) callerOf(k kind) string {
	if k.caller != "" {
		return s.ids[k.caller]
	}
	return s.Who(s.given).Person()
}

// What can happen between two steps of a call, for each kind of call. Nobody whose access
// has ended gets data, whoever made a change hears of it, and no failure hides one.
func TestWhatHappensBetweenTwoStepsOfACall(t *testing.T) {
	run, wait := together(t)
	defer wait()
	ends := map[string]func(*site, string){
		"an end":    func(s *site, id string) { noError(s.t, s.EndAccess(s.t.Context(), id)) },
		"a removal": func(s *site, id string) { noError(s.t, s.Remove(s.t.Context(), id)) },
	}
	broken := map[error]func(kind) cloud.Code{
		errors.New("broken"): func(k kind) cloud.Code { return k.noAudit },
		sqlite.ErrFull:       func(k kind) cloud.Code { return k.noRoom },
	}
	check := func(s *site, k kind, want cloud.Code) {
		s.t.Helper()
		data, err := k.do(s)
		if cloud.CodeOf(err) != want || err != nil && want == sent || data {
			s.t.Errorf("%v, data %v, want %q", err, data, want)
		}
		if k.made != nil && k.made(s) != (want == sent) {
			s.t.Errorf("made %v, and the answer is %v", k.made(s), err)
		}
	}
	for name, k := range calls {
		// Whoever lost a right is still in, and gets no answer by the rights of before.
		for moment, want := range k.lost {
			run(name+" and the loss of a right "+moment, func(t *testing.T) {
				s := prepared(t, k)
				s.at(moment, func() { s.demote(k.caller) })
				check(s, k, want)
				if _, err := s.Authenticate(t.Context(), s.tokens[k.caller].Access); err != nil && s.given.Access == "" {
					t.Errorf("they are out: %v", err)
				}
			})
		}
		for moment, want := range k.ended {
			for what, end := range ends {
				run(name+" and "+what+" "+moment, func(t *testing.T) {
					s := prepared(t, k)
					s.at(moment, func() { end(s, s.callerOf(k)) })
					if check(s, k, want); s.given.Access != "" {
						if _, err := s.Authenticate(t.Context(), s.given.Access); err == nil {
							t.Error("the tokens still open something")
						}
					}
				})
			}
		}
		for err, want := range broken {
			run(name+" and an audit that says "+err.Error(), func(t *testing.T) {
				s := prepared(t, k)
				s.serve(s.Service, trouble{Store: s.store.Directory(), err: err})
				check(s, k, want(k))
			})
		}
	}
}

// prepared is a site on which a call of this kind can be made.
func prepared(t *testing.T, k kind) *site {
	s := twoAdmins.copy(t)
	if k.prepare != nil {
		k.prepare(s)
	}
	return s
}

// A caller can leave at each moment, and a server can stop. What the test hears is
// what would have gone out.
func TestACallerWhoLeavesAtAnyMoment(t *testing.T) {
	run, wait := together(t)
	defer wait()
	for name, k := range calls {
		for moment := range k.ended {
			run(name+" "+moment, func(t *testing.T) {
				s := prepared(t, k)
				entries := len(s.audit())
				var leave context.CancelFunc
				s.at(moment, func() { leave() })
				h := s.server.Config.Handler
				s.server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					ctx, cancel := context.WithCancel(r.Context())
					defer cancel()
					leave = cancel
					h.ServeHTTP(w, r.WithContext(ctx))
				})
				_, err := k.do(s)
				s.server.Close() // It waits for the handler, which goes on when the caller has left.
				if k.caller == "" {
					if err == nil {
						t.Error("whoever left is in")
					}
					if _, in := s.Authenticate(t.Context(), s.given.Access); in == nil {
						t.Error("the session that nobody knows of goes on")
					}
				}
				if k.made == nil || k.caller != "admin" {
					return
				}
				made, entries := k.made(s), len(s.audit())-entries
				if made != (err == nil) || made != (entries == 1) {
					t.Errorf("made %v, %d entries, %v", made, entries, err)
				}
			})
		}
	}
}

// Somebody who did not hear the answer asks again.
func TestALostAnswer(t *testing.T) {
	want := map[string]cloud.Code{"a sign-in": cloud.ProofRefused, "a renewal": no, "another day": no, "a refused removal": cloud.Denied}
	for name, k := range calls {
		s := prepared(t, k)
		_, _ = k.do(s)
		entries := len(s.audit())
		_, err := k.do(s)
		if cloud.CodeOf(err) != want[name] || err != nil && want[name] == sent {
			t.Errorf("%s: %v, want %q", name, err, want[name])
		}
		if k.made != nil && k.caller == "admin" {
			if lines := s.audit(); !k.made(s) || len(lines) != entries+1 || !strings.HasPrefix(lines[0].Rule, "done-before:") {
				t.Errorf("%s is made twice: %+v", name, lines[0])
			}
		}
	}
}

// A sign-in whose proof is used up is not sent again by the SDK, whatever went wrong.
func TestTheSDKSendsASignInOnce(t *testing.T) {
	for _, broken := range []error{errors.New("broken"), sqlite.ErrFull} {
		s := newSite(t)
		s.serve(s.Service, trouble{Store: s.store.Directory(), err: broken})
		sent := 0
		client, err := cloud.New(cloud.Options{Address: s.Home.String(), Credentials: new(keychain), Base: inProcess(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/Exchange") {
				sent++
			}
			s.guard.ServeHTTP(w, r)
		})})
		noError(t, err)
		_, challenge, err := client.BeginSignIn(t.Context())
		noError(t, err)
		_, err = client.SignIn(t.Context(), challenge, s.Google.Token(s.Proof("bob", s.Home.Nonce(challenge))), peopletest.Computer)
		if cloud.CodeOf(err) != no || sent != 1 {
			t.Errorf("%v after %d requests", err, sent)
		}
	}
}

type keychain struct{ cloud.Session }

func (k *keychain) Load(context.Context) (cloud.Session, error)   { return k.Session, nil }
func (k *keychain) Save(_ context.Context, s cloud.Session) error { k.Session = s; return nil }

// inProcess answers requests without a network.
type inProcess http.HandlerFunc

func (h inProcess) RoundTrip(r *http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	in := r.Clone(r.Context())
	if in.Body == nil {
		in.Body = http.NoBody
	}
	h(w, in)
	res := w.Result()
	res.Request = r
	return res, nil
}

// On a full store an admin still ends access, also when they ask again, and nobody who is
// refused can use up the room that this needs.
func TestAFullStoreStillTakesAccessAway(t *testing.T) {
	s := siteOf(t, 12<<20)
	for _, name := range []string{"admin", "member", "target", "outsider"} {
		s.enter(name)
	}
	first := cloud.NewOperation()
	if code, _ := s.change("admin", "EndAccess", first, s.ids["outsider"]); code != "" {
		t.Fatal(code)
	}
	given := cloud.NewOperation()
	if code, _ := s.change("admin", "GrantPlatformAdmin", given, s.ids["outsider"]); code != "" {
		t.Fatal(code)
	}
	fill(s)
	refused := func() cloud.Code {
		code, _ := s.change("member", "RemovePerson", cloud.NewOperation(), s.ids["target"])
		return code
	}
	for left := 1000; refused() != cloud.Full; left-- { // The last page can have room for some.
		if left == 0 {
			t.Fatal("refusals go on and on")
		}
	}
	entries := len(s.audit())
	for range 20 {
		if code := refused(); code != cloud.Full {
			t.Fatalf("a refusal on a full store: %q", code)
		}
	}
	if n := len(s.audit()); n != entries {
		t.Errorf("whoever is refused fills the reserve with %d entries", n-entries)
	}
	if code, _ := s.change("admin", "EndAccess", first, s.ids["outsider"]); code != "" {
		t.Errorf("the same end again: %q", code)
	}
	second := cloud.NewOperation()
	for range 2 {
		if code, _ := s.change("admin", "RemovePerson", second, s.ids["target"]); code != "" {
			t.Errorf("a removal: %q", code)
		}
	}
	if code, _ := s.change("admin", "EndAccess", second, s.ids["target"]); code != cloud.OperationReused {
		t.Errorf("an id of another order: %q", code)
	}
	if code, _ := s.change("admin", "PurgePerson", cloud.NewOperation(), s.ids["outsider"]); code != cloud.NotRemoved {
		t.Errorf("a purge of somebody who is not removed: %q", code)
	}
	if code, _ := s.change("admin", "GrantPlatformAdmin", given, s.ids["outsider"]); code != cloud.Full {
		t.Errorf("the same grant again has a part of the reserve: %q", code)
	}
	for method, whom := range map[string]string{"TakeBackPerson": "target", "GrantPlatformAdmin": "member"} {
		if code, _ := s.change("admin", method, cloud.NewOperation(), s.ids[whom]); code != cloud.Full {
			t.Errorf("%s has a part of the reserve: %q", method, code)
		}
	}
	third := cloud.NewOperation()
	for range 2 {
		if code, _ := s.change("admin", "RevokePlatformAdmin", third, s.ids["outsider"]); code != "" {
			t.Errorf("a revocation: %q", code)
		}
	}
	if code, _ := s.change("admin", "RevokePlatformAdmin", cloud.NewOperation(), s.ids["admin"]); code != cloud.LastPlatformAdmin && code != cloud.Full {
		t.Errorf("the last admin: %q", code)
	}
}

// fill adds projects until not even an entry of the audit has room.
func fill(s *site) {
	s.t.Helper()
	n, long := 0, string(bytes.Repeat([]byte("x"), 100))
	for _, some := range []int{4000, 200, 1} {
		for {
			err := s.store.Write(s.t.Context(), func(tx sqlite.Tx) error {
				for range some {
					n++
					if err := tx.AddNode(graph.Node{ID: "p" + strconv.Itoa(n) + long, Kind: "project"}); err != nil {
						return err
					}
				}
				return nil
			})
			if errors.Is(err, sqlite.ErrFull) {
				break
			}
			noError(s.t, err)
		}
	}
}

// A sign-in whose answer is thrown away behind its handler leaves no session, whatever the
// reason. A renewal and another day neither: their old token is used up.
func TestAnAnswerThatIsThrownAwayLeavesNoSession(t *testing.T) {
	run, wait := together(t)
	defer wait()
	for _, name := range []string{"a sign-in", "a renewal", "another day"} {
		for what, c := range map[string]struct {
			happens func(*site, func())
			after   func(*site)
		}{
			"the caller leaves": {happens: func(_ *site, leave func()) { leave() }},
			"the clock is corrected": {
				happens: func(s *site, _ func()) { s.Clock.Correct(time.Hour) },
				after:   func(s *site) { s.Clock.Correct(-time.Hour) },
			},
			"the handler breaks": {happens: func(*site, func()) { panic("behind the handler") }},
			"a right is lost": {happens: func(s *site, _ func()) {
				s.ids["given"] = s.Who(s.given).Person()
				s.link("member_of", "given", "orchard")
				s.unlink("member_of", "given", "orchard")
			}},
		} {
			run(name+", "+what, func(t *testing.T) {
				k := calls[name]
				if name != "a sign-in" && (c.after != nil || what == "a right is lost") {
					t.Skip("the answer is about nobody, so it goes out")
				}
				s := prepared(t, k)
				ctx, leave := context.WithCancel(t.Context())
				defer leave()
				h := s.server.Config.Handler
				s.server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h.ServeHTTP(w, r.WithContext(ctx)) })
				s.at(beforeSend, func() { c.happens(s, leave) })
				if _, err := k.do(s); err == nil || cloud.CodeOf(err) != no && what != "the caller leaves" {
					t.Errorf("%v", err)
				}
				if c.after != nil {
					c.after(s)
				}
				if _, err := s.Renew(t.Context(), s.given.Renewal); !errors.Is(err, people.ErrNotSignedIn) {
					t.Errorf("the session goes on: %v", err)
				}
			})
		}
	}
}
