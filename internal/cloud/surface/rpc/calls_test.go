package rpc_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/directory"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
	"github.com/arafathusayn/herdsman/internal/cloud/people/peopletest"
	"github.com/arafathusayn/herdsman/internal/cloud/sqlite"
	"github.com/arafathusayn/herdsman/sdk/cloud"
	cloudv1beta1 "github.com/arafathusayn/herdsman/sdk/cloud/v1beta1"
	corev1 "github.com/arafathusayn/herdsman/sdk/core/v1"
	binding "github.com/arafathusayn/herdsman/sdk/rpc"
)

func wantCode(t *testing.T, what string, err error, want cloud.Code) {
	t.Helper()
	if cloud.CodeOf(err) != want {
		t.Errorf("%s: %v, want %q", what, err, want)
	}
}

// field is the one that a failure names.
func field(err error) string {
	var hint cloudv1beta1.Hint
	if e, ok := errors.AsType[*binding.Error](err); ok && e.Detail(&hint) {
		return hint.GetField()
	}
	return ""
}

func (s *site) page(who string, size int32, token string) (*cloudv1beta1.ListPeopleResponse, error) {
	return s.people(who).ListPeople(s.t.Context(), &cloudv1beta1.ListPeopleRequest{PageSize: size, PageToken: token})
}

func TestAListHasPages(t *testing.T) {
	s := newSite(t)
	s.enter("admin")
	for i := range 6 {
		s.enter("p" + strconv.Itoa(i))
	}
	var all []string
	var tokens []string
	for token := ""; ; {
		page, err := s.page("admin", 3, token)
		noError(t, err)
		for _, p := range page.GetPeople() {
			all = append(all, p.GetId())
		}
		if token = page.GetNextPageToken(); token == "" {
			break
		}
		if len(page.GetPeople()) != 3 {
			t.Errorf("a page has %d", len(page.GetPeople()))
		}
		tokens = append(tokens, token)
	}
	want := []string{}
	for _, id := range s.ids {
		want = append(want, id)
	}
	slices.Sort(want)
	if !slices.Equal(all, want) || len(tokens) != 2 {
		t.Fatalf("%v in %d pages, want %v", all, len(tokens)+1, want)
	}
	if page, err := s.page("admin", 7, ""); err != nil || page.GetNextPageToken() != "" {
		t.Errorf("a page that has all says that there is more: %v", err)
	}
	if page, err := s.page("admin", 1<<30, ""); err != nil || len(page.GetPeople()) != 7 {
		t.Errorf("a very large page: %v", err)
	}
	_, err := s.page("admin", -1, "")
	if wantCode(t, "a page of less than nothing", err, cloud.Invalid); field(err) != "page_size" {
		t.Errorf("it names %q", field(err))
	}
	for what, token := range map[string]string{"text": "x", "a changed token": tokens[0][:len(tokens[0])-2] + "zz", "a long one": strings.Repeat("a", 5000)} {
		_, err := s.page("admin", 3, token)
		wantCode(t, what, err, cloud.ListChanged)
	}
	_, err = s.page("p0", 3, tokens[0])
	wantCode(t, "the token of somebody else", err, cloud.ListChanged)
	s.serve(s.Service, s.store.Directory())
	_, err = s.page("admin", 3, tokens[0])
	wantCode(t, "a token from before a restart", err, cloud.ListChanged)

	page, err := s.page("admin", 3, "")
	noError(t, err)
	if code, _ := s.change("admin", "RemovePerson", cloud.NewOperation(), s.ids["p3"]); code != "" {
		t.Fatal(code)
	}
	if _, err = s.page("admin", 3, page.GetNextPageToken()); err != nil {
		t.Errorf("the removal of somebody else ends the list: %v", err)
	}
	s.project("project_orchard")
	s.link("member_of", "admin", "project_orchard")
	_, err = s.page("admin", 3, page.GetNextPageToken())
	wantCode(t, "a token from before a change of the reader's rights", err, cloud.ListChanged)
	page, err = s.page("admin", 0, "")
	noError(t, err)
	if len(page.GetPeople()) != 7 {
		t.Errorf("%d people, and a removed one stays in the list", len(page.GetPeople()))
	}
	for _, p := range page.GetPeople() {
		if removed := p.GetState() == cloudv1beta1.PersonState_PERSON_STATE_REMOVED; removed != (p.GetId() == s.ids["p3"]) {
			t.Errorf("%v", p.GetState())
		}
	}
}

