package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloudlink"
	"github.com/arafathusayn/herdsman/internal/identity"
	"github.com/arafathusayn/herdsman/internal/identity/oidc"
	daemonv1beta1 "github.com/arafathusayn/herdsman/sdk/daemon/v1beta1"
	"github.com/arafathusayn/herdsman/sdk/rpc"
)

// googleIssuer is where a sign-in at a Cloud goes. A Cloud that names another provider
// could otherwise send a person to a page of its own.
const googleIssuer = "https://accounts.google.com"

// newCloudLink joins the sign-in at a Cloud with the keychain, the provider and the note.
// It reads and starts nothing.
func newCloudLink(d *Daemon) *cloudlink.Link {
	issuer := d.cfg.CloudIssuer
	if issuer == "" {
		issuer = googleIssuer
	}
	return cloudlink.New(cloudlink.Ports{
		Prover: cloudProver{d.now},
		Vault:  cloudVault{d.secrets()},
		Notes:  cloudNotes{filepath.Join(d.daemonDir(), "cloud.json")},
		Issuer: issuer,
		Now:    d.now,
		Log:    d.logf,
	})
}

// stopCloud ends what is under way at a Cloud. A keychain that hangs holds the end up for
// stopWait at most.
func (d *Daemon) stopCloud() {
	ended := make(chan struct{})
	go func() { defer close(ended); d.cloud.Close() }()
	select {
	case <-ended:
	case <-time.After(stopWait):
		d.logf("cloud: the keychain does not answer, so the daemon ends without it")
	}
}

// cloudProver signs in at the provider as herdsman auth does.
type cloudProver struct{ now func() time.Time }

func (p cloudProver) at(at cloudlink.Provider, nonce string) *oidc.Provider {
	return &oidc.Provider{Issuer: at.Issuer, ClientID: at.ClientID, Required: map[string]string{"hd": at.Domain}, Nonce: nonce, Google: true, Now: p.now}
}

// Prove implements cloudlink.Prover.
func (p cloudProver) Prove(ctx context.Context, at cloudlink.Provider, nonce string, with cloudlink.Dialog) (cloudlink.Proof, error) {
	got, err := p.at(at, nonce).SignIn(ctx, with)
	return proofOf(at, got, err)
}

// Renew implements cloudlink.Prover.
func (p cloudProver) Renew(ctx context.Context, at cloudlink.Provider, g cloudlink.Grant) (cloudlink.Proof, error) {
	if g.Renewal == "" {
		return cloudlink.Proof{}, cloudlink.ErrProofEnded
	}
	got, err := p.at(at, "").Refresh(ctx, identity.Grant{Refresh: g.Renewal, Nonce: g.Nonce, ClientSecret: g.ClientSecret})
	return proofOf(at, got, err)
}

func proofOf(at cloudlink.Provider, got identity.Tokens, err error) (cloudlink.Proof, error) {
	// The Cloud chose the domain, and what a Cloud writes goes into no message. The words are
	// those of oidc for an account of another one.
	if err != nil && (strings.Contains(err.Error(), at.Domain) || strings.Contains(err.Error(), "this account cannot be used here")) {
		err = errors.New("this account is not of the organisation that the Cloud is for")
	}
	switch {
	case errors.Is(err, identity.ErrEnded):
		err = cloudlink.ErrProofEnded
	case errors.Is(err, oidc.ErrClientRefused):
		err = cloudlink.ErrClientRefused
	}
	if err != nil {
		return cloudlink.Proof{}, err
	}
	return cloudlink.Proof{Subject: got.Person.Subject, Email: got.Person.Email, IDToken: got.ID,
		Grant: cloudlink.Grant{Renewal: got.Grant.Refresh, Nonce: got.Grant.Nonce, ClientSecret: got.Grant.ClientSecret}}, nil
}

// cloudVault is the keychain that herdsman auth uses, with names of its own.
type cloudVault struct{ identity.Secrets }

// Load implements cloudlink.Vault.
func (v cloudVault) Load(ctx context.Context, name string) ([]byte, error) {
	raw, err := v.Secrets.Load(ctx, name)
	if errors.Is(err, identity.ErrNoSecret) {
		return nil, nil
	}
	return raw, err
}

// cloudNotes is a private file. It is not in the database, because that would need a new
// schema, and an older herdsman refuses a database with one. A beta that nobody has to use
// may not take the way back from everybody.
type cloudNotes struct{ path string }

// cloudNoteVersion is the beta that wrote a note.
const cloudNoteVersion = "cloud-link/0.1.0"

type cloudNote struct {
	Version  string   `json:"version"`
	Computer string   `json:"computer"`
	Address  string   `json:"address"`
	Login    string   `json:"login"`
	Over     []string `json:"over"`
}

// Read implements cloudlink.Notes.
func (n cloudNotes) Read() (cloudlink.Note, error) {
	raw, err := readSmall(n.path, 4096)
	if errors.Is(err, os.ErrNotExist) {
		return cloudlink.Note{}, nil
	}
	if err != nil {
		return cloudlink.Note{}, err
	}
	var note cloudNote
	if err := strictDecode(raw, &note); err != nil || note.Version != cloudNoteVersion {
		return cloudlink.Note{}, fmt.Errorf("%s is not of this version; without it nobody is signed in at a Cloud", n.path)
	}
	return cloudlink.Note{Computer: note.Computer, Address: note.Address, Login: note.Login, Over: note.Over}, nil
}

// Write implements cloudlink.Notes.
func (n cloudNotes) Write(ctx context.Context, note cloudlink.Note) error {
	raw, err := json.Marshal(cloudNote{Version: cloudNoteVersion, Computer: note.Computer, Address: note.Address, Login: note.Login, Over: note.Over})
	if err != nil {
		return err
	}
	return writeDurableUnless(ctx.Err, n.path, append(raw, '\n'), 0o600)
}

