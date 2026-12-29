package oauth_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/people"
	"github.com/arafathusayn/herdsman/sdk/cloud"
)

func TestAToolIsLetInOnTheWayThroughASignIn(t *testing.T) {
	s := newSite(t)
	x := s.tool(s.register("Helper", back))
	b := s.browser()
	res := b.get(x.address())
	page := text(res)
	if res.StatusCode != 200 || !strings.Contains(page, "<strong>Helper</strong> wants to read") || b.cookies[waiting] == "" {
		t.Fatal(res.StatusCode, page)
	}
	if to := b.google(form(page, ""), "ann"); to != "/oauth/consent" {
		t.Fatal("after the sign-in the browser is at", to)
	}
	res = b.get("/oauth/consent")
	page = text(res)
	for _, want := range []string{"Let Helper read for you?", "<strong>ann@example.org</strong>", "<strong>tool.example</strong>", "now 1 person", "now 0 projects"} {
		if !strings.Contains(page, want) {
			t.Errorf("the question does not say %q: %s", want, page)
		}
	}
	if got := res.Header.Get("Content-Security-Policy"); !strings.Contains(got, "form-action 'self' https://tool.example;") {
		t.Error(got)
	}
	x.take(x.redeem(x.answer(b.post("/oauth/consent", form(page, "yes"))).Get("code")))
	if x.tokens.Lasts != 300 {
		t.Error("the token lasts", x.tokens.Lasts)
	}
	x.reads("after the yes", true)
	old := *x
	x.take(x.renewal())
	x.reads("after a renewal", true)
	if b.cookies[waiting] != "" {
		t.Error("the answered question still waits")
	}
	// Nothing of it is in the log.
	for _, secret := range []string{x.verifier, old.tokens.Access, old.tokens.Renewal, x.tokens.Access, x.tokens.Renewal, "st-1", "ann@", b.cookies[session], "hcloud_"} {
		if strings.Contains(s.log.String(), secret) {
			t.Errorf("the log has %q", secret)
		}
	}
	if len(s.troubles) != 0 {
		t.Error(s.troubles)
	}
}

func TestNoYesIsRemembered(t *testing.T) {
	s := newSite(t)
	x, b := s.tool(s.register("Helper", back)), s.browser().signIn("ann")
	x.letIn(b)
	if page := x.ask(b); !strings.Contains(page, "Let Helper read for you?") {
		t.Error(page)
	}
}

// What the page says of the rights is what this person sees.
func TestTheQuestionSaysWhatTheToolWouldSee(t *testing.T) {
	s := newSite(t)
	b, first := s.browser().signIn("ann"), s.browser().signIn("first")
	_, err := s.projects.Create(t.Context(), s.admin, cloud.NewOperation(), "Bridge")
	ok(t, err)
	x := s.tool(s.register("Helper", back, "http://127.0.0.1/back"))
	page := x.ask(b)
	for _, want := range []string{"those of the people that you see, now 1 person", "id and email address", "whether somebody was removed", "the id and name of the projects that you see, now 0 projects", "no roles and no usage"} {
		if !strings.Contains(page, want) {
			t.Errorf("the question lacks %q: %s", want, page)
		}
	}
	x.back = "http://127.0.0.1:4321/back"
	page = x.ask(first)
	if !strings.Contains(page, "everybody in this Cloud, now 2 people") || !strings.Contains(page, "the id and name of every project, now 1 project") {
		t.Error(page)
	}
	if !strings.Contains(page, "a program on <strong>this computer</strong>, at 127.0.0.1:4321") {
		t.Error(page)
	}
}