// What a caller sends as an id is never written down when it is none.
func TestAnIdThatIsNone(t *testing.T) {
	s := full(t)
	before := len(s.audit())
	good := s.ids["target"]
	for _, c := range []struct{ operation, person, field string }{
		{"", good, "operation_id"}, {"my secret", good, "operation_id"}, {strings.Repeat("a", 65), good, "operation_id"},
		{"op_1", "", "person_id"}, {"op_1", "ann@example.org", "person_id"}, {"op_1", "project_1", "person_id"},
		{"op_1", "person_ mine", "person_id"}, {"op_1", "person_" + strings.Repeat("a", 64), "person_id"},
	} {
		_, err := s.people("admin").EndAccess(t.Context(), &cloudv1beta1.EndAccessRequest{OperationId: c.operation, PersonId: c.person})
		if wantCode(t, c.operation+" "+c.person, err, cloud.Invalid); field(err) != c.field {
			t.Errorf("it names %q, want %q", field(err), c.field)
		}
		if c.person != "" && strings.Contains(err.Error(), c.person) {
			t.Errorf("it repeats what was sent: %v", err)
		}
	}
	if len(s.audit()) != before {
		t.Error("it is in the audit")
	}
}

func TestNobodyIsAnAdminAlone(t *testing.T) {
	s := full(t)
	code, _ := s.change("admin", "EndAccess", cloud.NewOperation(), s.ids["admin"])
	if code != "" {
		t.Fatal("an admin cannot end their own access:", code)
	}
	s.Clock.Add(time.Minute) // A sign-in has to be younger than the end.
	s.enter("admin")
	if code, _ := s.change("admin", "RemovePerson", cloud.NewOperation(), s.ids["admin"]); code != cloud.LastPlatformAdmin {
		t.Error("the last admin was removed:", code)
	}
	organisation, err := s.store.Organisation(t.Context())
	noError(t, err)
	s.link("platform_admin_of", "lead", organisation)
	if code, _ := s.change("admin", "RemovePerson", cloud.NewOperation(), s.ids["admin"]); code != "" {
		t.Error("an admin who is not the last cannot go:", code)
	}
	if code, _ := s.change("lead", "RemovePerson", cloud.NewOperation(), s.ids["lead"]); code != cloud.LastPlatformAdmin {
		t.Error("an admin who was removed counts:", code)
	}
}

// Two admins who remove each other at the same moment have both passed the door. The second
// one is refused because their own access is gone, not because nobody would be left.
func TestTwoAdminsRemoveEachOtherAtOnce(t *testing.T) {
	s := full(t)
	organisation, err := s.store.Organisation(t.Context())
	noError(t, err)
	s.link("platform_admin_of", "lead", organisation)
	s.link("platform_admin_of", "member", organisation) // Somebody is always left.
	pair := []string{"admin", "lead"}
	var who []people.Subject
	for _, name := range pair {
		subject, err := s.Authenticate(t.Context(), s.tokens[name].Access)
		noError(t, err)
		who = append(who, subject)
	}
	before := len(s.audit())
	start, errs := make(chan struct{}), make([]error, 2)
	var both sync.WaitGroup
	for i := range who {
		both.Go(func() {
			<-start
			errs[i] = s.answers.Remove(t.Context(), who[i], cloud.NewOperation(), s.ids[pair[1-i]])
		})
	}
	close(start)
	both.Wait()
	first := slices.Index(errs, nil)
	if first < 0 || !errors.Is(errs[1-first], people.ErrNotSignedIn) {
		t.Fatalf("want one removal and one refusal of the sign-in: %v", errs)
	}
	lines := s.audit()
	if len(lines) != before+1 || lines[0].Actor != s.ids[pair[first]] || lines[0].Object != s.ids[pair[1-first]] {
		t.Errorf("%d entries, the last one %+v", len(lines)-before, lines[0])
	}
	if _, err := s.page(pair[first], 0, ""); err != nil {
		t.Error("whoever was first is out too:", err)
	}
	_, err = s.page(pair[1-first], 0, "")
	wantCode(t, "whoever was second", err, cloud.NotSignedIn)
}

