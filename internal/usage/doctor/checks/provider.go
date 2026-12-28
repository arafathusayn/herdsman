package checks

import (
	"context"
	"errors"
	"strings"

	"github.com/arafathusayn/herdsman/internal/usage/doctor"
)

// ErrOtherIssuer is a provider that has another name than the settings give it.
var ErrOtherIssuer = errors.New("the provider calls itself by another address than the settings do")

// ProviderCheck looks whether the sign-in provider of each organisation answers.
type ProviderCheck struct {
	Facts
	// Reach asks a provider for its description, and sends nothing about anybody.
	Reach func(ctx context.Context, issuer string) error
}

// Name implements doctor.Check.
func (ProviderCheck) Name() string { return "provider" }

// Look implements doctor.Check.
func (c ProviderCheck) Look(ctx context.Context) []doctor.Finding {
	s, skip := c.settings(ctx)
	if skip != nil {
		return skip
	}
	return beside(s.Orgs, func(o Org) doctor.Finding { return of(c.reach(ctx, o), o.Name) })
}

func (c ProviderCheck) reach(ctx context.Context, o Org) doctor.Finding {
	if o.Issuer == "" {
		return skipped(complete(o.Name), "the settings name no provider")
	}
	show := doctor.Command("curl", "-sS", strings.TrimSuffix(o.Issuer, "/")+"/.well-known/openid-configuration")
	switch err := c.Reach(ctx, o.Issuer); {
	case err == nil:
		return ok("%s answers", o.Issuer)
	case errors.Is(err, ErrOtherIssuer):
		return failed(show, "%v; the command shows its own as issuer, which has to be in usage.orgs.%s.issuer", err, o.Name)
	default:
		return failed(show, "%v", err)
	}
}
