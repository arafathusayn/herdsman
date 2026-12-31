package daemon

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"text/template"
	"time"

	"github.com/arafathusayn/herdsman/internal/inbox"
)

// The supervisor units (3.1): a user LaunchAgent with KeepAlive on macOS,
// a user systemd unit with Restart=always on Linux, without systemd's limit of
// five starts in ten seconds: past that the daemon would stay down.
const (
	launchdLabel = "ai.herdsman.daemon"
	systemdUnit  = "herdsman-daemon.service"
)

var plistTmpl = template.Must(template.New("plist").Funcs(template.FuncMap{"xml": xmlText}).Parse(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>{{xml .Label}}</string>
	<key>ProgramArguments</key>
	<array>
		<string>{{xml .Binary}}</string>
		<string>daemon</string>
		<string>run</string>
		<string>--private-home</string>
		<string>{{xml .PrivateHome}}</string>
	</array>
	<key>KeepAlive</key>
	<true/>
	<key>RunAtLoad</key>
	<true/>
	<key>ProcessType</key>
	<string>Background</string>
	<key>StandardErrorPath</key>
	<string>{{xml .Log}}</string>
</dict>
</plist>
`))

var unitTmpl = template.Must(template.New("unit").Funcs(template.FuncMap{"arg": systemdArg}).Parse(`[Unit]
Description=herdsman daemon: the adjutant message channel
StartLimitIntervalSec=0

[Service]
ExecStart={{arg .Binary}} daemon run --private-home {{arg .PrivateHome}}
Restart=always
RestartSec=1

[Install]
WantedBy=default.target
`))

// xmlText escapes a value for a plist string.
func xmlText(v string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(v))
	return b.String()
}

// systemdArg quotes one ExecStart argument: a double-quoted word with
// backslash and quote escaped, and the specifier and variable signs
// doubled, so the service manager passes the path unchanged.
func systemdArg(v string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "%", "%%", "$", "$$")
	return `"` + r.Replace(v) + `"`
}

// systemdPlain takes back what systemdArg does inside the quotes.
var systemdPlain = strings.NewReplacer(`\\`, `\`, `\"`, `"`, "%%", "%", "$$", "$")

// Supervisor runs the system's service manager for the daemon's unit.
type Supervisor struct {
	Home        string
	PrivateHome string
	Binary      string
	Version     string
	GOOS        string
	// Run runs a supervisor program (nil: exec, bounded by the
	// operation's deadline).
	Run func(name string, args ...string) error
	// Query runs a supervisor program and returns its output (nil: exec).
	Query func(name string, args ...string) (string, error)
	// Identity reads a process's native identity (nil: the system's).
	Identity func(pid int) (ProcID, error)
	// Signal signals a process (nil: kill(2)).
	Signal func(pid int, sig syscall.Signal) error
	Now    func() time.Time
	Sleep  func(time.Duration)
	// Wait bounds each lifecycle command as a whole: its manager calls
	// and its wait for hello or for the lock (default 10 s, on macOS 30 s).
	Wait time.Duration
	// UnitRoots are the folders of systemd's units for every user (nil: the
	// system's).
	UnitRoots []string

	end time.Time       // the running command's deadline
	off bool            // the running command turned the service off
	ctx context.Context // the running command's; nil: it cannot be cancelled
}

func (s *Supervisor) context() context.Context {
	if s.ctx == nil {
		return context.Background()
	}
	return s.ctx
}

func (s *Supervisor) goos() string {
	if s.GOOS == "" {
		return runtime.GOOS
	}
	return s.GOOS
}

// begin starts a lifecycle command's deadline.
func (s *Supervisor) begin() { s.end, s.off = s.now().Add(s.wait()), false }

func (s *Supervisor) remaining() time.Duration {
	if s.end.IsZero() {
		s.begin()
	}
	return max(s.end.Sub(s.now()), 0)
}

func (s *Supervisor) exec(name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(s.context(), s.remaining())
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	// A manager child that keeps the output pipe open cannot hold the
	// call past the deadline.
	cmd.WaitDelay = 50 * time.Millisecond
	out, err := cmd.CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("%s %s: %v: %s", name, strings.Join(args, " "), err, bytes.TrimSpace(out))
	}
	return string(out), nil
}

func (s *Supervisor) run(name string, args ...string) error {
	if err := s.context().Err(); err != nil {
		return err
	}
	if s.Run != nil {
		return s.Run(name, args...)
	}
	_, err := s.exec(name, args...)
	return err
}

func (s *Supervisor) query(name string, args ...string) (string, error) {
	if err := s.context().Err(); err != nil {
		return "", err
	}
	if s.Query != nil {
		return s.Query(name, args...)
	}
	return s.exec(name, args...)
}

func (s *Supervisor) now() time.Time {
	if s.Now == nil {
		return time.Now()
	}
	return s.Now()
}

func (s *Supervisor) sleep(d time.Duration) {
	if s.Sleep == nil {
		select {
		case <-time.After(d):
		case <-s.context().Done():
		}
		return
	}
	s.Sleep(d)
}

func (s *Supervisor) wait() time.Duration {
	if s.Wait != 0 {
		return s.Wait
	}
	if s.goos() == "darwin" {
		// launchd starts a job again only ten seconds after its last start,
		// and launchctl kickstart waits for that.
		return 30 * time.Second
	}
	return 10 * time.Second
}

// UnitPath is the unit file's path.
func (s *Supervisor) UnitPath() string {
	if s.goos() == "darwin" {
		return filepath.Join(s.Home, "Library", "LaunchAgents", launchdLabel+".plist")
	}
	return filepath.Join(s.Home, ".config", "systemd", "user", systemdUnit)
}

// logPath is the daemon's log, the LaunchAgent's StandardErrorPath.
func (s *Supervisor) logPath() string { return filepath.Join(s.PrivateHome, "daemon", "daemon.log") }

// UnitText is the unit's text for this binary and private home.
func (s *Supervisor) UnitText() (string, error) {
	var b bytes.Buffer
	data := struct{ Label, Binary, PrivateHome, Log string }{launchdLabel, s.Binary, s.PrivateHome, s.logPath()}
	t := unitTmpl
	if s.goos() == "darwin" {
		t = plistTmpl
	}
	if err := t.Execute(&b, data); err != nil {
		return "", err
	}
	return b.String(), nil
}

func (s *Supervisor) domain() string  { return "gui/" + strconv.Itoa(os.Getuid()) }
func (s *Supervisor) service() string { return s.domain() + "/" + launchdLabel }

// Installed reports whether the unit file exists.
func (s *Supervisor) Installed() bool { return exists(s.UnitPath()) }

// managed is the service manager's own state of the unit: whether it is
// loaded (launchd) or active (systemd), and the pid it runs (0: none).
// Only a verified answer counts as not loaded (launchd: no such service;
// systemd: inactive or failed); any other failure of the query is
// returned, so no lifecycle step treats a supervised daemon as manual.
func (s *Supervisor) managed() (loaded bool, pid int, err error) {
	if s.goos() == "darwin" {
		out, err := s.query("launchctl", "print", s.service())
		if err != nil {
			if strings.Contains(out+err.Error(), "Could not find service") {
				return false, 0, nil
			}
			return false, 0, fmt.Errorf("reading the LaunchAgent's state: %v", err)
		}
		return true, fieldInt(out, "pid = "), nil
	}
	out, err := s.query("systemctl", "--user", "show", "-p", "ActiveState", "-p", "MainPID", systemdUnit)
	if err != nil {
		if none := asManagerError(err); none != nil {
			return false, 0, none
		}
		return false, 0, fmt.Errorf("reading the systemd unit's state: %v", err)
	}
	state := ""
	for _, l := range strings.Split(out, "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(l), "ActiveState="); ok {
			state = v
		}
	}
	switch state {
	case "inactive", "failed":
		return false, 0, nil
	case "active", "activating", "deactivating", "reloading", "refreshing":
		return true, fieldInt(out, "MainPID="), nil
	}
	return false, 0, fmt.Errorf("reading the systemd unit's state: unknown ActiveState %q", state)
}

// fieldInt is the integer after the first line that starts with key.
func fieldInt(out, key string) int {
	for _, l := range strings.Split(out, "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(l), key); ok {
			n, _ := strconv.Atoi(strings.TrimSpace(v))
			return n
		}
	}
	return 0
}

// running is what a lifecycle command finds before it changes anything. The
// daemon it may stop is the one of this look: another one can take the account
// lock while the service manager works, and is left alone.
type running struct {
	held   bool        // the account lock is held
	lock   AccountLock // its record then; empty when it cannot be read
	loaded bool        // the service manager's unit is loaded
	pid    int         // and runs this process (0: none)
	// noManager is set when no service manager answers and no unit was ever
	// written, so that a daemon that runs was started by hand.
	noManager error
}

// look reads the account lock and its record first, then the service
// manager's state. A lock that cannot be checked is an error, so every caller
// fails closed (S38 F3).
func (s *Supervisor) look() (running, error) {
	held, err := accountLockState(s.Home)
	if err != nil {
		return running{}, err
	}
	r := running{held: held}
	if held {
		r.lock, _ = ReadAccountLock(s.Home)
	}
	r.loaded, r.pid, err = s.managed()
	if _, none := errors.AsType[*managerError](err); none && !s.Installed() {
		r.noManager, err = runItYourself(err), nil
	}
	return r, err
}

// manual reports whether the daemon runs outside the supervisor: the lock is
// held, and the manager's pid is not the pid of its record.
func (r running) manual() bool {
	return r.held && (r.lock.PID == 0 || r.lock.PID != r.pid)
}

// lookBeside is look for a command that would start the service. It refuses while a daemon
// runs that is not the service's: the service could not take that one's lock, and its manager
// would try again and again. A daemon that is just starting has its lock a moment before its
// record is there, so when it can be the service's own, a second look decides.
func (s *Supervisor) lookBeside() (running, error) {
	for again := false; ; again = true {
		found, err := s.look()
		if err != nil {
			return found, err
		}
		err = s.beside(found)
		refused, ok := errors.AsType[*ErrRunning](err)
		if !ok || again {
			return found, err
		}
		pid := refused.Holder.PID
		if !found.loaded && pid > 0 && !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
			return found, err
		}
		s.sleep(300 * time.Millisecond)
	}
}

// beside is an ErrRunning unless the service can take both locks that a daemon needs, or has
// them: that of the account, and that inside the private home in which the service will run.
// A holder of one says nothing about the other. A daemon that got its folder through
// HERDSMAN_STATE_DIR has its account lock inside it, so the one of the account can be free.
//
//	account lock      lock of the folder   start and install
//	nobody, service   nobody, service      go on
//	nobody, service   another, unclear     refuse
//	another, unclear  any                  refuse
//
// Unclear is a lock that somebody holds, with a record that names nobody. A lock that cannot
// be looked at is an error of its own.
func (s *Supervisor) beside(found running) error {
	if found.manual() {
		return s.besideAccount(found.lock)
	}
	return s.besideFolder(found.pid)
}

// besideFolder is beside for the lock of the folder alone: only the daemon with the pid own may
// hold it.
func (s *Supervisor) besideFolder(own int) error {
	l, path, err := s.holdsFolder(own)
	if err != nil || path == "" {
		return err
	}
	// Stop does not know this lock, so it is no advice.
	return &ErrRunning{Holder: l, words: "a daemon that is not the service's holds " + path + "; the service is unchanged. See what it is: " + s.statusHere()}
}

// holdsFolder is the lock of the folder, with what its record says, when a daemon with another
// pid than own holds it. Otherwise path is "".
func (s *Supervisor) holdsFolder(own int) (l AccountLock, path string, err error) {
	held, err := stateLockState(s.PrivateHome)
	if err != nil || !held {
		return l, "", err
	}
	path = filepath.Join(s.PrivateHome, stateLockName)
	if b, err := readSmall(path, 4096); err != nil || strictDecode(b, &l) != nil || l.PID <= 0 {
		return AccountLock{}, path, nil // Half a record is none.
	}
	if l.PID == own {
		return l, "", nil
	}
	return l, path + fmt.Sprintf(" (pid %d, version %s)", l.PID, l.Version), nil
}

func (s *Supervisor) statusHere() string {
	return "herdsman daemon --private-home " + shellWord(s.PrivateHome) + " status"
}

// besideAccount is the refusal for the holder of the account lock. It advises a stop only where
// Stop can work.
func (s *Supervisor) besideAccount(l AccountLock) error {
	refused := &ErrRunning{Holder: l}
	switch {
	case s.checkIdentity(l) == nil: // Stop can signal it.
	case s.cannotAsk(l) == nil: // Stop asks it, and it can say no.
		refused.words = l.runs() + "; the service is unchanged. To end it, try herdsman daemon stop, or use it"
	case l.PID == 0:
		refused.words = fmt.Sprintf("a daemon holds %s, and its record does not say which one; the service is unchanged. See what answers: herdsman daemon status", AccountLockPath(s.Home))
	default:
		refused.words = l.runs() + "; the service is unchanged" + s.lookAt(l)
	}
	return refused
}

func (l AccountLock) runs() string {
	return fmt.Sprintf("another daemon runs for this user (pid %d, version %s, socket %s)", l.PID, l.Version, l.Socket)
}

// lookAt is the sentence with the command that looks at the daemon of l, in the folder that its
// record names. Without a folder there is none.
func (s *Supervisor) lookAt(l AccountLock) string {
	switch l.PrivateHome {
	case "":
		return ""
	case s.PrivateHome:
		return ". See what it is: herdsman daemon status"
	}
	return ". See what it is: herdsman daemon --private-home " + shellWord(l.PrivateHome) + " status"
}

// otherFolder is an error when the installed unit surely runs the daemon in another private home
// than this one. A start or restart would change that service, look at the locks of the wrong
// folder and wait here for an answer that never comes. The error names command for that folder.
func (s *Supervisor) otherFolder(command string) error {
	text, err := readSmall(s.UnitPath(), maxUnit)
	if err != nil {
		return nil // The service manager says what is wrong with it.
	}
	folder := s.unitFolder(string(text))
	if folder == "" || sameFolder(folder, s.PrivateHome) {
		return nil
	}
	return fmt.Errorf("the service file %s is for the private home %s and not for %s, so nothing was changed. For that service: herdsman daemon --private-home %s %s. To have one for this folder instead: herdsman daemon --private-home %s install",
		s.UnitPath(), folder, s.PrivateHome, shellWord(folder), command, shellWord(s.PrivateHome))
}

// unitFolder is the private home that a unit names in the form in which herdsman writes it, or
// "" when a person wrote it in another one.
func (s *Supervisor) unitFolder(text string) string {
	if s.goos() == "darwin" {
		_, rest, _ := strings.Cut(text, "<string>--private-home</string>")
		word, found := strings.CutPrefix(strings.TrimSpace(rest), "<string>")
		word, _, ended := strings.Cut(word, "</string>")
		var folder string
		if !found || !ended || xml.Unmarshal([]byte("<string>"+word+"</string>"), &folder) != nil {
			return ""
		}
		return folder
	}
	line, _ := fieldText(text, "ExecStart=")
	_, word, _ := strings.Cut(line, ` --private-home "`)
	for i := 0; i < len(word); i++ {
		switch word[i] {
		case '\\':
			i++
		case '"':
			return systemdPlain.Replace(word[:i])
		}
	}
	return ""
}

func sameFolder(a, b string) bool {
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	x, err1 := os.Stat(a)
	y, err2 := os.Stat(b)
	return err1 == nil && err2 == nil && os.SameFile(x, y)
}

// waitHello waits for the daemon's hello and returns its version.
func (s *Supervisor) waitHello() (string, error) {
	c := NewClient(SocketPath(s.PrivateHome), s.Version)
	defer c.Close()
	for {
		ctx, cancel := context.WithTimeout(s.context(), min(time.Second, max(s.remaining(), time.Millisecond)))
		h, err := c.Hello(ctx)
		cancel()
		if err == nil {
			return h.DaemonVersion, nil
		}
		if err := s.context().Err(); err != nil {
			return "", err
		}
		if s.remaining() == 0 {
			return "", fmt.Errorf("no hello from the daemon within %s", s.wait())
		}
		s.sleep(200 * time.Millisecond)
	}
}

// waitFree waits until the account lock is free; a lock that cannot be
// checked is never free.
func (s *Supervisor) waitFree() error {
	for {
		held, err := accountLockState(s.Home)
		if err != nil || !held {
			return err
		}
		if s.remaining() == 0 {
			return fmt.Errorf("the daemon still holds the account lock after %s", s.wait())
		}
		s.sleep(200 * time.Millisecond)
	}
}

// ended reports whether the daemon of the record first has given the account
// lock up; with wait it gives it until the command's deadline. A lock that
// another daemon has taken, or whose record cannot be read any more, is an
// error that names no command to end it.
func (s *Supervisor) ended(first AccountLock, wait bool) (bool, error) {
	for {
		held, err := accountLockState(s.Home)
		if err != nil || !held {
			return err == nil, err
		}
		now, readErr := readAccountLock(s.Home)
		if readErr == nil && now != first {
			return false, fmt.Errorf("another daemon (pid %d, version %s) took the account lock meanwhile, and it was left alone; look at it with herdsman daemon status", now.PID, now.Version)
		}
		if !wait || s.remaining() == 0 {
			if readErr != nil {
				return false, fmt.Errorf("the account lock is held, but its record cannot be read (%v); inspect %s", readErr, AccountLockPath(s.Home))
			}
			return false, nil
		}
		s.sleep(200 * time.Millisecond)
	}
}

// Install writes the unit with the binary's absolute path and starts it;
// it refuses while a daemon of this account runs outside the supervisor.
// Run again, it converges: a loaded unit is reloaded with the new text.
func (s *Supervisor) Install() (string, error) {
	s.begin()
	if !filepath.IsAbs(s.Binary) {
		return "", fmt.Errorf("the binary path %s is not absolute", s.Binary)
	}
	if err := checkPrivateHome(s.PrivateHome); err != nil {
		return "", err
	}
	found, err := s.lookBeside()
	if err != nil {
		return "", err
	}
	loaded := found.loaded
	if found.noManager != nil {
		return "", found.noManager
	}
	text, err := s.UnitText()
	if err != nil {
		return "", err
	}
	if err := s.makeLogFolder(); err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(s.UnitPath()), 0o755); err != nil {
		return "", err
	}
	if err := writeDurable(s.UnitPath(), []byte(text), 0o644); err != nil {
		return "", err
	}
	if loaded && s.goos() == "darwin" {
		// bootstrap refuses a loaded service: unload the old unit first.
		if err := s.run("launchctl", "bootout", s.service()); err != nil {
			return "", err
		}
		if err := s.waitFree(); err != nil {
			return "", err
		}
	}
	if _, err := s.start(); err != nil {
		return "", err
	}
	if loaded && s.goos() != "darwin" {
		if err := s.run("systemctl", "--user", "restart", systemdUnit); err != nil {
			return "", err
		}
	}
	return s.waitHello()
}