// trouble is a store that fails where a test says so.
type trouble struct {
	directory.Store
	before func()
	err    error
	// between runs after the first of two readings, when it is there.
	between func()
}

func (s trouble) Read(ctx context.Context, fn func(directory.View) error) error {
	if s.between != nil {
		_ = s.Store.Read(ctx, fn)
		s.between()
	}
	return s.Store.Read(ctx, fn)
}

// Joined runs twice, as when a full store takes everything of the first time back.
func (s trouble) Joined(ctx context.Context, fn func(directory.View) error) error {
	_ = s.Store.Joined(ctx, fn)
	return s.Store.Joined(ctx, fn)
}

func (s trouble) Record(ctx context.Context, all []entry, allowed bool, look func(directory.View)) error {
	if s.before != nil {
		s.before()
	}
	if s.err != nil {
		return s.err
	}
	return s.Store.Record(ctx, all, allowed, look)
}

// Nobody gets an answer that is not in the audit, or that was made for a sign-in which has
// ended in the meantime.
func TestNoAnswerWithoutItsEntry(t *testing.T) {
	s := full(t)
	ask := func() []error {
		people, one := s.people("admin").ListPeople(t.Context(), &cloudv1beta1.ListPeopleRequest{})
		me, two := s.sessions("admin").WhoAmI(t.Context(), &cloudv1beta1.WhoAmIRequest{})
		if people != nil || me != nil {
			t.Errorf("there is an answer: %v %v", people, me)
		}
		return []error{one, two}
	}
	broken := errors.New("words of the disk about ann@example.org")
	s.serve(s.Service, trouble{Store: s.store.Directory(), err: broken})
	for _, err := range ask() {
		wantCode(t, "no audit", err, cloud.Unavailable)
		if cloud.RetryAfter(err) <= 0 || strings.Contains(err.Error(), "disk") {
			t.Errorf("%v, again after %v", err, cloud.RetryAfter(err))
		}
	}
	if len(s.troubles) == 0 || !errors.Is(s.troubles[0], broken) {
		t.Errorf("the operator hears %v", s.troubles)
	}
	_, err := s.people("member").EndAccess(t.Context(), &cloudv1beta1.EndAccessRequest{OperationId: "op_1", PersonId: s.ids["target"]})
	wantCode(t, "a refusal that is not in the audit", err, cloud.Unavailable)

	s.serve(s.Service, trouble{Store: s.store.Directory(), err: sqlite.ErrFull})
	for _, err := range ask() {
		wantCode(t, "a full disk", err, cloud.Full)
	}
	s.serve(s.Service, trouble{Store: s.store.Directory(), before: func() { noError(t, s.EndAccess(t.Context(), s.ids["admin"])) }})
	for _, err := range ask() {
		wantCode(t, "an end while the answer was made", err, cloud.NotSignedIn)
	}
}

