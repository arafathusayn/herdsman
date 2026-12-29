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
	Installs Ensured = iota // it makes the service file, and starts the service
	Starts                  // the service file is there, and it starts the service
)

// Ensure makes sure that the daemon answers, for a command that found none. It only adds
// what is missing: it never replaces a file, and never stops or restarts anything. A daemon
// that runs or is starting is only waited for. What is not clear is refused. All of it has
// one deadline, and ends with ctx.
//
// It calls announce at most once, before it installs, enables or starts anything. Then it
// looks at everything again, because much can change while a person is told.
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
	told, installs := false, false
	tell := func(what Ensured) {
		if !told {
			told, installs = true, what == Installs
			announce(what)
		}
	}
	for {
		next, err := s.prepare(tell)
		switch next {
		case lookAgain:
		case answers:
			return nil
		case startIt:
			return s.startOnce(false)
		case startNew:
			if err != nil {
				return s.madeFile(err)
			}
			return s.startOnce(true)
		default:
			if installs {
				err = fmt.Errorf("%w. This command installed nothing", err)
			}
			return err
		}
	}
}

// step is what comes after prepare.
type step int

const (
	refused   step = iota // nothing was made or started
	lookAgain             // somebody else made the service file a moment ago
	answers               // the daemon of somebody else answers
	startIt               // the service can be started
	startNew              // the service file is new; with an error it is not started
)

// prepare looks, tells and looks again. Then it makes the service file if there is none.
func (s *Supervisor) prepare(tell func(Ensured)) (step, error) {
	// What runs is not judged, so this comes before the rest.
	if next, err := s.waitForOther(); next != startIt {
		return next, err
	}
	installed, err := s.inspect()
	if err != nil {
		return refused, err
	}
	var staged string
	if installed {
		tell(Starts)
	} else {
		if staged, err = s.stage(); err != nil {
			return refused, err
		}
		defer os.Remove(staged)
		tell(Installs)
	}

	// The slow reads of the data come first, and the locks last. Who has won meanwhile is
	// waited for, whatever the rest says.
	still, unclear := s.inspect()
	if next, err := s.waitForOther(); next != startIt {
		return next, err
	}
	switch {
	case unclear != nil:
		return refused, unclear
	case s.context().Err() != nil:
		return refused, s.context().Err()
	case s.remaining() == 0:
		return refused, fmt.Errorf("the checks before the start did not end within %s, so nothing was started", s.wait())
	case installed && !still:
		return refused, fmt.Errorf("the service file %s was removed meanwhile, so nothing was started", s.UnitPath())
	case installed:
		return startIt, nil
	case still:
		return lookAgain, nil
	}
	linked, err := linkDurable(staged, s.UnitPath())
	switch {
	case linked:
		return startNew, err
	case errors.Is(err, os.ErrExist):
		return lookAgain, nil
	}
	return refused, err
}

// inspect looks at all that a start needs, and is an error when something is not clear. The
// data comes first, because reading it can take seconds.
func (s *Supervisor) inspect() (installed bool, err error) {
	if err := s.checkData(); err != nil {
		return false, err
	}
	if installed, err = s.ownUnit(); err != nil {
		return false, err
	}
	if err := s.context().Err(); err != nil {
		return false, err
	}
	// A home that the daemon refuses would make the manager start it again and again.
	if err := checkPrivateHome(s.PrivateHome); err != nil {
		return false, err
	}
	return installed, s.makeLogFolder()
}

