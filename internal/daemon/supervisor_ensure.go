package daemon

import (
	"cmp"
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

// Ensure makes sure that the daemon answers, for a command that found none. It only adds
// what is missing: it never replaces a file, and never stops or restarts anything. A daemon
// that runs or is starting is only waited for. What is not clear is refused. All of it has
// one deadline, and ends with ctx.
//
// It calls announce at most once, before it installs, enables or starts anything. Then it
// looks at everything again, because much can change while a person is told.
//
// The outcome says what this command did, also with an error. The error says only why it did
// not go on.
func (s *Supervisor) Ensure(ctx context.Context, announce func(Ensured)) (*EnsureOutcome, error) {
	s.begin()
	s.ctx = ctx
	defer func() { s.ctx = nil }()
	out := &EnsureOutcome{File: s.UnitPath()}
	err := s.ensure(announce, out)
	if err != nil && ctx.Err() != nil {
		err = ctx.Err() // A manager that was cut off says less.
	}
	return out, err
}

func (s *Supervisor) ensure(announce func(Ensured), out *EnsureOutcome) error {
	if !filepath.IsAbs(s.Binary) {
		return fmt.Errorf("the binary path %s is not absolute", s.Binary)
	}
	tell := func(what Ensured) {
		if out.Announced == SaysNothing {
			out.Announced = what
			announce(what)
		}
	}
	for {
		next, err := s.prepare(tell, out)
		switch next {
		case lookAgain:
			if s.remaining() == 0 {
				return fmt.Errorf("the service file %s changed again and again for %s", s.UnitPath(), s.wait())
			}
		case answers:
			out.Another = true
			return nil
		case startIt:
			return s.startOnce(out)
		default:
			return err
		}
	}
}

// step is what comes after prepare.
type step int

const (
	refused   step = iota // nothing is started
	lookAgain             // somebody else made the service file a moment ago
	answers               // the daemon of somebody else answers
	startIt               // the service can be started
)

// prepare looks, tells and looks again. Then it makes the service file if there is none, and
// notes that and what it leaves behind.
func (s *Supervisor) prepare(tell func(Ensured), out *EnsureOutcome) (step, error) {
	// What runs is not judged, so this comes before the rest.
	if next, err := s.waitForOther(); next != startIt {
		return next, err
	}
	installed, err := s.inspect()
	if errors.Is(err, errNewFile) {
		return lookAgain, nil
	}
	if err != nil {
		return refused, err
	}
	if !installed && s.unasked {
		return refused, s.notInstalled()
	}
	var staged string
	if installed {
		tell(Starts)
	} else {
		if staged, err = s.stage(); err != nil {
			if both, ok := errors.AsType[*leftoverError](err); ok {
				out.Leftovers, err = append(out.Leftovers, both.left), both.err
			}
			return refused, err
		}
		defer func() { out.tidy(staged) }()
		tell(Installs)
	}

	// The slow reads of the data come first, and the locks last. Who has won meanwhile is
	// waited for, whatever the rest says.
	still, unclear := s.inspect()
	if next, err := s.waitForOther(); next != startIt {
		return next, err
	}
	switch {
	case errors.Is(unclear, errNewFile):
		return lookAgain, nil
	case unclear != nil:
		return refused, unclear
	case s.context().Err() != nil:
		return refused, s.context().Err()
	case s.remaining() == 0:
		return refused, fmt.Errorf("the checks before the start did not end within %s", s.wait())
	case installed && !still:
		return refused, fmt.Errorf("the service file %s was removed meanwhile", s.UnitPath())
	case installed:
		return startIt, nil
	case still:
		return lookAgain, nil
	}
	// The file can be there although it is not surely on the disk.
	out.Made, err = linkDurable(staged, s.UnitPath())
	switch {
	case err == nil:
		return startIt, nil
	case !out.Made && errors.Is(err, os.ErrExist):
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
		return "", &ErrRunning{Holder: found.lock, words: found.lock.runs() + s.lookAt(found.lock)}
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
		return fmt.Errorf("%w; %s. It was left alone; look at it with:%s", err, by, sentences(s.toCopy(s.command("status"))))
	}
	return nil
}

// startOnce starts the service, unless another command does so at the same time.
func (s *Supervisor) startOnce(out *EnsureOutcome) error {
	did, startErr := s.startOwn()
	out.Enabled, out.Started = did.enabled, did.started
	if startErr == nil {
		if _, err := s.waitHello(); err != nil {
			return fmt.Errorf("%w. Look at it with%s", err, s.goingOn(s.command("status"), "and in "+s.logPath()))
		}
		return nil
	}
	by, err := s.taken()
	switch {
	case err != nil:
		return err
	case by == "":
		return startErr
	case out.asked():
		// The daemon that runs or starts now can be the one that was asked for.
		if _, err := s.waitHello(); err != nil {
			return fmt.Errorf("%w; %s", err, by)
		}
		return nil
	}
	if err := s.waitFor(by); err != nil {
		return err
	}
	out.Another = true
	return nil
}

// startOwn is start, but systemd enables only what this herdsman writes.
func (s *Supervisor) startOwn() (did orders, err error) {
	if s.goos() == "darwin" {
		return s.start()
	}
	if err := s.reload(); err != nil {
		return did, err
	}
	if err := s.checkLoaded(); err != nil {
		return did, err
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
	installed, err = s.ownFile()
	if err != nil || s.goos() == "darwin" {
		return installed, err
	}
	path := s.UnitPath()
	// systemd reads other folders too, and another file can go before this one.
	u, err := s.loadedUnit()
	if err != nil {
		return false, err
	}
	known := u.state == "loaded" && sameExecutable(u.file, path)
	if known && !installed {
		// Another command can have made the file after the look at it.
		if there, err := s.ownFile(); err != nil {
			return false, err
		} else if there {
			return false, errNewFile
		}
	}
	if s.harmless(u.dropIns) && (u.state == "not-found" || installed && known) {
		return installed, nil
	}
	return false, s.notOurs(u)
}

// errNewFile is a service file that appeared during a look, which begins again then.
var errNewFile = errors.New("the service file is new")

// ownFile is ownUnit for the file alone.
func (s *Supervisor) ownFile() (installed bool, err error) {
	path := s.UnitPath()
	st, err := os.Lstat(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return false, nil
	case err == nil && !st.Mode().IsRegular():
		if to, err := os.Readlink(path); err == nil && to == os.DevNull && s.goos() != "darwin" {
			return false, fmt.Errorf("somebody masked %s, so it was left alone; to undo that:%s", systemdUnit, sentences(s.toCopy("systemctl --user unmask "+systemdUnit)))
		}
		return false, fmt.Errorf("the service file %s is not a regular file, so it was left alone, and %s refuses it too. Look at what it is, and move it away when you do not need it", path, s.command("install"))
	}
	have, err := readSmall(path, maxUnit)
	if err != nil {
		return false, fmt.Errorf("the service file cannot be read (%v). %s", err, s.say(s.loadedAdvice()))
	}
	if !s.wouldWrite(string(have)) {
		return false, fmt.Errorf("the service file %s is not the one that this herdsman (%s) writes, so it was left alone. %s", path, s.Binary, s.say(s.loadedAdvice()))
	}
	return true, nil
}

// checkLoaded is an error unless the service that systemd has loaded is this herdsman's file
// and nothing else but harmless drop-ins. The file is read first: when systemd needs no reload after that, it has
// loaded what was read.
func (s *Supervisor) checkLoaded() error {
	path := s.UnitPath()
	if text, err := readSmall(path, maxUnit); err != nil {
		return fmt.Errorf("the service file cannot be read (%v)", err)
	} else if !s.wouldWrite(string(text)) {
		return fmt.Errorf("the service file %s is not the one that this herdsman (%s) writes any more. %s", path, s.Binary, s.say(s.loadedAdvice()))
	}
	u, err := s.loadedUnit()
	if err != nil {
		return err
	}
	if u.state != "loaded" || !sameExecutable(u.file, path) || !s.harmless(u.dropIns) || u.stale != "no" {
		return s.notOurs(u)
	}
	return nil
}

// loadedUnit is what systemd knows about the unit, which can be more than its file.
type loadedUnit struct {
	state, file, dropIns, stale string
	enabled                     string // UnitFileState, which not every systemd says; then ""
}

// notOurs says what systemd has, and what a person can do who wants it so. start and install
// take the settings of others as they are, but neither undoes a mask.
func (s *Supervisor) notOurs(u loadedUnit) error {
	next := "look at it with:" + s.toCopy("systemctl --user cat "+systemdUnit)
	switch {
	case u.state == "masked" && u.enabled == "masked-runtime":
		next = "to undo that:" + s.toCopy("systemctl --user unmask --runtime "+systemdUnit)
	case u.state == "masked":
		// The link of this user in the usual folder is found before. This one is somewhere else.
		next = sentences("for a mask that stays after a restart of the computer, run"+s.inSentence("systemctl --user unmask "+systemdUnit),
			"For one that does not, run"+s.inSentence("systemctl --user unmask --runtime "+systemdUnit),
			"When neither helps, the mask is for every user, so ask the administrator of this computer")
	case !s.fileDecides(u):
		next = sentences(next, s.lookHere())
	default:
		next = sentences(next, s.say(s.serviceAdvice("start")))
	}
	return fmt.Errorf("systemd has %s with the state %q from %q, the drop-ins %q and a reload needed %q, which is not the service that this herdsman writes, so it was left alone; %s", systemdUnit, u.state, u.file, u.dropIns, u.stale, sentences(next))
}

// fileDecides reports whether the service file surely says which program systemd runs in which
// folder. Another file can be for any, a drop-in can name others, and before a reload systemd
// can know less than there is.
func (s *Supervisor) fileDecides(u loadedUnit) bool {
	return (u.file == "" || sameExecutable(u.file, s.UnitPath())) && keepsProgram(u.dropIns) && u.stale == "no"
}

// loadedAdvice is serviceAdvice for somebody who wants the service to run, after a look at what
// systemd would run.
func (s *Supervisor) loadedAdvice() way {
	if !s.decided() {
		return way{why: "It is not sure that systemd runs what the service file says, so look at it before you change anything:" + s.toCopy("systemctl --user cat "+systemdUnit), lead: "Look at the daemon with", command: s.command("status")}
	}
	return s.serviceAdvice("start")
}

// decided is fileDecides for what systemd would run now. launchd has nothing beside the file.
func (s *Supervisor) decided() bool {
	if s.goos() == "darwin" {
		return true
	}
	u, err := s.loadedUnit()
	return err == nil && s.fileDecides(u)
}

// loadedUnit asks systemd. An answer that leaves something out is an error.
func (s *Supervisor) loadedUnit() (u loadedUnit, err error) {
	// Without --all it leaves out what is empty.
	out, err := s.query("systemctl", "--user", "show", "--all", "-p", "LoadState", "-p", "FragmentPath", "-p", "DropInPaths", "-p", "NeedDaemonReload", "-p", "UnitFileState", systemdUnit)
	if err != nil {
		return u, fmt.Errorf("reading what systemd has loaded: %v", err)
	}
	for key, value := range map[string]*string{"LoadState=": &u.state, "FragmentPath=": &u.file, "DropInPaths=": &u.dropIns, "NeedDaemonReload=": &u.stale} {
		var there bool
		if *value, there = fieldText(out, key); !there {
			return u, fmt.Errorf("systemd did not say %s for %s", strings.TrimSuffix(key, "="), systemdUnit)
		}
	}
	u.enabled, _ = fieldText(out, "UnitFileState=")
	return u, nil
}

// fieldText is the rest of the first line that starts with key, if there is one. It is not
// tidied, because a blank too many makes a list unclear.
func fieldText(out, key string) (string, bool) {
	for line := range strings.Lines(out) {
		if v, ok := strings.CutPrefix(strings.TrimSuffix(line, "\n"), key); ok {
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
	return systemdPlain.Replace(text), true
}

// checkData goes on only when a start surely converts nothing and can read what is there. The
// manager would start a daemon that cannot read its data again and again, and a conversion
// cannot be taken back.
func (s *Supervisor) checkData() error {
	if _, err := ReadRoutes(s.PrivateHome); err != nil {
		return fmt.Errorf("the daemon could not read %s: %w", filepath.Join(s.PrivateHome, "daemon", "routes.json"), err)
	}
	return s.checkAccount()
}

// checkAccount wants an account database with the schema of this herdsman, or surely none.
func (s *Supervisor) checkAccount() error {
	path := accountIn(s.PrivateHome)
	if s.unasked && convertsNothing(s.PrivateHome) == nil {
		return nil
	}
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return noSides(path)
	}
	err := readAccount(path)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, store.ErrSchemaOlder):
		return errors.New(sentences(fmt.Sprintf("the data in %s is from an earlier herdsman, or empty. A start converts it for good. For a way back, first make an export with that earlier version, because only that one can:", path)+s.toCopy(exportCommand),
			s.say(s.loadedAdvice().warned())))
	case errors.Is(err, store.ErrSchemaNewer):
		return fmt.Errorf("the data is from a newer herdsman: %w", err)
	}
	return fmt.Errorf("the data cannot be checked: %w. A start can fail or convert it. %s", err, s.say(s.loadedAdvice()))
}

func accountIn(folder string) string { return filepath.Join(folder, "daemon", "account.db") }

// noSides wants nothing beside a database that is not there. The daemon makes a new one, but not
// over what is left of another one.
func noSides(path string) error {
	for _, side := range []string{"-wal", "-shm", "-journal"} {
		if _, err := os.Lstat(path + side); err == nil {
			return fmt.Errorf("%s is there without its database %s", path+side, path)
		} else if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("the data cannot be checked: %w", err)
		}
	}
	return nil
}

