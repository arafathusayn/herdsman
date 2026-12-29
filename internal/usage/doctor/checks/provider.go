package checks

import (
	"context"
	"errors"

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
	return beside(s.Orgs, func(o Org) doctor.Finding { return of(c.reach(ctx, s, o), o.Name) })
}

func (c ProviderCheck) reach(ctx context.Context, s Settings, o Org) doctor.Finding {
	if o.Issuer == "" {
		return skipped(s.edit(o.key("issuer")), "the settings name no provider")
	}
	switch err := c.Reach(ctx, o.Issuer); {
	case err == nil:
		return ok("%s answers", origin(o.Issuer))
	case errors.Is(err, ErrOtherIssuer):
		return failed(s.edit(o.key("issuer")), "%v; correct %s", err, o.key("issuer"))
	default:
		return failed(doctor.Command("curl", "-sSv", origin(o.Issuer)), "%s; the command shows where it ends", why(err))
	}
}

// why is what a provider that cannot be used did wrong.
func why(err error) string {
	text := known(err.Error(), "it does not answer as a sign-in provider")
	if text == inDescription {
		return text + " is not a plain one that begins with https"
	}
	return text
}
