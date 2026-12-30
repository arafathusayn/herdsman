package web_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"html"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/directory"
	"github.com/arafathusayn/herdsman/internal/cloud/guard"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
	"github.com/arafathusayn/herdsman/internal/cloud/people/peopletest"
	"github.com/arafathusayn/herdsman/internal/cloud/projects"
	"github.com/arafathusayn/herdsman/internal/cloud/sqlite"
	"github.com/arafathusayn/herdsman/internal/cloud/surface/web"
	"github.com/arafathusayn/herdsman/internal/cloud/usage"
)

const session, attempt = "__Host-herdsman-session", "__Host-herdsman-sign-in"

type lateClock struct{ *peopletest.World }

func (c *lateClock) Now() time.Time {
	if c.World == nil {
		return time.Date(2030, 1, 2, 3, 0, 0, 0, time.UTC)
	}
	return c.Clock.Now()
}

func ok(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// site is a Cloud with the real store, rights, guard and pages. Only Google and the clock
// are not real.
type site struct {
	*peopletest.World
	t        *testing.T
	guard    *guard.Guard
	log      *bytes.Buffer
	reasons  []people.Reason
	troubles []error
	broken   error                       // What WhoAmI gives.
	during   func()                      // Runs within WhoAmI.
	made     func(people.BrowserSession) // Runs before anybody hears of a session.
	known    func(people.Subject)        // Runs when the pages know whose it is.
	stays    string                      // The session whose end the store refuses.

	folder   string
	store    *sqlite.Store
	work     *usage.Projects
	dir      *directory.Directory
	projects *projects.Projects
	browsers map[string]*browser // by the name of the person
	ids      map[string]string   // of people, projects and repositories, by name
}

type answers struct {
	*directory.Directory
	s *site
}

func (a answers) WhoAmI(ctx context.Context, who people.Subject) (directory.Me, error) {
	me, err := a.Directory.WhoAmI(ctx, who)
	if a.s.during != nil {
		a.s.during()
	}
	return me, errors.Join(err, a.s.broken)
}

type signIns struct {
	*people.Service
	s *site
}

func (i signIns) FinishBrowser(ctx context.Context, secret string, back people.Back) (people.BrowserSession, error) {
	out, err := i.Service.FinishBrowser(ctx, secret, back)
	if err == nil && i.s.made != nil {
		i.s.made(out)
	}
	return out, err
}

func (i signIns) AuthenticateBrowser(ctx context.Context, secret string) (people.Subject, error) {
	who, err := i.Service.AuthenticateBrowser(ctx, secret)
	if err == nil && i.s.known != nil {
		i.s.known(who)
	}
	return who, err
}

func (i signIns) SignOut(ctx context.Context, secret string) error {
	if i.s.stays != "" && secret == i.s.stays {
		return people.ErrUnavailable
	}
	return i.Service.SignOut(ctx, secret)
}

// browser keeps cookies as a browser does.
type browser struct {
	s       *site
	cookies map[string]string
}

func (s *site) browser() *browser { return &browser{s, map[string]string{}} }

func (b *browser) send(method, target string, header http.Header) *http.Response {
	b.s.t.Helper()
	return b.sendForm(method, target, header, nil)
}

func (b *browser) sendForm(method, target string, header http.Header, form url.Values) *http.Response {
	b.s.t.Helper()
	r := httptest.NewRequest(method, target, strings.NewReader(form.Encode()))
	if form != nil {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	maps.Copy(r.Header, header)
	for _, name := range slices.Sorted(maps.Keys(b.cookies)) {
		r.AddCookie(&http.Cookie{Name: name, Value: b.cookies[name]})
	}
	w := httptest.NewRecorder()
	func() {
		defer func() {
			if p := recover(); p != nil && p != http.ErrAbortHandler {
				panic(p)
			}
		}()
		b.s.guard.ServeHTTP(w, r)
	}()
	res := w.Result()
	for _, c := range res.Cookies() {
		if !strings.HasPrefix(c.Name, "__Host-") || !c.Secure || !c.HttpOnly || c.Path != "/" || c.Domain != "" || c.SameSite != http.SameSiteLaxMode || c.MaxAge == 0 {
			b.s.t.Errorf("a cookie that is not safe: %s", c.Name)
		}
		if b.cookies[c.Name] = c.Value; c.MaxAge < 0 {
			delete(b.cookies, c.Name)
		}
	}
	if res.Header.Get("Cache-Control") != "no-store" || !strings.Contains(res.Header.Get("Content-Security-Policy"), "frame-ancestors 'none'") {
		b.s.t.Errorf("%s %s: %v", method, target, res.Header)
	}
	return res
}

func (b *browser) get(target string) *http.Response {
	b.s.t.Helper()
	return b.send("GET", target, nil)
}

func (b *browser) post(target string) *http.Response {
	b.s.t.Helper()
	return b.send("POST", target, http.Header{"Origin": {b.s.Home.String()}})
}

// mark ties a form to the sign-in that this browser has now, as a page would.
func (b *browser) mark() string {
	who, err := b.s.AuthenticateBrowser(b.s.t.Context(), b.cookies[session])
	if err != nil {
		return "nobody"
	}
	sum := sha256.Sum256([]byte("a form of the sign-in " + who.Computer()))
	return hex.EncodeToString(sum[:16])
}

// submit sends a form of a page of this Cloud.
func (b *browser) submit(target string, form url.Values) *http.Response {
	b.s.t.Helper()
	if order := form["operation"]; len(order) == 1 && !strings.Contains(order[0], ".") {
		form = maps.Clone(form)
		form.Set("operation", b.mark()+"."+order[0])
	}
	return b.sendForm("POST", target, http.Header{"Origin": {b.s.Home.String()}}, form)
}

func text(res *http.Response) string {
	var b bytes.Buffer
	_, _ = b.ReadFrom(res.Body)
	return b.String()
}

// begin goes as far as the provider, and gives the address to come back to.
func (b *browser) begin(subject string) (back string, v *peopletest.Visit) {
	b.s.t.Helper()
	res := b.post("/sign-in")
	page := text(res)
	m := regexp.MustCompile(`content="0;url=([^"]*)"`).FindStringSubmatch(page)
	if res.StatusCode != 200 || m == nil || !strings.HasPrefix(html.UnescapeString(m[1]), peopletest.Issuer) || b.cookies[attempt] == "" {
		b.s.t.Fatalf("%d %s", res.StatusCode, page)
	}
	v = b.s.LastVisit(people.Begun{Secret: b.cookies[attempt], Address: html.UnescapeString(m[1])}, subject)
	return callback(v.Back), v
}

func callback(b people.Back) string {
	return web.Callback + "?" + url.Values{"state": {b.State}, "iss": {b.Issuer}, "code": {b.Code}}.Encode()
}

func (b *browser) signIn(subject string) {
	b.s.t.Helper()
	back, v := b.begin(subject)
	v.Proof.Email = emailOf(subject)
	if res := b.get(back); res.StatusCode != 303 || res.Header.Get("Location") != "/" || b.cookies[session] == "" || b.cookies[attempt] != "" {
		b.s.t.Fatalf("%d %v %s", res.StatusCode, res.Header, text(res))
	}
}

func TestSignInAndOut(t *testing.T) {
	s := newSite(t)
	b := s.browser()
	if res := b.get("/"); res.StatusCode != 401 || !strings.Contains(text(res), `action="/sign-in"`) {
		t.Error("before the sign-in", res.StatusCode)
	}
	b.signIn("ann")
	page := text(b.get("/"))
	if !strings.Contains(page, "<strong>ann@example.org</strong>, until 2030-01-02 11:04 UTC.") {
		t.Error(page)
	}
	kept := b.cookies[session]
	if res := b.post("/sign-out"); res.StatusCode != 303 || res.Header.Get("Location") != "/signed-out" || len(b.cookies) != 0 {
		t.Error(res.StatusCode, res.Header)
	}
	if res := b.get("/signed-out"); res.StatusCode != 200 || !strings.Contains(text(res), "signed out") {
		t.Error(res.StatusCode)
	}
	b.cookies[session] = kept // A copy of the cookie is worth nothing now.
	if res := b.get("/"); res.StatusCode != 401 || strings.Contains(text(res), "ann") {
		t.Error("after the sign-out", res.StatusCode)
	}
	if res := b.post("/sign-out"); res.StatusCode != 303 {
		t.Error("a second sign-out", res.StatusCode)
	}
	for _, secret := range []string{kept, "ann", "code-0"} {
		if strings.Contains(s.log.String(), secret) {
			t.Errorf("the log has %q", secret)
		}
	}
}

func TestASessionInTheBrowserEndsInTime(t *testing.T) {
	s := newSite(t)
	b := s.browser()
	b.signIn("ann")
	s.Clock.Add(8*time.Hour - time.Second)
	if res := b.get("/"); res.StatusCode != 200 {
		t.Error("just before the end", res.StatusCode)
	}
	s.Clock.Add(time.Second)
	if res := b.get("/"); res.StatusCode != 401 {
		t.Error("after eight hours", res.StatusCode)
	}
}

func TestWhatDoesNotSignIn(t *testing.T) {
	for name, x := range map[string]struct {
		do   func(b *browser, back string, v *peopletest.Visit) *http.Response
		text string
	}{
		"in another browser": {func(b *browser, back string, _ *peopletest.Visit) *http.Response { return b.s.browser().get(back) }, "did not bring back the cookie"},
		"in a browser with an attempt of its own": {func(b *browser, back string, _ *peopletest.Visit) *http.Response {
			other := b.s.browser()
			other.begin("eve")
			return other.get(back)
		}, "did not work"},
		"in the older of two tabs": {func(b *browser, back string, _ *peopletest.Visit) *http.Response { b.begin("ann"); return b.get(back) }, "did not work"},
		"too late": {func(b *browser, back string, _ *peopletest.Visit) *http.Response {
			b.s.Clock.Add(5 * time.Minute)
			return b.get(back)
		}, "did not work"},
		"without a state": {func(b *browser, _ string, v *peopletest.Visit) *http.Response {
			return b.get(web.Callback + "?iss=" + v.Back.Issuer + "&code=" + v.Back.Code)
		}, "did not work"},
		"without an issuer": {func(b *browser, _ string, v *peopletest.Visit) *http.Response {
			return b.get(web.Callback + "?state=" + v.Back.State + "&code=" + v.Back.Code)
		}, "did not work"},
		"with two states": {func(b *browser, back string, v *peopletest.Visit) *http.Response {
			return b.get(back + "&state=" + v.Back.State)
		}, "did not work"},
		"with two codes": {func(b *browser, back string, _ *peopletest.Visit) *http.Response { return b.get(back + "&code=x") }, "did not work"},
		"with an error beside it": {func(b *browser, back string, _ *peopletest.Visit) *http.Response {
			return b.get(back + "&error=access_denied")
		}, "did not work"},
		"with a token in place of the code": {func(b *browser, _ string, v *peopletest.Visit) *http.Response {
			token := b.s.Site.Token(v.Proof)
			return b.get(web.Callback + "?state=" + v.Back.State + "&iss=" + v.Back.Issuer + "&id_token=" + token)
		}, "did not work"},
		"with a query that nobody can read": {func(b *browser, back string, _ *peopletest.Visit) *http.Response { return b.get(back + "&a=%zz") }, "did not work"},
		"without anything":                  {func(b *browser, _ string, _ *peopletest.Visit) *http.Response { return b.get(web.Callback) }, "did not work"},
		"with a POST": {func(b *browser, back string, _ *peopletest.Visit) *http.Response {
			r := httptest.NewRequest("POST", back, nil)
			w := httptest.NewRecorder()
			b.s.guard.ServeHTTP(w, r)
			return w.Result()
		}, "not found"},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSite(t)
			b := s.browser()
			back, v := b.begin("ann")
			res := x.do(b, back, v)
			if page := text(res); res.StatusCode < 400 || !strings.Contains(page, x.text) || strings.Contains(page, "ann@") {
				t.Errorf("%d %s", res.StatusCode, page)
			}
			for _, c := range res.Cookies() {
				if c.Name == session {
					t.Error("there is a session")
				}
			}
		})
	}
}

