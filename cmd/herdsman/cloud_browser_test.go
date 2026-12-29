package main

import (
	"context"
	"html"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/sdk/cloud"
	cloudv1beta1 "github.com/arafathusayn/herdsman/sdk/cloud/v1beta1"
)

const (
	webClientID     = "2-web.apps.googleusercontent.com"
	webClientSecret = "GOCSPX-hunter2"
	sessionCookie   = "__Host-herdsman-session"
)

func webClientFile(t *testing.T, id, address string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "web.json")
	text := `{"web":{"client_id":"` + id + `","client_secret":"` + webClientSecret + `","redirect_uris":["` + address + `/sign-in/callback"]}}`
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// browserWindow is a browser that shows no page. It keeps the cookies as one does that takes Secure
// ones from this computer.
type browserWindow struct {
	t       *testing.T
	google  *pretendGoogle
	address string
	cookies map[string]string
	secrets []string
}

func (w *browserWindow) send(method, target string, form ...url.Values) (int, http.Header, string) {
	w.t.Helper()
	text := ""
	for _, f := range form {
		text = f.Encode()
	}
	req, err := http.NewRequestWithContext(w.t.Context(), method, target, strings.NewReader(text))
	if err != nil {
		w.t.Fatal(err)
	}
	if text != "" {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if method != http.MethodGet {
		req.Header.Set("Origin", w.address)
	}
	for name, value := range w.cookies {
		req.AddCookie(&http.Cookie{Name: name, Value: value})
	}
	client := http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		w.t.Fatal(err)
	}
	defer res.Body.Close()
	for _, c := range res.Cookies() {
		if w.cookies[c.Name] = c.Value; c.MaxAge < 0 {
			delete(w.cookies, c.Name)
		} else {
			w.secrets = append(w.secrets, c.Value)
		}
	}
	body, err := io.ReadAll(res.Body)
	if err != nil {
		w.t.Fatal(err)
	}
	return res.StatusCode, res.Header, string(body)
}

// signIn goes to Google and back. The token is for this client. The form is that of a page that
// an AI tool led to.
func (w *browserWindow) signIn(client, email, code string, form ...url.Values) (int, string) {
	w.t.Helper()
	_, _, page := w.send("POST", w.address+"/sign-in", form...)
	m := regexp.MustCompile(`content="0;url=([^"]*)"`).FindStringSubmatch(page)
	if m == nil {
		w.t.Fatal(page)
	}
	to, err := url.Parse(html.UnescapeString(m[1]))
	if err != nil || to.Host != "accounts.google.com" || to.Query().Get("client_id") != webClientID || to.Query().Get("redirect_uri") != w.address+"/sign-in/callback" {
		w.t.Fatal(to, err)
	}
	w.google.write("code-"+code, w.google.json(map[string]string{"id_token": w.google.token(client, email, to.Query().Get("nonce"), w.google.key)}))
	w.secrets = append(w.secrets, code, to.Query().Get("state"))
	back := url.Values{"state": {to.Query().Get("state")}, "iss": {"https://accounts.google.com"}, "code": {code}}
	status, header, _ := w.send("GET", w.address+"/sign-in/callback?"+back.Encode())
	return status, header.Get("Location")
}

func (w *browserWindow) isIn(what, email string) {
	w.t.Helper()
	status, _, page := w.send("GET", w.address+"/")
	if in := status == 200 && strings.Contains(page, "<strong>"+email+"</strong>"); in != (email != "") || !in && status != 401 {
		w.t.Errorf("%s: %d %s", what, status, page)
	}
}

