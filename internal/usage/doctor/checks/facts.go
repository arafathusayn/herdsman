// Package checks has the checks of herdsman usage doctor. Each knows its own small
// ports and no other check. What several of them need, the settings and the daemon's
// answer, is read once, in Facts.
package checks

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/arafathusayn/herdsman/internal/usage/doctor"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
)

// Settings are the person's settings, as far as a check needs them.
type Settings struct {
	Path       string            // the person's own file, where a new key goes
	Files      map[string]string // the file that sets each key
	Joined     map[string]bool   // the keys that two files set, so that a list of them is in both
	Named      bool              // HERDSMAN_CONFIG names one of them
	Digest     string            // names the settings as they count
	Enabled    bool
	Port       int      // of the receiver
	Containers []string // the programs that run an agent in a container
	Orgs       []Org    // by name; none when nothing is set up
}

// Org is one organisation of the settings.
type Org struct {
	Name, Issuer, ClientID string
	Claims                 map[string]string
	Endpoints, Services    []string
}

// key is a key of this organisation, or all of them without a name.
func (o Org) key(name string) string {
	return strings.TrimSuffix("usage.orgs."+o.Name+"."+name, ".")
}

// SettingsError says why the settings cannot be used.
type SettingsError struct {
	Path      string   // the file to change; empty when it is not known
	Secret    bool     // a secret is in it, or a place for one
	Variables []string // of the environment, which may not set [usage]
	Unnamed   bool     // such variables are there, and not all of their names can be shown
	Why       string   // is shown, so it has no value of the settings in it
}

func (e *SettingsError) Error() string { return e.Why }

var (
	// ErrDown says that the daemon does not run, and ErrNotInstalled that no service of
	// the system would start it either.
	ErrDown         = errors.New("the daemon is not running")
	ErrNotInstalled = errors.New("the daemon is not installed")
	// ErrOtherVersion says that the daemon does not know this question.
	ErrOtherVersion = errors.New("the daemon that runs is of another version than this command")
	// ErrStuck says that something did not answer in time.
	ErrStuck = errors.New("no answer came in time")
)

// Facts are what more than one check needs.
type Facts struct {
	Settings func(ctx context.Context) (Settings, error)
	// Daemon is what the daemon knows. It tries nothing out for that.
	Daemon func(ctx context.Context) (*daemonv1.UsageServiceStatusResponse, error)
	// Status is the command that looks at the daemon, and Start the one for a daemon that is
	// not there. Note is what a person has to know before that one.
	Status, Start, Note string
}

// Once asks one time, for everybody who wants to know. After limit the answer is
// ErrStuck, also when load does not keep to its context, as a file on a network
// folder does not.
func Once[T any](limit time.Duration, load func(ctx context.Context) (T, error)) func(ctx context.Context) (T, error) {
	type answer struct {
		got T
		err error
	}
	ask := sync.OnceValue(func() answer {
		ctx, cancel := context.WithTimeout(context.Background(), limit)
		defer cancel()
		loaded := make(chan answer, 1) // So that a late one can end.
		go func() {
			got, err := load(ctx)
			loaded <- answer{got, err}
		}()
		select {
		case a := <-loaded:
			return a
		case <-ctx.Done():
			return answer{err: ErrStuck}
		}
	})
	return func(ctx context.Context) (T, error) {
		asked := make(chan answer, 1)
		go func() { asked <- ask() }()
		select {
		case a := <-asked:
			return a.got, a.err
		case <-ctx.Done():
			var none T
			return none, ErrStuck
		}
	}
}

const (
	setUp = "herdsman auth setup"
	show  = "herdsman config show"
)

func ok(format string, args ...any) doctor.Finding {
	return doctor.Finding{State: doctor.OK, Detail: fmt.Sprintf(format, args...)}
}

func failed(next, format string, args ...any) doctor.Finding {
	return doctor.Finding{State: doctor.Failed, Detail: fmt.Sprintf(format, args...), Next: next}
}

func skipped(next, format string, args ...any) doctor.Finding {
	return doctor.Finding{State: doctor.Skipped, Detail: fmt.Sprintf(format, args...), Next: next}
}