// Whoever is refused learns from no word, status or cookie why.
func TestEveryRefusalLooksTheSame(t *testing.T) {
	s := newSite(t)
	gone := s.browser()
	gone.signIn("gone")
	who, err := s.AuthenticateBrowser(t.Context(), gone.cookies[session])
	ok(t, err)
	ok(t, s.Remove(t.Context(), who.Person()))
	ended := s.browser()
	ended.signIn("ended")
	who, err = s.AuthenticateBrowser(t.Context(), ended.cookies[session])
	ok(t, err)

	answer := func(res *http.Response) string {
		res.Header.Del("Content-Length")
		var all strings.Builder
		_ = res.Header.Write(&all)
		return res.Status + "\n" + all.String() + text(res)
	}
	b := s.browser()
	back, _ := b.begin("gone")
	removed := answer(b.get(back))
	if last := s.reasons[len(s.reasons)-1]; last != people.PersonRemoved || !strings.HasPrefix(removed, "403") {
		t.Fatal(last, removed)
	}
	others := map[string]func(b *browser) string{
		"unknown to Google": func(b *browser) string { _, v := b.begin("x"); v.Back.Code = "none"; return callback(v.Back) },
		"an ended access": func(b *browser) string {
			back, _ := b.begin("ended")
			s.Clock.Add(time.Second)
			ok(t, s.EndAccess(t.Context(), who.Person()))
			return back
		},
		"a wrong state": func(b *browser) string { _, v := b.begin("x"); v.Back.State = "x"; return callback(v.Back) },
	}
	for name, make := range others {
		b := s.browser()
		target := make(b)
		if got := answer(b.get(target)); got != removed {
			t.Errorf("%s:\n%s\nwant\n%s", name, got, removed)
		}
	}
	if len(s.reasons) != 4 || len(s.troubles) != 0 {
		t.Error(s.reasons, s.troubles)
	}
}

