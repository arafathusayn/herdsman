package googleid

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/big"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/origin"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
	"github.com/arafathusayn/herdsman/internal/cloud/people/memory"
	"github.com/arafathusayn/herdsman/internal/cloud/people/peopletest"
	"github.com/arafathusayn/herdsman/internal/idtoken"
)

const (
	desktop = "desktop.apps.example"
	web     = "web.apps.example"
	domain  = "example.org"
)

var (
	ctx       = context.Background()
	key, next = newKey(), newKey()
)

func newKey() *rsa.PrivateKey {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	return k
}

type object = map[string]any

func encode(v any) string {
	raw, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(raw)
}

func published(keys map[string]*rsa.PrivateKey) (set idtoken.KeySet) {
	var all []any
	for id, k := range keys {
		all = append(all, object{"kty": "RSA", "use": "sig", "alg": "RS256", "kid": id, "n": base64.RawURLEncoding.EncodeToString(k.N.Bytes()),
			"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(k.E)).Bytes())})
	}
	raw, _ := json.Marshal(object{"keys": all})
	if err := json.Unmarshal(raw, &set); err != nil {
		panic(err)
	}
	return set
}

func claims(now time.Time, change object) object {
	c := object{"iss": Issuer, "sub": "1234567890", "aud": desktop, "azp": desktop, "exp": now.Add(time.Hour).Unix(), "iat": now.Unix(),
		"hd": domain, "email": "ann@example.org", "email_verified": true}
	for name, value := range change {
		if value == nil {
			delete(c, name)
		} else {
			c[name] = value
		}
	}
	return c
}

func sign(k *rsa.PrivateKey, head, body object) string {
	h := object{"alg": "RS256", "kid": "k1", "typ": "JWT"}
	maps.Copy(h, head)
	text := encode(h) + "." + encode(body)
	sum := sha256.Sum256([]byte(text))
	s, err := rsa.SignPKCS1v15(rand.Reader, k, crypto.SHA256, sum[:])
	if err != nil {
		panic(err)
	}
	return text + "." + base64.RawURLEncoding.EncodeToString(s)
}

// google counts how often its keys are fetched.
type google struct {
	keys    map[string]*rsa.PrivateKey
	fresh   time.Duration
	down    bool
	slow    time.Duration
	fetches atomic.Int32
}

func (g *google) fetch(ctx context.Context) (idtoken.KeySet, time.Duration, error) {
	g.fetches.Add(1)
	select {
	case <-time.After(g.slow):
	case <-ctx.Done():
		return idtoken.KeySet{}, 0, ctx.Err()
	}
	if g.down {
		return idtoken.KeySet{}, 0, errors.New("away")
	}
	return published(g.keys), g.fresh, nil
}

func newGoogle() *google {
	return &google{keys: map[string]*rsa.PrivateKey{"k1": key}, fresh: time.Hour}
}

func verifier(t *testing.T, g *google, client string, now func() time.Time) *Verifier {
	t.Helper()
	v, err := New(client, domain, NewKeys(g.fetch, now), now)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// Each row is a good token with one change. The numbers are those of the checklist.
func TestClaims(t *testing.T) {
	now := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
	clock := func() time.Time { return now }
	at := func(d time.Duration) int64 { return now.Add(d).Unix() }
	for _, c := range []struct {
		name   string
		change object
		want   people.Reason
	}{
		{"nothing changed", nil, ""},
		{"V3 the other spelling of Google", object{"iss": "accounts.google.com"}, ""},
		{"V3 another issuer", object{"iss": "https://accounts.evil.test"}, people.BadProof},
		{"V3 the issuer with a slash", object{"iss": Issuer + "/"}, people.BadProof},
		{"V3 the issuer over http", object{"iss": "http://accounts.google.com"}, people.BadProof},
		{"V3 no issuer", object{"iss": nil}, people.BadProof},
		{"V4 another client", object{"aud": "other", "azp": nil}, people.BadProof},
		{"V4 no audience", object{"aud": nil}, people.BadProof},
		{"V4 an empty list", object{"aud": []string{}}, people.BadProof},
		{"V4 a list with ours alone", object{"aud": []string{desktop}}, ""},
		{"V4 ours and a foreign one", object{"aud": []string{desktop, "other"}}, people.BadProof},
		{"V4 ours twice", object{"aud": []string{desktop, desktop}}, people.BadProof},
		{"V5 no party", object{"azp": nil}, ""},
		{"V5 a foreign party", object{"azp": "other"}, people.BadProof},
		{"V5 an empty party", object{"azp": ""}, people.BadProof},
		{"V5 our party with a foreign audience", object{"aud": "other"}, people.BadProof},
		{"V6 ends in a second", object{"exp": at(time.Second)}, ""},
		{"V6 ended inside the tolerance", object{"exp": at(-people.Tolerance + time.Second)}, ""},
		{"V6 ended by the tolerance", object{"exp": at(-people.Tolerance)}, people.Expired},
		{"V6 no end", object{"exp": nil}, people.BadProof},
		{"V6 an end that is no time", object{"exp": 1e300}, people.BadProof},
		{"V6 an end as text", object{"exp": "4000000000"}, people.BadProof},
		{"V7 issued inside the tolerance", object{"iat": at(people.Tolerance)}, ""},
		{"V7 issued in the future", object{"iat": at(people.Tolerance + time.Second), "hd": "example.com"}, people.OtherDomain},
		{"V7 no time of issue", object{"iat": nil}, people.BadProof},
		{"V7 a negative time of issue", object{"iat": -1}, people.BadProof},
		{"V12 no subject", object{"sub": nil}, people.BadProof},
		{"V12 a subject as a number", object{"sub": 5}, people.BadProof},
		{"G1 G2 no domain, a work email", object{"hd": nil}, people.OtherDomain},
		{"G1 another domain", object{"hd": "example.com"}, people.OtherDomain},
		{"G1 a domain that ends like ours", object{"hd": "evil-example.org"}, people.OtherDomain},
		{"G1 a domain under ours", object{"hd": "sub.example.org"}, people.OtherDomain},
		{"G1 a domain that begins like ours", object{"hd": "example.org.evil.test"}, people.OtherDomain},
		{"G1 our domain in capitals", object{"hd": "EXAMPLE.ORG"}, people.OtherDomain},
		{"G2 our domain, another email", object{"email": "ann@elsewhere.test"}, ""},
		{"G4 G5 not verified", object{"email_verified": false}, people.BadProof},
		{"G5 verified as text", object{"email_verified": "true"}, ""},
		{"G5 not verified as text", object{"email_verified": "false"}, people.BadProof},
		{"G5 nothing about it", object{"email_verified": nil}, people.BadProof},
		{"G5 a number", object{"email_verified": 1}, people.BadProof},
		{"G4 no email", object{"email": nil}, people.BadProof},
	} {
		t.Run(c.name, func(t *testing.T) {
			proof, err := verifier(t, newGoogle(), desktop, clock).Verify(ctx, sign(key, nil, claims(now, c.change)))
			if got := people.ReasonOf(err); got != c.want || c.want == "" && err != nil {
				t.Fatalf("got %v (%q), want %q", err, got, c.want)
			}
			if c.want != "" {
				if proof != (people.Proof{}) {
					t.Error("a proof came with a refusal")
				}
				return
			}
			if proof.Issuer != Issuer || proof.Subject != "1234567890" || proof.Client != desktop || proof.Email == "" || proof.Issued.IsZero() || proof.Expires.IsZero() {
				t.Errorf("%+v", proof)
			}
		})
	}
}

// respell changes the bits at the end of the text that mean nothing.
func respell(s string) string {
	const letters = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
	return s[:len(s)-1] + string(letters[strings.IndexByte(letters, s[len(s)-1])^1])
}

// Google signed a token of the future, so our clock is behind. That is no fault of the
// person, whose computer would stop sending after a refusal.
func TestV7AWrongClockOfOursIsNoRefusal(t *testing.T) {
	now := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
	token := sign(key, nil, claims(now.Add(people.Tolerance+time.Second), nil))
	proof, err := verifier(t, newGoogle(), desktop, func() time.Time { return now }).Verify(ctx, token)
	if !errors.Is(err, people.ErrClock) || !errors.Is(err, people.ErrUnavailable) || proof != (people.Proof{}) {
		t.Errorf("%+v, %v", proof, err)
	}
}

func TestSignatures(t *testing.T) {
	now := time.Now()
	good := sign(key, nil, claims(now, nil))
	part := strings.Split(good, ".")
	flip := func(s string) string { // One bit of one byte in the middle.
		raw, _ := base64.RawURLEncoding.DecodeString(s)
		raw[len(raw)/2] ^= 1
		return base64.RawURLEncoding.EncodeToString(raw)
	}
	body := encode(claims(now, nil))
	public, _ := x509.MarshalPKIXPublicKey(&key.PublicKey)
	hs := encode(object{"alg": "HS256", "kid": "k1"}) + "." + body
	mac := hmac.New(sha256.New, public)
	mac.Write([]byte(hs))
	curve, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	es := encode(object{"alg": "ES256", "kid": "k1"}) + "." + body
	sum := sha256.Sum256([]byte(es))
	esSignature, _ := ecdsa.SignASN1(rand.Reader, curve, sum[:])

	for name, token := range map[string]string{
		"V1 a changed payload":                 part[0] + "." + flip(part[1]) + "." + part[2],
		"V1 a changed signature":               part[0] + "." + part[1] + "." + flip(part[2]),
		"V1 the signature in another spelling": part[0] + "." + part[1] + "." + respell(part[2]),
		"V1 no signature":                      part[0] + "." + part[1] + ".",
		"V1 another key under our key's id":    sign(next, nil, claims(now, nil)),
		"V1 the payload of another token":      part[0] + "." + encode(claims(now, object{"sub": "2"})) + "." + part[2],
		"V2 none":                              encode(object{"alg": "none", "kid": "k1"}) + "." + body + ".",
		"V2 none with a good signature":        sign(key, object{"alg": "none"}, claims(now, nil)),
		"V2 HS256 with the public key":         hs + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil)),
		"V2 ES256":                             es + "." + base64.RawURLEncoding.EncodeToString(esSignature),
		"V2 PS256 in the header":               sign(key, object{"alg": "PS256"}, claims(now, nil)),
		"V2 small letters":                     sign(key, object{"alg": "rs256"}, claims(now, nil)),
		"V2 no algorithm":                      sign(key, object{"alg": ""}, claims(now, nil)),
		"V10 no key id":                        sign(key, object{"kid": ""}, claims(now, nil)),
		"a header that has to be understood":   sign(key, object{"crit": []string{"x"}}, claims(now, nil)),
		"padding":                              good + "==",
		"four parts":                           good + "." + part[2],
		"two parts":                            part[0] + "." + part[1],
		"nothing":                              "",
		"a very long one":                      sign(key, nil, claims(now, object{"more": strings.Repeat("x", maxToken)})),
		"one of the Cloud's own":               "hcloud_access_abc",
	} {
		t.Run(name, func(t *testing.T) {
			proof, err := verifier(t, newGoogle(), desktop, time.Now).Verify(ctx, token)
			if people.ReasonOf(err) != people.BadProof || proof != (people.Proof{}) {
				t.Errorf("%+v, %v", proof, err)
			}
			if err != nil && token != "" && strings.Contains(fmt.Sprintf("%v %+v %#v", err, err, err), token) {
				t.Error("the error has the token in it")
			}
		})
	}
	if _, err := verifier(t, newGoogle(), desktop, time.Now).Verify(ctx, good); err != nil {
		t.Error(err)
	}
}

func TestV9KeysAreFetchedSeldom(t *testing.T) {
	unknown := func(i int) string {
		return sign(key, object{"kid": fmt.Sprint("random-", i)}, claims(time.Now(), nil))
	}
	refused := func(t *testing.T, err error, want people.Reason) {
		t.Helper()
		if people.ReasonOf(err) != want || want == "" && err != nil {
			t.Errorf("got %v (%q), want %q", err, people.ReasonOf(err), want)
		}
	}
	run := func(name string, fn func(*testing.T, *google, *Verifier)) {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				g := newGoogle()
				fn(t, g, verifier(t, g, desktop, time.Now))
			})
		})
	}
	good := func(v *Verifier) error {
		_, err := v.Verify(ctx, sign(key, nil, claims(time.Now(), nil)))
		return err
	}
	fetched := func(t *testing.T, g *google, want int32) {
		t.Helper()
		if got := g.fetches.Load(); got != want {
			t.Errorf("%d fetches, want %d", got, want)
		}
	}

	run("a token of no form fetches nothing", func(t *testing.T, g *google, v *Verifier) {
		_, err := v.Verify(ctx, "a.b.c")
		refused(t, err, people.BadProof)
		_, err = v.Verify(ctx, sign(key, object{"kid": ""}, claims(time.Now(), nil)))
		refused(t, err, people.BadProof)
		fetched(t, g, 0)
	})
	run("1000 unknown keys in a minute are one fetch", func(t *testing.T, g *google, v *Verifier) {
		refused(t, good(v), "")
		time.Sleep(gapAfterAnswer)
		token := unknown(1)
		_, err := v.Verify(ctx, token)
		refused(t, err, people.BadProof)
		for range 1000 {
			// Google was not asked about these, so nobody knows.
			if _, err := v.Verify(ctx, token); !errors.Is(err, people.ErrUnavailable) {
				t.Fatal(err)
			}
		}
		fetched(t, g, 2)
		time.Sleep(gapAfterAnswer)
		_, err = v.Verify(ctx, unknown(2))
		refused(t, err, people.BadProof)
		fetched(t, g, 3)
	})
	run("many at once are one fetch", func(t *testing.T, g *google, v *Verifier) {
		g.slow = time.Second
		token := sign(key, nil, claims(time.Now(), nil))
		for range 50 {
			go func() {
				if _, err := v.Verify(ctx, token); err != nil {
					t.Error(err)
				}
			}()
		}
		time.Sleep(2 * time.Second)
		fetched(t, g, 1)
	})
	t.Run("a clock that is set back starts no second fetch", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			g := newGoogle()
			g.slow = time.Second
			var back atomic.Int64
			v := verifier(t, g, desktop, func() time.Time { return time.Now().Add(-time.Duration(back.Load())) })
			token := sign(key, nil, claims(time.Now(), nil))
			for range 2 {
				go func() { _, _ = v.Verify(ctx, token) }()
				synctest.Wait()
				back.Store(int64(time.Second))
			}
			time.Sleep(2 * time.Second)
			fetched(t, g, 1)
		})
	})
	run("a rotated key passes after one fetch", func(t *testing.T, g *google, v *Verifier) {
		refused(t, good(v), "")
		time.Sleep(gapAfterAnswer)
		g.keys = map[string]*rsa.PrivateKey{"k1": key, "k2": next}
		_, err := v.Verify(ctx, sign(next, object{"kid": "k2"}, claims(time.Now(), nil)))
		refused(t, err, "")
		refused(t, good(v), "")
		fetched(t, g, 2)
	})
	run("a key that Google took away does not count for long", func(t *testing.T, g *google, v *Verifier) {
		refused(t, good(v), "")
		g.keys = map[string]*rsa.PrivateKey{"k2": next}
		time.Sleep(g.fresh)
		refused(t, good(v), "") // The first one after the end asks, and does not wait.
		synctest.Wait()
		time.Sleep(gapAfterAnswer)
		refused(t, good(v), people.BadProof)
	})
	run("a slow fetch holds nobody whose key is known", func(t *testing.T, g *google, v *Verifier) {
		refused(t, good(v), "")
		g.slow = 5 * time.Second
		time.Sleep(gapAfterAnswer)
		go func() { _, _ = v.Verify(ctx, unknown(1)) }()
		synctest.Wait()
		begin := time.Now()
		refused(t, good(v), "")
		if waited := time.Since(begin); waited != 0 {
			t.Errorf("it took %v", waited)
		}
		time.Sleep(g.slow)
	})
	run("an outage at the start is no refusal, and ends soon", func(t *testing.T, g *google, v *Verifier) {
		g.down = true
		for range 100 {
			if err := good(v); !errors.Is(err, people.ErrUnavailable) || people.ReasonOf(err) != "" {
				t.Fatal(err)
			}
		}
		fetched(t, g, 1)
		g.down = false
		time.Sleep(gapAfterFailure)
		refused(t, good(v), "")
	})
	run("an outage later leaves the known keys for some hours", func(t *testing.T, g *google, v *Verifier) {
		refused(t, good(v), "")
		g.down = true
		time.Sleep(g.fresh + keptOver - time.Second)
		refused(t, good(v), "")
		synctest.Wait()
		if _, err := v.Verify(ctx, unknown(1)); !errors.Is(err, people.ErrUnavailable) {
			t.Error("nobody can tell whether that key is a new one:", err)
		}
		time.Sleep(time.Second)
		if err := good(v); !errors.Is(err, people.ErrUnavailable) {
			t.Error(err)
		}
	})
	run("an answer without a usable key keeps the old ones", func(t *testing.T, g *google, v *Verifier) {
		refused(t, good(v), "")
		g.keys = nil
		time.Sleep(g.fresh)
		refused(t, good(v), "")
		synctest.Wait()
		refused(t, good(v), "")
	})
	run("Google's word on how long is kept between two limits", func(t *testing.T, g *google, v *Verifier) {
		g.fresh = 0
		refused(t, good(v), "")
		time.Sleep(leastFresh - time.Second)
		refused(t, good(v), "")
		synctest.Wait()
		fetched(t, g, 1)
		g.fresh = 1000 * time.Hour
		time.Sleep(time.Second)
		refused(t, good(v), "")
		synctest.Wait()
		fetched(t, g, 2)
		time.Sleep(mostFresh)
		refused(t, good(v), "")
		synctest.Wait()
		fetched(t, g, 3)
	})
	run("somebody who hangs up does not stop the fetch for the others", func(t *testing.T, g *google, v *Verifier) {
		g.slow = time.Second
		gone, cancel := context.WithCancel(ctx)
		cancel()
		if _, err := v.Verify(gone, sign(key, nil, claims(time.Now(), nil))); !errors.Is(err, people.ErrUnavailable) {
			t.Error(err)
		}
		refused(t, good(v), "")
		fetched(t, g, 1)
	})
	run("a Google that never answers is given up", func(t *testing.T, g *google, v *Verifier) {
		g.slow = 1000 * time.Hour
		begin := time.Now()
		if err := good(v); !errors.Is(err, people.ErrUnavailable) || time.Since(begin) != fetchTimeout {
			t.Error(err, time.Since(begin))
		}
	})
}

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestV10KeysComeFromOneAddress(t *testing.T) {
	var asked []string
	answer := func(status int, header http.Header, body []byte) http.Client {
		return http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
			asked = append(asked, r.URL.String())
			return &http.Response{StatusCode: status, Header: header, Body: io.NopCloser(bytes.NewReader(body)), Request: r}, nil
		})}
	}
	set, err := json.Marshal(published(map[string]*rsa.PrivateKey{"k1": key}))
	if err != nil {
		t.Fatal(err)
	}
	keys := NewKeys(Published(answer(200, http.Header{"Cache-Control": {"public, max-age=19800, must-revalidate"}}, set)), time.Now)
	v, err := New(desktop, domain, keys, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	head := object{"jku": "https://evil.test/keys", "x5u": "https://evil.test/cert", "jwk": object{"kty": "RSA"}}
	if _, err := v.Verify(ctx, sign(key, head, claims(time.Now(), nil))); err != nil {
		t.Error(err)
	}
	if len(asked) != 1 || asked[0] != "https://www.googleapis.com/oauth2/v3/certs" {
		t.Errorf("asked %v", asked)
	}
	if left := time.Until(keys.freshUntil); left < 5*time.Hour || left > 6*time.Hour {
		t.Errorf("fresh for %v", left)
	}

	asked = nil
	for name, client := range map[string]http.Client{
		"a redirect":     answer(302, http.Header{"Location": {"https://evil.test/keys"}}, set),
		"an error":       answer(500, nil, set),
		"no JSON":        answer(200, nil, []byte("<html>")),
		"a large answer": answer(200, nil, append(set, bytes.Repeat([]byte(" "), maxKeys)...)),
	} {
		if _, _, err := Published(client)(ctx); err == nil {
			t.Errorf("%s is taken", name)
		}
	}
	if len(asked) != 4 {
		t.Errorf("a redirect was followed: %v", asked)
	}
	for header, want := range map[string]time.Duration{"": 0, "no-store": 0, "max-age=x": 0, "max-age=-1": 0, "MAX-AGE=60": time.Minute, "a, max-age=5": 5 * time.Second, "s-maxage=7": 0} {
		if got := maxAge(header); got != want {
			t.Errorf("%q: %v", header, got)
		}
	}
}

