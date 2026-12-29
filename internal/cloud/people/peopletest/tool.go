package peopletest

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"strings"

	"github.com/arafathusayn/herdsman/internal/cloud/people"
)

// Tool is an AI tool that people let in.
var Tool = people.Tool{Client: "tool-1", Redirect: "https://tool.example/back", Resource: "https://cloud.example.org/mcp"}

// Verifier is what the tool has for its next code.
var Verifier = strings.Repeat("verifier.", 5)

// ChallengeOf is the S256 challenge of a verifier.
func ChallengeOf(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// InBrowser signs somebody in with a browser.
func (w *World) InBrowser(subject string) people.Subject {
	w.T.Helper()
	v := w.Visit(subject)
	session, err := w.FinishBrowser(context.Background(), v.Secret, v.Back)
	w.OK(err)
	who, err := w.AuthenticateBrowser(context.Background(), session.Secret)
	w.OK(err)
	return who
}

// Agreed is a yes that the rights allow. It is noted in the transaction.
func (w *World) Agreed(ctx context.Context, g people.Grant) error {
	return w.Fixture.Note(ctx, grantNote+g.Person)
}

// Agree lets the Tool read for somebody who is in a browser.
func (w *World) Agree(who people.Subject) people.Code {
	w.T.Helper()
	code, err := w.Grant(context.Background(), who, Tool, ChallengeOf(Verifier), w.Agreed)
	w.OK(err)
	return code
}

// LetIn does all of it: the tokens of the Tool for somebody.
func (w *World) LetIn(subject string) people.Tokens {
	w.T.Helper()
	got, err := w.Redeem(context.Background(), w.Agree(w.InBrowser(subject)).Secret, Tool, Verifier)
	w.OK(err)
	return got
}

// GrantID is the id of the grant that a tool's tokens came out of.
func (w *World) GrantID(t people.Tokens) (id string) {
	w.T.Helper()
	w.OK(w.Fixture.Store.Read(context.Background(), func(_ context.Context, v people.View) error {
		c, _, err := v.Credential(sha256.Sum256([]byte(t.Access)))
		id = c.Family
		return err
	}))
	return id
}

// WhoOf is the subject of a tool's access token.
func (w *World) WhoOf(t people.Tokens) people.Subject {
	w.T.Helper()
	who, err := w.AuthenticateMCP(context.Background(), t.Access, Tool.Resource)
	w.OK(err)
	return who
}
