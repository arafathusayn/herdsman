package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/arafathusayn/herdsman/internal/cloudlink"
	"github.com/arafathusayn/herdsman/internal/cloudlink/cloudlinktest"
	"github.com/arafathusayn/herdsman/internal/identity"
	"github.com/arafathusayn/herdsman/internal/identity/oidctest"
	"github.com/arafathusayn/herdsman/sdk/client"
	"github.com/arafathusayn/herdsman/sdk/cloud"
	daemonv1beta1 "github.com/arafathusayn/herdsman/sdk/daemon/v1beta1"
	"github.com/arafathusayn/herdsman/sdk/rpc"
)

// heardKeychain is a keychain in memory that notes what it is asked for.
type heardKeychain struct {
	oidctest.Keychain
	mu    sync.Mutex
	asked []string
}

func (k *heardKeychain) hear(name string) {
	k.mu.Lock()
	k.asked = append(k.asked, name)
	k.mu.Unlock()
}

func (k *heardKeychain) heard() []string {
	k.mu.Lock()
	defer k.mu.Unlock()
	return slices.Clone(k.asked)
}

func (k *heardKeychain) Load(ctx context.Context, name string) ([]byte, error) {
	k.hear(name)
	return k.Keychain.Load(ctx, name)
}

func (k *heardKeychain) Save(ctx context.Context, name string, secret []byte) error {
	k.hear(name)
	return k.Keychain.Save(ctx, name, secret)
}

func (k *heardKeychain) Delete(ctx context.Context, name string) error {
	k.hear(name)
	return k.Keychain.Delete(ctx, name)
}

// cloudHarness is a daemon in a folder of the test, with a provider and a Cloud that
// listen on this machine and a keychain in memory.
type cloudHarness struct {
	*harness
	link     daemonv1beta1.CloudLinkService
	google   *oidctest.Provider
	cloud    *cloudlinktest.Cloud
	keychain *heardKeychain
	ahead    atomic.Int64 // of this machine's clock
	logMu    sync.Mutex
	log      strings.Builder
}

func (h *cloudHarness) now() time.Time { return time.Now().Add(time.Duration(h.ahead.Load())) }