// refusedPage is what everybody gets who is refused, but for the one of
// TestAnAccountFromElsewhereHearsWhichOneToUse. It has to stay as it is, to the byte.
const refusedPage = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="robots" content="noindex">
<link rel="stylesheet" href="/style.css">
<title>Not signed in - Herdsman Cloud</title>
</head>
<body>
<main class="narrow">
<h1>That did not work</h1>
<p>A sign-in has to be finished within five minutes, in the browser and the window that began it, and with an account that may come in here.</p>
<p>Try again. If it goes wrong again, ask an admin of your organisation.</p>
<form method="post" action="/sign-in"><button>Sign in with Google</button></form>
</main>
</body>
</html>
`

// An account of no organisation or of another one is refused before this Cloud looks whether
// it knows the person. So its page can say which account to use, and says nothing else.
func TestAnAccountFromElsewhereHearsWhichOneToUse(t *testing.T) {
	const sentence = "<p>Use a Google Workspace account from the organisation that runs this Cloud.</p>\n"
	s := newSite(t)
	page := func(why people.Reason) (*http.Response, string) {
		t.Helper()
		b := s.browser()
		back, v := b.begin("x")
		v.Refusal = people.Refusal{Reason: why}
		res := b.get(back)
		return res, text(res)
	}
	generic, body := page(people.PersonRemoved)
	if generic.StatusCode != http.StatusForbidden || body != refusedPage {
		t.Fatalf("%s\n%s", generic.Status, body)
	}
	for _, why := range []people.Reason{people.NoToken, people.WrongKind, people.Expired, people.PastMark, people.Reused, people.AccessEnded, people.EndUndated, people.OlderEpoch,
		people.LaterClock, people.BadProof, people.OldProof, people.OtherPerson, people.BadChallenge, people.BadState, people.BadNonce, people.Closed, people.OtherTool, people.NotPresent, "one of tomorrow"} {
		if res, got := page(why); res.StatusCode != http.StatusForbidden || got != refusedPage {
			t.Errorf("%s: %s\n%s", why, res.Status, got)
		}
	}
	res, got := page(people.OtherDomain)
	if res.StatusCode != http.StatusForbidden || strings.Count(got, sentence) != 1 || strings.Contains(got, "example.org") || strings.Contains(got, "@") {
		t.Errorf("%s\n%s", res.Status, got)
	}
	// Apart from the sentence, the two pages and their headers are the same.
	start, end := strings.Index(refusedPage, "<p>"), strings.LastIndex(refusedPage, "</p>\n")+len("</p>\n")
	if got != refusedPage[:start]+sentence+refusedPage[end:] {
		t.Errorf("%s", got)
	}
	for _, r := range []*http.Response{generic, res} {
		r.Header.Del("Content-Length")
		r.Header.Del("Date")
	}
	if !maps.EqualFunc(generic.Header, res.Header, slices.Equal) {
		t.Errorf("headers %v, want %v", res.Header, generic.Header)
	}
	if last := s.reasons[len(s.reasons)-1]; last != people.OtherDomain {
		t.Errorf("the log has %q", last)
	}
}

func TestANewSignInEndsTheOneBefore(t *testing.T) {
	s := newSite(t)
	b := s.browser()
	b.signIn("ann")
	old := b.cookies[session]
	b.signIn("bob")
	if b.cookies[session] == old || !strings.Contains(text(b.get("/")), "bob@example.org") {
		t.Error("bob is not signed in")
	}
	if _, err := s.AuthenticateBrowser(t.Context(), old); people.ReasonOf(err) != people.NoToken {
		t.Error("the session of ann goes on", err)
	}
}

// Whoever changes the account hears that it worked only when the session before is over. If
// that cannot be ended, the browser keeps it and gets no other.
func TestWhenTheSessionBeforeCannotEndThereIsNoNewOne(t *testing.T) {
	s := newSite(t)
	b := s.browser()
	b.signIn("ann")
	old, made := b.cookies[session], ""
	back, _ := b.begin("bob")
	s.stays, s.made = old, func(got people.BrowserSession) { made = got.Secret }
	res := b.get(back)
	if res.StatusCode != 503 || len(res.Cookies()) != 0 || res.Header.Get("Location") != "" || len(s.troubles) != 1 {
		t.Errorf("%d %v %v", res.StatusCode, res.Header, s.troubles)
	}
	if _, err := s.AuthenticateBrowser(t.Context(), made); people.ReasonOf(err) != people.NoToken || made == "" {
		t.Error("the session of bob goes on", err)
	}
	if !strings.Contains(text(b.get("/")), "ann@example.org") {
		t.Error("ann is not signed in any more, and nobody said so")
	}
}

func TestANewSignInEndsEverySessionThatTheBrowserBrings(t *testing.T) {
	s := newSite(t)
	one, two, b := s.browser(), s.browser(), s.browser()
	one.signIn("ann")
	two.signIn("ann")
	back, _ := b.begin("bob")
	secrets := []string{one.cookies[session], two.cookies[session]}
	if res := b.send("GET", back, http.Header{"Cookie": {session + "=" + secrets[0] + "; " + session + "=" + secrets[1]}}); res.StatusCode != 303 {
		t.Fatal(res.StatusCode)
	}
	for i, secret := range secrets {
		if _, err := s.AuthenticateBrowser(t.Context(), secret); people.ReasonOf(err) != people.NoToken {
			t.Errorf("session %d goes on: %v", i, err)
		}
	}
}

// deaf is a connection that breaks while the answer goes out.
type deaf struct {
	*httptest.ResponseRecorder
	write, flush error
}

func (d deaf) Write(b []byte) (int, error) { return len(b), d.write }
func (d deaf) FlushError() error           { return d.flush }

func TestASessionEndsWhenItsAnswerCannotGoOut(t *testing.T) {
	broken := errors.New("broken")
	for name, w := range map[string]deaf{"the write": {write: broken}, "the flush": {flush: broken}} {
		s := newSite(t)
		b := s.browser()
		back, _ := b.begin("ann")
		var secret string
		s.made = func(got people.BrowserSession) { secret = got.Secret }
		w.ResponseRecorder = httptest.NewRecorder()
		r := httptest.NewRequest("GET", back, nil)
		r.AddCookie(&http.Cookie{Name: attempt, Value: b.cookies[attempt]})
		func() {
			defer func() { _ = recover() }()
			s.guard.ServeHTTP(w, r)
		}()
		if _, err := s.AuthenticateBrowser(t.Context(), secret); w.Code != 303 || secret == "" || people.ReasonOf(err) != people.NoToken {
			t.Errorf("%s: %d, and the session: %v", name, w.Code, err)
		}
	}
}

// Another site can send a browser here, with the cookies of the person.
func TestAnotherSiteChangesNothing(t *testing.T) {
	s := newSite(t)
	b := s.browser()
	b.signIn("ann")
	for _, origin := range []http.Header{nil, {"Origin": {"null"}}, {"Origin": {"https://evil.example"}}, {"Origin": {s.Home.String() + ".evil.example"}}} {
		for _, path := range []string{"/sign-in", "/sign-out"} {
			if res := b.send("POST", path, origin); res.StatusCode != 403 || len(res.Cookies()) != 0 {
				t.Errorf("%s from %v: %d %v", path, origin, res.StatusCode, res.Cookies())
			}
		}
	}
	for _, path := range []string{"/sign-in", "/sign-in?next=https://evil.example"} {
		if res := b.get(path); res.StatusCode != 200 || len(res.Cookies()) != 0 {
			t.Errorf("%s: %d %v", path, res.StatusCode, res.Cookies())
		}
	}
	if _, there := s.guard.Rules()["GET /sign-out"]; there {
		t.Error("a GET signs out")
	}
	if res := b.get("/"); res.StatusCode != 200 {
		t.Error("the session is over", res.StatusCode)
	}
}

func TestAfterTheSignInThereIsOnePlaceToGo(t *testing.T) {
	s := newSite(t)
	for _, next := range []string{"//evil.example", `/\evil.example`, "https://evil.example", "%2F%2Fevil.example", "/%0d%0aLocation:evil", "javascript:alert(1)"} {
		for _, name := range []string{"next", "redirect_uri", "return_to", "continue"} {
			b := s.browser()
			back, _ := b.begin("ann")
			if res := b.get(back + "&" + name + "=" + url.QueryEscape(next)); res.StatusCode != 303 || res.Header.Get("Location") != "/" {
				t.Errorf("%s=%s: %d to %q", name, next, res.StatusCode, res.Header.Get("Location"))
			}
		}
	}
}

// The session ends when its browser does not hear of it.
func TestASessionThatNobodyHearsOf(t *testing.T) {
	s := newSite(t)
	b := s.browser()
	var person string
	back, _ := b.begin("ann")
	s.made = func(people.BrowserSession) {
		ok(t, s.Fixture.Store.Read(t.Context(), func(_ context.Context, v people.View) error {
			p, _, err := v.PersonBy(people.Identity{Issuer: peopletest.Issuer, Subject: "ann"})
			person = p.ID
			return err
		}))
		ok(t, s.EndAccess(t.Context(), person))
	}
	if res := b.get(back); res.StatusCode < 400 || b.cookies[session] != "" {
		t.Error("the end of the access came first", res.StatusCode, b.cookies)
	}
	if person == "" {
		t.Error("this shows nothing")
	}

	s.made = nil
	s.Clock.Add(time.Second)
	back, _ = b.begin("ann")
	s.known = func(who people.Subject) { ok(t, s.EndAccess(t.Context(), who.Person())) }
	if res := b.get(back); res.StatusCode < 400 || b.cookies[session] != "" {
		t.Error("the access ended just before the answer", res.StatusCode, b.cookies)
	}

	s.known = nil
	s.Clock.Add(time.Second)
	back, _ = b.begin("ann")
	ctx, leave := context.WithCancel(t.Context())
	var secret string
	s.made = func(got people.BrowserSession) { secret = got.Secret; leave() }
	r := httptest.NewRequestWithContext(ctx, "GET", back, nil)
	r.AddCookie(&http.Cookie{Name: attempt, Value: b.cookies[attempt]})
	w := httptest.NewRecorder()
	func() {
		defer func() { _ = recover() }()
		s.guard.ServeHTTP(w, r)
	}()
	if _, err := s.AuthenticateBrowser(t.Context(), secret); people.ReasonOf(err) != people.NoToken || secret == "" {
		t.Error("a session of somebody who left goes on", err)
	}
}

func TestAPageDropsWhatItFoundWhenTheSessionEnds(t *testing.T) {
	s := newSite(t)
	b := s.browser()
	b.signIn("ann")
	secret := b.cookies[session]
	s.during = func() { ok(t, s.SignOut(t.Context(), secret)) }
	if res := b.get("/"); res.StatusCode != 401 || strings.Contains(text(res), "ann@") {
		t.Error(res.StatusCode)
	}
}

func TestATroubleIsNoRefusal(t *testing.T) {
	s := newSite(t)
	b := s.browser()
	b.signIn("ann")
	s.broken = errors.New("secret text")
	res := b.get("/")
	if page := text(res); res.StatusCode != 503 || strings.Contains(page, "secret") || len(s.troubles) != 1 {
		t.Error(res.StatusCode, page, s.troubles)
	}
	s.Site.Down(true)
	back, _ := b.begin("ann")
	if res := b.get(back); res.StatusCode != 503 || len(s.troubles) != 2 {
		t.Error(res.StatusCode, s.troubles)
	}
}

// The provider can say that it cannot now, and that is no refusal of the person. It counts
// only for the attempt of this browser.
func TestATroubleOfTheProviderIsNoRefusal(t *testing.T) {
	s := newSite(t)
	for _, x := range []struct {
		word, state string
		status      int
	}{
		{"temporarily_unavailable", "", 503}, {"server_error", "", 503},
		{"access_denied", "", 403}, {"interaction_required", "", 403}, {"", "", 403},
		{"server_error", "x", 403}, {"server_error&error=server_error", "", 403},
	} {
		b := s.browser()
		_, v := b.begin("ann")
		s.troubles = nil
		state := v.Back.State
		if x.state != "" {
			state = x.state
		}
		res := b.get(web.Callback + "?state=" + state + "&error=" + x.word)
		want, troubles := "did not work", 0
		if x.status == 503 {
			want, troubles = "Try again in a minute", 1
		}
		if page := text(res); res.StatusCode != x.status || !strings.Contains(page, want) || len(res.Cookies()) != 0 || len(s.troubles) != troubles {
			t.Errorf("%+v: %d %v %s", x, res.StatusCode, s.troubles, page)
		}
	}
	if s.Site.Asked() != 0 {
		t.Error("something went to the provider")
	}
}

// The page after a sign-out can be loaded again after somebody has signed in.
func TestThePageAfterASignOutIsOnlyForWhoIsOut(t *testing.T) {
	s := newSite(t)
	b := s.browser()
	b.signIn("ann")
	if res := b.get("/signed-out"); res.StatusCode != 303 || res.Header.Get("Location") != "/" || len(res.Cookies()) != 0 {
		t.Errorf("signed in: %d %v", res.StatusCode, res.Header)
	}
	ok(t, s.SignOut(t.Context(), b.cookies[session])) // The browser still has the cookie.
	if res := b.get("/signed-out"); res.StatusCode != 200 || !strings.Contains(text(res), "You are signed out") {
		t.Errorf("signed out: %d", res.StatusCode)
	}
}

func TestThePagesHaveNoScriptAndEscapeWhatTheyShow(t *testing.T) {
	s := newSite(t)
	b := s.browser()
	back, v := b.begin("ann")
	v.Proof.Email = `<script>alert(1)</script>@example.org`
	if res := b.get(back); res.StatusCode != 303 {
		t.Fatal(res.StatusCode)
	}
	all := []string{text(b.get("/")), text(b.get("/people"))}
	if !strings.Contains(all[0], "&lt;script&gt;") {
		t.Error(all[0])
	}
	if !strings.Contains(all[1], "&lt;script&gt;") {
		t.Error(all[1])
	}
	for _, path := range []string{"/sign-in", web.Callback} {
		all = append(all, text(b.get(path)))
	}
	all = append(all, text(s.browser().get("/signed-out")))
	for _, page := range append(all, text(b.post("/sign-in"))) {
		isPlainPage(t, page)
	}
	if res := b.get("/style.css"); res.StatusCode != 200 || !strings.HasPrefix(res.Header.Get("Content-Type"), "text/css") {
		t.Error(res.StatusCode, res.Header)
	}
}

// isPlainPage holds a page to what all of them have to keep.
func isPlainPage(t *testing.T, page string) {
	t.Helper()
	low := strings.ToLower(page)
	tags := regexp.MustCompile(`"[^"]*"`).ReplaceAllString(low, `""`) // Text in quotes ends no tag.
	if strings.Contains(low, "<script") || strings.Contains(low, "javascript:") || strings.Contains(low, " style=") || strings.Contains(low, "<style") || regexp.MustCompile(`<[^>]*\son\w+=`).MatchString(tags) ||
		!strings.Contains(low, `name="viewport"`) || !strings.Contains(low, "<title>") || !strings.Contains(low, `lang="en"`) || !strings.HasSuffix(strings.TrimSpace(low), "</html>") || strings.Count(low, "<h1>") != 1 {
		t.Error(page)
	}
}
