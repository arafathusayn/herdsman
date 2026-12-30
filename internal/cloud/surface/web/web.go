// Package web is where people come in with a browser: to sign in, and to look after the people,
// projects and usage of their Cloud. The pages run no script, and the guard says what a browser
// may load for them.
//
// They have no rule of their own. What they show comes from the same use cases as the answers
// to a command, and each change is decided there when it comes, whatever a page showed before.
package web

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/directory"
	"github.com/arafathusayn/herdsman/internal/cloud/guard"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
)

const (
	// Callback is the path that the provider sends a browser back to.
	Callback = "/sign-in/callback"

	home, signIn, signOut, signedOut, style = "/", "/sign-in", "/sign-out", "/signed-out", "/style.css"

	// attemptCookie ties a sign-in to the browser that began it. See guard.SessionCookie for
	// the prefix.
	attemptCookie = "__Host-herdsman-sign-in"
	attemptLife   = 5 * time.Minute
)

// SignIns gives and ends the sessions of browsers. *people.Service does.
type SignIns interface {
	BeginBrowser() (people.Begun, error)
	FinishBrowser(ctx context.Context, secret string, back people.Back) (people.BrowserSession, error)
	AuthenticateBrowser(ctx context.Context, secret string) (people.Subject, error)
	SignOut(ctx context.Context, secret string) error
}

// People answers about people. *directory.Directory does.
type People interface {
	WhoAmI(ctx context.Context, who people.Subject) (directory.Me, error)
	List(ctx context.Context, who people.Subject, size int, after string) (directory.Page, error)
	One(ctx context.Context, who people.Subject, person string) (directory.Listed, error)
	Find(ctx context.Context, who people.Subject, email string) ([]people.Person, error)
	Emails(ctx context.Context, who people.Subject, ids []string) (map[string]string, error)
	May(ctx context.Context, who people.Subject, person string) (map[string]bool, error)
	EndAccess(ctx context.Context, who people.Subject, operation, person string) error
	Remove(ctx context.Context, who people.Subject, operation, person string) error
	TakeBack(ctx context.Context, who people.Subject, operation, person string) error
	Grant(ctx context.Context, who people.Subject, operation, person string) error
	Revoke(ctx context.Context, who people.Subject, operation, person string) error
}

// Waiting is the request of an AI tool that waits in a browser while its person signs in.
type Waiting interface {
	// Began ties what waits to an attempt to sign in, if it is what the page with the form
	// was about. Shown comes from that form.
	Began(w http.ResponseWriter, r *http.Request, shown, attempt string)
	// Finished gives the page to go on to after that attempt. It is empty for every other
	// one, and then nothing waits any more.
	Finished(w http.ResponseWriter, r *http.Request, attempt string) string
	// Over ends what waits.
	Over(w http.ResponseWriter)
}

// Options is what the pages need. All of it is needed but Tools.
type Options struct {
	SignIns  SignIns
	People   People
	Projects Projects
	Figures  Figures
	// Full is the error of a store that has no room for new content.
	Full error
	// Refused gets why a sign-in was refused. The person hears only that an account is not
	// of this organisation.
	Refused func(people.Reason)
	// Trouble gets an error that nobody at a browser can do anything about.
	Trouble func(error)
	// Tools is nil when no AI tool can ask for anything here.
	Tools Waiting
}

// Routes gives the pages. A GET changes nothing, except that the provider can send a browser
// back only with one: there the state of the sign-in stands for the origin.
func Routes(o Options) []guard.Route {
	route := func(method, path string, rule guard.Rule, h guard.Handler) guard.Route {
		return guard.Route{Method: method, Path: path, Rule: rule, Handler: h, Refuse: refuse}
	}
	const before = "it is for somebody who is not signed in yet"
	return slices.Concat(o.peoplePages(), o.projectPages(), o.usagePages(), []guard.Route{
		o.page(home, o.me, "person.read", "rights.read"),
		route(http.MethodGet, signIn, guard.Page(before), func(w http.ResponseWriter, _ *http.Request, _ people.Subject) { show(w, http.StatusOK, "sign-in", nil) }),
		route(http.MethodPost, signIn, guard.Page(before), o.begin),
		route(http.MethodGet, Callback, guard.Page("what it takes is the proof itself"), o.finish),
		route(http.MethodPost, signOut, guard.Page("a session can be ended by whoever has it, also when it is over"), o.end),
		route(http.MethodGet, signedOut, guard.Page("it says only that this browser is not signed in"), o.out),
		route(http.MethodGet, style, guard.Page("it is the same for everybody"), showStyle),
	})
}

func (o Options) me(r *http.Request, who people.Subject) (view, error) {
	me, err := o.People.WhoAmI(r.Context(), who)
	return view{"me", struct {
		Email, Ends string
		Admin       bool
		Tools       bool
	}{me.Email, me.Ends.UTC().Format("2006-01-02 15:04 UTC"), me.PlatformAdmin, o.Tools != nil}}, err
}

// begin answers with a page that leads on to the provider, and not with a redirect. The rule
// that a form goes only to this Cloud holds for redirects too, and the provider can send the
// browser on to a sign-in of the organisation, whose address nobody knows here.
func (o Options) begin(w http.ResponseWriter, r *http.Request, _ people.Subject) {
	begun, err := o.SignIns.BeginBrowser()
	if err != nil {
		o.fail(w, err)
		return
	}
	guard.SetCookie(w, attemptCookie, begun.Secret, attemptLife)
	if o.Tools != nil {
		o.Tools.Began(w, r, r.PostFormValue("request"), begun.Secret)
	}
	show(w, http.StatusOK, "go-on", begun.Address)
}

