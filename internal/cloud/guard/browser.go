package guard

import (
	"errors"
	"net/http"

	"github.com/arafathusayn/herdsman/internal/cloud/people"
)

// SessionCookie is the cookie with the session of a browser. With __Host- a browser takes it
// only from this very host and over HTTPS, so no other subdomain can put one there.
const SessionCookie = "__Host-herdsman-session"

// errElsewhere says that a page of this Cloud did not send the request.
var errElsewhere = errors.New("the request comes from another site")

// pageHeaders are on every answer for a browser, also on a refusal. A page loads its style
// from here and nothing else, runs no script, and is in no frame. Its address, which can have
// a code of the provider in it, goes to no other site. With no-referrer instead, a browser
// would send its own forms with the origin "null".
func pageHeaders() http.Header {
	return http.Header{
		"Content-Security-Policy":      {"default-src 'none'; style-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'"},
		"X-Frame-Options":              {"DENY"},
		"Referrer-Policy":              {"same-origin"},
		"Cross-Origin-Opener-Policy":   {"same-origin"},
		"Cross-Origin-Resource-Policy": {"same-origin"},
	}
}

// fromHere refuses what another site can make a browser send. A browser always names the
// origin of a request that is not a GET, and no page can change that name.
func (g *Guard) fromHere(r *http.Request) error {
	if r.Method == http.MethodGet {
		return nil
	}
	if origins := r.Header.Values("Origin"); len(origins) != 1 || origins[0] != g.home {
		return errElsewhere
	}
	return nil
}

func (g *Guard) identifyBrowser(r *http.Request) (people.Subject, error) {
	if err := g.fromHere(r); err != nil {
		return people.Subject{}, err
	}
	secret, ok := Cookie(r, SessionCookie)
	if _, both := r.Header["Authorization"]; both || !ok {
		return people.Subject{}, errNoCredential
	}
	return g.who.AuthenticateBrowser(r.Context(), secret)
}

// Cookie gives the value of a cookie that is there exactly once. Of two with one name, nobody
// can tell which is the right one.
func Cookie(r *http.Request, name string) (string, bool) {
	all := r.CookiesNamed(name)
	if len(all) != 1 || all[0].Value == "" {
		return "", false
	}
	return all[0].Value, true
}