func TestBeforeTheToolIsRightNobodyIsSentAnywhere(t *testing.T) {
	s := newSite(t)
	x := s.tool(s.register("Helper", back, "http://127.0.0.1/back", "http://localhost:4000/back"))
	other := s.register("Other", "https://other.example/back")
	b := s.browser().signIn("ann")
	to := func(address string) func(url.Values) { return func(q url.Values) { q.Set("redirect_uri", address) } }
	for name, change := range map[string]func(url.Values){
		"no client":             func(q url.Values) { q.Del("client_id") },
		"two clients":           func(q url.Values) { q.Add("client_id", x.id) },
		"an unknown client":     func(q url.Values) { q.Set("client_id", "mcp_client_AAAAAAAAAAAAAAAAAAAAAA") },
		"another client":        func(q url.Values) { q.Set("client_id", other) },
		"no address":            func(q url.Values) { q.Del("redirect_uri") },
		"two addresses":         func(q url.Values) { q.Add("redirect_uri", back) },
		"another scheme":        to("http://tool.example/back"),
		"another host":          to("https://tool.example.evil.example/back"),
		"a user in it":          to("https://tool.example@evil.example/back"),
		"another port":          to("https://tool.example:444/back"),
		"another path":          to("https://tool.example/back/"),
		"a way up":              to("https://tool.example/x/../back"),
		"a query":               to(back + "?a=b"),
		"a fragment":            to(back + "#a"),
		"another spelling":      to("https://TOOL.example/back"),
		"a line end":            to(back + "\r\nSet-Cookie: a=b"),
		"another path here":     to("http://127.0.0.1:5000/other"),
		"another port by name":  to("http://localhost:4001/back"),
		"another own number":    to("http://127.0.0.2/back"),
		"another kind of local": to("http://[::1]:4000/back"),
	} {
		q := x.request()
		change(q)
		res := b.get("/oauth/authorize?" + q.Encode())
		if res.StatusCode != 400 || res.Header.Get("Location") != "" || b.cookies[waiting] != "" || !strings.Contains(text(res), "not known here") {
			t.Errorf("%s: %d %v", name, res.StatusCode, res.Header)
		}
	}
	if res := b.get(x.address() + "&a=%zz"); res.StatusCode != 400 || res.Header.Get("Location") != "" {
		t.Error("a query that nobody can read:", res.StatusCode)
	}
	x.back = "http://127.0.0.1:5000/back"
	x.ask(b) // The port is free there.
}

func TestAToolHearsWhatIsWrongWithItsRequest(t *testing.T) {
	s := newSite(t)
	x, b := s.tool(s.register("Helper", back)), s.browser().signIn("ann")
	set := func(name string, values ...string) func(url.Values) { return func(q url.Values) { q[name] = values } }
	challenge := x.request().Get("code_challenge")
	for name, c := range map[string]struct {
		change func(url.Values)
		want   string
	}{
		"no challenge":           {set("code_challenge"), "invalid_request"},
		"a short challenge":      {set("code_challenge", "abc"), "invalid_request"},
		"a challenge of letters": {set("code_challenge", strings.Repeat("+", 43)), "invalid_request"},
		"plain":                  {set("code_challenge_method", "plain"), "invalid_request"},
		"no method":              {set("code_challenge_method"), "invalid_request"},
		"two challenges":         {set("code_challenge", challenge, challenge), "invalid_request"},
		"no type":                {func(q url.Values) { q.Del("response_type") }, "invalid_request"},
		"a token at once":        {set("response_type", "token"), "unsupported_response_type"},
		"no resource":            {set("resource"), "invalid_target"},
		"another resource":       {set("resource", "https://other.example/mcp"), "invalid_target"},
		"two resources":          {set("resource", s.Home.String()+"/mcp", s.Home.String()+"/mcp"), "invalid_target"},
	} {
		q := x.request()
		c.change(q)
		if got := x.answer(b.get("/oauth/authorize?" + q.Encode())); got.Get("error") != c.want || got.Has("code") || b.cookies[waiting] != "" {
			t.Errorf("%s: %v", name, got)
		}
	}
	// A state that cannot be carried is not carried.
	q := x.request()
	x.state = ""
	for name, state := range map[string][]string{"too long": {strings.Repeat("s", 1001)}, "with a line end": {"a\r\nb"}, "twice": {"a", "b"}, "not ASCII": {"é"}} {
		q["state"] = state
		if got := x.answer(b.get("/oauth/authorize?" + q.Encode())); got.Get("error") != "invalid_request" {
			t.Errorf("a state %s: %v", name, got)
		}
	}
}

// The largest request that is taken fits into a cookie of any browser, also while its person
// signs in, and its state comes back letter by letter.
func TestTheLongestRequest(t *testing.T) {
	s := newSite(t)
	long := "https://tool.example/" + strings.Repeat("b", 479)
	x := s.tool(s.register(strings.Repeat("n", 100), long))
	x.back, x.state = long, strings.Repeat("\"", 500)+strings.Repeat("\\", 250)+strings.Repeat("<", 250)
	b := s.browser()
	page := text(b.get(x.address()))
	if to := b.google(form(page, ""), "ann"); to != "/oauth/consent" {
		t.Fatal(to)
	}
	if n := len(waiting) + len(b.cookies[waiting]); n > 4000 {
		t.Error("the cookie has", n)
	}
	x.answer(b.post("/oauth/consent", form(text(b.get("/oauth/consent")), "yes")))
}