// makeLogFolder makes the folder of the daemon's log, private. launchd opens
// StandardErrorPath before the daemon runs, so it must exist first.
func (s *Supervisor) makeLogFolder() error {
	dir := filepath.Dir(s.logPath())
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	if st, err := os.Lstat(dir); err != nil || !st.IsDir() {
		return fmt.Errorf("%s is not a folder; launchd could not open the daemon log there", dir)
	}
	return nil
}

// Start enables and starts the unit; an already loaded unit is left
// running. Like Install, it refuses while a daemon of this account or of this
// folder runs outside the supervisor. One that takes its lock after this look is
// not seen: the service is enabled then, and its manager tries again until
// that daemon ends.
func (s *Supervisor) Start() error {
	_, err := s.startService()
	return err
}

// startService is Start, and reports whether the service manager had the service already.
func (s *Supervisor) startService() (loaded bool, err error) {
	s.begin()
	found, err := s.lookBeside()
	if err != nil {
		return false, err
	}
	if found.noManager != nil {
		return false, found.noManager
	}
	if err := s.otherFolder("start"); err != nil {
		return false, err
	}
	_, err = s.start()
	return found.loaded, err
}

// errNotInstalled is what start says when there is no service to start. The
// manager's own error, such as "Input/output error", says nothing about it.
var errNotInstalled = errors.New("the daemon is not installed; install and start it with: herdsman daemon install")

