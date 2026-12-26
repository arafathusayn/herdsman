// Package web serves the herdsman web app: a pairing-guarded HTTP server that
// streams herdr state to the browser and runs its actions. The app it serves
// can also be hosted elsewhere and reach this server across origins.
package web

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/arafathusayn/herdsman/internal/afk"
	"github.com/arafathusayn/herdsman/internal/choices"
	"github.com/arafathusayn/herdsman/internal/doctor"
	"github.com/arafathusayn/herdsman/internal/herdr"
	"github.com/arafathusayn/herdsman/internal/route"
	"github.com/arafathusayn/herdsman/internal/secrets"
	"github.com/arafathusayn/herdsman/sdk/rpc"
)

//go:embed all:dist
var dist embed.FS

type Server struct {
	hub     *Hub
	queue   *Queue
	client  Backend
	cfg     Config
	devices *devices
	assets  fs.FS
	// assetInfo indexes the embedded assets by path: their content-hash ETag
	// and, for the types worth it, their gzip form. Handler builds it once
	// and a request only reads the map it finds, so no request compresses an
	// asset or waits on a lock.
	assetInfo atomic.Pointer[map[string]assetEntry]
	// diffSlots bounds how many code diff runs execute git at once.
	diffSlots chan struct{}
	// diffs shares each route's diff between callers and for diffTTL.
	diffMu    sync.Mutex
	diffs     map[string]*diffAnswer
	diffTTL   time.Duration
	artifacts *artifacts
	// catalog lists the harnesses a new route can start.
	catalog *catalogSource
	now     func() time.Time
	// lastActivity is the unix time of the last recorded user action.
	lastActivity atomic.Int64
}

// assetEntry is one embedded asset, as a handler serves it.
type assetEntry struct {
	etag    string
	gzipped []byte // nil when the asset is not worth compressing
}

// Config is what one run of the server is set up with.
type Config struct {
	// Token lets a browser ask to pair; it never grants access by itself.
	Token string
	// Redactor removes known secrets from every response; nil removes none.
	Redactor *secrets.Redactor
	// RefuseAgentStart, when set, is why this server may not start agents.
	RefuseAgentStart string
	// RefuseAgentIn, when set, is asked before an agent starts in a folder:
	// why the policy of that folder forbids it, or "".
	RefuseAgentIn func(folder string) string
	Port          int
	// Hosts names the non-loopback address bound with --host and the names
	// given with --allow-host (a proxy's domain); requests for any other
	// Host are refused.
	Hosts []string
	// Inbox is the private herdsman message folder, or "" for none.
	Inbox string
	// Executable is this herdsman binary (links resolved), which a new
	// route's checkpointer pane runs as `<Executable> checkpointer`; ""
	// turns the checkpointer of a new route off.
	Executable string
	// OnPair shows a pairing code to the person at the terminal.
	OnPair func(PairNotice)
	// OnRotate shows the person at the terminal the links for a new token,
	// after too many wrong codes ended the old one.
	OnRotate func(token string)
	// Choices keeps the picks a started route launched with (A30); nil
	// keeps none.
	Choices *choices.Store
	// GitHub probes the GitHub accounts that can read the repository of a
	// folder (A32), for the form to confirm; nil offers none.
	GitHub func(ctx context.Context, dir string) (doctor.GitHubAccess, error)
	// ActivityFile is where a paired browser's last action (a request that
	// changes something, not the app's own polling) is recorded for
	// `herdsman afk` (A33); "" records nothing.
	ActivityFile string
	// DaemonSocket is the daemon's Unix socket to forward RPC calls to; ""
	// turns the gateway off.
	DaemonSocket string
	// Origins are the exact origins besides this server's own that may call
	// the gateway.
	Origins []string
}

