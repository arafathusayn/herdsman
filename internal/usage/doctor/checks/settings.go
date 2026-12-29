package checks

import (
	"context"
	"errors"
	"strings"

	"github.com/arafathusayn/herdsman/internal/usage/doctor"
)

// SettingsCheck looks whether the settings are there, can be used and are whole.
type SettingsCheck struct{ Facts }

// Name implements doctor.Check.
func (SettingsCheck) Name() string { return "settings" }

// Look implements doctor.Check.
func (c SettingsCheck) Look(ctx context.Context) []doctor.Finding {
	s, err := c.Settings(ctx)
	broken, _ := errors.AsType[*SettingsError](err)
	switch {
	case errors.Is(err, ErrStuck):
		return []doctor.Finding{failed(repair(err), "the settings file does not answer, as on a network folder that is away")}
	case broken != nil && broken.Secret:
		return []doctor.Finding{failed(repair(err), "%s; take it out, and replace it at the provider when it was a real secret", broken.Why)}
	case broken != nil && broken.Unnamed:
		return []doctor.Finding{failed(repair(err), "%s; take each variable out that begins with HERDSMAN_USAGE__", broken.Why)}
	case broken != nil:
		return []doctor.Finding{failed(repair(err), "%s", broken.Why)}
	case err != nil: // Its text can be from anywhere.
		return []doctor.Finding{failed(show, "the settings cannot be read; the command says why")}
	case len(s.Orgs) == 0:
		return []doctor.Finding{failed(setUp, "usage reporting is not set up")}
	case !s.Enabled:
		return []doctor.Finding{failed(s.set("usage.enabled", "true"), "usage reporting is switched off, so nothing is reported")}
	}
	var out []doctor.Finding
	for _, o := range s.Orgs {
		if missing := o.missing(); len(missing) > 0 {
			out = append(out, of(failed(s.edit(o.key("")), "usage.orgs.%s has no %s", o.Name, strings.Join(missing, ", ")), o.Name))
			continue
		}
		out = append(out, of(ok("usage.orgs.%s has all it needs", o.Name), o.Name))
	}
	return out
}

// missing are the keys that an organisation needs and does not have.
func (o Org) missing() (keys []string) {
	for _, needs := range []struct {
		key   string
		there bool
	}{
		{"issuer", o.Issuer != ""},
		{"client_id", o.ClientID != ""},
		{"required_claims", len(o.Claims) > 0},
		{"endpoints", len(o.Endpoints) > 0},
		{"services", len(o.Services) > 0},
	} {
		if !needs.there {
			keys = append(keys, needs.key)
		}
	}
	return keys
}

// repair is the next step for settings that cannot be used.
func repair(err error) string {
	broken, _ := errors.AsType[*SettingsError](err)
	switch {
	case broken == nil:
		return doctor.Again
	case broken.Unnamed:
		return "env | grep -o '^HERDSMAN_USAGE__[^=]*'"
	case len(broken.Variables) > 0:
		return doctor.Command(append([]string{"unset"}, broken.Variables...)...)
	case broken.Path == "":
		return doctor.Again
	}
	return edit(broken.Path)
}