func newCloudHarness(t *testing.T) *cloudHarness {
	t.Helper()
	h := &cloudHarness{keychain: &heardKeychain{}}
	h.google = oidctest.Start(t, "ann@example.org", h.now)
	h.cloud = &cloudlinktest.Cloud{Now: h.now, SignInSettings: cloudlinktest.SignInSettings{Issuer: h.google.URL, ClientID: "herdsman", Domain: "example.org"}}
	server := httptest.NewServer(h.cloud)
	t.Cleanup(server.Close)
	h.cloud.Address = server.URL
	h.harness = newAccountHarnessWith(t, func(_ string, cfg *Config) {
		cfg.Secrets, cfg.CloudIssuer, cfg.Now, cfg.HeartbeatEvery = h.keychain, h.google.URL, h.now, 5*time.Millisecond
		cfg.Log = func(line string) { h.logMu.Lock(); h.log.WriteString(line + "\n"); h.logMu.Unlock() }
	})
	link, done, err := client.DialCloudLink(client.Options{Socket: SocketPath(h.ph)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(done)
	h.link = link
	return h
}

// private looks for a secret in an answer, the log and the daemon's files.
func (h *cloudHarness) private(answers ...proto.Message) {
	h.t.Helper()
	var all strings.Builder
	for _, m := range answers {
		all.WriteString(protojson.Format(m))
	}
	h.logMu.Lock()
	all.WriteString(h.log.String())
	h.logMu.Unlock()
	if err := filepath.WalkDir(h.ph, func(path string, e os.DirEntry, err error) error {
		if err == nil && e.Type().IsRegular() {
			raw, _ := os.ReadFile(path)
			all.Write(raw)
		}
		return nil
	}); err != nil {
		h.t.Fatal(err)
	}
	for _, secret := range append(h.cloud.Secrets(), "refresh-1", "s3cret", "wr0ng") {
		if strings.Contains(all.String(), secret) {
			h.t.Errorf("%s is somewhere outside the keychain", secret)
		}
	}
}

func (h *cloudHarness) login() (*daemonv1beta1.FinishLoginResponse, error) {
	h.t.Helper()
	began, err := h.link.BeginLogin(h.t.Context(), &daemonv1beta1.BeginLoginRequest{Address: h.cloud.Address + "/"})
	if err != nil {
		return nil, err
	}
	if err := h.google.Agree(began.GetSignInAddress()); err != nil {
		h.t.Fatal(err)
	}
	req := &daemonv1beta1.FinishLoginRequest{Attempt: began.GetAttempt()}
	got, err := h.link.FinishLogin(h.t.Context(), req)
	if err == nil && got.GetNeedsClientSecret() {
		req.ClientSecret = "s3cret"
		got, err = h.link.FinishLogin(h.t.Context(), req)
	}
	h.private(began, got)
	return got, err
}

func (h *cloudHarness) who(state daemonv1beta1.CloudLinkState, email string) *daemonv1beta1.CloudLink {
	h.t.Helper()
	got, err := h.link.WhoAmI(h.t.Context(), &daemonv1beta1.WhoAmIRequest{})
	if err != nil || got.GetLink().GetState() != state || got.GetLink().GetEmail() != email {
		h.t.Fatalf("who am I: %v, %v; want %v %q", got, err, state, email)
	}
	h.private(got)
	return got.GetLink()
}

const (
	cloudIn  = daemonv1beta1.CloudLinkState_CLOUD_LINK_STATE_SIGNED_IN
	cloudOut = daemonv1beta1.CloudLinkState_CLOUD_LINK_STATE_SIGNED_OUT
)

// The Cloud is a beta that nobody has to use, so a daemon without a sign-in has nothing to
// do with one.
func TestADaemonWithoutASignInLeavesTheCloudAlone(t *testing.T) {
	h := newCloudHarness(t)
	h.who(cloudOut, "")
	h.restart()
	h.ahead.Add(int64(100 * time.Hour))
	time.Sleep(100 * time.Millisecond) // Some twenty heartbeats.
	h.who(cloudOut, "")
	if res, err := h.link.Logout(t.Context(), &daemonv1beta1.LogoutRequest{}); err != nil || res.GetAddress() != "" {
		t.Error(res, err)
	}
	if calls, asked := h.cloud.Calls(), h.keychain.heard(); len(calls)+len(asked) != 0 {
		t.Errorf("the Cloud was asked %q, the keychain %q", calls, asked)
	}
	if _, err := os.Lstat(filepath.Join(h.ph, "daemon", "cloud.json")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a note of the Cloud: %v", err)
	}
}

func TestTheDaemonKeepsAPersonSignedInToACloud(t *testing.T) {
	h := newCloudHarness(t)
	h.google.Demand("s3cret")
	got, err := h.login()
	if err != nil || got.GetLink().GetState() != cloudIn || got.GetLink().GetEmail() != "ann@example.org" || got.GetLink().GetAddress() != h.cloud.Address {
		t.Fatalf("%v, %v", got, err)
	}
	if asked := h.keychain.heard(); slices.ContainsFunc(asked, func(name string) bool { return !strings.HasPrefix(name, "cloud/"+h.cloud.Address+"/") }) {
		t.Errorf("the keychain was asked for %q", asked)
	}
	first := h.who(cloudIn, "ann@example.org").GetSessionEndsAtMs()
	if left := time.Until(time.UnixMilli(first)); left < 23*time.Hour || left > 24*time.Hour {
		t.Errorf("%v left", left)
	}
	h.restart()
	h.who(cloudIn, "ann@example.org")

	// The heartbeat gets another day with Google's grant, which is in the keychain.
	h.ahead.Store(int64(13 * time.Hour))
	for end := time.Now().Add(20 * time.Second); !slices.Contains(h.cloud.Calls(), "Extend"); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("nobody asked for another day: %q\n%s", h.cloud.Calls(), h.log.String())
		}
	}
	h.who(cloudIn, "ann@example.org")

	h.google.Be("bob@example.org", "example.org")
	if _, err := h.login(); codeOf(err) != rpc.FailedPrecondition || !strings.Contains(err.Error(), "herdsman cloud logout") || strings.Contains(err.Error(), "ann@") {
		t.Fatal(err)
	}
	h.who(cloudIn, "ann@example.org")
	if _, err := h.link.Logout(t.Context(), &daemonv1beta1.LogoutRequest{}); err != nil {
		t.Fatal(err)
	}
	if got, err := h.login(); err != nil || got.GetLink().GetEmail() != "bob@example.org" {
		t.Fatalf("%v, %v", got, err)
	}
	h.who(cloudIn, "bob@example.org")

	if res, err := h.link.Logout(t.Context(), &daemonv1beta1.LogoutRequest{}); err != nil || res.GetAddress() != h.cloud.Address || res.GetUnfinished() != "" {
		t.Errorf("%v, %v", res, err)
	}
	h.who(cloudOut, "")
	if open := h.cloud.Open(); len(open) != 0 || h.keychain.Len() != 0 || h.google.Revoked() {
		t.Errorf("open %q, %d items, revoked at the provider: %v", open, h.keychain.Len(), h.google.Revoked())
	}
	// Somebody of another organisation does not get as far as the Cloud.
	h.google.Be("eve@other.example", "other.example")
	if _, err := h.login(); err == nil {
		t.Error("eve is signed in")
	}
}