// NewToken returns a random token for one run of the server.
func NewToken() string {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

func NewServer(b Backend, hub *Hub, q *Queue, cfg Config) *Server {
	sub, _ := fs.Sub(dist, "dist")
	if cfg.OnPair == nil {
		cfg.OnPair = func(PairNotice) {}
	}
	if cfg.OnRotate == nil {
		cfg.OnRotate = func(string) {}
	}
	if q != nil {
		q.redactor, q.refuseStart, q.refuseIn = cfg.Redactor, cfg.RefuseAgentStart, cfg.RefuseAgentIn
	}
	return &Server{
		hub: hub, queue: q, client: b, cfg: cfg, devices: newDevices(cfg.Token), assets: sub,
		diffSlots: make(chan struct{}, 2), artifacts: newArtifacts(),
		diffTTL: diffTTL,
		catalog: newCatalogSource(runAgent), now: time.Now,
	}
}

// A paired browser sends its device secret as a bearer token, and a browser
// that is pairing sends its pairing secret in X-Herdsman-Pair. No cookies:
// the app may be served from another origin, and a request without a header
// carries no authority, so another site cannot ride on a paired browser.
func bearer(r *http.Request) string {
	h := r.Header.Get("Authorization")
	if len(h) > 7 && strings.EqualFold(h[:7], "Bearer ") {
		return strings.TrimSpace(h[7:])
	}
	return ""
}

func (s *Server) Handler() http.Handler {
	s.indexAssets()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/session", s.session)
	mux.HandleFunc("GET /api/pair", s.pairStatus)
	mux.HandleFunc("POST /api/pair", s.pair)
	mux.Handle("GET /api/stream", s.auth(http.HandlerFunc(s.stream)))
	mux.Handle("GET /api/pane/{id}", s.auth(http.HandlerFunc(s.pane)))
	mux.Handle("GET /api/route/file", s.auth(http.HandlerFunc(s.routeFile)))
	mux.Handle("GET /api/route/diff", s.auth(http.HandlerFunc(s.routeDiff)))
	mux.Handle("GET /api/route/runstate", s.auth(http.HandlerFunc(s.routeRunState)))
	mux.Handle("POST /api/actions", s.auth(http.HandlerFunc(s.action)))
	// The app's explicit "the user is here" (A33): sent, throttled, from the
	// paired user's own clicks and keys, which may not make any request.
	mux.Handle("POST /api/activity", s.auth(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})))
	mux.Handle("GET /api/artifacts", s.auth(http.HandlerFunc(s.listArtifacts)))
	mux.Handle("POST /api/artifacts/open", s.auth(http.HandlerFunc(s.openArtifact)))
	mux.HandleFunc("GET /artifact/{cap}/{path...}", s.serveArtifact)
	mux.Handle("GET /api/catalog", s.auth(http.HandlerFunc(s.catalogJSON)))
	mux.Handle("GET /api/choices", s.auth(http.HandlerFunc(s.choicesJSON)))
	mux.Handle("POST /api/routes", s.auth(http.HandlerFunc(s.createRoute)))
	mux.Handle("GET /api/routes/inbox", s.auth(http.HandlerFunc(s.inboxState)))
	mux.Handle("GET /api/routes/github", s.auth(http.HandlerFunc(s.githubAccess)))
	mux.Handle("GET /api/messages", s.auth(http.HandlerFunc(s.messages)))
	mux.Handle("GET /api/messages/{box}/{id}", s.auth(http.HandlerFunc(s.messageBody)))
	if s.cfg.DaemonSocket != "" {
		gateway := newGateway(s.cfg.DaemonSocket, s.cfg.Origins, s.devices, s.recordActivity)
		mux.Handle("POST "+rpc.BasePath, gateway)
		mux.Handle("GET "+rpc.BasePath, gateway) // the stream's upgrade
	}
	// Assets are the build's own bytes; a compressed form fed through
	// redaction would be scanned as binary and its holdback could rewrite it.
	// So paths the mux does not name - the app page and every asset - go to
	// their own mux around redaction, under the same host guard, and keep the
	// path cleaning and method rules a mux gives them. Every API, artifact and
	// gateway path still goes through redact(guard(mux)).
	assets := http.NewServeMux()
	assets.HandleFunc("GET /", s.static)
	api := s.redact(mux)
	return s.guard(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !reserved(r.URL.Path) {
			assets.ServeHTTP(w, r)
			return
		}
		api.ServeHTTP(w, r)
	}))
}