// Whoever is out hears only that, and not what became of their order. The guard would say
// the same, so this asks the use case itself.
func TestTheEndGoesBeforeEveryOtherAnswer(t *testing.T) {
	s := full(t)
	for what, c := range map[string]struct {
		who, person string
		change      func(*directory.Directory) func(context.Context, people.Subject, string, string) error
	}{
		"nothing to take back": {"admin", s.ids["target"], func(d *directory.Directory) func(context.Context, people.Subject, string, string) error {
			return d.TakeBack
		}},
		"nobody there": {"admin", "person_unknown", func(d *directory.Directory) func(context.Context, people.Subject, string, string) error {
			return d.Remove
		}},
		"the last admin": {"admin", s.ids["admin"], func(d *directory.Directory) func(context.Context, people.Subject, string, string) error {
			return d.Remove
		}},
		"a refusal": {"member", s.ids["target"], func(d *directory.Directory) func(context.Context, people.Subject, string, string) error {
			return d.Remove
		}},
	} {
		s.Clock.Add(time.Minute)
		s.enter(c.who)
		who, err := s.Authenticate(t.Context(), s.tokens[c.who].Access)
		noError(t, err)
		s.serve(s.Service, s.store.Directory())
		if err := c.change(s.answers)(t.Context(), who, cloud.NewOperation(), c.person); err == nil || errors.Is(err, people.ErrNotSignedIn) {
			t.Errorf("%s: %v without an end", what, err)
		}
		s.serve(s.Service, trouble{Store: s.store.Directory(), before: func() { noError(t, s.EndAccess(t.Context(), who.Person())) }})
		if err := c.change(s.answers)(t.Context(), who, cloud.NewOperation(), c.person); !errors.Is(err, people.ErrNotSignedIn) {
			t.Errorf("%s: %v", what, err)
		}
	}
}

