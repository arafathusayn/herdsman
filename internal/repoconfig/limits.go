package repoconfig

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/arafathusayn/herdsman/sdk/config"
	configv1 "github.com/arafathusayn/herdsman/sdk/config/v1"
)

// The profiles as a file spells them. They are written here because a command
// that only talks to the daemon may not import the policy engine.
const (
	profileRestricted   = "restricted"
	profileTrustedLocal = "trusted-local"
)

// Limits are the [policy] keys that something acts on.
type Limits struct {
	Profile string
	Deny    []string
	Roots   []string
	// NamesRoots says that roots were written, an empty list included: that
	// grants none, while saying nothing about roots narrows nobody's grant.
	NamesRoots bool
}

// StricterError is a start refused because Where states limits that the
// configuration governing it does not have.
type StricterError struct {
	Where string
	Keys  []string
}

func (e *StricterError) Error() string {
	return fmt.Sprintf("%s sets a stricter %s than the repository's configuration, and only that configuration governs what starts here: set it in the repository's herdsman.config file or in the user's configuration file, then start again", e.Where, strings.Join(e.Keys, ", "))
}

// LimitsOf reads the limits of a loaded configuration. A value that nothing
// can enforce is an error, because it would otherwise read as no limit.
func LimitsOf(result *config.Result) (Limits, error) {
	return limitsIn(result, result.Config, "")
}

// limitsIn reads the limits of section, which the result holds under prefix.
func limitsIn(result *config.Result, section *configv1.Config, prefix string) (Limits, error) {
	_, named := result.Sources[prefix+"policy.roots"]
	limits := Limits{Profile: section.GetPolicy().GetProfile(), Deny: section.GetPolicy().GetDeny(), Roots: section.GetPolicy().GetRoots(), NamesRoots: named}
	if !slices.Contains([]string{"", profileRestricted, profileTrustedLocal}, limits.Profile) {
		return Limits{}, fmt.Errorf("policy.profile %q is not %s or %s", limits.Profile, profileRestricted, profileTrustedLocal)
	}
	if slices.ContainsFunc(limits.Deny, func(entry string) bool { return strings.TrimSpace(entry) == "" }) {
		return Limits{}, errors.New("policy.deny has an empty entry")
	}
	return limits, nil
}

// Admit refuses a start for which stated, read from where, sets a stricter
// limit than governing, which is what the daemon reads for the repository. The
// stated limits are not applied instead: whatever acts on the route or the task
// later reads the repository's configuration again and would drop them.
func (stated Limits) Admit(where string, governing Limits) error {
	var keys []string
	if stated.Profile == profileRestricted && governing.Profile != profileRestricted {
		keys = append(keys, "policy.profile")
	}
	if slices.ContainsFunc(stated.Deny, func(entry string) bool { return !slices.Contains(governing.Deny, entry) }) {
		keys = append(keys, "policy.deny")
	}
	if stated.NamesRoots && slices.ContainsFunc(governing.Roots, func(root string) bool { return !slices.Contains(stated.Roots, root) }) {
		keys = append(keys, "policy.roots")
	}
	if len(keys) == 0 {
		return nil
	}
	return &StricterError{Where: where, Keys: keys}
}

// AdmitEnvironment is Admit for the environment of the command that asks for a
// start: it can name another file, or lay a policy over the files, and the
// daemon sees neither. governing is asked only when it does one of the two.
func AdmitEnvironment(opts config.Options, governing func() (Limits, error)) error {
	environ := opts.Environ
	if environ == nil {
		environ = os.Environ()
	}
	if !slices.ContainsFunc(environ, func(entry string) bool { return statesPolicy(entry, opts.ConfigPath != "") }) {
		return nil
	}
	const where = "the environment of this command (HERDSMAN_CONFIG or HERDSMAN_POLICY__...)"
	result, err := Load(opts)
	if err != nil {
		return err
	}
	stated, err := LimitsOf(result)
	if err != nil {
		return fmt.Errorf("%s: %w", where, err)
	}
	held, err := governing()
	if err != nil {
		return err
	}
	return stated.Admit(where, held)
}

// statesPolicy reports a variable that can change the policy. A file named on
// the command line takes the place of the one HERDSMAN_CONFIG names.
func statesPolicy(entry string, fileNamed bool) bool {
	name, value, _ := strings.Cut(entry, "=")
	if name == "HERDSMAN_CONFIG" {
		return value != "" && !fileNamed
	}
	rest, ours := strings.CutPrefix(name, "HERDSMAN_")
	section, _, nested := strings.Cut(rest, "__")
	return ours && nested && strings.EqualFold(section, "policy")
}

// AdmitFile is Admit for the configuration file a start in repo was given,
// with what the file says about that repository alone. The user's own file
// states nothing beyond governing: it is part of it, and its settings for the
// repository may be looser than its general ones.
func AdmitFile(repo, path string, governing Limits) error {
	if user, _, err := config.UserFile(config.Options{}); err == nil && filepath.Clean(path) == user {
		return nil
	}
	file, err := config.ReadFile(path)
	if err != nil {
		return err
	}
	stated, err := LimitsOf(file)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	if err := stated.Admit(path, governing); err != nil {
		return err
	}
	if len(file.Config.GetProjects()) == 0 {
		return nil
	}
	name, err := Key(repo)
	if err != nil {
		return err
	}
	key, err := spelling(name, slices.Collect(maps.Keys(file.Config.GetProjects())))
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	if stated, err = limitsIn(file, file.Config.GetProjects()[key], "projects."+key+"."); err != nil {
		return fmt.Errorf("%s: projects.%s: %w", path, key, err)
	}
	return stated.Admit(path, governing)
}