// reserved says whether a path belongs to the API, an artifact or the
// gateway: those are always served through the mux and redaction.
func reserved(p string) bool {
	return strings.HasPrefix(p, "/api/") || strings.HasPrefix(p, "/artifact/") || strings.HasPrefix(p, rpc.BasePath)
}

// guard rejects requests whose Host is not a name this server answers to
// (DNS rebinding), answers CORS preflights, and lets any origin read the
// API: every call needs a header secret that only a paired browser holds.
func (s *Server) guard(next http.Handler) http.Handler {
	allowed := map[string]bool{"127.0.0.1": true, "localhost": true, "::1": true}
	for _, h := range s.cfg.Hosts {
		allowed[strings.ToLower(strings.Trim(h, "[]"))] = true
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := r.Host
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		if !allowed[strings.ToLower(strings.Trim(host, "[]"))] {
			http.Error(w, "forbidden host: start herdsman web with --allow-host "+host+" to serve it", http.StatusForbidden)
			return
		}
		h := w.Header()
		if r.Header.Get("Origin") != "" {
			h.Set("Access-Control-Allow-Origin", "*")
			h.Set("Access-Control-Expose-Headers", "ETag")
		}
		if r.Method == http.MethodOptions {
			h.Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
			h.Set("Access-Control-Allow-Headers", "Authorization, Content-Type, If-None-Match, X-Herdsman-Token, X-Herdsman-Pair, "+rpc.HeaderProtocolVersion+", "+rpc.HeaderTimeout)
			h.Set("Access-Control-Max-Age", "600")
			// A public page reaching a loopback or private address (Chrome's
			// private network access) must be let through by the server.
			if r.Header.Get("Access-Control-Request-Private-Network") == "true" {
				h.Set("Access-Control-Allow-Private-Network", "true")
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		if !strings.HasPrefix(r.URL.Path, "/artifact/") {
			h.Set("X-Frame-Options", "DENY")
		}
		next.ServeHTTP(w, r)
	})
}

// auth lets only paired browsers through.
func (s *Server) auth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.devices.isPaired(bearer(r)) {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "this browser is not paired: open the URL that herdsman web printed"})
			return
		}
		if userAction(r) {
			s.recordActivity()
		}
		next.ServeHTTP(w, r)
	})
}

// apiRevision counts what the app can ask of this server. The hosted app comes
// from another build than the server, so it compares this number with the one
// it was built for. Raise it here and in web/src/sdk/index.ts when the app
// starts to need something that older servers do not have.
const apiRevision = 1

type pairState struct {
	Status string `json:"status"` // "paired", "pairing" or "none"
	// Revision is this server's apiRevision; servers from before it send none.
	Revision int    `json:"revision"`
	Error    string `json:"error,omitempty"`
	Left     int    `json:"left,omitempty"`
	Expires  string `json:"expires,omitempty"`
	// Link names the current link: its weblink.Digest, for whoever has the link and
	// asks whether it still works.
	Link string `json:"link,omitempty"`
	// Pair is the secret of a new pairing request, Device the secret of a
	// newly paired browser; each is sent once, to the browser that asked.
	Pair   string `json:"pair,omitempty"`
	Device string `json:"device,omitempty"`
}

// writePair answers a pairing request, always with the revision.
func writePair(w http.ResponseWriter, status int, st pairState) {
	st.Revision = apiRevision
	writeJSON(w, status, st)
}

const oldTokenMessage = "The token in this URL is wrong or from an older run."

