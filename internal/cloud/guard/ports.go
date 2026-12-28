package guard

import (
	"context"

	"github.com/arafathusayn/herdsman/internal/cloud/people"
)

// SignIns says who a credential belongs to. *people.Service does.
type SignIns interface {
	// Authenticate takes an access token of the Cloud.
	Authenticate(ctx context.Context, access string) (people.Subject, error)
	// AuthenticateUsage takes a token of the identity provider.
	AuthenticateUsage(ctx context.Context, token string) (people.Subject, error)
}

// Rights knows the actions that a role can allow.
type Rights interface {
	Known(action string) bool
}