// readAccount reads the schema of an account database, and changes nothing.
func readAccount(path string) error {
	c, err := store.Open(path, store.Reader, store.KindAccount)
	if err == nil {
		err = c.Close()
	}
	return err
}

// convertsNothing is nil when a start in folder surely converts nothing: the account database is
// of this version, empty or not there. Else it says why, store.ErrSchemaOlder when it surely does.
func convertsNothing(folder string) error {
	path := accountIn(folder)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) || err == nil && info.Mode().IsRegular() && info.Size() == 0 {
		return noSides(path)
	}
	return readAccount(path)
}

// EnsureRunning is for a command that found no daemon, and starts it. When it is not
// installed, it installs it as `herdsman daemon install` does. See Supervisor.Ensure. What it
// did goes to Stderr, also when the error is only that ctx has ended.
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
	home, homeErr := os.UserHomeDir()
	s := a.supervisor(home, usual.Root, "")
	if dir.Overridden || filepath.Clean(dir.Root) != usual.Root {
		why := fmt.Sprintf("no daemon runs for the folder %s, and only the one for %s is started by itself", dir.Root, usual.Root)
		return errors.New(s.say(s.byHand(dir.Root, why, "To start this one in another terminal, with the same environment")))
	}
	if homeErr != nil {
		return homeErr
	}
	out, err := s.Ensure(ctx, func(what Ensured) { a.announce(what, s.command) })
	for _, line := range out.Words(err, s.command) {
		fmt.Fprintln(a.Stderr, "herdsman: "+line)
	}
	if err != nil {
		return err
	}
	a.warnStale(usual.Root)
	return nil
}