// orders are what the service manager was asked for, and what is known about each.
type orders struct{ enabled, started Fact }

// order is run, and what is known afterwards about what it asked for. A manager that fails or
// is cut off can have done it all the same.
func (s *Supervisor) order(name string, args ...string) (Fact, error) {
	if err := s.context().Err(); err != nil {
		return FactNo, err
	}
	if err := s.run(name, args...); err != nil {
		return FactUnknown, err
	}
	return FactYes, nil
}

func (s *Supervisor) start() (did orders, err error) {
	if s.goos() == "darwin" {
		// The state first: a failed query changes nothing.
		loaded, _, err := s.managed()
		if err != nil {
			return did, err
		}
		if !loaded && !s.Installed() {
			return did, errNotInstalled
		}
		if did.enabled, err = s.order("launchctl", "enable", s.service()); err != nil || loaded {
			return did, err
		}
		did.started, err = s.order("launchctl", "bootstrap", s.domain(), s.UnitPath())
		return did, err
	}
	if err := s.reload(); err != nil {
		return did, err
	}
	return s.enableNow()
}

// reload makes systemd read the unit files again.
func (s *Supervisor) reload() error {
	err := s.run("systemctl", "--user", "daemon-reload")
	if err != nil {
		if none := asManagerError(err); none != nil {
			return none
		}
	}
	return err
}

