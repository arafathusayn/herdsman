// Package checks has the checks of herdsman usage doctor. Each knows its own small
// ports and no other check. What several of them need, the settings and the daemon's
// answer, is read once, in Facts.
package checks

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/arafathusayn/herdsman/internal/usage/doctor"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
)

// Settings are the person's settings, as far as a check needs them.
type Settings struct {
	Path       string // the file that has them, where a change goes
	Named      bool   // HERDSMAN_CONFIG names that file
	Digest     string // names the settings as they count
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

// SettingsError says why the settings cannot be used.
type SettingsError struct {
	Path      string   // the file to change; empty when it is not known
	Secret    bool     // a secret is in it, or a place for one
	Variables []string // of the environment, which may not set [usage]
	Err       error
}

func (e *SettingsError) Error() string { return e.Err.Error() }
func (e *SettingsError) Unwrap() error { return e.Err }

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
	setUp   = "herdsman auth setup"
	restart = "herdsman daemon restart"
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

func logOut(org string) string { return doctor.Command("herdsman", "auth", "logout", "--org", org) }

func complete(org string) string { return doctor.Command("herdsman", "auth", "setup", "--org", org) }

func status(org string) string { return doctor.Command("herdsman", "usage", "status", "--org", org) }

// edit opens a file in the person's own editor.
func edit(path string) string { return `"${EDITOR:-vi}" ` + doctor.Command(path) }

// set is the command that changes one key in the file that the settings are in.
func (s Settings) set(key, value string) string {
	return doctor.Command("herdsman", "config", "set", key, value, "-c", s.Path)
}

// without is the command that takes one item from a list of the settings.
func (s Settings) without(key string, items []string, item string) string {
	left := slices.DeleteFunc(slices.Clone(items), func(one string) bool { return one == item })
	if len(left) == 0 {
		return doctor.Command("herdsman", "config", "unset", key, "-c", s.Path)
	}
	return s.set(key, strings.Join(left, ","))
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
		return nil, []doctor.Finding{skipped(wake(err), "only the daemon knows this, and it gave no answer")}
	case d.GetSettingsDigest() != s.Digest:
		return nil, []doctor.Finding{skipped(s.align(), "the daemon has other usage settings than this command")}
	}
	return d, nil
}

// align is the next step when the daemon has other settings than these.
func (s Settings) align() string {
	if s.Named {
		return "unset HERDSMAN_CONFIG"
	}
	return restart
}

// wake is the next step when the daemon gives no answer.
func wake(err error) string {
	switch {
	case errors.Is(err, ErrDown):
		return "herdsman daemon start"
	case errors.Is(err, ErrNotInstalled):
		return "herdsman daemon install"
	}
	return restart
}
