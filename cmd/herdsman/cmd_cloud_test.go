package main

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/adapter/googleid"
	"github.com/arafathusayn/herdsman/internal/cloud/adapter/systemclock"
	"github.com/arafathusayn/herdsman/internal/cloud/graph"
	"github.com/arafathusayn/herdsman/internal/cloud/installation"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
	"github.com/arafathusayn/herdsman/internal/cloud/people/peopletest"
	"github.com/arafathusayn/herdsman/internal/cloud/server"
	"github.com/arafathusayn/herdsman/internal/cloud/sqlite"
	"github.com/arafathusayn/herdsman/internal/cloud/sqlite/storetest"
	cloudusage "github.com/arafathusayn/herdsman/internal/cloud/usage"
	"github.com/arafathusayn/herdsman/internal/sys"
	"github.com/arafathusayn/herdsman/sdk/cloud"
	cloudv1beta1 "github.com/arafathusayn/herdsman/sdk/cloud/v1beta1"
	"github.com/arafathusayn/herdsman/sdk/rpc"
)

func init() { sqlite.Calls = storetest.NoNesting }

// Every route of the Cloud and its rule. This list is written by hand: a new route has to
// be added here, where a reviewer sees who may call it.
func TestTheRoutesOfTheCloud(t *testing.T) {
	folder, clock := installation.Folder(filepath.Join(t.TempDir(), "cloud")), systemclock.Clock{}
	path, _ := receiptKey(t)
	key := installation.Key{File: path}
	settings := installation.Settings{Address: "https://cloud.example.org", ClientID: "1-a.apps.googleusercontent.com", Domain: "example.org", FirstAdmin: "ada@example.org"}
	if _, err := folder.Make(t.Context(), settings, key, cloudStore(clock)); err != nil {
		t.Fatal(err)
	}
	settings, store, err := folder.Open(t.Context(), key, cloudStore(clock))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	log := slog.New(slog.DiscardHandler)
	work, err := startUsage(t.Context(), store, people.StartTime(clock), clock.Elapsed(), sys.BootName, log)
	if err != nil {
		t.Fatal(err)
	}
	rules := func(browsers people.Site, ai cloudTools) map[string]string {
		t.Helper()
		g, _, err := cloudGuard(t.Context(), settings, store, people.StartTime(clock), googleid.NewKeys(nil, clock.Now), installation.TerminalClient{}, browsers, ai, work, server.NewHealth(nil, log), log)
		if err != nil {
			t.Fatal(err)
		}
		return g.Rules()
	}
	const call, proof = "POST /rpc/herdsman.cloud.v1beta1.", "open: what the call takes is the proof itself"
	want := map[string]string{
		"GET /healthz": "open: a host asks whether the process answers",
		"GET /readyz":  "open: a host asks whether to send requests here",

		call + "DiscoveryService/Describe":    "open: a computer asks which Cloud this is before anybody signs in",
		call + "SessionService/BeginSignIn":   proof,
		call + "SessionService/Exchange":      proof,
		call + "SessionService/Renew":         proof,
		call + "SessionService/Extend":        proof,
		call + "SessionService/SignOut":       proof,
		call + "SessionService/WhoAmI":        "signed in: person.read, rights.read",
		call + "PeopleService/ListPeople":     "signed in: person.read, rights.read",
		call + "PeopleService/EndAccess":      "signed in: person.end_access",
		call + "PeopleService/RemovePerson":   "signed in: person.remove",
		call + "PeopleService/TakeBackPerson": "signed in: person.restore",
		call + "PeopleService/PurgePerson":    "signed in: person.purge",

		call + "PeopleService/GrantPlatformAdmin":  "signed in: platform_admin.grant",
		call + "PeopleService/RevokePlatformAdmin": "signed in: platform_admin.revoke",

		call + "ProjectService/CreateProject":       "signed in: project.create",
		call + "ProjectService/RenameProject":       "signed in: project.change",
		call + "ProjectService/ListProjects":        "signed in: project.read",
		call + "ProjectService/ListMembers":         "signed in: member.read, person.read",
		call + "ProjectService/AddMember":           "signed in: member.add",
		call + "ProjectService/RemoveMember":        "signed in: member.remove",
		call + "ProjectService/AppointProjectAdmin": "signed in: project_admin.appoint",
		call + "ProjectService/DismissProjectAdmin": "signed in: project_admin.remove",
		call + "ProjectService/ListRepositories":    "signed in: repository.read",
		call + "ProjectService/AddRepository":       "signed in: repository.add",
		call + "ProjectService/RemoveRepository":    "signed in: repository.remove",
		call + "ProjectService/ListMyRepositories":  "signed in: repository.read, project.read",

		"POST /v1/logs":                          "usage: usage.send",
		call + "UsageService/ListPeopleUsage":    "signed in: usage.read, usage.total",
		call + "UsageService/ListProjectUsage":   "signed in: usage.read, usage.total",
		call + "UsageService/SendProjectRecords": "signed in: usage.send",

		call + "McpClientService/ListMcpClients":  "signed in: mcp_client.read",
		call + "McpClientService/AddMcpClient":    "signed in: mcp_client.add",
		call + "McpClientService/RemoveMcpClient": "signed in: mcp_client.remove",
	}
	for _, ai := range []cloudTools{{}, {on: true}} { // AI tools need the pages.
		if got := rules(nil, ai); !maps.Equal(got, want) {
			t.Errorf("the routes are %v, want %v", got, want)
		}
	}
	browsers, err := cloudBrowsers(folder, settings, webClientFile(t, webClientID, settings.Address), googleid.NewKeys(nil, clock.Now), people.StartTime(clock))
	if err != nil {
		t.Fatal(err)
	}
	maps.Copy(want, map[string]string{
		"GET /":                 "browser: person.read, rights.read",
		"GET /sign-in":          "page: it is for somebody who is not signed in yet",
		"POST /sign-in":         "page: it is for somebody who is not signed in yet",
		"GET /sign-in/callback": "page: what it takes is the proof itself",
		"POST /sign-out":        "page: a session can be ended by whoever has it, also when it is over",
		"GET /signed-out":       "page: it says only that this browser is not signed in",
		"GET /style.css":        "page: it is the same for everybody",

		"GET /people":                "browser: person.read, rights.read",
		"GET /people/person":         "browser: person.read, rights.read",
		"GET /people/confirm":        "browser: person.read, rights.read",
		"POST /people/end-access":    "browser: person.end_access",
		"POST /people/remove":        "browser: person.remove",
		"POST /people/take-back":     "browser: person.restore",
		"POST /people/make-admin":    "browser: platform_admin.grant",
		"POST /people/dismiss-admin": "browser: platform_admin.revoke",

		"GET /projects":                        "browser: project.read",
		"GET /projects/project":                "browser: project.read, member.read, person.read, repository.read",
		"GET /projects/member":                 "browser: project.read, member.read, person.read",
		"GET /projects/confirm":                "browser: project.read, member.read, person.read, repository.read",
		"POST /projects/create":                "browser: project.create",
		"POST /projects/rename":                "browser: project.change",
		"POST /projects/members/add":           "browser: member.add, person.read",
		"POST /projects/members/remove":        "browser: member.remove",
		"POST /projects/members/make-admin":    "browser: project_admin.appoint",
		"POST /projects/members/dismiss-admin": "browser: project_admin.remove",
		"POST /projects/repositories/add":      "browser: repository.add",
		"POST /projects/repositories/remove":   "browser: repository.remove",

		"GET /usage":          "browser: usage.read, usage.total, person.read, rights.read",
		"GET /usage/people":   "browser: usage.read, usage.total, person.read, rights.read",
		"GET /usage/projects": "browser: usage.read, usage.total, person.read, rights.read, project.read",
	})
	if got := rules(browsers, cloudTools{}); !maps.Equal(got, want) {
		t.Errorf("with browsers the routes are %v, want %v", got, want)
	}
	const about, only = "open: a tool has to learn where to ask, and it holds nothing but addresses", "open: it says only that nothing is here for this method"
	maps.Copy(want, map[string]string{
		"POST /mcp":   "tool: person.read, project.read",
		"GET /mcp":    only,
		"DELETE /mcp": only,

		"GET /.well-known/oauth-protected-resource/mcp": about,
		"GET /.well-known/oauth-authorization-server":   about,
		"POST /oauth/token":                             "open: what it takes is the proof itself",
		"GET /oauth/authorize":                          "page: whoever comes from a tool may not be signed in yet",
		"GET /oauth/consent":                            "browser: person.read, rights.read, project.read, with the cookie __Host-herdsman-tool",
		"POST /oauth/consent":                           "browser: mcp_grant.make, with the cookie __Host-herdsman-tool",
		"GET /ai-tools":                                 "browser: mcp_grant.read",
		"POST /ai-tools/end":                            "browser: mcp_grant.end",
	})
	if got := rules(browsers, cloudTools{on: true}); !maps.Equal(got, want) {
		t.Errorf("with AI tools the routes are %v, want %v", got, want)
	}
}

