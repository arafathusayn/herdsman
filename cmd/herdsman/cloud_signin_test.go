package main

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io/fs"
	"math/big"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/sdk/cloud"
	cloudv1beta1 "github.com/arafathusayn/herdsman/sdk/cloud/v1beta1"
)

// pretendGoogle signs tokens with a key of its own, and the program under test takes that
// key and its time from the folder. Both are only in a program that is built here.
type pretendGoogle struct {
	t      *testing.T
	folder string
	key    *rsa.PrivateKey
	ahead  time.Duration
}

func newPretendGoogle(t *testing.T) *pretendGoogle {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	g := &pretendGoogle{t: t, folder: t.TempDir(), key: key}
	text := func(n *big.Int) string { return base64.RawURLEncoding.EncodeToString(n.Bytes()) }
	g.write("keys.json", g.json(map[string]any{"keys": []any{map[string]any{
		"kty": "RSA", "use": "sig", "alg": "RS256", "kid": "k1", "n": text(key.N), "e": text(big.NewInt(int64(key.E))),
	}}}))
	g.pass(0)
	return g
}

func (g *pretendGoogle) json(v any) []byte {
	raw, err := json.Marshal(v)
	if err != nil {
		g.t.Fatal(err)
	}
	return raw
}

// write takes the place of a file in one step, because the program reads it at any time.
func (g *pretendGoogle) write(name string, text []byte) {
	g.t.Helper()
	part := filepath.Join(g.folder, name+".part")
	if err := os.WriteFile(part, text, 0o600); err != nil {
		g.t.Fatal(err)
	}
	if err := os.Rename(part, filepath.Join(g.folder, name)); err != nil {
		g.t.Fatal(err)
	}
}

// pass lets time go by for the Cloud and for Google.
func (g *pretendGoogle) pass(d time.Duration) {
	g.t.Helper()
	g.ahead += d
	g.write("ahead", []byte(g.ahead.String()))
}

func (g *pretendGoogle) token(client, email, nonce string, by *rsa.PrivateKey) string {
	now := time.Now().Add(g.ahead)
	name, _, _ := strings.Cut(email, "@")
	part := func(v any) string { return base64.RawURLEncoding.EncodeToString(g.json(v)) }
	text := part(map[string]any{"alg": "RS256", "kid": "k1", "typ": "JWT"}) + "." + part(map[string]any{
		"iss": "https://accounts.google.com", "sub": "sub-of-" + name, "aud": client, "azp": client, "hd": "example.org",
		"email": email, "email_verified": true, "nonce": nonce, "iat": now.Unix(), "exp": now.Add(time.Hour).Unix(),
	})
	sum := sha256.Sum256([]byte(text))
	signature, err := rsa.SignPKCS1v15(rand.Reader, by, crypto.SHA256, sum[:])
	if err != nil {
		g.t.Fatal(err)
	}
	return text + "." + base64.RawURLEncoding.EncodeToString(signature)
}

// program is the real one but for its time and its keys of Google.
func (g *pretendGoogle) program() string {
	g.t.Helper()
	here, err := os.Getwd()
	if err != nil {
		g.t.Fatal(err)
	}
	overlay := filepath.Join(g.t.TempDir(), "overlay.json")
	if err := os.WriteFile(overlay, g.json(map[string]any{"Replace": map[string]string{
		filepath.Join(here, "cloud_outside.go"): filepath.Join(here, "testdata", "cloud", "outside.go.txt"),
	}}), 0o600); err != nil {
		g.t.Fatal(err)
	}
	program := filepath.Join(g.t.TempDir(), "herdsman")
	if out, err := exec.Command("go", "build", "-overlay", overlay, "-o", program, ".").CombinedOutput(); err != nil {
		g.t.Fatalf("%v\n%s", err, out)
	}
	return program
}

// pocket keeps the session of one computer.
type pocket struct{ cloud.Session }