func TestANoGoesToTheTool(t *testing.T) {
	s := newSite(t)
	x, b := s.tool(s.register("Helper", back+"?from=cloud")), s.browser().signIn("ann")
	x.back = back + "?from=cloud"
	page := x.ask(b)
	res := b.post("/oauth/consent", form(page, "no"))
	to, err := url.Parse(res.Header.Get("Location"))
	ok(t, err)
	if q := to.Query(); res.StatusCode != 303 || q.Get("error") != "access_denied" || q.Get("from") != "cloud" || q.Get("iss") != s.Home.String() || q.Get("state") != "st-1" || q.Has("code") {
		t.Error(res.StatusCode, to)
	}
	if b.cookies[waiting] != "" {
		t.Error("the question still waits")
	}
}

func TestOnlyThePersonAtThisPageCanAnswer(t *testing.T) {
	s := newSite(t)
	x := s.tool(s.register("Helper", back))
	y := s.tool(s.register("Other", back))
	yes := func(b *browser, page string) *http.Response { return b.post("/oauth/consent", form(page, "yes")) }
	with := func(name string, values ...string) func(*browser, string) *http.Response {
		return func(b *browser, page string) *http.Response {
			return b.send("POST", "/oauth/consent", form(page, "yes"), http.Header{name: values})
		}
	}
	for name, c := range map[string]struct {
		do     func(b *browser, page string) *http.Response
		status int
	}{
		"another site": {with("Origin", "https://evil.example"), 403},
		"no origin":    {with("Origin"), 403},
		"no session": {func(b *browser, page string) *http.Response {
			delete(b.cookies, session)
			return yes(b, page)
		}, 401},
		"no mark of the page": {func(b *browser, _ string) *http.Response {
			return b.post("/oauth/consent", url.Values{"answer": {"yes"}})
		}, 409},
		"no answer":         {func(b *browser, page string) *http.Response { return b.post("/oauth/consent", form(page, "")) }, 409},
		"an unclear answer": {func(b *browser, page string) *http.Response { return b.post("/oauth/consent", form(page, "Yes")) }, 409},
		"in the address": {func(b *browser, page string) *http.Response {
			return b.post("/oauth/consent?"+form(page, "yes").Encode(), nil)
		}, 409},
		"another question came since": {func(b *browser, page string) *http.Response {
			y.ask(b)
			return yes(b, page)
		}, 409},
		"somebody else signed in since": {func(b *browser, page string) *http.Response {
			kept := b.cookies[waiting]
			b.signIn("eve")
			b.cookies[waiting] = kept
			return yes(b, page)
		}, 409},
		"the cookie of another browser": {func(b *browser, page string) *http.Response {
			other := s.browser().signIn("ann")
			x.ask(other)
			b.cookies[waiting] = other.cookies[waiting]
			return yes(b, page)
		}, 409},
		"a changed cookie": {func(b *browser, page string) *http.Response {
			b.cookies[waiting] = "A" + b.cookies[waiting][1:]
			return yes(b, page)
		}, 400},
		"a cookie without its seal": {func(b *browser, page string) *http.Response {
			b.cookies[waiting], _, _ = strings.Cut(b.cookies[waiting], ".")
			return yes(b, page)
		}, 400},
		"two cookies": {with("Cookie", waiting+"=planted"), 400},
		"too late": {func(b *browser, page string) *http.Response {
			s.Clock.Add(10 * time.Minute)
			return yes(b, page)
		}, 400},
	} {
		b := s.browser().signIn("ann")
		page := x.ask(b)
		if res := c.do(b, page); res.StatusCode != c.status || res.Header.Get("Location") != "" {
			t.Errorf("%s: %d %v", name, res.StatusCode, res.Header)
		}
	}
	if len(s.troubles) != 0 {
		t.Error(s.troubles)
	}
}

func TestAnAnswerCountsOnce(t *testing.T) {
	s := newSite(t)
	x, b := s.tool(s.register("Helper", back)), s.browser().signIn("ann")
	page := x.ask(b)
	kept := b.cookies[waiting]
	if x.answer(b.post("/oauth/consent", form(page, "yes"))).Get("code") == "" {
		t.Fatal("no code")
	}
	for _, answer := range []string{"yes", "no"} {
		b.cookies[waiting] = kept // A browser that sent it twice at once still had it.
		if res := b.post("/oauth/consent", form(page, answer)); res.StatusCode != 409 || res.Header.Get("Location") != "" || b.cookies[waiting] != "" {
			t.Errorf("a second %s: %d", answer, res.StatusCode)
		}
	}
	// When the yes did not work here, the same page can say it again.
	page = x.ask(b)
	s.fails = errors.New("private text")
	res := b.post("/oauth/consent", form(page, "yes"))
	if body := text(res); res.StatusCode != 503 || strings.Contains(body, "private") || res.Header.Get("Location") != "" || b.cookies[waiting] == "" || len(s.troubles) != 1 {
		t.Error("with a trouble here:", res.StatusCode, body, s.troubles)
	}
	s.fails = nil
	x.answer(b.post("/oauth/consent", form(page, "yes")))
}