// startedCloud is an installation whose computer has this clock and names its boots like that.
func startedCloud(t *testing.T, folder string, clock people.Clock, boot func() (string, error)) (*sqlite.Store, *cloudusage.Projects) {
	t.Helper()
	now := people.StartTime(clock)
	o := cloudStore(now)
	o.ReceiptKey = bytes.Repeat([]byte{7}, 32)
	if _, err := os.Stat(filepath.Join(folder, "db")); err != nil {
		if _, err := sqlite.Init(t.Context(), folder, o); err != nil {
			t.Fatal(err)
		}
	}
	store, err := sqlite.Open(t.Context(), folder, o)
	if err != nil {
		t.Fatal(err)
	}
	work, err := startUsage(t.Context(), store, now, clock.Elapsed(), boot, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	return store, work
}

// The clock of the machine is corrected by some seconds while the Cloud runs. A change of
// rights after that has a date from the same time as the work, so work still counts.
func TestACorrectedClockDoesNotStopTheRecords(t *testing.T) {
	clock := new(peopletest.Clock)
	clock.Correct(time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC).Sub(clock.Now()))
	store, work := startedCloud(t, t.TempDir(), clock, sys.BootName)
	defer store.Close()
	clock.Correct(20 * time.Second)
	clock.Add(time.Second)
	if err := store.Write(t.Context(), func(tx sqlite.Tx) error { return tx.AddNode(graph.Node{ID: "project_a", Kind: "project"}) }); err != nil {
		t.Fatal(err)
	}
	clock.Add(time.Second)
	if _, err := work.Sample(t.Context()); err != nil {
		t.Errorf("after a correction: %v", err)
	}
	clock.Correct(10 * time.Minute)
	if _, err := work.Sample(t.Context()); !errors.Is(err, people.ErrClock) {
		t.Errorf("after a jump: %v", err)
	}
}