func TestNew(t *testing.T) {
	keys := NewKeys(newGoogle().fetch, time.Now)
	for _, c := range []struct {
		client, domain string
		keys           *Keys
		now            func() time.Time
	}{{"", domain, keys, time.Now}, {desktop, "", keys, time.Now}, {desktop, "Example.org", keys, time.Now}, {desktop, " example.org", keys, time.Now}, {desktop, domain, nil, time.Now}, {desktop, domain, keys, nil}} {
		if _, err := New(c.client, c.domain, c.keys, c.now); err == nil {
			t.Errorf("%q %q is taken", c.client, c.domain)
		}
	}
}

// The rules and the check of the tokens together.
func TestWithTheRules(t *testing.T) {
	start := func(t *testing.T) (*peopletest.World, *google) {
		t.Helper()
		w, g := peopletest.NewWorld(t, peopletest.OnMemory(memory.New())), newGoogle()
		w.Verifier = verifier(t, g, desktop, w.Clock.Now)
		w.Restart(w.Fixture)
		return w, g
	}
	t.Run("T1 a hostile server passes a token on", func(t *testing.T) {
		w, _ := start(t)
		evil, err := origin.Parse("https://evil.test")
		if err != nil {
			t.Fatal(err)
		}
		// It gives the computer a real challenge of ours. The computer answers for the
		// address that it was told to use.
		challenge := w.Challenge()
		token := sign(key, nil, claims(w.Clock.Now(), object{"nonce": evil.Nonce(challenge)}))
		_, err = w.Exchange(ctx, challenge, token)
		w.Refused(err, people.BadNonce)
		token = sign(key, nil, claims(w.Clock.Now(), object{"nonce": w.Home.Nonce(challenge)}))
		_, err = w.Exchange(ctx, challenge, token)
		w.OK(err)
	})
	t.Run("R2 V3 a removed person under both spellings of the issuer", func(t *testing.T) {
		for _, pair := range [][2]string{{Issuer, otherIssuer}, {otherIssuer, Issuer}} {
			w, _ := start(t)
			who, err := w.AuthenticateUsage(ctx, sign(key, nil, claims(w.Clock.Now(), object{"iss": pair[0]})))
			w.OK(err)
			w.OK(w.Remove(ctx, who.Person()))
			w.Clock.Add(10 * time.Minute)
			for _, issuer := range pair {
				_, err = w.AuthenticateUsage(ctx, sign(key, nil, claims(w.Clock.Now(), object{"iss": issuer, "email": "new@example.org"})))
				w.Refused(err, people.PersonRemoved)
				challenge := w.Challenge()
				_, err = w.Exchange(ctx, challenge, sign(key, nil, claims(w.Clock.Now(), object{"iss": issuer, "nonce": w.Home.Nonce(challenge)})))
				w.Refused(err, people.PersonRemoved)
			}
		}
	})
	t.Run("new keys cannot be had: a fresh proof under a known key moves the mark, and nothing else does", func(t *testing.T) {
		w, g := start(t)
		g.fresh = 12 * time.Hour
		challenge := w.Challenge()
		have, err := w.Exchange(ctx, challenge, sign(key, nil, claims(w.Clock.Now(), object{"nonce": w.Home.Nonce(challenge)})))
		w.OK(err)
		g.down = true
		at := func(d time.Duration) string { // The computer still gets tokens from Google.
			w.Clock.Add(d)
			return sign(key, nil, claims(w.Clock.Now(), nil))
		}
		first := have.Mark
		token := at(12*time.Hour + time.Minute)
		stale := sign(key, nil, claims(w.Clock.Now().Add(-5*time.Minute-time.Second), nil))
		have, err = w.Renew(ctx, have.Renewal)
		w.OK(err)
		_, err = w.Extend(ctx, have.Renewal, stale)
		w.Refused(err, people.OldProof)
		if !errors.Is(err, people.ErrProofRefused) {
			t.Error(err)
		}
		if !have.Mark.Equal(first) {
			t.Errorf("the mark moved without a fresh proof: %v", have.Mark)
		}
		have, err = w.Extend(ctx, have.Renewal, token)
		w.OK(err)
		second := w.Clock.Now().Truncate(time.Second).Add(24 * time.Hour)
		if !have.Mark.Equal(second) {
			t.Errorf("mark %v, want %v", have.Mark, second)
		}
		// Now the known key is too old as well.
		_, err = w.Extend(ctx, have.Renewal, at(6*time.Hour))
		if !errors.Is(err, people.ErrUnavailable) || people.ReasonOf(err) != "" {
			t.Error(err)
		}
		have, err = w.Renew(ctx, have.Renewal)
		w.OK(err)
		if !have.Mark.Equal(second) {
			t.Errorf("the mark moved: %v", have.Mark)
		}
		w.Clock.Add(second.Sub(w.Clock.Now()))
		_, err = w.Renew(ctx, have.Renewal)
		w.Refused(err, people.PastMark)
	})
	t.Run("a wrong clock of ours is an outage at an extension and for usage", func(t *testing.T) {
		for name, off := range map[string]time.Duration{"behind": -2 * time.Minute, "ahead": 3 * time.Hour} {
			for _, restart := range []bool{false, true} {
				if restart && name == "ahead" {
					continue // The token looks as if it had ended, and nothing says otherwise.
				}
				w, _ := start(t)
				challenge := w.Challenge()
				have, err := w.Exchange(ctx, challenge, sign(key, nil, claims(w.Clock.Now(), object{"nonce": w.Home.Nonce(challenge)})))
				w.OK(err)
				w.Clock.Add(time.Hour)
				token := sign(key, nil, claims(w.Clock.Now(), nil))
				w.Clock.Correct(off)
				if restart {
					w.Restart(w.Fixture)
				}
				_, atExtend := w.Extend(ctx, have.Renewal, token)
				_, atUsage := w.AuthenticateUsage(ctx, token)
				for _, err := range []error{atExtend, atUsage} {
					if !errors.Is(err, people.ErrClock) || people.ReasonOf(err) != "" {
						t.Errorf("%s: %v (%s)", name, err, people.ReasonOf(err))
					}
				}
			}
		}
	})
	t.Run("V11 a token of the web client", func(t *testing.T) {
		w, _ := start(t)
		challenge := w.Challenge()
		token := sign(key, nil, claims(w.Clock.Now(), object{"aud": web, "azp": web, "nonce": w.Home.Nonce(challenge)}))
		_, err := w.Exchange(ctx, challenge, token)
		w.Refused(err, people.BadProof)
		_, err = w.AuthenticateUsage(ctx, token)
		w.Refused(err, people.BadProof)
	})
	t.Run("V6 the same token again after its end, with the keys at hand", func(t *testing.T) {
		w, g := start(t)
		g.fresh = 24 * time.Hour
		token := sign(key, nil, claims(w.Clock.Now(), nil))
		_, err := w.AuthenticateUsage(ctx, token)
		w.OK(err)
		w.Clock.Add(time.Hour + people.Tolerance)
		_, err = w.AuthenticateUsage(ctx, token)
		w.Refused(err, people.Expired)
	})
}