// Until the tool has come with its code, the list says so, and it can be ended already.
func TestAToolThatHasNotComeYet(t *testing.T) {
	s := newSite(t)
	x, b := s.tool(s.register("Helper", back)), s.browser().signIn("ann")
	const latest = "2030-01-03 03:04 UTC"
	code := x.code(b)
	page := text(b.get("/ai-tools"))
	until := s.Clock.Now().Add(time.Minute).Format("15:04:05 UTC")
	for _, want := range []string{"has not come for its access yet", "until " + until, "ends at " + latest + " at the latest"} {
		if !strings.Contains(page, want) {
			t.Errorf("while the code waits, the page lacks %q: %s", want, page)
		}
	}
	if strings.Contains(page, "Last had new access") {
		t.Error(page)
	}
	x.take(x.redeem(code))
	if page = text(b.get("/ai-tools")); strings.Contains(page, "yet") || !strings.Contains(page, "Last had new access at 2030-01-02") || !strings.Contains(page, "Ends at "+latest+" at the latest") {
		t.Error(page)
	}
	end := func() {
		m := regexp.MustCompile(`name="tool" value="([^"]+)"`).FindStringSubmatch(text(b.get("/ai-tools")))
		if m == nil {
			t.Fatal("nothing can be ended")
		}
		b.post("/ai-tools/end", url.Values{"tool": {m[1]}})
	}
	end()
	x.reads("after its end", false)
	code = x.code(b)
	end()
	if status, got := s.token(x.redeem(code)); status != 400 || got.Access != "" {
		t.Errorf("a code that was ended while it waited: %d %+v", status, got)
	}
}

// Whoever began a sign-in from the page of a tool hears that they have to start again there,
// also when nothing waits any more. In no other case is there anything to say.
func TestTheSignInOfAQuestionThatIsGone(t *testing.T) {
	s := newSite(t)
	x, y := s.tool(s.register("Helper", back)), s.tool(s.register("Other", back))
	b := s.browser()
	older, newer := form(text(b.get(x.address())), ""), form(text(b.get(y.address())), "")
	for _, f := range []url.Values{older, newer} {
		if to := b.google(f, "ann"); to != "/oauth/consent" {
			t.Error("the browser is at", to)
		}
		if res := b.get("/oauth/consent"); res.StatusCode != 400 || !strings.Contains(text(res), "Start again in the AI tool") {
			t.Error(res.StatusCode)
		}
	}
	if to := b.google(nil, "ann"); to != "/" {
		t.Error("a later sign-in of its own is at", to)
	}
	b = s.browser() // One that was left at Google says nothing about the next one.
	b.post("/sign-in", form(text(b.get(x.address())), ""))
	if to := b.google(nil, "ann"); to != "/" {
		t.Error("after one that was left, the browser is at", to)
	}
	b = s.browser() // The newer one first is as before.
	b.get(x.address())
	if to := b.google(form(text(b.get(y.address())), ""), "ann"); to != "/oauth/consent" {
		t.Error("the browser is at", to)
	}
	if page := text(b.get("/oauth/consent")); !strings.Contains(page, "Let Other read for you?") {
		t.Error(page)
	}
}

// An address that is not registered any more gets no answer at all.
func TestANoToARemovedTool(t *testing.T) {
	s := newSite(t)
	x, b := s.tool(s.register("Helper", back)), s.browser().signIn("ann")
	page := x.ask(b)
	ok(t, s.clients.Remove(t.Context(), s.admin, cloud.NewOperation(), x.id))
	if res := b.post("/oauth/consent", form(page, "no")); res.StatusCode != 400 || res.Header.Get("Location") != "" || b.cookies[waiting] != "" {
		t.Error(res.StatusCode, res.Header)
	}
}