func (p *pocket) Load(context.Context) (cloud.Session, error)   { return p.Session, nil }
func (p *pocket) Save(_ context.Context, s cloud.Session) error { p.Session = s; return nil }

// computer is one with the client of the SDK.
type computer struct {
	*cloud.Client
	*pocket
	t      *testing.T
	google *pretendGoogle
	email  string
}

func (g *pretendGoogle) computer(address, email string) *computer {
	g.t.Helper()
	c := &computer{pocket: &pocket{}, t: g.t, google: g, email: email}
	var err error
	if c.Client, err = cloud.New(cloud.Options{Address: address, Credentials: c.pocket}); err != nil {
		g.t.Fatal(err)
	}
	return c
}

func (c *computer) signIn(by *rsa.PrivateKey) (*cloudv1beta1.Person, error) {
	c.t.Helper()
	settings, challenge, err := c.BeginSignIn(c.t.Context())
	if err != nil {
		c.t.Fatal(err)
	}
	if settings.GetDomain() != "example.org" || settings.GetClientId() != "1-a.apps.googleusercontent.com" || settings.GetIssuer() != "https://accounts.google.com" {
		c.t.Errorf("the settings of the sign-in are %v", settings)
	}
	token := c.google.token(settings.GetClientId(), c.email, cloud.Nonce(c.Address(), challenge), by)
	return c.SignIn(c.t.Context(), challenge, token, "computer-0123456789abcdef")
}

func (c *computer) enter() *cloudv1beta1.Person {
	c.t.Helper()
	person, err := c.signIn(c.google.key)
	if err != nil {
		c.t.Fatalf("%s: %v", c.email, err)
	}
	return person
}

// isIn asks the Cloud who this is.
func (c *computer) isIn(what string, want bool) {
	c.t.Helper()
	me, err := c.WhoAmI(c.t.Context())
	if want && (err != nil || me.GetPerson().GetEmail() != c.email) || !want && cloud.CodeOf(err) != cloud.NotSignedIn {
		c.t.Errorf("%s: %s is %v %v", what, c.email, me.GetPerson().GetId(), err)
	}
}

func freePort(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().String()
}