// The guard lets somebody through, and then their access ends before the use case begins.
func TestTheUseCaseAsksForTheSignInAgain(t *testing.T) {
	s := full(t)
	who, err := s.Authenticate(t.Context(), s.tokens["admin"].Access)
	noError(t, err)
	noError(t, s.EndAccess(t.Context(), s.ids["admin"]))
	before, id := len(s.audit()), s.ids["target"]
	change := func(fn func(context.Context, people.Subject, string, string) error) func() error {
		return func() error { return fn(t.Context(), who, cloud.NewOperation(), id) }
	}
	for name, call := range map[string]func() error{
		"who am I": func() error { _, err := s.answers.WhoAmI(t.Context(), who); return err },
		"list":     func() error { _, err := s.answers.List(t.Context(), who, 0, ""); return err },
		"end":      change(s.answers.EndAccess), "remove": change(s.answers.Remove), "take back": change(s.answers.TakeBack), "purge": change(s.answers.Purge),
		"grant": change(s.answers.Grant), "revoke": change(s.answers.Revoke),
	} {
		if err := call(); !errors.Is(err, people.ErrNotSignedIn) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if after := len(s.audit()); after != before {
		t.Errorf("%d entries for nobody", after-before)
	}
	if _, err := s.sessions("target").WhoAmI(t.Context(), &cloudv1beta1.WhoAmIRequest{}); err != nil {
		t.Error("somebody was changed:", err)
	}
}

func TestAnEntryForEachRuleAndNotForEachRow(t *testing.T) {
	s := full(t)
	before := len(s.audit())
	// A list with one row is no question about that person.
	_, err := s.page("admin", 1, "")
	noError(t, err)
	if lines := s.audit(); lines[0].Object != "list" || lines[1].Object != "list" || len(lines) != before+2 {
		t.Errorf("%+v", lines[:2])
	}
	before = len(s.audit())
	_, err = s.page("admin", 0, "")
	noError(t, err)
	_, err = s.sessions("member").WhoAmI(t.Context(), &cloudv1beta1.WhoAmIRequest{})
	noError(t, err)
	lines := s.audit()
	lines = lines[:len(lines)-before]
	seen := map[string]bool{}
	for _, e := range lines {
		if e.Rule == "" || seen[e.Actor+e.Action+e.Rule] {
			t.Errorf("%+v is there twice or has no rule", e)
		}
		seen[e.Actor+e.Action+e.Rule] = true
	}
	for _, want := range []entry{{Actor: s.ids["admin"], Action: "person.read", Object: "list"}, {Actor: s.ids["admin"], Action: "rights.read", Object: "list"},
		{Actor: s.ids["member"], Action: "person.read", Object: s.ids["member"]}, {Actor: s.ids["member"], Action: "rights.read", Object: s.ids["member"]}} {
		if !slices.ContainsFunc(lines, func(e entry) bool {
			return e.Actor == want.Actor && e.Action == want.Action && e.Object == want.Object
		}) {
			t.Errorf("%+v is missing in %+v", want, lines)
		}
	}
	// One of a list and one of what each question found, for two actions and two callers.
	if len(lines) > 6 {
		t.Errorf("%d entries: %+v", len(lines), lines)
	}
}

func TestACallerWhoLeavesIsInTheAudit(t *testing.T) {
	s := full(t)
	ctx, leave := context.WithCancel(t.Context())
	s.serve(s.Service, trouble{Store: s.store.Directory(), before: leave})
	who, err := s.Authenticate(ctx, s.tokens["admin"].Access)
	noError(t, err)
	before := len(s.audit())
	if _, err := s.answers.List(ctx, who, 0, ""); err != nil || len(s.audit()) == before {
		t.Errorf("%d entries, %v", len(s.audit())-before, err)
	}
}

func TestADecisionThatIsMadeTwiceIsOneEntry(t *testing.T) {
	s := full(t)
	s.serve(s.Service, trouble{Store: s.store.Directory()})
	before := len(s.audit())
	if code, _ := s.change("member", "RemovePerson", cloud.NewOperation(), s.ids["target"]); code != cloud.Denied {
		t.Error(code)
	}
	if lines := s.audit(); len(lines) != before+1 || lines[0].Object != s.ids["target"] {
		t.Errorf("%d entries: %+v", len(lines)-before, lines[0])
	}
	// What the first run decided does not count when the second one goes otherwise.
	broken := trouble{Store: s.store.Directory()}
	s.serve(s.Service, &broken)
	broken.between = func() { noError(t, s.EndAccess(t.Context(), s.ids["admin"])) }
	who, err := s.Authenticate(t.Context(), s.tokens["admin"].Access)
	noError(t, err)
	if _, err := s.answers.List(t.Context(), who, 0, ""); !errors.Is(err, people.ErrNotSignedIn) {
		t.Errorf("a second run after the end: %v", err)
	}
	if lines := s.audit(); lines[0].Action != "person.end_access" {
		t.Errorf("the first run is in the audit: %+v", lines[0])
	}
}

func TestASignInOverHTTP(t *testing.T) {
	s := newSite(t)
	open := s.sessions("nobody")
	begin := func(name string) *cloudv1beta1.ExchangeRequest {
		t.Helper()
		res, err := open.BeginSignIn(t.Context(), &cloudv1beta1.BeginSignInRequest{})
		noError(t, err)
		proof := s.Proof(name, s.Home.Nonce(res.GetChallenge()))
		if name == "admin" {
			proof.Email = peopletest.FirstEmail
		}
		return &cloudv1beta1.ExchangeRequest{Challenge: res.GetChallenge(), IdToken: s.Google.Token(proof), ComputerId: peopletest.Computer}
	}
	first := begin("admin")
	in, err := open.Exchange(t.Context(), first)
	noError(t, err)
	if p := in.GetPerson(); p.GetId() == "" || p.GetEmail() != peopletest.FirstEmail || !p.GetPlatformAdmin() || p.GetState() != cloudv1beta1.PersonState_PERSON_STATE_ACTIVE {
		t.Errorf("the first admin is %v", p)
	}
	now := s.Clock.Now().UnixMilli()
	if k := in.GetTokens(); k.GetServerTimeMs() != now || k.GetAccessEndsAtMs() <= now || k.GetSessionEndsAtMs() <= k.GetAccessEndsAtMs() || k.GetSessionEndsAtMs() > now+(24*time.Hour).Milliseconds() {
		t.Error("the times of the tokens are wrong")
	}
	_, err = open.Exchange(t.Context(), first)
	wantCode(t, "a challenge that was used", err, cloud.ProofRefused)
	wrong := begin("bob")
	wrong.Challenge = begin("bob").GetChallenge()
	_, err = open.Exchange(t.Context(), wrong)
	wantCode(t, "a token for another challenge", err, cloud.ProofRefused)
	nameless := begin("bob")
	nameless.ComputerId = "x"
	_, err = open.Exchange(t.Context(), nameless)
	if wantCode(t, "a computer without a name", err, cloud.Invalid); field(err) != "computer_id" {
		t.Errorf("it names %q", field(err))
	}
	s.Google.Down(true)
	_, err = open.Exchange(t.Context(), begin("bob"))
	wantCode(t, "Google is away", err, cloud.Unavailable)
	s.Google.Down(false)

	next, err := open.Renew(t.Context(), &cloudv1beta1.RenewRequest{RenewalToken: in.GetTokens().GetRenewalToken()})
	noError(t, err)
	s.tokens["admin"] = people.Tokens{Access: next.GetTokens().GetAccessToken()}
	me, err := s.sessions("admin").WhoAmI(t.Context(), &cloudv1beta1.WhoAmIRequest{})
	if err != nil || me.GetPerson().GetId() != in.GetPerson().GetId() || me.GetSessionEndsAtMs() != in.GetTokens().GetSessionEndsAtMs() || me.GetServerTimeMs() != now {
		t.Errorf("%v %v", me, err)
	}
	_, err = open.SignOut(t.Context(), &cloudv1beta1.SignOutRequest{RenewalToken: next.GetTokens().GetRenewalToken()})
	noError(t, err)
	_, err = s.sessions("admin").WhoAmI(t.Context(), &cloudv1beta1.WhoAmIRequest{})
	wantCode(t, "after the sign-out", err, cloud.NotSignedIn)
	_, err = open.Renew(t.Context(), &cloudv1beta1.RenewRequest{RenewalToken: next.GetTokens().GetRenewalToken()})
	wantCode(t, "a renewal after the sign-out", err, cloud.NotSignedIn)
	if len(s.troubles) != 1 { // Google was away.
		t.Errorf("the operator hears %v", s.troubles)
	}
}

// Another day costs a new token of the provider for the same person and client. A refusal of
// that token leaves the session as it was, and an end of the session wins over any token.
func TestAnotherDayOverHTTP(t *testing.T) {
	s := full(t)
	open := s.sessions("nobody")
	extend := func(renewal, token string) (*cloudv1beta1.Tokens, error) {
		res, err := open.Extend(t.Context(), &cloudv1beta1.ExtendRequest{RenewalToken: renewal, IdToken: token})
		return res.GetTokens(), err
	}
	fresh := func(name string) string { return s.Google.Token(s.Proof(name, "")) }
	have := s.tokens["member"].Renewal
	s.Clock.Add(13 * time.Hour)
	for what, with := range map[string]func(*people.Proof){
		"another person":  func(p *people.Proof) { p.Subject = "target" },
		"another client":  func(p *people.Proof) { p.Client = "client-2" },
		"an old token":    func(p *people.Proof) { p.Issued = p.Issued.Add(-5*time.Minute - time.Second) },
		"the first token": func(p *people.Proof) { p.Issued = p.Issued.Add(-13 * time.Hour) },
		"another nonce":   func(p *people.Proof) { p.Nonce = "other" },
	} {
		proof := s.Proof("member", "")
		with(&proof)
		tokens, err := extend(have, s.Google.Token(proof))
		if wantCode(t, what, err, cloud.ProofRefused); tokens != nil {
			t.Errorf("%s: tokens came with a refusal", what)
		}
	}
	_, err := extend(have, "no token of Google")
	wantCode(t, "no token", err, cloud.ProofRefused)
	s.Google.Down(true)
	_, err = extend(have, fresh("member"))
	wantCode(t, "Google is away", err, cloud.Unavailable)
	s.Google.Down(false)

	proof := s.Proof("member", "")
	got, err := extend(have, s.Google.Token(proof)) // None of the refusals has used it up.
	noError(t, err)
	if now := s.Clock.Now().UnixMilli(); got.GetSessionEndsAtMs() != proof.Issued.Add(24*time.Hour).UnixMilli() || got.GetServerTimeMs() != now || got.GetAccessEndsAtMs() <= now || got.GetRenewalToken() == have {
		t.Error("the times or the tokens of the new day are wrong")
	}
	s.Clock.Add(12 * time.Hour) // The first day is over.
	next, err := open.Renew(t.Context(), &cloudv1beta1.RenewRequest{RenewalToken: got.GetRenewalToken()})
	noError(t, err)
	s.tokens["member"] = people.Tokens{Access: next.GetTokens().GetAccessToken()}
	me, err := s.sessions("member").WhoAmI(t.Context(), &cloudv1beta1.WhoAmIRequest{})
	if err != nil || me.GetPerson().GetId() != s.ids["member"] || me.GetSessionEndsAtMs() != got.GetSessionEndsAtMs() {
		t.Errorf("on the second day: %v %v", me, err)
	}
	_, err = extend(s.tokens["target"].Renewal, fresh("target"))
	wantCode(t, "after a day without a new token", err, cloud.NotSignedIn)

	// A token that was used ends the session, also with a good proof.
	_, err = extend(got.GetRenewalToken(), fresh("member"))
	wantCode(t, "a used token", err, cloud.NotSignedIn)
	_, err = extend(next.GetTokens().GetRenewalToken(), fresh("member"))
	wantCode(t, "the last token after that", err, cloud.NotSignedIn)
	s.enter("lead")
	s.enter("outsider")
	noError(t, s.EndAccess(t.Context(), s.ids["lead"]))
	noError(t, s.Remove(t.Context(), s.ids["outsider"]))
	s.Clock.Add(time.Minute)
	for _, name := range []string{"lead", "outsider"} {
		_, err = extend(s.tokens[name].Renewal, fresh(name))
		wantCode(t, name+" after an end", err, cloud.NotSignedIn)
	}
}

// Without an answer to who they are, nobody keeps a session that they do not know of.
func TestASignInWithoutAnAnswerEnds(t *testing.T) {
	s := newSite(t)
	s.serve(s.Service, trouble{Store: s.store.Directory(), err: errors.New("no")})
	challenge := s.Challenge()
	token := s.Google.Token(s.Proof("bob", s.Home.Nonce(challenge)))
	_, err := s.sessions("nobody").Exchange(t.Context(), &cloudv1beta1.ExchangeRequest{Challenge: challenge, IdToken: token, ComputerId: peopletest.Computer})
	wantCode(t, "a sign-in without an audit", err, cloud.NotSignedIn)
	if len(s.troubles) != 1 {
		t.Errorf("the operator hears %v", s.troubles)
	}
	if s.given.Renewal == "" {
		t.Fatal("there was no session")
	}
	if _, err := s.Renew(t.Context(), s.given.Renewal); !errors.Is(err, people.ErrNotSignedIn) {
		t.Errorf("the session goes on: %v", err)
	}
}

func TestWhatIsNoCall(t *testing.T) {
	s := full(t)
	path := binding.Path(cloudv1beta1.SessionServiceName, "BeginSignIn")
	for what, c := range map[string]struct {
		body   string
		status int
	}{
		"too large": {`{"x":"` + strings.Repeat("a", 1<<20) + `"}`, http.StatusTooManyRequests},
		"no JSON":   {`{`, http.StatusBadRequest},
	} {
		res, err := http.Post(s.server.URL+path, "application/json", strings.NewReader(c.body))
		noError(t, err)
		noError(t, res.Body.Close())
		if res.StatusCode != c.status {
			t.Errorf("%s: %d", what, res.StatusCode)
		}
	}
	res, err := http.Get(s.server.URL + path)
	noError(t, err)
	noError(t, res.Body.Close())
	if res.StatusCode != http.StatusMethodNotAllowed && res.StatusCode != http.StatusNotFound {
		t.Errorf("GET: %d", res.StatusCode)
	}
	if e := new(corev1.Error); !binding.FromError(cloud.Failure(cloud.Denied, "", nil)).Detail(e) || e.GetCode() != string(cloud.Denied) {
		t.Error("a failure has no code of the contract")
	}
}