// Only the sign-in that began from the question leads to it.
func TestASignInOfItsOwnLeadsToNoQuestion(t *testing.T) {
	s := newSite(t)
	x, y := s.tool(s.register("Helper", back)), s.tool(s.register("Other", back))
	begin := func(b *browser, x *tool) url.Values { return form(text(b.get(x.address())), "") }
	for name, do := range map[string]func(b *browser) url.Values{ // The page behind each of them asks nothing.
		"planted, then a sign-in from the start page": func(b *browser) url.Values { begin(b, x); return nil },
		"a second question in another tab":            func(b *browser) url.Values { first := begin(b, x); begin(b, y); return first },
		"the mark of another browser":                 func(b *browser) url.Values { begin(b, x); return begin(s.browser(), x) },
		"too old":                                     func(b *browser) url.Values { f := begin(b, x); s.Clock.Add(10 * time.Minute); return f },
	} {
		b := s.browser()
		if to := b.google(do(b), "ann"); (to != "/") != (name != "planted, then a sign-in from the start page") || b.cookies[waiting] != "" {
			t.Errorf("%s: the browser is at %s", name, to)
		}
		if res := b.get("/oauth/consent"); res.StatusCode != 400 {
			t.Errorf("%s: %d", name, res.StatusCode)
		}
	}
	// A question that comes while the person is at Google takes the place of the first one, and
	// is not the one that this sign-in began from.
	b := s.browser()
	b.post("/sign-in", begin(b, x))
	v := s.LastVisit(people.Begun{Secret: b.cookies[attempt]}, "ann").Back
	begin(b, y)
	if res := b.get(callback(v)); res.StatusCode != 303 || res.Header.Get("Location") != "/oauth/consent" || b.cookies[waiting] != "" {
		t.Error(res.StatusCode, res.Header)
	}
	if res := b.get("/oauth/consent"); res.StatusCode != 400 {
		t.Error("the other question comes up:", res.StatusCode)
	}
}

func TestWhatElseEndsAQuestion(t *testing.T) {
	s := newSite(t)
	x := s.tool(s.register("Helper", back))
	b := s.browser().signIn("ann")
	x.ask(b)
	if b.post("/sign-out", nil); len(b.cookies) != 0 {
		t.Error("after a sign-out there is", b.cookies)
	}
	if page := text(b.get("/signed-out")); !strings.Contains(page, "AI tools that you let in still read for you") || !strings.Contains(page, `href="/ai-tools"`) {
		t.Error(page)
	}
	b = s.browser()
	b.post("/sign-in", form(text(b.get(x.address())), ""))
	if res := b.get("/sign-in/callback?state=wrong&iss=x&code=y"); res.StatusCode != 403 || b.cookies[waiting] != "" {
		t.Error("after a refused sign-in:", res.StatusCode, b.cookies)
	}
}

func TestAStolenCodeIsWorthNothing(t *testing.T) {
	s := newSite(t)
	x, b := s.tool(s.register("Helper", back, "https://tool.example/other")), s.browser().signIn("ann")
	thief := s.register("Thief", back)
	code := x.code(b)
	set := func(name string, values ...string) func(url.Values) { return func(f url.Values) { f[name] = values } }
	for name, c := range map[string]struct {
		change func(url.Values)
		want   string
	}{
		"another client":     {set("client_id", thief), "invalid_grant"},
		"no client":          {set("client_id"), "invalid_request"},
		"another address":    {set("redirect_uri", "https://tool.example/other"), "invalid_grant"},
		"two addresses":      {set("redirect_uri", back, back), "invalid_request"},
		"another, no client": {func(f url.Values) { f.Set("redirect_uri", back+"/"); f.Del("client_id") }, "invalid_request"},
		"another verifier":   {set("code_verifier", strings.Repeat("w", 43)), "invalid_grant"},
		"no verifier":        {set("code_verifier"), "invalid_request"},
		"another resource":   {set("resource", s.Home.String()+"/rpc"), "invalid_target"},
		"no resource":        {set("resource"), "invalid_target"},
		"two codes":          {set("code", code, code), "invalid_request"},
		"a guess":            {set("code", code+"x"), "invalid_grant"},
		"no kind":            {set("grant_type"), "invalid_request"},
		"another kind":       {set("grant_type", "client_credentials"), "unsupported_grant_type"},
		"as a renewal token": {func(f url.Values) { f.Set("grant_type", "refresh_token"); f.Set("refresh_token", code) }, "invalid_grant"},
	} {
		f := x.redeem(code)
		c.change(f)
		if status, got := s.token(f); status != 400 || got.Error != c.want || got.Access != "" {
			t.Errorf("%s: %d %+v", name, status, got)
		}
	}
	// In the address nothing counts, and no other form of a body is read.
	r := httptest.NewRequest("POST", "/oauth/token?"+x.redeem(code).Encode(), nil)
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if res := s.serve(r); res.StatusCode != 400 {
		t.Error("in the address:", res.StatusCode)
	}
	r = httptest.NewRequest("POST", "/oauth/token", strings.NewReader(x.redeem(code).Encode()))
	r.Header.Set("Content-Type", "text/plain")
	if res := s.serve(r); res.StatusCode != 400 {
		t.Error("as text:", res.StatusCode)
	}
	x.take(x.redeem(code)) // None of them has used it up.
	x.reads("after all the guesses", true)
}