// finish makes a session. It goes to the start page afterwards, or to the question of the tool
// that this sign-in began from. No address comes from a request, so nobody can have a browser
// sent elsewhere with it.
func (o Options) finish(w http.ResponseWriter, r *http.Request, _ people.Subject) {
	secret, begun := guard.Cookie(r, attemptCookie)
	if !begun {
		o.over(w)
		show(w, http.StatusForbidden, "no-cookie", nil)
		return
	}
	back, whole := backOf(r.URL.RawQuery)
	if !whole {
		o.refused(w, people.BadProof)
		return
	}
	session, err := o.SignIns.FinishBrowser(r.Context(), secret, back)
	if err != nil {
		o.fail(w, err)
		return
	}
	if err := o.hold(r.Context(), session); err != nil {
		o.fail(w, err)
		return
	}
	// Whoever was signed in with this browser is not any more. If that cannot be done, the
	// answer is no, and the guard takes the new session back.
	if err := o.signOut(r); err != nil {
		o.fail(w, err)
		return
	}
	guard.SetCookie(w, attemptCookie, "", 0)
	guard.SetCookie(w, guard.SessionCookie, session.Secret, session.Ends.Sub(session.Given))
	next := home
	if o.Tools != nil {
		next = cmp.Or(o.Tools.Finished(w, r, secret), home)
	}
	http.Redirect(w, r, next, http.StatusSeeOther)
}

// hold has the session ended when its browser does not hear of it, and the answer dropped when
// the session ends first.
func (o Options) hold(ctx context.Context, s people.BrowserSession) error {
	guard.Made(ctx, func(ctx context.Context) {
		if err := o.SignIns.SignOut(ctx, s.Secret); err != nil {
			o.Trouble(err)
		}
	})
	who, err := o.SignIns.AuthenticateBrowser(ctx, s.Secret)
	if err != nil {
		return err
	}
	return guard.AnswerFor(ctx, who)
}

// backOf reads what the provider sent. A name that is there twice has no meaning, and what
// else is there, such as a token, is not looked at.
func backOf(query string) (people.Back, bool) {
	all, err := url.ParseQuery(query)
	if err != nil {
		return people.Back{}, false
	}
	if all.Has("error") {
		word := all.Get("error")
		cannot := word == "temporarily_unavailable" || word == "server_error"
		return people.Back{State: all.Get("state"), Trouble: true}, cannot && len(all["error"]) == 1 && len(all["state"]) == 1
	}
	for _, name := range []string{"state", "iss", "code"} {
		if len(all[name]) != 1 {
			return people.Back{}, false
		}
	}
	return people.Back{State: all.Get("state"), Issuer: all.Get("iss"), Code: all.Get("code")}, true
}

func (o Options) end(w http.ResponseWriter, r *http.Request, _ people.Subject) {
	if err := o.signOut(r); err != nil {
		o.fail(w, err) // The cookie stays, so that the person can try again.
		return
	}
	guard.SetCookie(w, guard.SessionCookie, "", 0)
	o.over(w)
	http.Redirect(w, r, signedOut, http.StatusSeeOther)
}

// out is the page after a sign-out. It can be loaded again later, so somebody who is signed in
// goes to the start page.
func (o Options) out(w http.ResponseWriter, r *http.Request, _ people.Subject) {
	if secret, ok := guard.Cookie(r, guard.SessionCookie); ok {
		if _, err := o.SignIns.AuthenticateBrowser(r.Context(), secret); err == nil {
			http.Redirect(w, r, home, http.StatusSeeOther)
			return
		} else if !errors.Is(err, people.ErrNotSignedIn) {
			o.fail(w, err)
			return
		}
	}
	show(w, http.StatusOK, "signed-out", o.Tools != nil)
}

// signOut ends every session that a request brings, also when there are several.
func (o Options) signOut(r *http.Request) error {
	for _, cookie := range r.CookiesNamed(guard.SessionCookie) {
		if err := o.SignIns.SignOut(r.Context(), cookie.Value); err != nil {
			return err
		}
	}
	return nil
}

// fail says one of two things: the sign-in was refused, or something is wrong here. Why
// somebody was refused, such as that they were removed, is only for the log. An account from
// elsewhere is the exception: the provider's proof says that before anybody looks whether the
// Cloud knows the person, so it tells nothing about them.
func (o Options) fail(w http.ResponseWriter, err error) {
	if errors.Is(err, people.ErrProofRefused) || errors.Is(err, people.ErrNotSignedIn) {
		o.refused(w, people.ReasonOf(err))
		return
	}
	o.Trouble(err)
	show(w, http.StatusServiceUnavailable, "trouble", nil)
}

func (o Options) refused(w http.ResponseWriter, why people.Reason) {
	o.Refused(why)
	o.over(w)
	page := "refused"
	if why == people.OtherDomain {
		page = "elsewhere"
	}
	show(w, http.StatusForbidden, page, nil)
}

func (o Options) over(w http.ResponseWriter) {
	if o.Tools != nil {
		o.Tools.Over(w)
	}
}

// refuse writes the refusals of the guard.
func refuse(w http.ResponseWriter, status int) {
	page, ok := map[int]string{http.StatusUnauthorized: "sign-in", http.StatusForbidden: "refused"}[status]
	if !ok {
		page = "trouble"
	}
	show(w, status, page, nil)
}
