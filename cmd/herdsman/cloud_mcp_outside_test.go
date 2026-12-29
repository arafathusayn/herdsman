package main

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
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

// aiTool is a small AI tool that speaks MCP. It knows the address for tools and its client id,
// and finds the rest as the protocol says.
type aiTool struct {
	t               *testing.T
	mcp, id, back   string
	asks, tokens    string // Addresses that it found.
	verifier, state string
	access, renewal string
	secrets         []string
}

func (a *aiTool) do(method, target, kind, body string, header ...string) (int, http.Header, string) {
	a.t.Helper()
	req, err := http.NewRequestWithContext(a.t.Context(), method, target, strings.NewReader(body))
	if err != nil {
		a.t.Fatal(err)
	}
	if kind != "" {
		req.Header.Set("Content-Type", kind)
	}
	for i := 0; i < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	client := http.Client{Timeout: 30 * time.Second}
	res, err := client.Do(req)
	if err != nil {
		a.t.Fatal(err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		a.t.Fatal(err)
	}
	return res.StatusCode, res.Header, string(raw)
}

// ask sends one request in the newest revision.
func (a *aiTool) ask(method, name string) (int, http.Header, string) {
	a.t.Helper()
	const version = "2026-07-28"
	params := map[string]any{"_meta": map[string]any{"io.modelcontextprotocol/protocolVersion": version, "io.modelcontextprotocol/clientCapabilities": map[string]any{}}}
	header := []string{"MCP-Protocol-Version", version, "Mcp-Method", method, "Accept", "application/json, text/event-stream"}
	if name != "" {
		params["name"], params["arguments"] = name, map[string]any{}
		header = append(header, "Mcp-Name", name)
	}
	if a.access != "" {
		header = append(header, "Authorization", "Bearer "+a.access)
	}
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	if err != nil {
		a.t.Fatal(err)
	}
	return a.do("POST", a.mcp, "application/json", string(body), header...)
}

// sees calls a tool and looks for texts in the answer.
func (a *aiTool) sees(what, name string, texts ...string) {
	a.t.Helper()
	status, _, body := a.ask("tools/call", name)
	var got struct {
		Result struct {
			IsError           bool
			StructuredContent json.RawMessage
		}
	}
	if err := json.Unmarshal([]byte(body), &got); err != nil || status != 200 || got.Result.IsError {
		a.t.Errorf("%s: %d %s", what, status, body)
	}
	for _, text := range texts {
		absent := strings.HasPrefix(text, "!")
		if strings.Contains(string(got.Result.StructuredContent), strings.TrimPrefix(text, "!")) == absent {
			a.t.Errorf("%s: %q in %s", what, text, body)
		}
	}
}

func (a *aiTool) seesNothing(what string) {
	a.t.Helper()
	if status, header, body := a.ask("tools/call", "list_people"); status != 401 || !strings.Contains(header.Get("WWW-Authenticate"), "resource_metadata=") || strings.Contains(body, "@") {
		a.t.Errorf("%s: %d %s", what, status, body)
	}
}

// find learns from the refusal of the first request where to ask.
func (a *aiTool) find() {
	a.t.Helper()
	status, header, _ := a.ask("server/discover", "")
	m := regexp.MustCompile(`^Bearer resource_metadata="([^"]+)"$`).FindStringSubmatch(header.Get("WWW-Authenticate"))
	if status != 401 || m == nil {
		a.t.Fatal(status, header)
	}
	var about struct {
		Resource string
		Servers  []string `json:"authorization_servers"`
	}
	if status, _, body := a.do("GET", m[1], "", ""); status != 200 || json.Unmarshal([]byte(body), &about) != nil || about.Resource != a.mcp || len(about.Servers) != 1 {
		a.t.Fatal(status, body)
	}
	var server struct {
		Issuer string
		Asks   string   `json:"authorization_endpoint"`
		Tokens string   `json:"token_endpoint"`
		PKCE   []string `json:"code_challenge_methods_supported"`
	}
	if status, _, body := a.do("GET", about.Servers[0]+"/.well-known/oauth-authorization-server", "", ""); status != 200 || json.Unmarshal([]byte(body), &server) != nil || server.Issuer != about.Servers[0] || len(server.PKCE) != 1 || server.PKCE[0] != "S256" {
		a.t.Fatal(status, body)
	}
	a.asks, a.tokens = server.Asks, server.Tokens
}

// begin gives the address that the tool opens in the browser of its person.
func (a *aiTool) begin(round string) string {
	a.verifier, a.state = strings.Repeat("verifier-"+round+"-", 5), "state-"+round
	sum := sha256.Sum256([]byte(a.verifier))
	a.secrets = append(a.secrets, a.verifier)
	return a.asks + "?" + url.Values{"response_type": {"code"}, "client_id": {a.id}, "redirect_uri": {a.back}, "state": {a.state}, "resource": {a.mcp},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"}}.Encode()
}

// take asks for tokens and gives what is wrong otherwise.
func (a *aiTool) take(form url.Values) string {
	a.t.Helper()
	form.Set("client_id", a.id)
	form.Set("resource", a.mcp)
	_, _, body := a.do("POST", a.tokens, "application/x-www-form-urlencoded", form.Encode())
	var got struct {
		Access  string `json:"access_token"`
		Renewal string `json:"refresh_token"`
		Error   string
	}
	if err := json.Unmarshal([]byte(body), &got); err != nil || (got.Access == "") != (got.Error != "") {
		a.t.Fatal(body)
	}
	if got.Error == "" {
		a.access, a.renewal = got.Access, got.Renewal
		a.secrets = append(a.secrets, got.Access, got.Renewal)
	}
	return got.Error
}

func (a *aiTool) renew() string {
	return a.take(url.Values{"grant_type": {"refresh_token"}, "refresh_token": {a.renewal}})
}

var formMark = regexp.MustCompile(`name="request" value="([^"]+)"`)

// agree answers the question at the page and takes the tokens.
func (a *aiTool) agree(w *browserWindow, page string) {
	a.t.Helper()
	m := formMark.FindStringSubmatch(page)
	if m == nil || !strings.Contains(page, "Let Notes read for you?") {
		a.t.Fatal(page)
	}
	status, header, _ := w.send("POST", w.address+"/oauth/consent", url.Values{"request": {m[1]}, "answer": {"yes"}})
	to, err := url.Parse(header.Get("Location"))
	if err != nil || status != 303 || !strings.HasPrefix(to.String(), a.back+"?") || to.Query().Get("state") != a.state || to.Query().Get("iss") != w.address {
		a.t.Fatal(status, to, err)
	}
	code := to.Query().Get("code")
	a.secrets = append(a.secrets, code)
	if wrong := a.take(url.Values{"grant_type": {"authorization_code"}, "code": {code}, "code_verifier": {a.verifier}}); wrong != "" {
		a.t.Fatal(wrong)
	}
}

// From the registration of a tool to each of its ends, as the tool and a browser see it.
func TestAnAIToolReadsAtTheRealProgram(t *testing.T) {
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
	serve := func(more ...string) cloudRun {
		return startCloud(t, program, append(append(where, "--listen", listen, "--web-client-file", webClientFile(t, webClientID, address)), more...)...)
	}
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

	// Without the option nothing of it is there.
	w := &browserWindow{t: t, google: g, address: address, cookies: map[string]string{}}
	run := serve()
	for _, one := range []string{"POST /mcp", "GET /mcp", "DELETE /mcp", "GET /.well-known/oauth-protected-resource/mcp", "GET /.well-known/oauth-authorization-server", "GET /oauth/authorize", "GET /oauth/consent",
		"POST /oauth/consent", "POST /oauth/token", "GET /ai-tools", "POST /ai-tools/end"} {
		method, path, _ := strings.Cut(one, " ")
		if status, _, _ := w.send(method, address+path); status != 404 {
			t.Errorf("without the option, %s answers %d", one, status)
		}
	}
	stop(run)
	run = serve("--mcp")
	defer func() {
		if t.Failed() {
			t.Logf("the log:\n%s%s", &logs, run.log)
		}
	}()

	// An admin registers the tool. Bob, who is no admin, is in one of two projects.
	ada, bob := g.computer(address, "ada@example.org"), g.computer(address, "bob@example.org")
	ada.enter()
	bobID := bob.enter().GetId()
	g.computer(address, "eve@example.org").enter()
	for _, name := range []string{"Orchard", "Quarry"} {
		p, err := ada.Projects.CreateProject(t.Context(), &cloudv1beta1.CreateProjectRequest{OperationId: cloud.NewOperation(), Name: name})
		if err != nil {
			t.Fatal(err)
		}
		if name == "Orchard" {
			if _, err := ada.Projects.AddMember(t.Context(), &cloudv1beta1.AddMemberRequest{OperationId: cloud.NewOperation(), ProjectId: p.GetProject().GetId(), PersonId: bobID}); err != nil {
				t.Fatal(err)
			}
		}
	}
	const back = "http://127.0.0.1:4567/back"
	registered, err := ada.McpClients.AddMcpClient(t.Context(), &cloudv1beta1.AddMcpClientRequest{OperationId: cloud.NewOperation(), Name: "Notes", RedirectUris: []string{"http://127.0.0.1/back"}})
	if err != nil {
		t.Fatal(err)
	}
	client := registered.GetClient().GetId()
	tool := &aiTool{t: t, mcp: address + "/mcp", id: client, back: back}
	tool.find()

	// The person is not signed in yet, and comes to the question on the way.
	_, _, page := w.send("GET", tool.begin("one"))
	m := formMark.FindStringSubmatch(page)
	if m == nil {
		t.Fatal(page)
	}
	status, to := w.signIn(webClientID, "bob@example.org", "code1", url.Values{"request": {m[1]}})
	if status != 303 || to != "/oauth/consent" {
		t.Fatal(status, to)
	}
	_, _, page = w.send("GET", address+to)
	tool.agree(w, page)
	tool.sees("people", "list_people", "bob@example.org", "!eve@", "!admin")
	tool.sees("projects", "list_projects", "Orchard", "!Quarry")
	if status, _, body := tool.ask("tools/list", ""); status != 200 || !strings.Contains(body, `"list_projects"`) {
		t.Errorf("the tools: %d %s", status, body)
	}
	// Its token opens nothing else.
	if status, _, _ := tool.do("POST", address+"/rpc/herdsman.cloud.v1beta1.PeopleService/ListPeople", "application/json", "{}", "Authorization", "Bearer "+tool.access); status != 401 {
		t.Errorf("the calls of a command answer a tool with %d", status)
	}

	// Its access is short, and it renews it, also after a restart.
	g.pass(10 * time.Minute)
	tool.seesNothing("after ten minutes")
	stop(run)
	run = serve("--mcp")
	if wrong := tool.renew(); wrong != "" {
		t.Fatal(wrong)
	}
	tool.sees("after the renewal", "list_people", "bob@example.org")

	// The person ends it. To sign out does not.
	if status, _, _ := w.send("POST", address+"/sign-out"); status != 303 {
		t.Error("sign-out:", status)
	}
	tool.sees("after the sign-out", "list_people", "bob@example.org")
	if status, _ := w.signIn(webClientID, "bob@example.org", "code2"); status != 303 {
		t.Fatal(status)
	}
	_, _, page = w.send("GET", address+"/ai-tools")
	own := regexp.MustCompile(`name="tool" value="([^"]+)"`).FindStringSubmatch(page)
	if own == nil || !strings.Contains(page, "Notes") {
		t.Fatal(page)
	}
	if status, _, _ := w.send("POST", address+"/ai-tools/end", url.Values{"tool": {own[1]}}); status != 303 {
		t.Error("the end of the tool:", status)
	}
	ended := func(what string) {
		t.Helper()
		tool.seesNothing(what)
		if wrong := tool.renew(); wrong != "invalid_grant" {
			t.Errorf("%s: a renewal gives %q", what, wrong)
		}
	}
	ended("after its end")

	// An admin ends the access of the person, everywhere.
	again := func(round string) {
		t.Helper()
		_, header, page := w.send("GET", tool.begin(round))
		if to := header.Get("Location"); to != "" {
			_, _, page = w.send("GET", address+to)
		}
		tool.agree(w, page)
		tool.sees(round, "list_projects", "Orchard")
	}
	again("two")
	if _, err := ada.People.EndAccess(t.Context(), &cloudv1beta1.EndAccessRequest{OperationId: cloud.NewOperation(), PersonId: bobID}); err != nil {
		t.Fatal(err)
	}
	ended("after the end of the access")
	g.pass(2 * time.Minute)
	if status, _ := w.signIn(webClientID, "bob@example.org", "code3"); status != 303 {
		t.Fatal(status)
	}

	// An admin removes the tool, for everybody.
	again("three")
	if _, err := ada.McpClients.RemoveMcpClient(t.Context(), &cloudv1beta1.RemoveMcpClientRequest{OperationId: cloud.NewOperation(), ClientId: client}); err != nil {
		t.Fatal(err)
	}
	ended("after the removal of the tool")
	if status, header, _ := w.send("GET", tool.begin("four")); status != 400 || header.Get("Location") != "" {
		t.Errorf("a removed tool asks: %d %v", status, header)
	}
	stop(run)

	secrets := append(append(tool.secrets, w.secrets...), ada.AccessToken, bob.AccessToken)
	if text := logs.String(); !strings.Contains(text, "an AI tool got no tokens") || strings.Contains(text, "a sign-in with a browser was refused") {
		t.Error("the log does not say who was refused")
	}
	for _, not := range append(secrets, "@example.org", "state-", client, bobID, "Orchard") {
		if not == "" || strings.Contains(logs.String(), not) {
			t.Errorf("the log has %q", not)
		}
	}
	isNowhere(t, folder, secrets)
}