// enableNow enables and starts the unit that systemd has loaded, with one order.
func (s *Supervisor) enableNow() (orders, error) {
	both, err := s.order("systemctl", "--user", "enable", "--now", systemdUnit)
	// systemd also reads units from folders that Installed does not know.
	if err != nil && !s.Installed() {
		err = fmt.Errorf("%w (%v)", errNotInstalled, err)
	}
	return orders{enabled: both, started: both}, err
}

// Stop stops the daemon so it stays stopped: the supervisor's automatic
// restart is disabled first and every manager error is reported; a
// daemon that runs outside the supervisor gets SIGTERM only after its
// process is checked against the account lock, and where that check
// refuses, it is asked over its socket instead. It waits until the lock
// is free, all within the command's deadline. Only the daemon that ran when
// the command began is stopped.
func (s *Supervisor) Stop() error {
	s.begin()
	found, err := s.look()
	if err != nil {
		return err
	}
	return s.stop(found)
}

// stop is Stop for the daemon that look found.
func (s *Supervisor) stop(found running) error {
	loaded := found.loaded
	if loaded || s.Installed() {
		if s.goos() == "darwin" {
			if err := s.run("launchctl", "disable", s.service()); err != nil {
				return err
			}
			s.off = true
			if loaded {
				if err := s.run("launchctl", "bootout", s.service()); err != nil {
					return err
				}
			}
		} else {
			if err := s.run("systemctl", "--user", "disable", systemdUnit); err != nil {
				return err
			}
			s.off = true
			if err := s.run("systemctl", "--user", "stop", systemdUnit); err != nil {
				return err
			}
		}
	}
	if !found.held {
		return s.waitFree()
	}
	l := found.lock
	if found.manual() {
		// The manager's work took time.
		if ended, err := s.ended(l, false); ended || err != nil {
			return err
		}
		if refusal := s.checkIdentity(l); refusal != nil {
			return s.askToStop(l, refusal)
		}
		sig := s.Signal
		if sig == nil {
			sig = syscall.Kill
		}
		if err := sig(l.PID, syscall.SIGTERM); err != nil {
			return fmt.Errorf("signal pid %d: %v", l.PID, err)
		}
	}
	if ended, err := s.ended(l, true); ended || err != nil {
		return err
	}
	return fmt.Errorf("the daemon still holds the account lock after %s", s.wait())
}

