package daemon

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/statedir"
)

// Ensured is what Ensure does because no daemon runs.
type Ensured int

const (
	Installs Ensured = iota // it wrote the service file, and starts the service
	Starts                  // the service file is there, and it starts the service
)

// Ensure makes sure that the daemon answers, for a command that found none. It only adds
// what is missing: it never replaces a file, and never stops or restarts anything. A daemon
// that runs or is starting is only waited for. What is not clear is refused, and then
// nothing has changed. All of it has one deadline, and ends with ctx.
//
// It calls announce once, before it enables and starts the service, and not at all when it
// does neither.
func (s *Supervisor) Ensure(ctx context.Context, announce func(Ensured)) error {
	s.begin()
	s.ctx = ctx
	defer func() { s.ctx = nil }()
	err := s.ensure(announce)
	if err != nil && ctx.Err() != nil {
		return ctx.Err() // A manager that was cut off says less.
	}
	return err
}

func (s *Supervisor) ensure(announce func(Ensured)) error {
	if !filepath.IsAbs(s.Binary) {
		return fmt.Errorf("the binary path %s is not absolute", s.Binary)
	}
	for {
		by, err := s.taken()
		if err != nil {
			return err
		}
		if by != "" {
			return s.waitFor(by)
		}
		installed, err := s.ownUnit()
		if err != nil {
			return err
		}
		if err := s.checkAccount(installed); err != nil {
			return err
		}
		// A home that the daemon refuses would make the manager start it again and again.
		if err := checkPrivateHome(s.PrivateHome); err != nil {
			return err
		}
		if err := s.makeLogFolder(); err != nil {
			return err
		}
		if err := s.context().Err(); err != nil {
			return err
		}
		if installed {
			announce(Starts)
			return s.startOnce()
		}
		published, err := s.publish()
		if published {
			announce(Installs) // Nothing can fail between the file and this.
		}
		switch {
		case errors.Is(err, os.ErrExist) && !published && s.remaining() > 0:
			continue // Somebody else was faster, so everything is looked at again.
		case err != nil:
			return err
		}
		return s.startOnce()
	}
}

// taken says what already runs or starts the daemon, or "". Only a daemon outside the
// service manager that names another folder is an error at once: it never answers here.
func (s *Supervisor) taken() (by string, err error) {
	found, err := s.look()
	if err != nil {
		return "", err
	}
	switch {
	case found.manual() && found.lock.PID != 0 && found.lock.PrivateHome != s.PrivateHome:
		return "", &ErrRunning{Holder: found.lock}
	case found.held && found.lock.PID != 0:
		return fmt.Sprintf("pid %d (version %s, socket %s) holds %s", found.lock.PID, found.lock.Version, found.lock.Socket, AccountLockPath(s.Home)), nil
	case found.held:
		return "a daemon holds " + AccountLockPath(s.Home), nil
	case found.loaded:
		return "the service manager has the service of " + s.UnitPath() + " loaded", nil
	}
	held, err := stateLockState(s.PrivateHome)
	if err != nil {
		return "", err
	}
	if held {
		return "a daemon holds " + filepath.Join(s.PrivateHome, stateLockName), nil
	}
	return "", found.noManager
}

// waitFor waits for the daemon of somebody else, and never looks at the locks meanwhile: a
// look holds a lock for a moment, in which a daemon that starts cannot take it.
func (s *Supervisor) waitFor(by string) error {
	if _, err := s.waitHello(); err != nil {
		return fmt.Errorf("%w; %s. It was left alone; look at it with: herdsman daemon status", err, by)
	}
	return nil
}

// startOnce starts the service, unless another command does so at the same time.
func (s *Supervisor) startOnce() error {
	if startErr := s.start(); startErr != nil {
		by, err := s.taken()
		if err != nil {
			return err
		}
		if by == "" {
			return startErr
		}
		return s.waitFor(by)
	}
	if _, err := s.waitHello(); err != nil {
		return fmt.Errorf("%w; its service stays installed and enabled. Look at it with herdsman daemon status and in %s", err, s.logPath())
	}
	return nil
}

// publish writes the service file where there is none.
func (s *Supervisor) publish() (published bool, err error) {
	text, err := s.UnitText()
	if err != nil {
		return false, err
	}
	if err := os.MkdirAll(filepath.Dir(s.UnitPath()), 0o755); err != nil {
		return false, err
	}
	return createDurable(s.UnitPath(), []byte(text), 0o644)
}