// finish signs in with this client id, or none, and brings this secret when it is asked for
// one. With "" nobody may ask.
func (h *cloudHarness) finish(clientID, secret string) error {
	h.t.Helper()
	began, err := h.link.BeginLogin(h.t.Context(), &daemonv1beta1.BeginLoginRequest{Address: h.cloud.Address, ClientId: clientID})
	if err != nil {
		h.t.Fatal(err)
	}
	if err := h.google.Agree(began.GetSignInAddress()); err != nil {
		h.t.Fatal(err)
	}
	req := &daemonv1beta1.FinishLoginRequest{Attempt: began.GetAttempt()}
	got, err := h.link.FinishLogin(h.t.Context(), req)
	if asks := err == nil && got.GetNeedsClientSecret(); asks != (secret != "") {
		h.t.Errorf("it asks for the secret: %v, %v", asks, err)
	} else if asks {
		req.ClientSecret = secret
		got, err = h.link.FinishLogin(h.t.Context(), req)
	}
	h.private(began, got)
	if err != nil && (strings.Contains(err.Error(), "s3cret") || strings.Contains(err.Error(), "wr0ng")) {
		h.t.Errorf("the error has a secret: %v", err)
	}
	return err
}

// The address is enough to sign in when the Cloud gives the client's secret. That and what a
// caller brings are never mixed, and only a person's own Cloud can be blamed for its own.
func TestTheDaemonUsesTheSecretOfTheCloud(t *testing.T) {
	h := newCloudHarness(t)
	h.google.Demand("s3cret")
	seen := 0
	step := func(what, clouds, clientID, secret, says string, sent ...string) {
		t.Helper()
		h.cloud.ClientSecret = clouds
		err := h.finish(clientID, secret)
		if (err == nil) != (says == "") || err != nil && !strings.Contains(err.Error(), says) {
			t.Errorf("%s: %v, want %q", what, err, says)
		}
		if err != nil && strings.Contains(err.Error(), "admin") != strings.Contains(says, "admin") {
			t.Errorf("%s blames the wrong one: %v", what, err)
		}
		all := h.google.Secrets()
		if got := all[seen:]; !slices.Equal(got, sent) {
			t.Errorf("%s: the provider got %q, want %q", what, got, sent)
		}
		seen = len(all)
		h.who(cloudIn, "ann@example.org") // One that fails leaves the one of before.
	}
	const admins, own = "the Cloud's admin has to look at the client's file", "did not take the client or its secret"
	step("the address alone", "s3cret", "", "", "", "", "s3cret")
	step("a wrong one of the Cloud", "wr0ng", "", "", admins, "", "wr0ng")
	step("a file beside a wrong one of the Cloud", "wr0ng", "herdsman", "s3cret", "", "", "s3cret")
	step("a wrong file beside a good one of the Cloud", "s3cret", "herdsman", "wr0ng", own, "", "wr0ng")
	step("a Cloud that gives none", "", "", "s3cret", "", "", "s3cret")
	h.google.Demand("")
	step("nobody demands it", "s3cret", "", "", "", "")
	h.google.Demand("s3cret")
	h.google.End()
	step("a code that is too old", "s3cret", "", "", "invalid_grant", "", "s3cret")
}

// The renewals need the secret, so it is in the keychain, where the next daemon finds it.
func TestARenewalAfterARestartHasTheSecretOfTheCloud(t *testing.T) {
	h := newCloudHarness(t)
	h.google.Demand("s3cret")
	h.cloud.ClientSecret = "s3cret"
	if err := h.finish("", ""); err != nil {
		t.Fatal(err)
	}
	h.cloud.ClientSecret = "" // The next daemon has no other place for it.
	h.restart()
	h.ahead.Store(int64(13 * time.Hour))
	for end := time.Now().Add(20 * time.Second); !slices.Contains(h.cloud.Calls(), "Extend"); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("nobody asked for another day: %q", h.cloud.Calls())
		}
	}
	h.who(cloudIn, "ann@example.org")
	if got := h.google.Secrets(); !slices.Equal(got, []string{"", "s3cret", "s3cret"}) {
		t.Errorf("the provider got %q", got)
	}
}