// A tool of OAuth 2.0 repeats the address, and one of OAuth 2.1 leaves it out. A name without
// a value is as good as none there.
func TestTheAddressCanBeLeftOutWithTheCode(t *testing.T) {
	s := newSite(t)
	x, b := s.tool(s.register("Helper", back)), s.browser().signIn("ann")
	for name, change := range map[string]func(url.Values){
		"with it":    func(url.Values) {},
		"without it": func(f url.Values) { f.Del("redirect_uri") },
		"empty":      func(f url.Values) { f.Set("redirect_uri", "") },
	} {
		f := x.redeem(x.code(b))
		change(f)
		x.take(f)
		x.reads(name, true)
		first := x.tokens
		x.take(x.renewal())
		x.reads(name+", renewed", true)
		if first == x.tokens {
			t.Error(name, "is not renewed")
		}
		if status, got := s.token(f); status != 400 || got.Error != "invalid_grant" {
			t.Errorf("%s, a second time: %d %+v", name, status, got)
		}
		x.reads(name+", after the code came twice", false)
	}
}

func TestACodeOrARenewalThatComesTwiceEndsTheTool(t *testing.T) {
	s := newSite(t)
	b := s.browser().signIn("ann")
	x := s.tool(s.register("Helper", back))
	code := x.code(b)
	x.take(x.redeem(code))
	stolen := x.redeem(code)
	stolen.Set("resource", "https://other.example") // Whatever else the second one says.
	if status, got := s.token(stolen); status != 400 || got.Access != "" {
		t.Error(status, got)
	}
	x.reads("after the second use of the code", false)

	x.letIn(b)
	used := x.renewal()
	x.take(used)
	for _, name := range []string{"client_id", "resource", "refresh_token"} {
		f := x.renewal()
		f.Set(name, "x")
		if status, got := s.token(f); status != 400 || got.Access != "" {
			t.Error("another", name, status, got)
		}
	}
	x.reads("after wrong renewals", true)
	x.take(x.renewal()) // And they have not used it up.
	if status, got := s.token(used); status != 400 || got.Error != "invalid_grant" {
		t.Error(status, got)
	}
	x.reads("after the second use of a renewal", false)
	if status, got := s.token(x.renewal()); status != 400 || got.Error != "invalid_grant" {
		t.Error("the new renewal token:", status, got)
	}
}

// Of several that come at the same moment one gets something at most, and in the end nobody
// has anything.
func TestACodeThatComesTwiceAtTheSameMoment(t *testing.T) {
	s := newSite(t)
	x := s.tool(s.register("Helper", back))
	form := x.redeem(x.code(s.browser().signIn("ann"))).Encode()
	got := make([]tokens, 4)
	var wait sync.WaitGroup
	for i := range got {
		wait.Go(func() {
			r := httptest.NewRequest("POST", "/oauth/token", strings.NewReader(form))
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			_ = json.NewDecoder(s.serve(r).Body).Decode(&got[i])
		})
	}
	wait.Wait()
	n := 0
	for _, one := range got {
		if one.Access != "" {
			n++
			x.tokens = one
			x.reads("after four at once", false)
		}
	}
	if n > 1 {
		t.Error(n, "got tokens")
	}
}

