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
		return []doctor.Finding{failed(repair(err), "%v; take it out, and replace it at the provider when it was a real secret", err)}
	case err != nil: // It says what is wrong, and shows no value of [usage].
		return []doctor.Finding{failed(repair(err), "%v", err)}
	case len(s.Orgs) == 0:
		return []doctor.Finding{failed(setUp, "usage reporting is not set up")}
	case !s.Enabled:
		return []doctor.Finding{failed(s.set("usage.enabled", "true"), "usage reporting is switched off, so nothing is reported")}
	}
	var out []doctor.Finding
	labels := map[string][]string{}
	for _, a := range s.addresses() {
		labels[a.org] = append(labels[a.org], a.label)
	}
	for _, o := range s.Orgs {
		if missing := o.missing(); len(missing) > 0 {
			out = append(out, of(failed(complete(o.Name), "usage.orgs.%s has no %s", o.Name, strings.Join(missing, ", ")), o.Name))
			continue
		}
		out = append(out, of(ok("reports about %s go to %s", strings.Join(o.Services, ", "), strings.Join(labels[o.Name], " and ")), o.Name))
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
	case len(broken.Variables) > 0:
		return doctor.Command(append([]string{"unset"}, broken.Variables...)...)
	case broken.Path == "":
		return doctor.Again
	}
	return edit(broken.Path)
}