// session takes the token from the URL fragment and opens a pairing request:
// the code goes to the terminal, never to the browser.
func (s *Server) session(w http.ResponseWriter, r *http.Request) {
	// A paired browser stays paired whatever link it opens: a wrong or old
	// token must not make it drop its device secret.
	if s.devices.isPaired(bearer(r)) {
		writePair(w, http.StatusOK, pairState{Status: "paired"})
		return
	}
	tok := r.Header.Get("X-Herdsman-Token")
	if !s.devices.validToken(tok) {
		writePair(w, http.StatusUnauthorized, pairState{Status: "none", Error: oldTokenMessage})
		return
	}
	if sec := r.Header.Get("X-Herdsman-Pair"); s.devices.isPending(sec) {
		writePair(w, http.StatusOK, pairState{Status: "pairing"})
		return
	}
	device := describeDevice(r.UserAgent())
	// begin checks the token again under the pairing lock: it may have been
	// replaced since the check above.
	sec, code, expires, err := s.devices.begin(tok, device)
	if errors.Is(err, errOldToken) {
		writePair(w, http.StatusUnauthorized, pairState{Status: "none", Error: oldTokenMessage})
		return
	}
	if err != nil {
		writePair(w, http.StatusTooManyRequests, pairState{Status: "none", Error: err.Error()})
		return
	}
	s.cfg.OnPair(PairNotice{Code: code, Device: device, Remote: remoteIP(r.RemoteAddr), Expires: expires})
	writePair(w, http.StatusOK, pairState{Status: "pairing", Expires: expires.Format(time.RFC3339), Pair: sec})
}

func (s *Server) pairStatus(w http.ResponseWriter, r *http.Request) {
	switch {
	case s.devices.isPaired(bearer(r)):
		writePair(w, http.StatusOK, pairState{Status: "paired"})
	case s.devices.isPending(r.Header.Get("X-Herdsman-Pair")):
		writePair(w, http.StatusOK, pairState{Status: "pairing"})
	default:
		writePair(w, http.StatusOK, pairState{Status: "none", Link: s.devices.link()})
	}
}