// ProcID is a process's native identity: its executable as the kernel
// reports it, its argument vector and its start time.
type ProcID struct {
	Executable string
	Args       []string
	Start      time.Time
}

// DaemonIdentity is <private home>/daemon/identity.json, written by
// `daemon run` once it holds the account lock: its own native identity,
// which stop compares before it signals (5.7).
type DaemonIdentity struct {
	PID        int    `json:"pid"`
	Executable string `json:"executable"`
	StartNS    int64  `json:"start_ns"`
}

func identityPath(ph string) string { return filepath.Join(ph, "daemon", "identity.json") }

// readDaemonIdentity reads the identity record strictly.
func readDaemonIdentity(ph string) (DaemonIdentity, bool) {
	var r DaemonIdentity
	b, err := readSmall(identityPath(ph), 4096)
	if err != nil || inbox.StrictJSON(b) != nil || strictDecode(b, &r) != nil || r.PID <= 1 || r.Executable == "" || r.StartNS <= 0 {
		return DaemonIdentity{}, false
	}
	return r, true
}

// daemonRunArgv reports whether an argument vector is the command
// herdsman daemon run: daemon, then (after its global options) run.
func daemonRunArgv(args []string) bool {
	if len(args) < 3 || args[1] != "daemon" {
		return false
	}
	for i := 2; i < len(args); i++ {
		switch args[i] {
		case "--json":
		case "--private-home":
			i++
		default:
			return args[i] == "run"
		}
	}
	return false
}

