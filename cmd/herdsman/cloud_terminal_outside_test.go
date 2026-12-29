package main

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

const (
	terminalClientID     = "1-a.apps.googleusercontent.com"
	terminalClientSecret = "GOCSPX-hunter3"
)

func terminalClientFile(t *testing.T, kind, id, secret string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "terminal.json")
	if err := os.WriteFile(path, []byte(`{"`+kind+`":{"client_id":"`+id+`","client_secret":"`+secret+`"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// agree waits for the address that the program opens in the browser, and does what a person
// does there.
func (c *adminsComputer) agree(ctx context.Context, opened, email string) {
	var raw []byte
	for err := error(os.ErrNotExist); err != nil; raw, err = os.ReadFile(opened) {
		select {
		case <-ctx.Done():
			return // It opened none.
		case <-time.After(20 * time.Millisecond):
		}
	}
	open, err := url.Parse(string(raw))
	if err != nil || open.Host != "accounts.google.com" {
		c.t.Errorf("it opened %q", raw)
		return
	}
	q := open.Query()
	c.google.email, c.google.nonce = email, q.Get("nonce")
	res, err := http.Get(q.Get("redirect_uri") + "?" + url.Values{"code": {"c"}, "state": q["state"]}.Encode())
	if err != nil {
		c.t.Error(err)
		return
	}
	_ = res.Body.Close()
}

// login runs the real herdsman cloud login without a terminal. The program that opens a browser
// is one of the test. It gives everything that was printed.
func (c *adminsComputer) login(code int, email string, args ...string) string {
	c.t.Helper()
	tools := c.t.TempDir()
	opened := filepath.Join(tools, "opened")
	script := "#!/bin/sh\nprintf %s \"$1\" > '" + opened + ".part' && mv '" + opened + ".part' '" + opened + "'\n"
	for _, name := range []string{"open", "xdg-open"} {
		if err := os.WriteFile(filepath.Join(tools, name), []byte(script), 0o700); err != nil {
			c.t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(c.t.Context(), time.Minute)
	defer cancel()
	agreed := make(chan struct{})
	go func() { defer close(agreed); c.agree(ctx, opened, email) }()
	cmd := exec.CommandContext(ctx, c.program, append([]string{"cloud", "login"}, args...)...)
	cmd.Env = []string{"HOME=" + c.home, "HERDSMAN_PRIVATE_HOME=" + c.private, "PATH=" + tools + ":/usr/bin:/bin"}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	out, _ := cmd.CombinedOutput()
	cancel()
	<-agreed
	if got := cmd.ProcessState.ExitCode(); got != code {
		c.t.Errorf("login %q ended with %d, want %d:\n%s", args, got, code, out)
	}
	return string(out)
}

// From the option of the server to a person who types nothing but the address.
func TestPeopleSignInWithTheAddressAloneToTheRealProgram(t *testing.T) {
	g := newPretendGoogle(t)
	program := g.program()
	t.Setenv("HERDSMAN_CLOUD_TEST", g.folder)
	t.Setenv("HOME", t.TempDir())
	key, _ := receiptKey(t)
	base, listen := t.TempDir(), freePort(t)
	folder, address := filepath.Join(base, "cloud"), "http://"+listen
	where := cloudOptions(folder, key)
	if out, err := exec.Command(program, append(append(append([]string{"cloud", "init"}, where...), cloudSettings...), "--url", address)...).CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	var logs strings.Builder
	serve := func(folder string, more ...string) (stop func()) {
		t.Helper()
		run := startCloud(t, program, append(append(cloudOptions(folder, key), "--listen", listen), more...)...)
		return func() {
			t.Helper()
			if err := run.Process.Signal(syscall.SIGTERM); err != nil {
				t.Fatal(err)
			}
			if err := run.Wait(); err != nil {
				t.Errorf("%v\n%s", err, run.log)
			}
			logs.WriteString(run.log.String())
		}
	}

	good := terminalClientFile(t, "installed", terminalClientID, terminalClientSecret)
	inside := filepath.Join(folder, "terminal.json")
	if err := os.Rename(terminalClientFile(t, "installed", terminalClientID, terminalClientSecret), inside); err != nil {
		t.Fatal(err)
	}
	for name, x := range map[string]struct{ path, want string }{
		"a web client":        {webClientFile(t, webClientID, address), "Desktop app"},
		"named a web client":  {terminalClientFile(t, "web", terminalClientID, terminalClientSecret), "Desktop app"},
		"another client":      {terminalClientFile(t, "installed", webClientID, terminalClientSecret), "another client"},
		"in the installation": {inside, "lies in the folder of the installation"},
		"no file":             {filepath.Join(base, "none"), "cannot be read"},
	} {
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second) // One that serves would never end.
		out, err := exec.CommandContext(ctx, program, append(append([]string{"cloud", "serve"}, where...), "--listen", listen, "--terminal-client-file", x.path)...).CombinedOutput()
		cancel()
		if err == nil || !strings.Contains(string(out), x.want) || strings.Contains(string(out), "hunter") || strings.Contains(string(out), "listens") {
			t.Errorf("%s: %v %s", name, err, out)
		}
	}
	if err := os.Remove(inside); err != nil {
		t.Fatal(err)
	}

	// ask is anybody who can reach the server.
	ask := func(call, body string) string {
		t.Helper()
		res, err := http.Post(address+"/rpc/herdsman.cloud.v1beta1."+call, "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		raw, err := io.ReadAll(res.Body)
		if err != nil || res.StatusCode != http.StatusOK {
			t.Fatalf("%s: %d %s %v", call, res.StatusCode, raw, err)
		}
		return string(raw)
	}
	begin := func(id string) string {
		return ask("SessionService/BeginSignIn", `{"desktopClientId":"`+id+`"}`)
	}

	ada := newAdminsComputer(t, g, program)
	ada.google.secret = terminalClientSecret
	var printed []string
	login := func(code int, want string, more ...string) {
		t.Helper()
		out := ada.login(code, "ada@example.org", append([]string{"--url", address}, more...)...)
		if !strings.Contains(out, want) {
			t.Errorf("login %q lacks %q:\n%s", more, want, out)
		}
		if code != 0 && strings.Contains(out, "admin") != strings.Contains(want, "admin") {
			t.Errorf("login %q blames the wrong one:\n%s", more, out)
		}
		printed = append(printed, out)
	}
	browsers := []string{"--web-client-file", webClientFile(t, webClientID, address)}
	both := append(slices.Clone(browsers), "--terminal-client-file", good)

	stop := serve(folder, browsers...)
	if got := begin(terminalClientID); strings.Contains(got, "ecret") {
		t.Errorf("without the option the answer is %s", got)
	}
	login(1, "there is no terminal to ask at")
	stop()

	stop = serve(folder, both...)
	login(0, "as ada@example.org until")
	ada.run(0, []string{"as ada@example.org until"}, "whoami")
	if got := begin(terminalClientID); !strings.Contains(got, terminalClientSecret) {
		t.Errorf("with the option the answer is %s", got)
	}
	for _, got := range []string{begin(terminalClientID), begin(webClientID), begin(""), ask("DiscoveryService/Describe", "{}")} {
		if strings.Contains(got, webClientSecret) {
			t.Errorf("the secret of the web client is in %s", got)
		}
	}
	for _, got := range []string{begin(webClientID), begin(""), ask("DiscoveryService/Describe", "{}")} {
		if strings.Contains(got, "ecret") {
			t.Errorf("whoever did not ask gets %s", got)
		}
	}
	bad := terminalClientFile(t, "installed", terminalClientID, "GOCSPX-hunter4")
	login(1, "did not take the client or its secret", "--client-file", bad)
	ada.run(0, []string{"as ada@example.org until"}, "whoami")
	stop()

	// The admin replaced the secret at Google and gave the server a wrong file.
	stop = serve(folder, "--terminal-client-file", bad)
	login(1, "the Cloud's admin has to look at the client's file on the server")
	ada.run(0, []string{"as ada@example.org until"}, "whoami")
	login(0, "as ada@example.org until", "--client-file", good)

	// A backup does not have the secret, so a copy that starts without the option gives none.
	keys := filepath.Join(t.TempDir(), "backup.key")
	if err := os.WriteFile(keys, []byte(strings.Repeat("A", 43)+"=\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	copied, restored := filepath.Join(base, "copy"), filepath.Join(base, "restored")
	for _, args := range [][]string{
		{"backup", "--folder", folder, "--backup-key-file", keys, "--out", copied},
		{"restore", "--from", copied, "--folder", restored, "--admin", "ada@example.org", "--backup-key-file", keys, "--receipt-key-file", key},
	} {
		if out, err := exec.Command(program, append([]string{"cloud"}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("%q: %v\n%s", args, err, out)
		}
	}
	stop()
	stop = serve(restored)
	if got := begin(terminalClientID); strings.Contains(got, "ecret") {
		t.Errorf("after a restore the answer is %s", got)
	}
	stop()

	secrets := []string{terminalClientSecret, "GOCSPX-hunter4", webClientSecret}
	for _, secret := range secrets {
		if strings.Contains(logs.String()+strings.Join(printed, "\n"), secret) {
			t.Errorf("%s is in the log or in what was printed", secret)
		}
	}
	isNowhere(t, base, secrets)
	isNowhere(t, ada.private, secrets)
	if !strings.Contains(logs.String(), "BeginSignIn") {
		t.Error("the log does not have the call, so this looked at nothing")
	}
}