// ownUnit reports whether the service file is there. One that this herdsman would not write
// can be somebody's own and is an error, and so is one that cannot be read.
func (s *Supervisor) ownUnit() (installed bool, err error) {
	path := s.UnitPath()
	have, err := readSmall(path, 64<<10)
	installed = !errors.Is(err, os.ErrNotExist)
	if installed && err != nil {
		return false, fmt.Errorf("the service file cannot be read (%v), so nothing was started; herdsman daemon install replaces it", err)
	}
	if installed && !s.wouldWrite(string(have)) {
		return false, fmt.Errorf("the service file %s is not the one that this herdsman (%s) writes, so it was left alone and nothing was started; herdsman daemon install replaces it", path, s.Binary)
	}
	if s.goos() == "darwin" {
		return installed, nil
	}
	// systemd reads other folders too, and another file can go before this one.
	out, err := s.query("systemctl", "--user", "show", "-p", "LoadState", "-p", "FragmentPath", systemdUnit)
	if err != nil {
		return false, fmt.Errorf("reading the systemd unit's file: %v", err)
	}
	state, file := fieldText(out, "LoadState="), fieldText(out, "FragmentPath=")
	if state == "not-found" || installed && state == "loaded" && sameExecutable(file, path) {
		return installed, nil
	}
	return false, fmt.Errorf("systemd has %s with the state %q from %q, which is not the file that this herdsman writes, so it was left alone and nothing was started; look at it with: systemctl --user cat %s", systemdUnit, state, file, systemdUnit)
}

// fieldText is the rest of the first line that starts with key.
func fieldText(out, key string) string {
	for line := range strings.Lines(out) {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), key); ok {
			return v
		}
	}
	return ""
}

// wouldWrite reports whether text is the whole unit of this herdsman and this private home.
// It can name the program by another path to the same file, such as a package manager's link.
func (s *Supervisor) wouldWrite(text string) bool {
	own := *s
	if program, ok := s.unitProgram(text); ok && filepath.IsAbs(program) && sameExecutable(program, s.Binary) {
		own.Binary = program
	}
	want, err := own.UnitText()
	return err == nil && text == want
}

// unitProgram is the program that a unit names in the place where UnitText names one.
func (s *Supervisor) unitProgram(text string) (string, bool) {
	const mark = "@program@"
	marked := *s
	marked.Binary = mark
	form, err := marked.UnitText()
	if err != nil {
		return "", false
	}
	before, after, _ := strings.Cut(form, mark)
	text, found := strings.CutPrefix(text, before)
	text, ended := strings.CutSuffix(text, after)
	if !found || !ended {
		return "", false
	}
	if s.goos() == "darwin" {
		var program string
		err := xml.Unmarshal([]byte("<string>"+text+"</string>"), &program)
		return program, err == nil
	}
	return strings.NewReplacer(`\\`, `\`, `\"`, `"`, "%%", "%", "$$", "$").Replace(text), true
}

// checkAccount goes on only when a start surely converts nothing: the account database is not
// there, or it has the schema of this herdsman. The manager would start a daemon that cannot
// read its data again and again, and a conversion cannot be taken back.
func (s *Supervisor) checkAccount(installed bool) error {
	path := filepath.Join(s.PrivateHome, "daemon", "account.db")
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	anyway := "herdsman daemon install"
	if installed {
		anyway = "herdsman daemon start"
	}
	c, err := store.Open(path, store.Reader, store.KindAccount)
	if err == nil {
		err = c.Close()
	}
	switch {
	case err == nil:
		return nil
	case errors.Is(err, store.ErrSchemaOlder):
		return fmt.Errorf("nothing was started, because the data in %s is from an earlier herdsman, or empty. A start converts it for good. For a way back, first make an export with that earlier version, because only that one can. To convert it now: %s", path, anyway)
	case errors.Is(err, store.ErrSchemaNewer):
		return fmt.Errorf("nothing was started, because the data is from a newer herdsman: %w", err)
	}
	return fmt.Errorf("nothing was started, because the data cannot be checked: %w. To start the daemon all the same: %s", err, anyway)
}

// EnsureRunning is for a command that found no daemon, and starts it. When it is not
// installed, it installs it as `herdsman daemon install` does. See Supervisor.Ensure.
//
// It does so only for the usual folder. The account has one service, and one for a folder
// that somebody uses for a trial would take its place.
func (a *AdminEnv) EnsureRunning(ctx context.Context) error {
	dir, err := statedir.Resolve("", a.env)
	if err != nil {
		return err
	}
	usual, err := statedir.Resolve("", func(string) string { return "" })
	if err != nil {
		return err
	}
	if dir.Overridden || filepath.Clean(dir.Root) != usual.Root {
		return fmt.Errorf("no daemon runs for the folder %s, and only the one for %s is started by itself. Start this one in another terminal, with the same environment: herdsman daemon run", dir.Root, usual.Root)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	if err := a.supervisor(home, usual.Root).Ensure(ctx, a.announce); err != nil {
		return err
	}
	a.warnStale(usual.Root)
	return nil
}

// announce says what a person did not ask for by name, and how to undo it.
func (a *AdminEnv) announce(what Ensured) {
	text := "herdsman: the daemon was not running, so its service is being started. It goes on with recorded work, and starts at each login from now on\n" +
		"herdsman: to stop it again: herdsman daemon stop\n"
	if what == Installs {
		text = "herdsman: the daemon was not installed, so it is being installed as your service and started. It goes on with recorded work, and starts at each login from now on\n" +
			"herdsman: to undo this: herdsman daemon uninstall\n"
	}
	fmt.Fprint(a.Stderr, text)
}