// sameExecutable reports whether a process's executable is this herdsman:
// the same path, or the same file once links are resolved (a daemon
// started through a stable link, such as a Homebrew bin link, still
// matches after an upgrade moves the link).
func sameExecutable(exe, binary string) bool {
	if exe == "" || binary == "" {
		return false
	}
	if exe == binary {
		return true
	}
	a, err1 := filepath.EvalSymlinks(exe)
	b, err2 := filepath.EvalSymlinks(binary)
	return err1 == nil && err2 == nil && a == b
}

// checkIdentity checks that the account lock's pid is the daemon that
// took the lock (5.7): the daemon's identity record names that pid, and
// the live process runs herdsman daemon run as its command, from this
// herdsman's executable (the trusted reference; the record alone is not
// trusted) and the recorded one, with exactly the recorded native start
// time, at most a minute before the lock's start and not after it. A
// missing record or any mismatch refuses, so a stale or miswritten lock
// never signals another process.
func (s *Supervisor) checkIdentity(l AccountLock) error {
	if l.PID <= 1 {
		return fmt.Errorf("the account lock is held but names no process; inspect %s, and find its holder with lsof %q", AccountLockPath(s.Home), AccountLockPath(s.Home))
	}
	// A refusal leads on to what a person can do: only a person may decide
	// that the process is the daemon after all.
	refuse := func(why string) error {
		return fmt.Errorf("pid %d of the account lock %s; inspect %s, nothing was signalled. See what the process is: ps -o lstart=,command= -p %d. Only if it is your herdsman daemon, end it: kill %d. Once it has ended, start this version: herdsman daemon restart",
			l.PID, why, AccountLockPath(s.Home), l.PID, l.PID)
	}
	rec, ok := readDaemonIdentity(s.PrivateHome)
	if !ok {
		return refuse("cannot be checked: no valid identity record " + identityPath(s.PrivateHome))
	}
	if rec.PID != l.PID {
		return refuse(fmt.Sprintf("does not match the identity record (pid %d)", rec.PID))
	}
	id := s.Identity
	if id == nil {
		id = procIdentity
	}
	p, err := id(l.PID)
	if err != nil {
		return refuse(fmt.Sprintf("cannot be checked (%v)", err))
	}
	lock := time.Unix(l.Start, 0)
	recStart := time.Unix(0, rec.StartNS)
	switch {
	case !daemonRunArgv(p.Args):
		return refuse("does not match: not herdsman daemon run")
	case !sameExecutable(p.Executable, s.Binary):
		return refuse(fmt.Sprintf("runs %q, not this herdsman (%s), as an older version's daemon does after an upgrade", p.Executable, s.Binary))
	case p.Executable != rec.Executable:
		return refuse(fmt.Sprintf("does not match: executable %q, recorded %q", p.Executable, rec.Executable))
	case !p.Start.Equal(recStart):
		return refuse("does not match: its native start time is not the record's (another process with a reused pid)")
	case p.Start.After(lock.Add(time.Second)) || lock.Sub(p.Start) > time.Minute:
		return refuse("does not match: not the daemon that took it at " + lock.Format(time.RFC3339))
	}
	return nil
}