// StartUnasked starts the daemon of this folder for a command that found none, when Unasked is
// nil. It starts only a service that surely runs this program in this folder, as EnsureRunning
// does, because the service of another folder could convert the data there. It never installs one.
func (a *AdminEnv) StartUnasked(ctx context.Context) error {
	advice := a.Advice("")
	if err := advice.Unasked(); err != nil || advice.s == nil {
		return cmp.Or(err, errors.New("the folder of the daemon is not known"))
	}
	advice.s.unasked, advice.s.rows = true, true
	defer func() { advice.s.unasked, advice.s.rows = false, false }()
	_, err := advice.s.Ensure(ctx, func(Ensured) {})
	return err
}

// announce says what a person did not ask for by name, and how to undo it. Another command can
// still be faster, so the way back is only for what this one really does.
func (a *AdminEnv) announce(what Ensured, command func(verb string) string) {
	text := "herdsman: the daemon was not running, so its service is being started. It goes on with recorded work, and starts at each login from now on\n" +
		"herdsman: if this command starts it, stop it again with: " + command("stop") + "\n"
	if what == Installs {
		text = "herdsman: the daemon was not installed, so it is being installed as your service and started. It goes on with recorded work, and starts at each login from now on\n" +
			"herdsman: if this command installs it, undo that with: " + command("uninstall") + "\n"
	}
	fmt.Fprint(a.Stderr, text)
}
