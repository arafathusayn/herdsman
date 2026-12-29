package oauth

import (
	"context"
	"encoding/json"
	"errors"
	"mime"
	"net/http"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/guard"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
)

// token gives a tool its tokens for a code or a renewal token. No mistake ends anything. The
// rules in package people do, when one that was given out comes a second time, and they decide
// that first: so what else is wrong with a request is looked at only after they refused it.
func (o Options) token(w http.ResponseWriter, r *http.Request, _ people.Subject) {
	if !o.Calls.Take(o.Caller(r)) {
		tooMany(w)
		wrongTool(w, http.StatusTooManyRequests, "temporarily_unavailable", "too many requests, try again later")
		return
	}
	if kind, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || kind != "application/x-www-form-urlencoded" {
		wrongTool(w, http.StatusBadRequest, "invalid_request", "the request has to be a form")
		return
	}
	if err := r.ParseForm(); err != nil {
		wrongTool(w, http.StatusBadRequest, "invalid_request", "nobody can read the form")
		return
	}
	f := r.PostForm // What is in the address does not count, because an address gets into logs.
	for _, all := range f {
		if len(all) > 1 {
			wrongTool(w, http.StatusBadRequest, "invalid_request", "a parameter is there twice")
			return
		}
	}
	var tokens people.Tokens
	var err error
	var needed []string
	switch f.Get("grant_type") {
	case "authorization_code":
		needed = []string{"code", "client_id", "redirect_uri", "code_verifier"}
		tokens, err = o.SignIns.Redeem(r.Context(), f.Get("code"), people.Tool{Client: f.Get("client_id"), Redirect: f.Get("redirect_uri"), Resource: f.Get("resource")}, f.Get("code_verifier"))
	case "refresh_token":
		needed = []string{"refresh_token", "client_id"}
		tokens, err = o.SignIns.RenewMCP(r.Context(), f.Get("refresh_token"), f.Get("client_id"), f.Get("resource"))
	case "":
		wrongTool(w, http.StatusBadRequest, "invalid_request", "grant_type is missing")
		return
	default:
		wrongTool(w, http.StatusBadRequest, "unsupported_grant_type", "only authorization_code and refresh_token are supported")
		return
	}
	if err == nil {
		err = o.hold(r.Context(), tokens)
	}
	if err == nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"access_token": tokens.Access, "token_type": "Bearer", "refresh_token": tokens.Renewal,
			"expires_in": int64(tokens.AccessExpires.Sub(tokens.Given) / time.Second),
		})
		return
	}
	if !errors.Is(err, people.ErrNotSignedIn) && !errors.Is(err, people.ErrProofRefused) {
		o.Trouble(err)
		later(w)
		return
	}
	o.Refused(people.ReasonOf(err))
	for _, name := range needed {
		if f.Get(name) == "" {
			wrongTool(w, http.StatusBadRequest, "invalid_request", name+" is missing")
			return
		}
	}
	if f.Get("resource") != o.resource() {
		wrongTool(w, http.StatusBadRequest, "invalid_target", "resource has to be "+o.resource())
		return
	}
	badGrant(w)
}

// hold has the sign-in ended when the tool does not hear of its tokens: what it sent is used
// up, and whoever comes with it again is taken for a thief. The answer is dropped when the
// sign-in ends first.
func (o Options) hold(ctx context.Context, t people.Tokens) error {
	guard.Made(ctx, func(ctx context.Context) {
		if err := o.SignIns.SignOut(ctx, t.Renewal); err != nil {
			o.Trouble(err)
		}
	})
	who, err := o.SignIns.AuthenticateMCP(ctx, t.Access, o.resource())
	if err != nil {
		return err
	}
	return guard.AnswerFor(ctx, who)
}

// refuseTool writes the refusals of the guard in the words of OAuth.
func refuseTool(w http.ResponseWriter, status int) {
	if status == http.StatusUnauthorized {
		w.Header().Del("WWW-Authenticate")
		badGrant(w)
		return
	}
	later(w)
}

func badGrant(w http.ResponseWriter) {
	wrongTool(w, http.StatusBadRequest, "invalid_grant", "it is not known, over, used, or was made for another request; ask the person again")
}

func later(w http.ResponseWriter) {
	w.Header().Set("Retry-After", "30")
	wrongTool(w, http.StatusServiceUnavailable, "temporarily_unavailable", "not available now, try again later")
}

func wrongTool(w http.ResponseWriter, status int, word, why string) {
	writeJSON(w, status, map[string]string{"error": word, "error_description": why})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	text, err := json.Marshal(v)
	if err != nil {
		http.Error(w, "not available now, try again later", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(text)
}