type cloudLinkRPC struct{ d *Daemon }

// refused says why a caller may not use the sign-in at a Cloud at all.
func (s cloudLinkRPC) refused(ctx context.Context) error {
	switch {
	case s.d.cfg.Inspect:
		return rpc.Errorf(rpc.FailedPrecondition, "this daemon only reads")
	case fromBrowser(ctx):
		return rpc.Errorf(rpc.PermissionDenied, "the sign-in at a Cloud is for a terminal of this machine: herdsman cloud")
	}
	return nil
}

// cloudFailure is for the caller. The text is always one of ours: cloudlink lets none of a
// Cloud through.
func cloudFailure(err error) error {
	code := rpc.FailedPrecondition
	if errors.Is(err, cloudlink.ErrCanReturn) { // First, because its cause can be one of the others.
		return rpc.Errorf(code, "%v", cloudlink.ErrCanReturn)
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, cloudlink.ErrOvertaken) {
		code = rpc.Aborted
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return rpc.Errorf(rpc.DeadlineExceeded, "the Cloud or the keychain did not answer in time")
	}
	return rpc.Errorf(code, "%v", err)
}

// BeginLogin implements CloudLinkService.
func (s cloudLinkRPC) BeginLogin(ctx context.Context, req *daemonv1beta1.BeginLoginRequest) (*daemonv1beta1.BeginLoginResponse, error) {
	if err := s.refused(ctx); err != nil {
		return nil, err
	}
	got, err := s.d.cloud.Begin(ctx, req.GetAddress(), req.GetClientId())
	if err != nil {
		return nil, cloudFailure(err)
	}
	return &daemonv1beta1.BeginLoginResponse{Attempt: got.Attempt, SignInAddress: got.Open, Address: got.Address}, nil
}

// FinishLogin implements CloudLinkService.
func (s cloudLinkRPC) FinishLogin(ctx context.Context, req *daemonv1beta1.FinishLoginRequest) (*daemonv1beta1.FinishLoginResponse, error) {
	if err := s.refused(ctx); err != nil {
		return nil, err
	}
	got, err := s.d.cloud.Finish(ctx, req.GetAttempt(), req.GetClientSecret())
	switch {
	case err != nil:
		return nil, cloudFailure(err)
	case got.NeedsSecret:
		return &daemonv1beta1.FinishLoginResponse{NeedsClientSecret: true}, nil
	}
	return &daemonv1beta1.FinishLoginResponse{Link: wireCloudLink(got.Who)}, nil
}

// CancelLogin implements CloudLinkService.
func (s cloudLinkRPC) CancelLogin(ctx context.Context, req *daemonv1beta1.CancelLoginRequest) (*daemonv1beta1.CancelLoginResponse, error) {
	if err := s.refused(ctx); err != nil {
		return nil, err
	}
	s.d.cloud.Cancel(req.GetAttempt())
	return &daemonv1beta1.CancelLoginResponse{}, nil
}

// WhoAmI implements CloudLinkService.
func (s cloudLinkRPC) WhoAmI(ctx context.Context, _ *daemonv1beta1.WhoAmIRequest) (*daemonv1beta1.WhoAmIResponse, error) {
	if err := s.refused(ctx); err != nil {
		return nil, err
	}
	who, err := s.d.cloud.WhoAmI(ctx)
	if err != nil {
		return nil, cloudFailure(err)
	}
	h, _ := ctx.Value(signInKey{}).(signInHeaders)
	if err := cloudlink.SameSignIn(h.in.Get(daemonv1beta1.HeaderCloudSignIn), who.SignIn); err != nil {
		return nil, err
	}
	if who.SignIn != "" && h.out != nil {
		h.out.Set(daemonv1beta1.HeaderCloudSignIn, who.SignIn)
	}
	return &daemonv1beta1.WhoAmIResponse{Link: wireCloudLink(who)}, nil
}

// Logout implements CloudLinkService.
func (s cloudLinkRPC) Logout(ctx context.Context, _ *daemonv1beta1.LogoutRequest) (*daemonv1beta1.LogoutResponse, error) {
	if err := s.refused(ctx); err != nil {
		return nil, err
	}
	left, err := s.d.cloud.Logout(ctx)
	if err != nil {
		return nil, cloudFailure(err)
	}
	res := &daemonv1beta1.LogoutResponse{Address: left.Address, StillKept: left.StillKept}
	if left.Unfinished != nil {
		res.Unfinished = left.Unfinished.Error()
	}
	return res, nil
}

var wireCloudStates = map[cloudlink.State]daemonv1beta1.CloudLinkState{
	cloudlink.SignedOut: daemonv1beta1.CloudLinkState_CLOUD_LINK_STATE_SIGNED_OUT,
	cloudlink.SignedIn:  daemonv1beta1.CloudLinkState_CLOUD_LINK_STATE_SIGNED_IN,
	cloudlink.Ended:     daemonv1beta1.CloudLinkState_CLOUD_LINK_STATE_ENDED,
}

func wireCloudLink(who cloudlink.Who) *daemonv1beta1.CloudLink {
	link := &daemonv1beta1.CloudLink{State: wireCloudStates[who.State], Address: who.Address, Email: who.Email, PersonId: who.PersonID, OrdersOf: who.Orders}
	if !who.Ends.IsZero() {
		link.SessionEndsAtMs = who.Ends.UnixMilli()
	}
	if who.Doubt != nil {
		link.Unconfirmed = who.Doubt.Error()
	}
	return link
}
