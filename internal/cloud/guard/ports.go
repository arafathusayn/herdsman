package guard

import (
	"context"

	"github.com/arafathusayn/herdsman/internal/cloud/access"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
)

// SignIns says who a credential belongs to. *people.Service does.
type SignIns interface {
	// Authenticate takes an access token of the Cloud.
	Authenticate(ctx context.Context, access string) (people.Subject, error)
	// AuthenticateUsage takes a token of the identity provider.
	AuthenticateUsage(ctx context.Context, token string) (people.Subject, error)
}

// Rights knows the actions that a role can allow. *access.Policy does.
type Rights interface {
	Known(action string) bool
}

// Table loads the rights that ship with the program. No other package may do so: a use
// case gets them from whoever joins the parts, together with this guard.
func Table() (*access.Policy, error) { return access.Builtin() }