// pair checks the code the person typed from the terminal.
func (s *Server) pair(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Code string `json:"code"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&body); err != nil {
		writePair(w, http.StatusBadRequest, pairState{Status: "pairing", Error: "bad request"})
		return
	}
	code := strings.Map(func(c rune) rune {
		if c >= '0' && c <= '9' {
			return c
		}
		return -1
	}, body.Code)
	dev, err := s.devices.confirm(r.Header.Get("X-Herdsman-Pair"), code)
	if err != nil {
		e, _ := errors.AsType[*errPair](err)
		st := pairState{Status: "pairing", Error: err.Error()}
		if e != nil {
			st.Left = e.left
			if e.gone {
				st.Status = "none"
			}
			if e.token != "" {
				// Every link printed so far is dead; paired browsers keep working.
				s.cfg.OnRotate(e.token)
			}
		}
		writePair(w, http.StatusForbidden, st)
		return
	}
	writePair(w, http.StatusOK, pairState{Status: "paired", Device: dev})
}

func (s *Server) stream(w http.ResponseWriter, r *http.Request) {
	if _, ok := w.(http.Flusher); !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	h.Set("Connection", "keep-alive")
	ch, state, entries := s.hub.subscribe()
	defer s.hub.unsubscribe(ch)
	// Each write must reach the browser within streamWriteTimeout: one that
	// stops reading ends its stream, and with it this handler and its
	// buffers, instead of blocking here for good.
	rc := http.NewResponseController(w)
	send := func(f func()) bool {
		_ = rc.SetWriteDeadline(time.Now().Add(streamWriteTimeout))
		f()
		return rc.Flush() == nil
	}
	write := func(event string, data []byte) {
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, data)
	}
	if !send(func() {
		if state != nil {
			write("state", state)
		}
		if entries != nil {
			write("entries", entries)
		}
	}) {
		return
	}
	ping := time.NewTicker(streamPing)
	defer ping.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case m, ok := <-ch:
			if !ok {
				return // dropped as stalled; the browser reconnects to a fresh snapshot
			}
			if !send(func() { write(m.event, m.data) }) {
				return
			}
		case <-ping.C:
			if !send(func() { fmt.Fprint(w, ": ping\n\n") }) {
				return
			}
		}
	}
}

// streamWriteTimeout bounds one write of the live stream; tests shorten it.
var streamWriteTimeout = 30 * time.Second

// streamPing is how often an idle stream sends a comment, so proxies keep it
// open; tests shorten it.
var streamPing = 15 * time.Second

// pane returns the last lines of a pane, with ?format=ansi in color. The
// ETag lets a browser that polls once a second get a bodyless 304 while
// nothing changes; it is over the redacted answer, so it covers every field
// and never depends on a value that is hidden.
func (s *Server) pane(w http.ResponseWriter, r *http.Request) {
	lines, _ := strconv.Atoi(r.URL.Query().Get("lines"))
	if lines <= 0 || lines > 2000 {
		lines = 300
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	q := r.URL.Query()
	read, err := s.client.ReadPane(ctx, r.PathValue("id"), herdr.ReadOptions{
		Lines:   lines,
		ANSI:    q.Get("format") == "ansi",
		Visible: q.Get("source") == "visible",
	})
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	read.Text = s.cfg.Redactor.String(read.Text)
	b, err := json.Marshal(read)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	redacted := s.cfg.Redactor.JSON().String(string(b))
	sum := sha256.Sum256([]byte(redacted))
	etag := `"` + hex.EncodeToString(sum[:8]) + `"`
	w.Header().Set("ETag", etag)
	if r.Header.Get("If-None-Match") == etag {
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = io.WriteString(w, redacted)
}

// routeFile serves one Markdown file from a route folder the hub knows.
// The ETag is over the redacted bytes, so a secret the response carries as
// the marker never changes the tag, and a repeat read is bodyless.
func (s *Server) routeFile(w http.ResponseWriter, r *http.Request) {
	rv := findRoute(s.hub.Current().Routes, r.URL.Query().Get("route"))
	if rv == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown route"})
		return
	}
	b, err := route.ReadFile(rv.Dir, r.URL.Query().Get("path"))
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	// Redacted here, not only by the response writer: the tag must cover the
	// text the browser gets, and only here is it known.
	redacted := s.cfg.Redactor.String(string(b))
	sum := sha256.Sum256([]byte(redacted))
	etag := `"` + hex.EncodeToString(sum[:8]) + `"`
	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", "no-cache")
	if IfNoneMatch(r, etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = io.WriteString(w, redacted)
}

func (s *Server) action(w http.ResponseWriter, r *http.Request) {
	var a Action
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&a); err != nil {
		writeJSON(w, http.StatusBadRequest, Result{Code: "bad_request", Error: err.Error()})
		return
	}
	res := s.queue.Do(r.Context(), a)
	status := http.StatusOK
	switch {
	case res.Code == "needs_force":
		status = http.StatusConflict
	case res.Code == "invalid_action":
		status = http.StatusBadRequest
	case res.Code == codeReadOnly:
		status = http.StatusForbidden
	case !res.OK:
		status = http.StatusBadGateway
	}
	writeJSON(w, status, res)
}

func (s *Server) static(w http.ResponseWriter, r *http.Request) {
	p := strings.TrimPrefix(r.URL.Path, "/")
	if p == "" || strings.HasSuffix(p, "/") {
		p += "index.html"
	}
	if fi, err := fs.Stat(s.assets, p); err != nil {
		p = "index.html" // client-side routes
	} else if fi.IsDir() {
		// A page folder such as docs: its relative links need the slash.
		if _, err := fs.Stat(s.assets, path.Join(p, "index.html")); err == nil {
			to := "./" + path.Base(p) + "/"
			if r.URL.RawQuery != "" {
				to += "?" + r.URL.RawQuery
			}
			http.Redirect(w, r, to, http.StatusMovedPermanently)
			return
		}
		p = "index.html"
	}
	if _, err := fs.Stat(s.assets, "index.html"); err != nil {
		http.Error(w, "web assets are not built into this binary: run `make web` and build again", http.StatusNotFound)
		return
	}
	// Asset names carry no hash, so the browser revalidates every load. The
	// tag is the asset's content hash, which revalidating reads without
	// sending the asset again.
	e, ok := s.asset(p)
	if !ok {
		http.ServeFileFS(w, r, s.assets, p)
		return
	}
	w.Header().Set("Cache-Control", "no-cache")
	if strings.HasSuffix(p, ".html") {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Security-Policy", appPolicy)
	}
	w.Header().Set("ETag", e.etag)
	// This handler runs outside redaction (see Handler): an asset is the
	// build's bytes, not user data, and a compressed form would be scanned as
	// binary. A range request keeps identity bytes, whose offsets it names.
	if e.gzipped != nil && r.Header.Get("Range") == "" && acceptsGzip(r) {
		// A compressed body is another representation, so it gets its own
		// tag; the identity tag stays valid for the bytes it names.
		gzTag := `"` + strings.Trim(e.etag, `"`) + `-gzip"`
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Set("Vary", "Accept-Encoding")
		w.Header().Set("ETag", gzTag)
		if IfNoneMatch(r, gzTag) {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		http.ServeContent(w, r, p, time.Time{}, bytes.NewReader(e.gzipped))
		return
	}
	if e.gzipped != nil {
		// The identity form of an asset that has a compressed one still varies
		// on Accept-Encoding: a cache may not answer one with the other.
		w.Header().Set("Vary", "Accept-Encoding")
	}
	http.ServeFileFS(w, r, s.assets, p)
}