// What a Cloud writes is in no answer and in no log.
func TestTheDaemonKeepsTheWordsOfACloudOut(t *testing.T) {
	h := newCloudHarness(t)
	if _, err := h.login(); err != nil {
		t.Fatal(err)
	}
	h.ahead.Store(int64(13 * time.Hour)) // So the scheduler asks the Cloud too.
	h.cloud.Say(cloud.Invalid, "s3cret")
	if got := h.who(cloudIn, "ann@example.org"); got.GetUnconfirmed() == "" {
		t.Error("the Cloud was not asked")
	}
	if _, err := h.login(); err == nil || strings.Contains(err.Error(), "s3cret") {
		t.Error(err)
	}
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		h.logMu.Lock()
		said := strings.Contains(h.log.String(), "cloud: the Cloud did not understand")
		h.logMu.Unlock()
		if said {
			break
		}
		if time.Now().After(end) {
			t.Fatal("the scheduler said nothing")
		}
	}
	left, err := h.link.Logout(t.Context(), &daemonv1beta1.LogoutRequest{})
	if err != nil || left.GetUnfinished() == "" || left.GetStillKept() {
		t.Errorf("%v, %v", left, err)
	}
	h.private(left)
}

// A Cloud also chooses the domain that an account has to be of.
func TestTheDomainOfACloudIsInNoMessage(t *testing.T) {
	h := newCloudHarness(t)
	h.cloud.Domain = "planted.example"
	if _, err := h.login(); err == nil || strings.Contains(err.Error(), "planted") || !strings.Contains(err.Error(), "organisation") {
		t.Error(err)
	}
	// Also when the words of oidc do not name it.
	_, err := proofOf(cloudlink.Provider{Domain: "planted.example"}, identity.Tokens{}, errors.New("this account cannot be used here: required_claims.hd"))
	if err == nil || strings.Contains(err.Error(), "required_claims") || !strings.Contains(err.Error(), "organisation") {
		t.Error(err)
	}
}

// Why it can come back is no reason to say something else.
func TestTheWarningArrives(t *testing.T) {
	for _, cause := range []error{context.DeadlineExceeded, context.Canceled, cloudlink.ErrOvertaken} {
		err := cloudFailure(errors.Join(fmt.Errorf("the keychain: %w", cause), cloudlink.ErrCanReturn))
		if got := rpc.FromError(err); got.Code != rpc.FailedPrecondition || got.Message != cloudlink.ErrCanReturn.Error() {
			t.Errorf("%v: %v", cause, err)
		}
	}
	if got := rpc.FromError(cloudFailure(fmt.Errorf("the keychain: %w", context.DeadlineExceeded))); got.Code != rpc.DeadlineExceeded {
		t.Error(got)
	}
}

// Whoever leaves is heard until the new note is ready, and not after that.
func TestTheLastLookBeforeANote(t *testing.T) {
	notes := cloudNotes{filepath.Join(t.TempDir(), "cloud.json")}
	first, second := cloudlink.Note{Computer: "1"}, cloudlink.Note{Computer: "2"}
	if err := notes.Write(t.Context(), first); err != nil {
		t.Fatal(err)
	}
	try := func(want cloudlink.Note, good bool) {
		t.Helper()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		sync, move := fsync, rename
		defer func() { fsync, rename = sync, move }()
		if good {
			rename = func(from, to string) error { cancel(); return move(from, to) }
		} else {
			fsync = func(f *os.File) error { cancel(); return sync(f) }
		}
		if err := notes.Write(ctx, second); good != (err == nil) || !good && !errors.Is(err, context.Canceled) {
			t.Error(err)
		}
		if got, err := notes.Read(); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%+v, %v", got, err)
		}
		if files, _ := os.ReadDir(filepath.Dir(notes.path)); len(files) != 1 {
			t.Errorf("%d files", len(files))
		}
	}
	try(first, false)
	try(second, true)
}