// Somebody corrects the clock while the Cloud starts, after its time began and before the
// sign-ins are made, and then sets it right. All parts have one time, so people sign in.
func TestACorrectionWhileTheCloudStarts(t *testing.T) {
	folder, clock := installation.Folder(filepath.Join(t.TempDir(), "cloud")), new(peopletest.Clock)
	clock.Correct(time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC).Sub(clock.Now()))
	path, _ := receiptKey(t)
	key, now, log := installation.Key{File: path}, people.StartTime(clock), slog.New(slog.DiscardHandler)
	settings := installation.Settings{Address: "https://cloud.example.org", ClientID: "1-a.apps.googleusercontent.com", Domain: "example.org", FirstAdmin: "ada@example.org"}
	if _, err := folder.Make(t.Context(), settings, key, cloudStore(now)); err != nil {
		t.Fatal(err)
	}
	settings, store, err := folder.Open(t.Context(), key, cloudStore(now))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	work, err := startUsage(t.Context(), store, now, clock.Elapsed(), sys.BootName, log)
	if err != nil {
		t.Fatal(err)
	}
	clock.Correct(75 * time.Second)
	g, _, err := cloudGuard(t.Context(), settings, store, now, googleid.NewKeys(nil, now.Now), installation.TerminalClient{}, nil, cloudTools{}, work, server.NewHealth(nil, log), log)
	if err != nil {
		t.Fatal(err)
	}
	site := httptest.NewServer(g)
	defer site.Close()
	begin := func() error {
		_, err := cloudv1beta1.NewSessionServiceClient(&http.Client{Transport: &rpc.Transport{Base: http.DefaultTransport}}, site.URL).BeginSignIn(t.Context(), &cloudv1beta1.BeginSignInRequest{})
		return err
	}
	if err := begin(); cloud.CodeOf(err) != cloud.Unavailable || now.Right() == nil {
		t.Errorf("while the clock is wrong: %v", err)
	}
	clock.Correct(-75 * time.Second)
	if err := begin(); err != nil || now.Right() != nil {
		t.Errorf("after it was set right: %v", err)
	}
}

