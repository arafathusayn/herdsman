package oauth

import (
	"context"
	"crypto/hmac"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/arafathusayn/herdsman/internal/cloud/clients"
	"github.com/arafathusayn/herdsman/internal/cloud/decision"
	"github.com/arafathusayn/herdsman/internal/cloud/guard"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
)

// question is what the page asks a person.
type question struct {
	Name, Email, Host string
	// Here says that the tool runs on the person's own computer.
	Here bool
	// Everything says that the person sees everybody and all projects.
	Everything       bool
	People, Projects string
	Request          string
}

// ask shows what a tool wants. It is asked each time: no yes is remembered.
func (o Options) ask(w http.ResponseWriter, r *http.Request, who people.Subject) {
	a, ok := o.Waiting.of(r)
	if !ok {
		o.Waiting.Over(w)
		show(w, http.StatusBadRequest, "over", nil)
		return
	}
	q, err := o.question(r.Context(), who, a)
	if err != nil {
		o.fail(w, err)
		return
	}
	guard.FormsTo(w, originOf(a.Redirect))
	show(w, http.StatusOK, "consent", q)
}

func (o Options) question(ctx context.Context, who people.Subject, a request) (question, error) {
	name, err := o.Clients.Asking(ctx, a.Client, a.Redirect) // It can be gone since.
	if err != nil {
		return question{}, err
	}
	me, err := o.People.WhoAmI(ctx, who)
	if err != nil {
		return question{}, err
	}
	seen, err := o.People.List(ctx, who, 0, "")
	if err != nil {
		return question{}, err
	}
	in, more, err := o.Projects.List(ctx, who, 0, "")
	if err != nil {
		return question{}, err
	}
	scheme, host, _ := strings.Cut(originOf(a.Redirect), "://")
	return question{
		Name: name, Email: me.Email, Host: host, Here: scheme == "http", Everything: me.PlatformAdmin,
		People: number(len(seen.People), seen.Next != "", "person", "people"), Projects: number(len(in), more != "", "project", "projects"),
		Request: o.Waiting.shown(a, who.Person()),
	}, nil
}

// answer takes the yes or the no of a person, once. Only the request that the page was about
// can be answered, by the person that it named.
func (o Options) answer(w http.ResponseWriter, r *http.Request, who people.Subject) {
	a, ok := o.Waiting.of(r)
	if !ok {
		o.Waiting.Over(w)
		show(w, http.StatusBadRequest, "over", nil)
		return
	}
	said := r.PostFormValue("answer")
	if said != "yes" && said != "no" || !hmac.Equal([]byte(r.PostFormValue("request")), []byte(o.Waiting.shown(a, who.Person()))) {
		show(w, http.StatusConflict, "other", nil) // What waits now has a page of its own.
		return
	}
	// A tool that was removed since hears nothing: its address counts no more.
	if _, err := o.Clients.Asking(r.Context(), a.Client, a.Redirect); err != nil {
		if errors.Is(err, clients.ErrUnknown) {
			o.Waiting.Over(w)
		}
		o.fail(w, err)
		return
	}
	if !o.Waiting.answer(a) {
		o.Waiting.Over(w)
		show(w, http.StatusConflict, "over", nil)
		return
	}
	if said == "no" {
		o.Waiting.Over(w)
		o.sendBack(w, a, url.Values{"error": {"access_denied"}, "error_description": {"the person said no"}})
		return
	}
	code, err := o.Grants.Agree(r.Context(), who, people.Tool{Client: a.Client, Redirect: a.Redirect, Resource: o.resource()}, a.Challenge)
	switch {
	case errors.Is(err, decision.ErrDenied):
		o.Waiting.Over(w)
		o.sendBack(w, a, url.Values{"error": {"access_denied"}, "error_description": {"the person may not let a tool in"}})
	case errors.Is(err, clients.ErrUnknown):
		o.Waiting.Over(w)
		o.fail(w, err)
	case err != nil:
		o.Waiting.unanswered(a) // There is no code, so the person can say yes again.
		o.fail(w, err)
	default:
		o.Waiting.Over(w)
		o.sendBack(w, a, url.Values{"code": {code.Secret}})
	}
}

// originOf is the scheme, the host and the port of an address that was found right.
func originOf(address string) string {
	scheme, rest, _ := strings.Cut(address, "://")
	host, _, _ := strings.Cut(rest, "/")
	return scheme + "://" + host
}

// tool is a line in the list of a person's own tools. Code is empty once the tool has come with
// its code.
type tool struct{ ID, Name, Last, Ends, Code string }

func (o Options) own(w http.ResponseWriter, r *http.Request, who people.Subject) {
	all, err := o.Grants.List(r.Context(), who)
	if err != nil {
		o.fail(w, err)
		return
	}
	out := make([]tool, len(all))
	for i, g := range all {
		name, err := o.Clients.Name(r.Context(), g.Client)
		if err != nil {
			o.fail(w, err)
			return
		}
		out[i] = tool{ID: g.ID, Name: name, Last: day(g.Last), Ends: day(g.Ends)}
		if !g.Code.IsZero() {
			out[i].Code = g.Code.UTC().Format("15:04:05 UTC") // It is at most a minute from now.
		}
	}
	show(w, http.StatusOK, "own", out)
}

// end ends one tool. The list afterwards shows whether it is gone. For a tool that is not
// there, and for one of somebody else, the answer is the same.
func (o Options) end(w http.ResponseWriter, r *http.Request, who people.Subject) {
	err := o.Grants.End(r.Context(), who, r.PostFormValue("tool"))
	if _, field := errors.AsType[decision.FieldError](err); err != nil && !field && !errors.Is(err, decision.ErrDenied) {
		o.fail(w, err)
		return
	}
	seeOther(w, own)
}