func TestPeopleSignInToTheRealProgramWithABrowser(t *testing.T) {
	g := newPretendGoogle(t)
	program := g.program()
	t.Setenv("HERDSMAN_CLOUD_TEST", g.folder)
	t.Setenv("HOME", t.TempDir())
	key, _ := receiptKey(t)
	folder, listen := filepath.Join(t.TempDir(), "cloud"), freePort(t)
	address := "http://" + listen
	where := cloudOptions(folder, key)
	if out, err := exec.Command(program, append(append(append([]string{"cloud", "init"}, where...), cloudSettings...), "--url", address)...).CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	var logs strings.Builder
	stop := func(run cloudRun) {
		t.Helper()
		if err := run.Process.Signal(syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
		if err := run.Wait(); err != nil {
			t.Errorf("%v\n%s", err, run.log)
		}
		logs.WriteString(run.log.String())
	}
	serve := func(more ...string) cloudRun {
		return startCloud(t, program, append(append(where, "--listen", listen), more...)...)
	}

	for name, x := range map[string]struct{ path, want string }{
		"the client for terminals": {webClientFile(t, "1-a.apps.googleusercontent.com", address), "one of their own"},
		"another address":          {webClientFile(t, webClientID, "https://cloud.example.org"), address + "/sign-in/callback"},
		"no file":                  {filepath.Join(t.TempDir(), "none"), "cannot be read"},
		"an empty name":            {"", "needs a path"},
		"AI tools without it":      {"none", "--mcp needs --web-client-file"},
	} {
		option := "--web-client-file"
		if x.path == "none" {
			option, x.path = "--mcp", "--behind-proxy"
		}
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second) // One that serves would never end.
		out, err := exec.CommandContext(ctx, program, append(append([]string{"cloud", "serve"}, where...), "--listen", listen, option, x.path)...).CombinedOutput()
		cancel()
		if err == nil || !strings.Contains(string(out), x.want) || strings.Contains(string(out), "hunter2") || strings.Contains(string(out), "listens") {
			t.Errorf("%s: %v %s", name, err, out)
		}
	}

	w := &browserWindow{t: t, google: g, address: address, cookies: map[string]string{}}
	pages := []string{"GET /", "GET /sign-in", "POST /sign-in", "GET /sign-in/callback", "POST /sign-out", "GET /signed-out", "GET /style.css",
		"GET /people", "POST /people/remove", "GET /projects", "POST /projects/create", "GET /usage", "GET /usage/people"}
	run := serve()
	for _, page := range pages {
		method, path, _ := strings.Cut(page, " ")
		if status, _, _ := w.send(method, address+path); status != 404 {
			t.Errorf("without the option, %s answers %d", page, status)
		}
	}
	stop(run)

	with := []string{"--web-client-file", webClientFile(t, webClientID, address)}
	run = serve(with...)
	defer func() {
		if t.Failed() {
			t.Logf("the log:\n%s%s", &logs, run.log)
		}
	}()
	w.isIn("before", "")
	if status, _ := w.signIn("1-a.apps.googleusercontent.com", "ada@example.org", "code1"); status != 403 {
		t.Errorf("a token for the terminals: %d", status)
	}
	w.isIn("after a token for the terminals", "")
	if status, to := w.signIn(webClientID, "ada@example.org", "code2"); status != 303 || to != "/" {
		t.Fatalf("%d %s", status, to)
	}
	w.isIn("signed in", "ada@example.org")
	asked, err := os.ReadFile(filepath.Join(g.folder, "asked"))
	if err != nil || !strings.HasPrefix(string(asked), "https://oauth2.googleapis.com/token\n") || !strings.Contains(string(asked), "client_secret="+webClientSecret) {
		t.Errorf("%s %v", asked, err)
	}
	stop(run)
	run = serve(with...)
	w.isIn("after a restart", "ada@example.org")

	// The first admin came in with a browser. At a terminal it is the same person, who ends the
	// access everywhere.
	ada := g.computer(address, "ada@example.org")
	me := ada.enter()
	if !me.GetPlatformAdmin() {
		t.Error("ada is no admin")
	}
	if _, err := ada.People.EndAccess(t.Context(), &cloudv1beta1.EndAccessRequest{OperationId: cloud.NewOperation(), PersonId: me.GetId()}); err != nil {
		t.Error(err)
	}
	ada.isIn("after the end", false)
	w.isIn("after the end", "")
	g.pass(2 * time.Minute)
	if status, _ := w.signIn(webClientID, "ada@example.org", "code3"); status != 303 {
		t.Errorf("again: %d", status)
	}
	g.pass(7*time.Hour + 59*time.Minute)
	w.isIn("just before the end of eight hours", "ada@example.org")
	g.pass(2 * time.Minute)
	w.isIn("after eight hours", "")
	if status, _ := w.signIn(webClientID, "ada@example.org", "code4"); status != 303 {
		t.Errorf("once more: %d", status)
	}
	kept := w.cookies[sessionCookie]
	if status, header, _ := w.send("POST", address+"/sign-out"); status != 303 || header.Get("Location") != "/signed-out" || len(w.cookies) != 0 {
		t.Errorf("sign-out: %d", status)
	}
	w.cookies[sessionCookie] = kept
	w.isIn("after the sign-out", "")
	stop(run)

	secrets := append(w.secrets, webClientSecret)
	for _, not := range append(secrets, "@example.org", "sub-of-", me.GetId()) {
		if not == "" || strings.Contains(logs.String(), not) {
			t.Errorf("the log has %q", not)
		}
	}
	isNowhere(t, folder, secrets)
}