// A container may not be allowed to ask for the name of the boot. The Cloud starts there
// too, and never goes on with the run of the clock from before.
func TestAComputerThatDoesNotNameItsBoots(t *testing.T) {
	clock, folder := new(peopletest.Clock), t.TempDir()
	clock.Correct(time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC).Sub(clock.Now()))
	run, none := "", func() (string, error) { return "a name that is none", errors.New("not a name") }
	for _, boot := range []func() (string, error){
		sys.BootName,
		func() (string, error) { return "", errors.New("not allowed") },
		none, none, // The same one twice is no name either.
	} {
		store, work := startedCloud(t, folder, clock, boot)
		clock.Add(time.Second)
		if err := store.Write(t.Context(), func(tx sqlite.Tx) error { return tx.AddNode(graph.Node{ID: "project_" + run, Kind: "project"}) }); err != nil {
			t.Fatal(err)
		}
		clock.Add(time.Second)
		sample, err := work.Sample(t.Context())
		if err != nil || sample.Clock == "" || sample.Clock == run {
			t.Errorf("the run is %q after %q, %v", sample.Clock, run, err)
		}
		run = sample.Clock
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestTheLogSaysOfWhatAnErrorIsMade(t *testing.T) {
	secret := errors.New("ada@example.org")
	got := kindOf(fmt.Errorf("a: %w", errors.Join(secret, &fs.PathError{Err: syscall.ENOSPC})))
	if want := "*fmt.wrapError of *errors.joinError of (*errors.errorString, *fs.PathError of syscall.Errno)"; got != want {
		t.Errorf("%q, want %q", got, want)
	}
}

// Whoever reads the log sees whether a person at a page or an AI tool had the trouble.
func TestTheLogNamesWhoHadATrouble(t *testing.T) {
	var out bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&out, nil))
	pages, asks, calls := cloudPages(nil, nil, nil, nil, log), cloudToolAccess(log), cloudToolCalls(log)
	for _, x := range []struct {
		do   func()
		want string
	}{
		{func() { pages.Refused(people.BadProof) }, "a sign-in with a browser was refused"},
		{func() { pages.Trouble(io.EOF) }, "a page was not answered"},
		{func() { asks.Refused(people.OtherTool) }, "an AI tool got no tokens"},
		{func() { asks.Trouble(io.EOF) }, "a request to let an AI tool in was not answered"},
		{func() { calls.Trouble(io.EOF) }, "a call of an AI tool was not answered"},
	} {
		out.Reset()
		if x.do(); !strings.Contains(out.String(), `"msg":"`+x.want+`"`) {
			t.Errorf("want %q, the log says %s", x.want, &out)
		}
	}
}

// A folder of an earlier build has no organisation. Whoever serves it hears what to do.
func TestAnInstallationWithoutAnOrganisation(t *testing.T) {
	folder, clock := t.TempDir(), systemclock.Clock{}
	o := cloudStore(clock)
	o.ReceiptKey = bytes.Repeat([]byte{7}, 32)
	if _, err := sqlite.Init(t.Context(), folder, o); err != nil {
		t.Fatal(err)
	}
	store, err := sqlite.Open(t.Context(), folder, o)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	settings := installation.Settings{Address: "https://cloud.example.org", ClientID: "1-a.apps.googleusercontent.com", Domain: "example.org"}
	log := slog.New(slog.DiscardHandler)
	_, _, err = cloudGuard(t.Context(), settings, store, people.StartTime(clock), googleid.NewKeys(nil, clock.Now), installation.TerminalClient{}, nil, cloudTools{}, nil, server.NewHealth(nil, log), log)
	if err == nil || !strings.Contains(err.Error(), "make a new installation in another folder with herdsman cloud init") {
		t.Error(err)
	}
}

func cloudOptions(folder, key string) []string {
	return []string{"--folder", folder, "--receipt-key-file", key}
}

var cloudSettings = []string{"--url", "https://cloud.example.org", "--client-id", "1-a.apps.googleusercontent.com", "--domain", "example.org", "--first-admin", "ada@example.org"}

