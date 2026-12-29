// Package people decides who somebody is and how long they may stay. It holds the rules
// of the sign-in, of the Cloud's own tokens and of the three ways to end them, and it
// knows no provider, no database and no request.
//
//   - A person is an issuer and a subject. The email is only shown.
//   - Everything that the Cloud gives ends at the mark: 24 hours after the provider last
//     vouched for the person.
//   - Every question is answered from the stored state, so an end counts from the next
//     request on.
package people

import (
	"errors"
	"time"
)

const (
	// Tolerance is how far the provider's clock and ours can be apart.
	Tolerance = time.Minute
	// markAfter is how long the word of the provider counts.
	markAfter = 24 * time.Hour
	// accessLife is the life of an access token.
	accessLife = 5 * time.Minute
	// challengeLife is the time for a sign-in in the browser.
	challengeLife = 5 * time.Minute
	// freshProof is the greatest age of a token of the provider that moves the mark.
	freshProof = 5 * time.Minute
	// usageProof is the greatest age of a token of the provider that brings usage.
	usageProof = time.Hour
)

// Identity is who somebody is at the provider, in one spelling.
type Identity struct{ Issuer, Subject string }

// Proof is what a checked token of the provider says. A Verifier makes it.
type Proof struct {
	Identity
	Email           string
	Client          string // The client that the token is for.
	Nonce           string
	Issued, Expires time.Time
}

// State says whether a person may be here.
type State string

// The states of a person.
const (
	Active  State = "active"
	Removed State = "removed"
)

// Person is one person. The row stays after a removal: it is what refuses them.
type Person struct {
	ID string
	Identity
	Email string
	// Added is when they first came.
	Added time.Time
	// EmailFrom is when the provider said so. An older proof does not change the email.
	EmailFrom time.Time
	State     State
	// Ended is when an admin last ended the access. Older proof does not count.
	Ended time.Time
	// Undated says that an end came while nobody knew the time. Nobody enters until it
	// has got one: the next time that somebody tries.
	Undated bool
	// Generation rises with each end, so that a request from before notices it.
	Generation int64
}

// Family is one sign-in on one computer, in one browser or of one AI tool, with all tokens that came out of it.
type Family struct {
	ID, Person string
	// Computer is a label that the computer chose for itself, at random if it does as it
	// should. It is for the person's own work and shown to nobody else.
	Computer string
	Client   string
	// Resource is what the tokens of a tool are good for. It is "" for everything else, and
	// so it also says that this is the sign-in of a tool.
	Resource string
	// Nonce ties it to the request that began it. The provider repeats it, and a tool has to
	// send what makes it.
	Nonce  string
	Issued time.Time // When the provider issued the newest proof.
	Mark   time.Time
	Saved  time.Time // When it last got tokens.
	Epoch  string
}

// Kind says what a token is good for.
type Kind string

// The kinds of tokens.
const (
	Access  Kind = "access"
	Renewal Kind = "renewal"
	// Browser is the session of a browser. It cannot be renewed.
	Browser Kind = "browser"
	// These are for an AI tool. The code is for one use, and the other two come out of it.
	MCPCode    Kind = "mcp_code"
	MCPAccess  Kind = "mcp_access"
	MCPRenewal Kind = "mcp_renewal"
)

// Digest is the SHA-256 of a secret. The secret itself is never stored.
type Digest [32]byte

// Credential is one token of a family.
type Credential struct {
	Digest  Digest
	Family  string
	Kind    Kind
	Expires time.Time
	Used    bool // A renewal token and a code work once.
}

// Installation is the one row about the Cloud itself.
type Installation struct {
	// Epoch is a random text that the store makes anew at its start and at each restore.
	// It is never empty, and what names another one does not count.
	Epoch string
	// Since is when the epoch began.
	Since time.Time
	// FirstAdmin is the person who became it. It is set once.
	FirstAdmin string
}

// Reason says why somebody was refused. It is for the log and for an admin, and has
// nothing in it that the person sent.
type Reason string