// Google is the only place that a person is sent to, whatever a Cloud says.
func TestOnlyGoogleSignsPeopleInToACloud(t *testing.T) {
	h := newCloudHarness(t)
	h.stop()
	h.cfg.CloudIssuer = ""
	h.start()
	if _, err := h.login(); err == nil || !strings.Contains(err.Error(), "another provider than https://accounts.google.com,") {
		t.Error(err)
	}
}

func TestTheCloudLinkIsForATerminalAlone(t *testing.T) {
	h := newCloudHarness(t)
	calls := func(ctx context.Context, s daemonv1beta1.CloudLinkService) map[string]error {
		out := map[string]error{}
		_, out["BeginLogin"] = s.BeginLogin(ctx, &daemonv1beta1.BeginLoginRequest{Address: h.cloud.Address})
		_, out["FinishLogin"] = s.FinishLogin(ctx, &daemonv1beta1.FinishLoginRequest{Attempt: "x"})
		_, out["CancelLogin"] = s.CancelLogin(ctx, &daemonv1beta1.CancelLoginRequest{Attempt: "x"})
		_, out["WhoAmI"] = s.WhoAmI(ctx, &daemonv1beta1.WhoAmIRequest{})
		_, out["Logout"] = s.Logout(ctx, &daemonv1beta1.LogoutRequest{})
		return out
	}
	check := func(what string, s daemonv1beta1.CloudLinkService, want rpc.Code) {
		t.Helper()
		for name, err := range calls(t.Context(), s) {
			if codeOf(err) != want {
				t.Errorf("%s: %s: %v", what, name, err)
			}
		}
	}
	web, done, err := client.DialCloudLink(client.Options{Socket: SocketPath(h.ph), Header: http.Header{webSessionHeader: {"s-1"}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(done)
	check("a browser", web, rpc.PermissionDenied)
	// The service refuses by itself too, should the list for browsers ever change.
	for name, err := range calls(context.WithValue(t.Context(), browserKey{}, true), cloudLinkRPC{h.d}) {
		if codeOf(err) != rpc.PermissionDenied {
			t.Errorf("the service: %s: %v", name, err)
		}
	}
	h.stop()
	h.cfg.Inspect = true
	h.start()
	check("inspect mode", h.link, rpc.FailedPrecondition)
	for name, err := range calls(t.Context(), cloudLinkRPC{h.d}) {
		if codeOf(err) != rpc.FailedPrecondition || !strings.Contains(err.Error(), "only reads") {
			t.Errorf("the service in inspect mode: %s: %v", name, err)
		}
	}
	if n := len(h.cloud.Calls()); n != 0 {
		t.Errorf("%d calls to the Cloud", n)
	}
}

// The server of a Cloud takes both spellings of Google, so the daemon does too.
func TestOnlyTheCloudLinkTakesTheSpellingsOfGoogle(t *testing.T) {
	at := cloudProver{time.Now}.at(cloudlink.Provider{Issuer: googleIssuer, ClientID: "c", Domain: "example.org"}, "n")
	if !at.Google || at.Nonce != "n" || at.Required["hd"] != "example.org" {
		t.Errorf("%+v", at)
	}
}

func TestAnEmptyKeychainIsNoTroubleForTheCloudLink(t *testing.T) {
	if raw, err := (cloudVault{&oidctest.Keychain{}}).Load(t.Context(), "cloud/x"); raw != nil || err != nil {
		t.Error(raw, err)
	}
}

func TestTheCloudNoteIsPrivateAndStrict(t *testing.T) {
	notes := cloudNotes{filepath.Join(t.TempDir(), "cloud.json")}
	want := cloudlink.Note{Computer: "c", Address: "https://cloud.example", Login: "a", Over: []string{"b"}}
	if err := notes.Write(t.Context(), want); err != nil {
		t.Fatal(err)
	}
	if got, err := notes.Read(); !reflect.DeepEqual(got, want) || err != nil {
		t.Errorf("%+v, %v", got, err)
	}
	if info, err := os.Stat(notes.path); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("%v, %v", info.Mode(), err)
	}
	for _, text := range []string{`{}`, `{"version":"cloud-link/9.0.0","computer":"c","address":"","login":"","over":null}`, `{"version":"cloud-link/0.1.0","computer":"c","address":"","leaving":false}`, `x`} {
		if err := os.WriteFile(notes.path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if got, err := notes.Read(); err == nil {
			t.Errorf("%s was read as %+v", text, got)
		}
	}
}