// acceptsGzip says whether the request accepts a gzip-encoded response.
func acceptsGzip(r *http.Request) bool {
	for _, part := range strings.Split(r.Header.Get("Accept-Encoding"), ",") {
		name, params, _ := strings.Cut(strings.TrimSpace(part), ";")
		if !strings.EqualFold(name, "gzip") {
			continue
		}
		q, _ := strings.CutPrefix(strings.TrimSpace(params), "q=")
		return q != "0" && q != "0.0" && q != "0.00" && q != "0.000"
	}
	return false
}

// IfNoneMatch says whether the request's If-None-Match covers etag.
func IfNoneMatch(r *http.Request, etag string) bool {
	for _, tag := range strings.Split(r.Header.Get("If-None-Match"), ",") {
		tag = strings.TrimSpace(tag)
		if tag == "*" || tag == etag || strings.TrimPrefix(tag, "W/") == etag {
			return true
		}
	}
	return false
}

// asset returns the indexed form of one embedded asset: its content hash and
// its compressed form, both read from the index Handler built.
func (s *Server) asset(p string) (assetEntry, bool) {
	if info := s.assetInfo.Load(); info != nil {
		if e, ok := (*info)[p]; ok {
			return e, true
		}
	}
	return assetEntry{}, false
}

// indexAssets builds the index of the embedded assets: each one's
// content-hash ETag and, for the types that gain from it, its gzip form. It
// runs with the handler, so no request compresses an asset; the map is
// published whole, so a request reads one build or none.
func (s *Server) indexAssets() {
	info := map[string]assetEntry{}
	_ = fs.WalkDir(s.assets, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		b, err := fs.ReadFile(s.assets, p)
		if err != nil {
			return nil
		}
		sum := sha256.Sum256(b)
		e := assetEntry{etag: `"` + hex.EncodeToString(sum[:8]) + `"`}
		if compressible(p) {
			var z bytes.Buffer
			zw, _ := gzip.NewWriterLevel(&z, gzip.BestCompression)
			_, _ = zw.Write(b)
			_ = zw.Close()
			if z.Len() < len(b) {
				e.gzipped = z.Bytes()
			}
		}
		info[p] = e
		return nil
	})
	s.assetInfo.Store(&info)
}