// Uninstall disables automatic start, stops the daemon, waits for the
// lock, removes the unit and reloads the supervisor.
func (s *Supervisor) Uninstall() error {
	if err := s.Stop(); err != nil {
		return err
	}
	err := os.Remove(s.UnitPath())
	if os.IsNotExist(err) {
		return nil // Nothing for a manager to read again.
	}
	if err != nil {
		return err
	}
	if s.goos() != "darwin" {
		return s.run("systemctl", "--user", "daemon-reload")
	}
	return nil
}

// restartRefusal is why Restart can neither signal the running daemon nor ask
// it to stop, or nil. It reads only and asks the daemon nothing, so a daemon
// that would decline, such as one in inspect mode, shows first in Restart.
func (s *Supervisor) restartRefusal() error {
	s.begin()
	found, err := s.look()
	if err != nil {
		return err
	}
	if found.manual() && s.cannotAsk(found.lock) != nil {
		return s.checkIdentity(found.lock)
	}
	return nil
}

// staleUnit adds the way out to a supervised restart's failure when the
// installed unit does not start this herdsman, such as one written with the
// folder of an older version.
func (s *Supervisor) staleUnit(err error) error {
	want, textErr := s.UnitText()
	have, readErr := os.ReadFile(s.UnitPath())
	if textErr != nil || readErr != nil || string(have) == want {
		return err
	}
	return fmt.Errorf("%w; %s was not written for this herdsman (%s): write it again with herdsman daemon install", err, s.UnitPath(), s.Binary)
}