func receiptKey(t *testing.T) (path, text string) {
	t.Helper()
	path, text = filepath.Join(t.TempDir(), "key"), base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32))
	if err := os.WriteFile(path, []byte(text+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path, text
}

func TestCloudRefusesABadCall(t *testing.T) {
	key, _ := receiptKey(t)
	folder := filepath.Join(t.TempDir(), "cloud")
	whole := cloudOptions(folder, key)
	for name, c := range map[string]struct {
		args []string
		want string
	}{
		"no verb":          {nil, "usage: herdsman cloud init"},
		"unknown verb":     {[]string{"fly"}, "usage: herdsman cloud init"},
		"no folder":        {[]string{"serve", "--receipt-key-file", key}, "--folder is needed"},
		"no file":          {append([]string{"export"}, whole...), "--out is needed"},
		"no backup file":   {[]string{"backup", "--folder", folder, "--backup-key-file", key}, "--out is needed"},
		"no backup key":    {[]string{"backup", "--folder", folder, "--out", "x"}, "--backup-key-file is needed"},
		"nothing to put":   {append([]string{"restore", "--backup-key-file", key}, whole...), "--from is needed"},
		"no key to open":   {append([]string{"restore", "--from", "x"}, whole...), "--backup-key-file is needed"},
		"nobody to repeat": {append([]string{"restore", "--from", "x", "--backup-key-file", key}, whole...), "--admin is needed"},
		"no zone":          {append([]string{"restore", "--from", "x", "--backup-key-file", key, "--admin", "a", "--time", "2026-12-31T10:05:00"}, whole...), "--time has to look like"},
		"no time":          {append([]string{"restore", "--from", "x", "--backup-key-file", key, "--admin", "a", "--time", ""}, whole...), "--time has to look like"},
		"open with what":   {[]string{"open", "--folder", folder}, "one of --receipt-key-file"},
		"no receipt key":   {[]string{"restore", "--folder", folder, "--from", "x", "--backup-key-file", key}, "one of --receipt-key-file"},
		"the wrong key":    {append([]string{"backup", "--out", "x", "--backup-key", "hunter2"}, whole...), "unknown or incomplete options"},
		"no web client":    {append([]string{"serve", "--web-client-file", ""}, whole...), "--web-client-file needs a path"},
		"no client's file": {append([]string{"serve", "--terminal-client-file", ""}, whole...), "--terminal-client-file needs a path"},
		"the secret":       {append([]string{"serve", "--terminal-client-secret", "hunter2"}, whole...), "unknown or incomplete options"},
		"no key":           {[]string{"serve", "--folder", folder}, "one of --receipt-key-file and --receipt-key-fd"},
		"standard input":   {[]string{"serve", "--folder", folder, "--receipt-key-fd", "0"}, "a number from 3 on"},
		"standard error":   {[]string{"init", "--folder", folder, "--receipt-key-fd", "2"}, "a number from 3 on"},
		"below zero":       {[]string{"serve", "--folder", folder, "--receipt-key-fd", "-1"}, "a number from 3 on"},
		"two keys":         {append([]string{"serve", "--receipt-key-fd", "3"}, whole...), "one of --receipt-key-file and --receipt-key-fd"},
		"the key itself":   {[]string{"serve", "--folder", folder, "--receipt-key", "hunter2"}, "unknown or incomplete options"},
		"a word too much":  {append(append([]string{"serve"}, whole...), "hunter2"), "unknown or incomplete options"},
		"no header":        {append(append([]string{"serve"}, whole...), "--behind-proxy", "--caller-header", ""), "a name of 1 to 64 letters"},
		"an odd header":    {append(append([]string{"serve"}, whole...), "--behind-proxy", "--caller-header", "hunter2:"), "a name of 1 to 64 letters"},
		"a header of many": {append(append([]string{"serve"}, whole...), "--behind-proxy", "--caller-header", "x-forwarded-for"), "hold lists"},
		"another one":      {append(append([]string{"serve"}, whole...), "--behind-proxy", "--caller-header=FORWARDED"), "hold lists"},
		"no proxy":         {append(append([]string{"serve"}, whole...), "--caller-header", "X-Real-IP"), "needs --behind-proxy"},
		"missing settings": {append([]string{"init", "--domain", "example.org"}, whole...), "missing: --url, --client-id, --first-admin"},
		"a secret client":  {append(append(append([]string{"init"}, whole...), cloudSettings...), "--client-id", "hunter2"), "the client id is the one from Google"},
	} {
		out, errOut, code := call(t, append([]string{"cloud"}, c.args...)...)
		if code != 2 || out != "" || !strings.Contains(errOut, c.want) || strings.Contains(errOut, "hunter2") {
			t.Errorf("%s: %d %q %q", name, code, out, errOut)
		}
	}
	if _, err := os.Lstat(folder); !errors.Is(err, os.ErrNotExist) {
		t.Error("a bad call made the folder")
	}
}

func TestCloudAsksForWhatIsMissing(t *testing.T) {
	s, out := installation.Settings{Domain: "example.org"}, new(bytes.Buffer)
	in := strings.NewReader("https://cloud.example.org\n 1-a.apps.googleusercontent.com \nada@example.org\n")
	if err := completeCloud(&s, in, out, true); err != nil {
		t.Fatal(err)
	}
	want := installation.Settings{Address: "https://cloud.example.org", ClientID: "1-a.apps.googleusercontent.com", Domain: "example.org", FirstAdmin: "ada@example.org"}
	if s != want || strings.Contains(out.String(), "Domain") {
		t.Errorf("%+v %q", s, out)
	}
	if err := completeCloud(&installation.Settings{}, strings.NewReader("x\n"), out, true); err == nil {
		t.Error("the end of the input was taken as an answer")
	}
}

// cloudProgram is the real program, built from this source.
func cloudProgram(t *testing.T) string {
	t.Helper()
	program := filepath.Join(t.TempDir(), "herdsman")
	if out, err := exec.Command("go", "build", "-o", program, ".").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	return program
}

type cloudRun struct {
	*exec.Cmd
	url string
	log *bytes.Buffer
}

func startCloud(t *testing.T, program string, args ...string) cloudRun {
	t.Helper()
	r := cloudRun{Cmd: exec.Command(program, append([]string{"cloud", "serve", "--listen", "127.0.0.1:0"}, args...)...), log: new(bytes.Buffer)}
	r.Stderr = r.log
	out, err := r.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Process.Kill() })
	line, _ := bufio.NewReader(out).ReadString('\n')
	_, url, ok := strings.Cut(strings.TrimSpace(line), "listens on ")
	if !ok || !strings.Contains(line, "beta") {
		_ = r.Wait()
		t.Fatalf("it says %q\n%s", line, r.log)
	}
	r.url = url
	return r
}