// The reasons.
const (
	NoToken       Reason = "no such token"
	WrongKind     Reason = "a token for something else"
	Expired       Reason = "the token has expired"
	PastMark      Reason = "the time of the sign-in is over"
	Reused        Reason = "a token for one use came twice"
	PersonRemoved Reason = "the person was removed"
	AccessEnded   Reason = "the access was ended"
	EndUndated    Reason = "the access was ended while the clock was wrong; the next proof can count"
	OlderEpoch    Reason = "it is from before this installation or its last restore"
	LaterClock    Reason = "it was made at a later time than it is now"
	BadProof      Reason = "the provider's token is not right"
	OtherDomain   Reason = "the account is not one of this organisation"
	OldProof      Reason = "the provider's token is too old"
	OtherPerson   Reason = "the provider's token is for another person or client"
	BadChallenge  Reason = "the challenge is unknown, used or too old"
	BadState      Reason = "another browser began the sign-in"
	BadNonce      Reason = "the provider's token was fetched for another sign-in"
	Closed        Reason = "the installation is closed after a restore, and this is not the person who can open it"
	OtherTool     Reason = "it was made for another tool or another request"
	NotPresent    Reason = "nobody is signed in"
)

// Refusal is a no. Its text is the same for every reason, because it goes to somebody
// who may be anybody. It is either an ErrProofRefused or an ErrNotSignedIn.
type Refusal struct {
	Reason Reason
	proof  bool
}

func (Refusal) Error() string { return "sign in again" }

// Is says which of the two it is.
func (r Refusal) Is(target error) bool {
	return r.proof && target == ErrProofRefused || !r.proof && target == ErrNotSignedIn
}

// ofProof marks a refusal as one of what came from the provider. The reason alone does
// not tell: a token of the provider can expire, and so can one of ours.
func ofProof(err error) error {
	if no, ok := errors.AsType[Refusal](err); ok {
		no.proof = true
		return no
	}
	return err
}

func refuse(r Reason) error { return Refusal{Reason: r} }

// ReasonOf is the reason of a refusal, or "" for another error.
func ReasonOf(err error) Reason {
	if no, ok := errors.AsType[Refusal](err); ok {
		return no.Reason
	}
	return ""
}

var (
	// ErrUnavailable says that nobody can tell now. It is not a refusal: the same
	// request can work later.
	ErrUnavailable = errors.New("the sign-in cannot be checked now")
	// ErrRightsLost says that an answer was made with a right that its reader has lost. The
	// sign-in goes on, and the same question gets an answer by the rights of now.
	// It is an ErrUnavailable.
	ErrRightsLost error = rightsError{}
	// ErrProofRefused says that the provider's token or the challenge was not taken. It
	// says nothing about tokens of the Cloud.
	ErrProofRefused = errors.New("the proof was refused")
	// ErrNotSignedIn says that the token of the Cloud, or the sign-in that it came from,
	// does not count.
	ErrNotSignedIn = errors.New("not signed in")
	// ErrComputer says that a computer's id has the wrong form.
	ErrComputer = errors.New("the id of a computer is 22 to 64 letters, digits, hyphens and underscores, made at random")
	// ErrTooManyCodes says that somebody has let in more tools than have come for their code.
	// It passes within a minute.
	ErrTooManyCodes = errors.New("too many codes wait for their tools")
	// ErrNoPerson says that there is no such person.
	ErrNoPerson = errors.New("there is no such person")
	// ErrNotRemoved says that a person has to be removed first.
	ErrNotRemoved = errors.New("the person has to be removed first")
	// ErrOtherOrder says that the id of an order was used for something else.
	ErrOtherOrder = errors.New("the id of this order was used for another one")
)

type rightsError struct{}

func (rightsError) Error() string        { return "the rights have changed" }
func (rightsError) Is(target error) bool { return target == ErrUnavailable }

// Subject is somebody who was let in, for one request. Only this package makes one, and
// the zero value is nobody.
type Subject struct {
	person     string
	family     string // Empty for somebody who may only add usage.
	computer   string
	generation int64
	epoch      string
	until      time.Time
	kind       Kind // Of the token that it came with.
}

// Person is the id of the person, or "" for nobody.
func (s Subject) Person() string { return s.person }

// Computer is the id of the computer that the person signed in on. It is "" for somebody
// who may only add usage: a token of the provider names no computer.
func (s Subject) Computer() string { return s.computer }

// String keeps the computer out of a log.
func (s Subject) String() string { return s.person }

// GoString does the same for %#v.
func (s Subject) GoString() string { return s.person }

// OnlyAddsUsage says that the subject may add their own usage and nothing else.
func (s Subject) OnlyAddsUsage() bool { return s.family == "" }