// compressible says whether an asset's type gains from gzip.
func compressible(p string) bool {
	switch path.Ext(p) {
	case ".js", ".css", ".svg", ".json", ".map":
		return true
	}
	return false
}

// appPolicy is the app page's content security policy. The app may reach
// another paired server, by HTTP and by its event stream.
const appPolicy = "default-src 'self'; img-src 'self' data:; style-src 'self' 'unsafe-inline'; connect-src 'self' http: https: ws: wss:; frame-src http: https:; base-uri 'none'; frame-ancestors 'none'; form-action 'none'"

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// Listen binds to one address: loopback unless the user names another with
// --host. Port 0 picks a free port.
func Listen(host string, port int) (net.Listener, int, error) {
	ln, err := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		return nil, 0, err
	}
	addr := ln.Addr().(*net.TCPAddr)
	if addr.IP.IsUnspecified() {
		_ = ln.Close()
		return nil, 0, fmt.Errorf("host %q listens on every interface; name the one address to use, such as a LAN or Tailscale IP", host)
	}
	return ln, addr.Port, nil
}

// polled are the GET endpoints the app reads on its own timers; a request to
// any other paired endpoint is the user's action or navigation (A33).
var polled = []string{"/api/stream", "/api/pane/", "/api/route/diff", "/api/routes/inbox", "/api/messages", "/api/artifacts"}

// userAction says whether a paired request is the user's own: a change, or
// a GET outside the polled endpoints (opening New route, a file, a message).
func userAction(r *http.Request) bool {
	if r.Method != http.MethodGet {
		return true
	}
	for _, p := range polled {
		if r.URL.Path == p || (strings.HasSuffix(p, "/") && strings.HasPrefix(r.URL.Path, p)) {
			return false
		}
	}
	// A message body is opened by the user; the message list is polled.
	return true
}

// activityEvery bounds how often the activity file is written.
const activityEvery = 10 * time.Second

// recordActivity writes the time of a user action for `herdsman afk`, at
// most once per activityEvery.
func (s *Server) recordActivity() {
	if s.cfg.ActivityFile == "" {
		return
	}
	now := s.now()
	last := s.lastActivity.Load()
	if now.Unix()-last < int64(activityEvery/time.Second) || !s.lastActivity.CompareAndSwap(last, now.Unix()) {
		return
	}
	if err := afk.WriteWebFile(s.cfg.ActivityFile, now); err != nil {
		log.Printf("herdsman web: cannot record activity: %v", err)
	}
}

// routeRunState pages a route's older run-state lines: up to runStateKept
// lines ending before line index `before`, within the newest route.Window
// records, read backward from the hub's snapshot of the file; a file that
// changed since gives 409 (A24).
func (s *Server) routeRunState(w http.ResponseWriter, r *http.Request) {
	rv := findRoute(s.hub.Current().Routes, r.URL.Query().Get("route"))
	if rv == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown route"})
		return
	}
	before, err := strconv.Atoi(r.URL.Query().Get("before"))
	if err != nil || before < 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "before must be a whole number"})
		return
	}
	before = max(rv.tail.From(), min(before, rv.tail.Total))
	lines, err := rv.tail.Page(before, runStateKept)
	switch {
	case errors.Is(err, route.ErrChanged):
		writeJSON(w, http.StatusConflict, map[string]string{"error": "the route file changed: reload the route"})
		return
	case err != nil:
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "the route file could not be read"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"lines": lines, "older": before - len(lines), "from": rv.tail.From(), "history": rv.tail.History()})
}
