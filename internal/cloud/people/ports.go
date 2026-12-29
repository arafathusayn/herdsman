package people

import (
	"context"
	"time"
)

// Verifier checks a token of the identity provider for one address of the Cloud. It
// gives a Proof, a Refusal, or an error that is ErrUnavailable when the provider cannot
// be asked.
type Verifier interface {
	Verify(ctx context.Context, token string) (Proof, error)
}

// Store keeps the state. A Write is one transaction: when fn gives an error, nothing of
// it is kept. Writes follow each other. The context that fn gets carries the
// transaction, so that the ports of other packages can join it. Times come in whole
// milliseconds and go out as the same instant; the zero time stays zero.
//
// Restrict is a Write that only takes something away, and works when there is no room for
// more. It can call fn a second time, after it took back everything of the first.
type Store interface {
	Restrict(ctx context.Context, fn func(context.Context, Tx) error) error
	Read(ctx context.Context, fn func(context.Context, View) error) error
	Write(ctx context.Context, fn func(context.Context, Tx) error) error
}

// View reads. A row that is not there gives false and no error.
type View interface {
	Installation() (Installation, error)
	Person(id string) (Person, bool, error)
	PersonBy(Identity) (Person, bool, error)
	Family(id string) (Family, bool, error)
	Credential(Digest) (Credential, bool, error)
	// WaitingCodes counts the codes of a person that no tool has used and that still count
	// at this time. One of an earlier epoch does not.
	WaitingCodes(person string, now time.Time) (int, error)
}

// Tx reads and changes.
type Tx interface {
	View
	// NewPersonID is the id for somebody who is not here yet. It is PersonID with a key that
	// belongs to the installation, so it is the same in every copy of it.
	NewPersonID(Identity) string
	// SetFirstAdmin fills the FirstAdmin of the installation.
	SetFirstAdmin(person string) error
	// SavePerson adds a person or changes the one with this id. An identity belongs to
	// one person at most.
	SavePerson(Person) error
	SaveFamily(Family) error
	// SaveCredential adds a token or changes the one with this digest.
	SaveCredential(Credential) error
	// EndFamily takes a family and its tokens away, and EndFamilies all of a person.
	EndFamily(id string) error
	EndFamilies(person string) error
	// EndTools takes away the sign-ins that a tool has, whoever let it in. The store tells of
	// them as a Loss.
	EndTools(client string) error
	// Spend notes that a challenge was used, and says false when it was used before.
	Spend(challenge Digest, until time.Time) (bool, error)
	// Forget takes away what has no use after this time: families past their mark,
	// tokens that expired, and challenges. A used token for one use stays until then,
	// because its second use has to be noticed.
	Forget(now time.Time) error
}

// Changes makes the changes that a restore must not undo. It is called inside the
// transaction of the change and with its context.
type Changes interface {
	// Do calls Apply of the ending in this transaction, and writes there who did it. It
	// does nothing if the same order was done before, and gives ErrOtherOrder if its id
	// was used for another action or another person.
	Do(ctx context.Context, o Order, e Ending) (Done, error)
}

// Admins is the part of the rights that a sign-in touches. Both are called inside the
// transaction of the change and with its context. What they write has to be part of it:
// it goes when the transaction fails.
type Admins interface {
	// MakeFirst makes the person a Platform Admin. A restore must not undo it, and the
	// row of the person can be newer than the restored copy.
	MakeFirst(ctx context.Context, p Person, at time.Time) error
	// MayGo gives an error when the person is the last Platform Admin.
	MayGo(ctx context.Context, person string) error
}

// Waiting is the work that was stored for a person and has not been done.
type Waiting interface {
	// Stop ends it. As with Admins, that is a part of the transaction of the context.
	Stop(ctx context.Context, person string) error
}

// Loss is who lost a right with one change.
type Loss struct {
	People []string
	// Everyone is true when it can be anybody, such as with a list that left a project.
	Everyone bool
	// Families are sign-ins that are gone, with their open answers.
	Families []string
}

// Rights tells of lost rights, whatever made the change.
type Rights interface {
	// OnLoss asks for a call after each transaction in which somebody lost a right, before
	// whoever made the change hears that it is made. The call must not use the store.
	OnLoss(func(Loss))
}