// of says which organisation, and which address of it, a finding is about.
func of(f doctor.Finding, org string, address ...string) doctor.Finding {
	f.Org, f.Address = org, strings.Join(address, "")
	return f
}

func logIn(org string) string { return doctor.Command("herdsman", "auth", "login", "--org", org) }

// costly adds what a new sign-in deletes to a finding that leads to one.
func costly(f doctor.Finding, o *daemonv1.UsageOrgStatus) doctor.Finding {
	if costs := doctor.SignInCosts(o.GetPersonalWaiting()); costs != "" {
		f.Detail += "; " + costs
	}
	return f
}

func logOut(org string) string { return doctor.Command("herdsman", "auth", "logout", "--org", org) }

func status(org string) string { return doctor.Command("herdsman", "usage", "status", "--org", org) }

// edit opens a file in the person's own editor.
func edit(path string) string { return `"${EDITOR:-vi}" ` + doctor.Command(path) }

// file is the file that sets a key. One that is nowhere yet belongs beside the nearest
// that is.
func (s Settings) file(key string) string {
	keys := slices.Sorted(maps.Keys(s.Files))
	for at := key; at != ""; at = at[:max(0, strings.LastIndexByte(at, '.'))] {
		for _, one := range keys {
			if one == at || strings.HasPrefix(one, at+".") {
				return s.Files[one]
			}
		}
	}
	return s.Path
}

// edit opens the file that sets a key.
func (s Settings) edit(key string) string { return edit(s.file(key)) }

// entry says where an item of a list is, and the command that opens it. A list that two
// files make together has no such command: the place does not say which file it is in.
func (s Settings) entry(key string, place int) (where, next string) {
	where = fmt.Sprintf("entry %d of %s", place, key)
	if s.Joined[key] {
		return where + ", of the list that your settings and the file in HERDSMAN_CONFIG make together", ""
	}
	return where, s.edit(key)
}

// set is the command that changes one key in the file that sets it.
func (s Settings) set(key, value string) string {
	return doctor.Command("herdsman", "config", "set", key, value, "-c", s.file(key))
}

// org returns one organisation. It is empty for one that left the settings.
func (s Settings) org(name string) Org {
	for _, o := range s.Orgs {
		if o.Name == name {
			return o
		}
	}
	return Org{Name: name}
}

// settings returns the settings, or why a check that needs them is skipped.
func (f Facts) settings(ctx context.Context) (Settings, []doctor.Finding) {
	s, err := f.Settings(ctx)
	switch {
	case err != nil:
		return s, []doctor.Finding{skipped(repair(err), "the settings have to be repaired first")}
	case len(s.Orgs) == 0:
		return s, []doctor.Finding{skipped(setUp, "no organisation is set up")}
	}
	return s, nil
}

// daemon returns what the daemon says, or why a check that needs it is skipped. With
// other settings than these its answer would be about something else.
func (f Facts) daemon(ctx context.Context, s Settings) (*daemonv1.UsageServiceStatusResponse, []doctor.Finding) {
	d, err := f.Daemon(ctx)
	switch {
	case err != nil:
		next, note := f.wake(err)
		return nil, []doctor.Finding{skipped(next, "only the daemon knows this, and it gave no answer%s", note)}
	case d.GetSettingsDigest() != s.Digest:
		next, detail := f.align(s)
		return nil, []doctor.Finding{skipped(next, "%s", detail)}
	}
	return d, nil
}

// align is the next step when the daemon has other settings than these.
func (f Facts) align(s Settings) (next, detail string) {
	const other = "the daemon has other usage settings than this command"
	if s.Named {
		return "unset HERDSMAN_CONFIG", other
	}
	return f.Status, other + "; it reads them when it is restarted"
}

// wake is the next step when the daemon gives no answer, and what to know before it.
func (f Facts) wake(err error) (next, note string) {
	switch {
	case !errors.Is(err, ErrDown) && !errors.Is(err, ErrNotInstalled):
		return f.Status, ""
	case f.Note != "":
		return f.Start, ". " + f.Note
	}
	return f.Start, ""
}
