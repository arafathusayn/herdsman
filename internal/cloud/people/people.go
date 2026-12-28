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
	// EmailFrom is when the provider said so. An older proof does not change the email.
	EmailFrom time.Time
	State     State
	// Ended is when an admin last ended the access. Older proof does not count.
	Ended time.Time
	// Generation rises with each end, so that a request from before notices it.
	Generation int64
}

// Family is one sign-in on one computer, with all tokens that came out of it.
type Family struct {
	ID, Person string
	Client     string
	Nonce      string
	Issued     time.Time // When the provider issued the newest proof.
	Mark       time.Time
	Saved      time.Time // When it last got tokens.
	Epoch      string
}

// Kind says what a token is good for.
type Kind string

// The kinds of tokens.
const (
	Access  Kind = "access"
	Renewal Kind = "renewal"
)

// Digest is the SHA-256 of a secret. The secret itself is never stored.
type Digest [32]byte

// Credential is one token of a family.
type Credential struct {
	Digest  Digest
	Family  string
	Kind    Kind
	Expires time.Time
	Used    bool // A renewal token works once.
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
	PastMark      Reason = "24 hours have passed since the provider vouched for the person"
	Reused        Reason = "a renewal token was used twice"
	PersonRemoved Reason = "the person was removed"
	AccessEnded   Reason = "the access was ended"
	OlderEpoch    Reason = "it is from before a restore"
	LaterClock    Reason = "it was made at a later time than it is now"
	BadProof      Reason = "the provider's token is not right"
	OtherDomain   Reason = "the account is not one of this organisation"
	OldProof      Reason = "the provider's token is too old"
	OtherPerson   Reason = "the provider's token is for another person or client"
	BadChallenge  Reason = "the challenge is unknown, used or too old"
	BadNonce      Reason = "the provider's token was fetched for another sign-in"
	NotPresent    Reason = "nobody is signed in"
)

// Refusal is a no. Its text is the same for every reason, because it goes to somebody
// who may be anybody.
type Refusal struct{ Reason Reason }

func (Refusal) Error() string { return "sign in again" }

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
	// ErrNoPerson says that there is no such person.
	ErrNoPerson = errors.New("there is no such person")
	// ErrNotRemoved says that a person has to be removed first.
	ErrNotRemoved = errors.New("the person has to be removed first")
)

// Subject is somebody who was let in, for one request. Only this package makes one, and
// the zero value is nobody.
type Subject struct {
	person     string
	family     string // Empty for somebody who may only add usage.
	generation int64
	epoch      string
	until      time.Time
}

// Person is the id of the person, or "" for nobody.
func (s Subject) Person() string { return s.person }

// OnlyAddsUsage says that the subject may add their own usage and nothing else.
func (s Subject) OnlyAddsUsage() bool { return s.family == "" }
