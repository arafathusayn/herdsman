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
type Store interface {
	Read(ctx context.Context, fn func(context.Context, View) error) error
	Write(ctx context.Context, fn func(context.Context, Tx) error) error
}

// View reads. A row that is not there gives false and no error, and an Installation that
// was never set is the zero value.
type View interface {
	Installation() (Installation, error)
	Person(id string) (Person, bool, error)
	PersonBy(Identity) (Person, bool, error)
	Family(id string) (Family, bool, error)
	Credential(Digest) (Credential, bool, error)
}

// Tx reads and changes.
type Tx interface {
	View
	SetInstallation(Installation) error
	// SavePerson adds a person or changes the one with this id. An identity belongs to
	// one person at most.
	SavePerson(Person) error
	SaveFamily(Family) error
	// SaveCredential adds a token or changes the one with this digest.
	SaveCredential(Credential) error
	// EndFamily takes a family and its tokens away, EndFamilies all of a person, and
	// EndEverybody all there are.
	EndFamily(id string) error
	EndFamilies(person string) error
	EndEverybody() error
	// Spend notes that a challenge was used, and says false when it was used before.
	Spend(challenge Digest, until time.Time) (bool, error)
	// Forget takes away what has no use after this time: families past their mark,
	// tokens that expired, and challenges. A used renewal token stays until then,
	// because its second use has to be noticed.
	Forget(now time.Time) error
}

// Admins is the part of the rights that a sign-in touches. Both are called inside the
// transaction of the change.
type Admins interface {
	// MakeFirst makes the person a Platform Admin.
	MakeFirst(ctx context.Context, person string) error
	// MayGo gives an error when the person is the last Platform Admin.
	MayGo(ctx context.Context, person string) error
}

// Waiting is the work that was stored for a person and has not been done.
type Waiting interface {
	// Stop ends it, inside the transaction of the end of the access.
	Stop(ctx context.Context, person string) error
}