// From the first command to the end of somebody's access, as the client of the SDK sees
// it from the outside.
func TestPeopleSignInToTheRealProgram(t *testing.T) {
	g := newPretendGoogle(t)
	program := g.program()
	t.Setenv("HERDSMAN_CLOUD_TEST", g.folder)
	t.Setenv("HOME", t.TempDir())
	key, _ := receiptKey(t)
	folder, listen := filepath.Join(t.TempDir(), "cloud"), freePort(t)
	address := "http://" + listen
	where := cloudOptions(folder, key)
	args := append(append([]string{"cloud", "init"}, where...), cloudSettings...)
	if out, err := exec.Command(program, append(args, "--url", address)...).CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	var logs strings.Builder
	run := startCloud(t, program, append(where, "--listen", listen)...)
	stop := func() {
		t.Helper()
		if err := run.Process.Signal(syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
		if err := run.Wait(); err != nil {
			t.Errorf("%v\n%s", err, run.log)
		}
		logs.WriteString(run.log.String())
	}
	defer func() {
		if t.Failed() {
			t.Logf("the log:\n%s%s", &logs, run.log)
		}
	}()
	restart := func() { t.Helper(); stop(); run = startCloud(t, program, append(where, "--listen", listen)...) }
	secrets := []string{}
	note := func(all ...*computer) {
		for _, c := range all {
			secrets = append(secrets, c.AccessToken, c.RenewalToken)
		}
	}

	ada, bob, bobAtHome := g.computer(address, "ada@example.org"), g.computer(address, "bob@example.org"), g.computer(address, "bob@example.org")
	other, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bob.signIn(other); cloud.CodeOf(err) != cloud.ProofRefused {
		t.Fatalf("somebody else signed the token: %v", err)
	}
	if p := ada.enter(); !p.GetPlatformAdmin() {
		t.Fatalf("the first admin is %v", p)
	}
	// A sign-out that the Cloud did not hear counts on this end.
	if left := time.Until(ada.Ends); left > cloudSessionHours*time.Hour || left < cloudSessionHours*time.Hour-time.Minute {
		t.Errorf("the session ends in %v, and a sign-out says %d hours", left, cloudSessionHours)
	}
	id := bob.enter().GetId()
	if again := bobAtHome.enter(); again.GetId() != id || again.GetPlatformAdmin() {
		t.Errorf("bob is %v on another computer", again)
	}
	note(ada, bob, bobAtHome)
	list := func(c *computer) (emails []string) {
		t.Helper()
		page, err := c.People.ListPeople(t.Context(), &cloudv1beta1.ListPeopleRequest{})
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range page.GetPeople() {
			emails = append(emails, p.GetEmail()+" "+strings.TrimPrefix(p.GetState().String(), "PERSON_STATE_"))
		}
		return emails
	}
	if all, own := list(ada), list(bob); len(all) != 2 || len(own) != 1 || own[0] != "bob@example.org ACTIVE" {
		t.Errorf("ada sees %v and bob sees %v", all, own)
	}
	if _, err := bob.People.EndAccess(t.Context(), &cloudv1beta1.EndAccessRequest{OperationId: cloud.NewOperation(), PersonId: ada.PersonID}); cloud.CodeOf(err) != cloud.Denied {
		t.Errorf("bob ends the access of ada: %v", err)
	}

	// Ada makes bob an admin and takes the role back. The last one keeps it.
	role := func(change func(string) error, person string, want cloud.Code) {
		t.Helper()
		if err := change(person); cloud.CodeOf(err) != want || err != nil && want == "" {
			t.Errorf("%v, want %q", err, want)
		}
	}
	grant := func(person string) error {
		_, err := ada.People.GrantPlatformAdmin(t.Context(), &cloudv1beta1.GrantPlatformAdminRequest{OperationId: cloud.NewOperation(), PersonId: person})
		return err
	}
	revoke := func(person string) error {
		_, err := ada.People.RevokePlatformAdmin(t.Context(), &cloudv1beta1.RevokePlatformAdminRequest{OperationId: cloud.NewOperation(), PersonId: person})
		return err
	}
	role(revoke, ada.PersonID, cloud.LastPlatformAdmin)
	role(grant, id, "")
	if all := list(bob); len(all) != 2 {
		t.Errorf("bob is an admin and sees %v", all)
	}
	role(revoke, id, "")
	if own := list(bob); len(own) != 1 {
		t.Errorf("bob is no admin any more and sees %v", own)
	}

	// A sign-in outlives the process, and not its 24 hours.
	restart()
	ada.isIn("after a restart", true)
	before := ada.Session
	g.pass(time.Hour)
	ada.isIn("after an hour", true)
	if ada.AccessToken == before.AccessToken || ada.RenewalToken == before.RenewalToken {
		t.Error("an hour later nothing was renewed")
	}
	note(ada)
	g.pass(22*time.Hour + 50*time.Minute)
	ada.isIn("just before the end of the day", true)
	bob.isIn("just before the end of the day", true)
	g.pass(20 * time.Minute)
	for _, c := range []*computer{ada, bob, bobAtHome} {
		c.isIn("after 24 hours", false)
	}
	restart()
	bob.isIn("after 24 hours and a restart", false)
	for _, c := range []*computer{ada, bob, bobAtHome} {
		c.enter()
		c.isIn("after another sign-in", true)
	}
	note(ada, bob, bobAtHome)

	// A new token of Google, without a nonce as after a refresh, gives another day.
	another := func(c *computer) error {
		return c.Extend(t.Context(), g.token("1-a.apps.googleusercontent.com", c.email, "", g.key))
	}
	g.pass(13 * time.Hour)
	for _, c := range []*computer{ada, bob, bobAtHome} {
		used := c.RenewalToken
		if err := another(c); err != nil {
			t.Fatalf("another day for %s: %v", c.email, err)
		}
		if left := time.Until(c.Ends); c.RenewalToken == used || left < 23*time.Hour { // It was 11 hours.
			t.Errorf("%s has %v left", c.email, left)
		}
	}
	note(ada, bob, bobAtHome)
	restart()
	g.pass(12 * time.Hour)
	for _, c := range []*computer{ada, bob, bobAtHome} {
		c.isIn("on the second day", true)
	}
	note(ada, bob, bobAtHome)

	// One order ends every session at once, and stays after a restart.
	order := &cloudv1beta1.EndAccessRequest{OperationId: cloud.NewOperation(), PersonId: id}
	if _, err := ada.People.EndAccess(t.Context(), order); err != nil {
		t.Fatal(err)
	}
	bob.isIn("after the end", false)
	bobAtHome.isIn("after the end", false)
	if err := another(bobAtHome); cloud.CodeOf(err) != cloud.NotSignedIn {
		t.Errorf("another day after the end: %v", err)
	}
	ada.isIn("after the end of another", true)
	restart()
	bob.isIn("after the end and a restart", false)
	if _, err := ada.People.EndAccess(t.Context(), order); err != nil {
		t.Errorf("the same order after a restart: %v", err)
	}
	g.pass(2 * time.Minute)
	bob.enter()
	if _, err := ada.People.EndAccess(t.Context(), order); err != nil {
		t.Error(err)
	}
	bob.isIn("after an old order came again", true)

	// Who was removed stays out until an admin takes them back.
	if _, err := ada.People.RemovePerson(t.Context(), &cloudv1beta1.RemovePersonRequest{OperationId: cloud.NewOperation(), PersonId: id}); err != nil {
		t.Fatal(err)
	}
	bob.isIn("after the removal", false)
	g.pass(2 * time.Minute)
	if _, err := bob.signIn(g.key); cloud.CodeOf(err) != cloud.ProofRefused {
		t.Errorf("a removed person signs in: %v", err)
	}
	if _, err := ada.People.TakeBackPerson(t.Context(), &cloudv1beta1.TakeBackPersonRequest{OperationId: cloud.NewOperation(), PersonId: id}); err != nil {
		t.Fatal(err)
	}
	g.pass(2 * time.Minute)
	if again := bob.enter(); again.GetId() != id {
		t.Errorf("bob came back as %v", again)
	}
	if err := bob.SignOut(t.Context()); err != nil {
		t.Error(err)
	}
	bob.isIn("after the sign-out", false)
	for _, call := range []func() error{
		func() error {
			_, err := ada.People.RemovePerson(t.Context(), &cloudv1beta1.RemovePersonRequest{OperationId: cloud.NewOperation(), PersonId: id})
			return err
		},
		func() error {
			_, err := ada.People.PurgePerson(t.Context(), &cloudv1beta1.PurgePersonRequest{OperationId: cloud.NewOperation(), PersonId: id})
			return err
		},
	} {
		if err := call(); err != nil {
			t.Fatal(err)
		}
	}
	if all := strings.Join(list(ada), ","); strings.Contains(all, "bob") || !strings.Contains(all, " REMOVED") {
		t.Errorf("after the purge ada sees %s", all)
	}
	stop()

	for _, not := range append(secrets, "@example.org", "sub-of-", id, "127.0.0.1") {
		if not == "" || strings.Contains(logs.String(), not) {
			t.Errorf("the log has %q", not)
		}
	}
	isNowhere(t, folder, secrets)
}

// isNowhere looks for texts in every file of a folder.
func isNowhere(t *testing.T, folder string, texts []string) {
	t.Helper()
	files := 0
	if err := filepath.WalkDir(folder, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		files++
		raw, err := os.ReadFile(path)
		for _, text := range texts {
			if strings.Contains(string(raw), text) {
				t.Errorf("%s has a token", d.Name())
			}
		}
		return err
	}); err != nil || files < 2 {
		t.Errorf("%d files, %v", files, err)
	}
}