func (r cloudRun) get(t *testing.T, path string) (int, string) {
	t.Helper()
	return r.ask(t, "GET", path)
}

func (r cloudRun) ask(t *testing.T, method, path string) (int, string) {
	t.Helper()
	q, err := http.NewRequest(method, r.url+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	q.Header.Set("Authorization", "Bearer find-me")
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(q)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

// A provider of the key that does not close its end must not hold the program.
func holdsNoStop(t *testing.T, program string, args ...string) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	_, text := receiptKey(t)
	if _, err := w.WriteString(text + "\n"); err != nil {
		t.Fatal(err)
	}
	for _, signal := range []os.Signal{syscall.SIGTERM, os.Interrupt} {
		c := exec.Command(program, append(args, "--receipt-key-fd", "3")...)
		log, err := c.StderrPipe()
		if err != nil {
			t.Fatal(err)
		}
		c.ExtraFiles = []*os.File{r}
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		_, _ = bufio.NewReader(log).ReadString('\n') // It says that it is a beta, and goes on to the key.
		time.Sleep(300 * time.Millisecond)
		if err := c.Process.Signal(signal); err != nil {
			t.Error(args[1], "ended before the signal:", err)
		}
		late := time.AfterFunc(10*time.Second, func() { t.Errorf("%s: %v does not end it", args[1], signal); _ = c.Process.Kill() })
		_ = c.Wait()
		late.Stop()
	}
	r.Close()
}

func TestTheRealProgramServesAnInstallation(t *testing.T) {
	program := cloudProgram(t)
	key, secret := receiptKey(t)
	folder := filepath.Join(t.TempDir(), "cloud")
	where := cloudOptions(folder, key)
	home := t.TempDir()
	t.Setenv("HOME", home)

	if out, err := exec.Command(program, append([]string{"cloud", "serve"}, where...)...).CombinedOutput(); err == nil || !strings.Contains(string(out), "no finished installation") {
		t.Fatalf("it serves nothing: %v\n%s", err, out)
	}
	if out, err := exec.Command(program, "cloud", "serve", "--folder", folder, "--receipt-key-fd", "hunter2").CombinedOutput(); err == nil || strings.Contains(string(out), "hunter2") {
		t.Errorf("it repeats what was given: %v\n%s", err, out)
	}
	initArgs := append(append([]string{"cloud", "init"}, where...), cloudSettings...)
	out, err := exec.Command(program, initArgs...).CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, want := range []string{"beta", "Nothing makes a backup by itself", "herdsman cloud backup --folder", "while the server runs", "Nothing runs yet"} {
		if !strings.Contains(string(out), want) {
			t.Errorf("init does not say %q:\n%s", want, out)
		}
	}
	if strings.Contains(string(out), secret) || strings.Contains(string(out), "ada@") {
		t.Errorf("init says too much:\n%s", out)
	}
	if out, err := exec.Command(program, initArgs...).CombinedOutput(); err == nil || !strings.Contains(string(out), "already") {
		t.Errorf("a second init: %v\n%s", err, out)
	}

	export := append(append([]string{"cloud", "export"}, where...), "--out", filepath.Join(t.TempDir(), "definitions.json"))
	if out, err := exec.Command(program, export...).CombinedOutput(); err != nil || !strings.Contains(string(out), "not a backup") {
		t.Errorf("export: %v\n%s", err, out)
	}
	if out, err := exec.Command(program, export...).CombinedOutput(); err == nil || !strings.Contains(string(out), "there already") {
		t.Errorf("a second export to the same file: %v\n%s", err, out)
	}

	for _, signal := range []os.Signal{syscall.SIGTERM, os.Interrupt} {
		r := startCloud(t, program, where...)
		beside := append(append([]string{"cloud", "export"}, where...), "--out", filepath.Join(t.TempDir(), "beside.json"))
		if out, err := exec.Command(program, beside...).CombinedOutput(); err == nil || !strings.Contains(string(out), "stop it first") {
			t.Errorf("an export beside the server: %v\n%s", err, out)
		}
		for path, want := range map[string]string{"/healthz": "ok\n", "/readyz": "ok\n"} {
			if code, body := r.get(t, path); code != 200 || body != want {
				t.Errorf("%s: %d %q", path, code, body)
			}
		}
		for _, path := range []string{"/", "/find-me", "/rpc/herdsman.daemon.v1.WorktreeService/List"} {
			if code, _ := r.get(t, path); code != 404 {
				t.Errorf("%s: %d", path, code)
			}
		}
		if code, body := r.ask(t, "POST", "/rpc/herdsman.cloud.v1beta1.KiteService/Fly"); code != 501 || !strings.Contains(body, "unimplemented") {
			t.Errorf("a call that is not there: %d %q", code, body)
		}
		// The paths of the exporters are no calls, whether the Cloud has them or not.
		for path, want := range map[string]int{"/v1/logs": 401, "/v1/metrics": 404, "/v1/traces": 404, "/v1/logs/x": 404} {
			if code, body := r.ask(t, "POST", path); code != want || strings.Contains(body, "unimplemented") || strings.Contains(body, "{") {
				t.Errorf("%s: %d %q", path, code, body)
			}
		}
		if err := r.Process.Signal(signal); err != nil {
			t.Fatal(err)
		}
		if err := waitSignalled(t, r.Cmd); err != nil {
			t.Errorf("%v: %v\n%s", signal, err, r.log)
		}
		for _, not := range []string{"find-me", secret, "ada@", "127.0.0.1"} {
			if strings.Contains(r.log.String(), not) {
				t.Errorf("the log has %q:\n%s", not, r.log)
			}
		}
		if !strings.Contains(r.log.String(), `"route":"GET /healthz"`) {
			t.Errorf("the log has no request:\n%s", r.log)
		}
	}
	holdsNoStop(t, program, "cloud", "serve", "--folder", folder, "--listen", "127.0.0.1:0")
	holdsNoStop(t, program, append([]string{"cloud", "init", "--folder", filepath.Join(t.TempDir(), "held")}, cloudSettings...)...)
	if left, err := os.ReadDir(home); err != nil || len(left) > 0 {
		t.Errorf("something was written to the home folder: %v %v", left, err)
	}
}