// startsAnother says whether the service manager runs the daemon from a unit that
// does not name this herdsman, so that a restart can start another one.
func (s *Supervisor) startsAnother() bool {
	s.begin()
	found, err := s.look()
	if err != nil || !found.loaded || found.manual() {
		return false
	}
	unit, err := os.ReadFile(s.UnitPath())
	program := "ExecStart=" + systemdArg(s.Binary) + " "
	if s.goos() == "darwin" {
		program = "<string>" + xmlText(s.Binary) + "</string>"
	}
	return err == nil && !strings.Contains(string(unit), program)
}

// Restart restarts the daemon, also when the running daemon's version
// differs: of the socket API it uses at most the one request every version
// accepts. It then checks the new daemon's version equals this client's.
func (s *Supervisor) Restart() (string, error) {
	s.begin()
	found, err := s.look()
	if err != nil {
		return "", err
	}
	loaded, manual := found.loaded, found.manual()
	// Another daemon would keep the new one out of the folder, and answer in its place. The
	// daemon that is to be replaced can be the service's or one by hand.
	own := found.pid
	if manual {
		own = found.lock.PID
	}
	if !manual || own != 0 { // stop says what is wrong with a record that names nobody.
		if err := s.besideFolder(own); err != nil {
			return "", err
		}
	}
	if !manual { // A daemon by hand is this folder's, whatever the service is for.
		if err := s.otherFolder("restart"); err != nil {
			return "", err
		}
	}
	explain := func(err error) error { return err }
	switch {
	case !manual && loaded && s.goos() == "darwin":
		explain = s.staleUnit
		if err := s.run("launchctl", "kickstart", "-k", s.service()); err != nil {
			return "", explain(err)
		}
	case !manual && loaded:
		explain = s.staleUnit
		if err := s.run("systemctl", "--user", "restart", systemdUnit); err != nil {
			return "", explain(err)
		}
	default:
		if err := s.stop(found); err != nil {
			return "", err
		}
		cmd := exec.Command(s.Binary, "daemon", "run", "--private-home", s.PrivateHome)
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err := cmd.Start(); err != nil {
			return "", err
		}
		_ = cmd.Process.Release()
	}
	v, err := s.waitHello()
	if err != nil {
		return "", explain(err)
	}
	if v != s.Version {
		return v, explain(fmt.Errorf("the restarted daemon reports %s, not this client's %s; install one herdsman on PATH", v, s.Version))
	}
	return v, nil
}