// waitForOther waits for a daemon that somebody else runs or starts. Without one, the next
// step is startIt.
func (s *Supervisor) waitForOther() (step, error) {
	by, err := s.taken()
	if err != nil {
		return refused, err
	}
	if by == "" {
		return startIt, nil
	}
	if err := s.waitFor(by); err != nil {
		return refused, err
	}
	return answers, nil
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
func (s *Supervisor) startOnce(made bool) error {
	if startErr := s.startOwn(); startErr != nil {
		by, err := s.taken()
		switch {
		case err == nil && by != "":
			return s.waitFor(by)
		case err != nil:
			startErr = err
		}
		if made {
			return s.madeFile(startErr)
		}
		return startErr
	}
	if _, err := s.waitHello(); err != nil {
		return fmt.Errorf("%w; its service stays installed and enabled. Look at it with herdsman daemon status and in %s", err, s.logPath())
	}
	return nil
}

// madeFile adds to err what this command leaves behind.
func (s *Supervisor) madeFile(err error) error {
	return fmt.Errorf("%w. This command made the service file %s and leaves it there", err, s.UnitPath())
}

// startOwn is start, but systemd enables only what this herdsman writes.
func (s *Supervisor) startOwn() error {
	if s.goos() == "darwin" {
		return s.start()
	}
	if err := s.reload(); err != nil {
		return err
	}
	if err := s.checkLoaded(); err != nil {
		return fmt.Errorf("%w, so this command did not enable or start it; look at it with: systemctl --user cat %s", err, systemdUnit)
	}
	return s.enableNow()
}

// stage writes the service file beside its place, under another name.
func (s *Supervisor) stage() (string, error) {
	text, err := s.UnitText()
	if err != nil {
		return "", err
	}
	dir := filepath.Dir(s.UnitPath())
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	return writeTemp(dir, []byte(text), 0o644)
}

// maxUnit is more than any service file of herdsman has.
const maxUnit = 64 << 10

// ownUnit reports whether the service file is there. One that this herdsman would not write
// can be somebody's own and is an error, and so is one that cannot be read.
func (s *Supervisor) ownUnit() (installed bool, err error) {
	path := s.UnitPath()
	have, err := readSmall(path, maxUnit)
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
	u, err := s.loadedUnit()
	if err != nil {
		return false, err
	}
	if u.dropIns == "" && (u.state == "not-found" || installed && u.state == "loaded" && sameExecutable(u.file, path)) {
		return installed, nil
	}
	return false, fmt.Errorf("%w, so it was left alone and nothing was started; look at it with: systemctl --user cat %s", u.notOurs(), systemdUnit)
}

// checkLoaded is an error unless the service that systemd has loaded is this herdsman's file
// and nothing else. The file is read first: when systemd needs no reload after that, it has
// loaded what was read.
func (s *Supervisor) checkLoaded() error {
	path := s.UnitPath()
	if text, err := readSmall(path, maxUnit); err != nil {
		return fmt.Errorf("the service file cannot be read (%v)", err)
	} else if !s.wouldWrite(string(text)) {
		return fmt.Errorf("the service file %s is not the one that this herdsman (%s) writes any more", path, s.Binary)
	}
	u, err := s.loadedUnit()
	if err != nil {
		return err
	}
	if u.state != "loaded" || !sameExecutable(u.file, path) || u.dropIns != "" || u.stale != "no" {
		return u.notOurs()
	}
	return nil
}

// loadedUnit is what systemd knows about the unit, which can be more than its file.
type loadedUnit struct{ state, file, dropIns, stale string }

func (u loadedUnit) notOurs() error {
	return fmt.Errorf("systemd has %s with the state %q from %q, the drop-ins %q and a reload needed %q, which is not the service that this herdsman writes", systemdUnit, u.state, u.file, u.dropIns, u.stale)
}

// loadedUnit asks systemd. An answer that leaves something out is an error.
func (s *Supervisor) loadedUnit() (u loadedUnit, err error) {
	// Without --all it leaves out what is empty.
	out, err := s.query("systemctl", "--user", "show", "--all", "-p", "LoadState", "-p", "FragmentPath", "-p", "DropInPaths", "-p", "NeedDaemonReload", systemdUnit)
	if err != nil {
		return u, fmt.Errorf("reading what systemd has loaded: %v", err)
	}
	for key, value := range map[string]*string{"LoadState=": &u.state, "FragmentPath=": &u.file, "DropInPaths=": &u.dropIns, "NeedDaemonReload=": &u.stale} {
		var there bool
		if *value, there = fieldText(out, key); !there {
			return u, fmt.Errorf("systemd did not say %s for %s, so nothing was started", strings.TrimSuffix(key, "="), systemdUnit)
		}
	}
	return u, nil
}

// fieldText is the rest of the first line that starts with key, if there is one.
func fieldText(out, key string) (string, bool) {
	for line := range strings.Lines(out) {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), key); ok {
			return v, true
		}
	}
	return "", false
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

// checkData goes on only when a start surely converts nothing and can read what is there. The
// manager would start a daemon that cannot read its data again and again, and a conversion
// cannot be taken back.
func (s *Supervisor) checkData() error {
	if _, err := ReadRoutes(s.PrivateHome); err != nil {
		return fmt.Errorf("nothing was started, because the daemon could not read %s: %w", filepath.Join(s.PrivateHome, "daemon", "routes.json"), err)
	}
	return s.checkAccount()
}

// checkAccount wants an account database with the schema of this herdsman, or surely none.
func (s *Supervisor) checkAccount() error {
	path := filepath.Join(s.PrivateHome, "daemon", "account.db")
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		// The daemon makes a new one, but not over what is left of another one.
		for _, side := range []string{"-wal", "-shm", "-journal"} {
			if _, err := os.Lstat(path + side); err == nil {
				return fmt.Errorf("nothing was started, because %s is there without its database %s", path+side, path)
			} else if !errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("nothing was started, because the data cannot be checked: %w", err)
			}
		}
		return nil
	}
	anyway := "herdsman daemon install"
	if s.Installed() {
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