// A tool that does not hear of its tokens has none, so that nobody else has them either.
func TestTokensThatNobodyHearsOf(t *testing.T) {
	s := newSite(t)
	x, b := s.tool(s.register("Helper", back)), s.browser().signIn("ann")
	f := x.redeem(x.code(b))
	s.hears = func(got people.Tokens) {
		x.tokens = tokens{Access: got.Access, Renewal: got.Renewal}
		ok(t, s.EndAccess(t.Context(), s.WhoOf(got).Person()))
	}
	if status, got := s.token(f); status != 400 || got.Error != "invalid_grant" || got.Access != "" {
		t.Errorf("%d %+v", status, got)
	}
	x.reads("after the end of access", false)

	x, b = s.tool(x.id), s.browser().signIn("cy")
	f, s.held = x.redeem(x.code(b)), func() { ok(t, s.EndAccess(t.Context(), s.WhoOf(people.Tokens{Access: x.tokens.Access}).Person())) }
	s.hears = func(got people.Tokens) { x.tokens = tokens{Access: got.Access, Renewal: got.Renewal} }
	if status, got := s.token(f); status == 200 || got.Access != "" {
		t.Errorf("an end just before the answer: %d %+v", status, got)
	}
	s.held = nil
	x.reads("after an end just before the answer", false)

	x, b = s.tool(x.id), s.browser().signIn("ben")
	r := httptest.NewRequest("POST", "/oauth/token", strings.NewReader(x.redeem(x.code(b)).Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	ctx, leave := context.WithCancel(t.Context())
	s.hears = func(got people.Tokens) { x.tokens = tokens{Access: got.Access}; leave() }
	s.serve(r.WithContext(ctx))
	x.reads("after the tool has left", false)

	// The connection breaks under the answer.
	s.hears = func(got people.Tokens) { x.tokens = tokens{Access: got.Access, Renewal: got.Renewal} }
	r = httptest.NewRequest("POST", "/oauth/token", strings.NewReader(x.redeem(x.code(b)).Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	s.serveTo(deaf{httptest.NewRecorder()}, r)
	x.reads("after an answer that did not arrive", false)
	if page := text(b.get("/ai-tools")); !strings.Contains(page, "No AI tool reads for you") {
		t.Error("the tool is still in the list:", page)
	}
}

func TestAPersonSeesAndEndsTheirOwnTools(t *testing.T) {
	s := newSite(t)
	one, two := s.register("Helper", back), s.register("Other", back)
	ann, ben := s.browser().signIn("ann"), s.browser().signIn("ben")
	a1, a2, b1 := s.tool(one).letIn(ann), s.tool(two).letIn(ann), s.tool(one).letIn(ben)
	id := func(x *tool) string { return s.GrantID(people.Tokens{Access: x.tokens.Access}) }
	page := text(ann.get("/ai-tools"))
	if !strings.Contains(page, id(a1)) || !strings.Contains(page, id(a2)) || strings.Contains(page, id(b1)) || !strings.Contains(page, "<strong>Helper</strong>") || !strings.Contains(page, "Ends at 2030-01-03 03:0") {
		t.Error(page)
	}
	for _, other := range []string{id(b1), "family_AAAAAAAAAAAAAAAAAAAAAA", "", "x"} {
		if res := ann.post("/ai-tools/end", url.Values{"tool": {other}}); res.StatusCode != 303 || res.Header.Get("Location") != "/ai-tools" {
			t.Error(other, res.StatusCode)
		}
	}
	b1.reads("after somebody else tried to end it", true)
	kept := id(a1)
	if res := ann.send("POST", "/ai-tools/end", url.Values{"tool": {kept}}, http.Header{"Origin": {"https://evil.example"}}); res.StatusCode != 403 {
		t.Error("from another site:", res.StatusCode)
	}
	a1.reads("before its end", true)
	ann.post("/ai-tools/end", url.Values{"tool": {kept}})
	a1.reads("after its end", false)
	a2.reads("the other tool of the same person", true)
	b1.reads("the same tool of another person", true)
	if status, _ := s.token(a1.renewal()); status != 400 {
		t.Error("an ended tool renews")
	}
	if page := text(ann.get("/ai-tools")); strings.Contains(page, kept) {
		t.Error(page)
	}
	ann.post("/sign-out", nil)
	a2.reads("after the sign-out in the browser", true)
	if res := ann.get("/ai-tools"); res.StatusCode != 401 || !strings.Contains(text(res), `action="/sign-in"`) {
		t.Error("the list after the sign-out:", res.StatusCode)
	}

	// The removal of a tool ends it for everybody, also a question and a code that wait.
	page = s.tool(one).ask(ben)
	late := s.tool(one)
	code := late.code(s.browser().signIn("ben"))
	ok(t, s.clients.Remove(t.Context(), s.admin, cloud.NewOperation(), one))
	b1.reads("a removed tool", false)
	a2.reads("a tool that stays", true)
	if status, _ := s.token(late.redeem(code)); status != 400 {
		t.Error("the code of a removed tool:", status)
	}
	if res := ben.post("/oauth/consent", form(page, "yes")); res.StatusCode != 400 || res.Header.Get("Location") != "" || ben.cookies[waiting] != "" {
		t.Error("a yes to a removed tool:", res.StatusCode, res.Header)
	}
	if len(s.troubles) != 0 {
		t.Error(s.troubles)
	}
}

func TestAToolEndsADayAfterTheProof(t *testing.T) {
	s := newSite(t)
	b := s.browser().signIn("ann")
	s.Clock.Add(7 * time.Hour)
	x := s.tool(s.register("Helper", back)).letIn(b)
	s.Clock.Add(17*time.Hour - 2*time.Second)
	x.take(x.renewal())
	if x.tokens.Lasts > 2 {
		t.Error("the last token lasts", x.tokens.Lasts)
	}
	s.Clock.Add(3 * time.Second)
	x.reads("a day after the proof", false)
	if status, _ := s.token(x.renewal()); status != 400 {
		t.Error("it renews after that")
	}
}

// The addresses come from the settings, whatever a request says about them.
func TestWhatToolsLearn(t *testing.T) {
	s := newSite(t)
	x := s.tool(s.register("Helper", back))
	forged := func(target string) *http.Response {
		r := httptest.NewRequest("GET", target, nil)
		r.Host = "evil.example"
		r.Header.Set("X-Forwarded-Host", "evil.example")
		r.Header.Set("Forwarded", "host=evil.example;proto=http")
		r.Header.Set("X-Forwarded-Proto", "http")
		return s.serve(r)
	}
	for path, want := range map[string]map[string]string{
		"/.well-known/oauth-protected-resource/mcp": {
			"resource": `"https://cloud.example.org/mcp"`, "authorization_servers": `["https://cloud.example.org"]`,
		},
		"/.well-known/oauth-authorization-server": {
			"issuer": `"https://cloud.example.org"`, "authorization_endpoint": `"https://cloud.example.org/oauth/authorize"`, "token_endpoint": `"https://cloud.example.org/oauth/token"`,
			"code_challenge_methods_supported": `["S256"]`, "authorization_response_iss_parameter_supported": `true`, "token_endpoint_auth_methods_supported": `["none"]`,
			"grant_types_supported": `["authorization_code","refresh_token"]`, "response_types_supported": `["code"]`,
		},
	} {
		var got map[string]json.RawMessage
		ok(t, json.Unmarshal([]byte(text(forged(path))), &got))
		for name, value := range want {
			if string(got[name]) != value {
				t.Errorf("%s says %s: %s", path, name, got[name])
			}
		}
	}
	x.answer(forged(strings.Replace(x.address(), "S256", "plain", 1))) // It checks the iss.
}

func TestANameAndAStateAreText(t *testing.T) {
	s := newSite(t)
	const bad = `<script>alert(1)</script>"'&`
	x := s.tool(s.register(bad, back))
	x.state = bad
	b := s.browser()
	pages := []string{text(b.get(x.address()))}
	b.signIn("ann")
	pages = append(pages, x.ask(b))
	x.letIn(b) // It checks that the state comes back as it was.
	pages = append(pages, text(b.get("/ai-tools")))
	for i, page := range pages {
		if strings.Contains(page, "<script") || !strings.Contains(page, "&lt;script&gt;") {
			t.Errorf("page %d: %s", i, page)
		}
	}
}

func TestAFloodHoldsUpNobodyElse(t *testing.T) {
	s := newSite(t)
	x, b := s.tool(s.register("Helper", back)), s.browser().signIn("ann")
	flood := func(method, target string) *http.Response {
		r := httptest.NewRequest(method, target, strings.NewReader("grant_type=refresh_token&refresh_token=x"))
		r.RemoteAddr = "flood"
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		return s.serve(r)
	}
	for range 60 {
		flood("POST", "/oauth/token")
	}
	asked := len(s.reasons)
	for _, one := range [][2]string{{"POST", "/oauth/token"}, {"GET", x.address()}} {
		if res := flood(one[0], one[1]); res.StatusCode != 429 || res.Header.Get("Retry-After") == "" {
			t.Error(one[0], res.StatusCode)
		}
	}
	if len(s.reasons) != asked || asked != 50 {
		t.Error("the store was asked", asked, len(s.reasons))
	}
	x.letIn(b)
	// One person with more waiting codes than are allowed can go on later, and another at once.
	for range 5 {
		x.code(b)
	}
	page := x.ask(b)
	if res := b.post("/oauth/consent", form(page, "yes")); res.StatusCode != 429 || b.cookies[waiting] == "" {
		t.Error("a sixth code:", res.StatusCode)
	}
	s.tool(x.id).code(s.browser().signIn("ben"))
	s.Clock.Add(time.Minute)
	x.answer(b.post("/oauth/consent", form(page, "yes")))
}
