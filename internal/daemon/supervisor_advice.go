package daemon

import (
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/statedir"
)

// The rule for advice: a command names the program and the folder that it acts on, and is advised
// only when it surely acts on those that are meant. Otherwise the advice is to look.

// programWord is the word that starts executable in a shell: herdsman only when that is the file
// onPath, which a shell finds first, because another one can be of another version.
func programWord(executable, onPath string) string {
	if executable == "" || sameExecutable(onPath, executable) {
		return "herdsman"
	}
	return shellWord(executable)
}

// firstOnPath is the herdsman that a shell with this PATH starts, or "" when there is none or
// when it depends on the folder that the shell is in.
func firstOnPath(path string) string {
	for _, dir := range filepath.SplitList(path) {
		file := filepath.Join(dir, "herdsman")
		if st, err := os.Stat(file); err != nil || st.IsDir() || st.Mode()&0o111 == 0 {
			continue
		}
		if !filepath.IsAbs(dir) {
			return ""
		}
		return file
	}
	return ""
}

// commandFor is `herdsman daemon <verb>` for the private home folder, as a person types it. A
// copy of it must reach that folder in the shell of this process, which can have other values
// than an assignment before this one command, and in a shell without the variables. So it names
// the folder, and clears what wins over that. Without variables and options the usual folder is
// not named, except by install, run and restart: those three can write or convert something in a
// folder that nobody meant, and a variable that was taken away from this process alone is not seen.
func (s *Supervisor) commandFor(folder, verb string) string {
	program := programWord(s.Binary, s.OnPath) + " daemon "
	switch at := filepath.Clean(folder); {
	case s.State != "" && at == filepath.Clean(s.State):
		return statedir.Env + "=" + shellWord(folder) + " " + program + verb
	case s.Plain != "" && at == filepath.Clean(s.Plain) && !slices.Contains([]string{"install", "run", "restart"}, verb):
		return program + verb
	}
	if whole, err := filepath.Abs(folder); err == nil && !filepath.IsAbs(folder) {
		folder = whole
	}
	return s.noState() + program + "--private-home " + shellWord(folder) + " " + verb
}

// noState goes before a command for a folder that is no state folder. A state folder would win
// over it, or, when it is the same, change the place of the lock.
func (s *Supervisor) noState() string {
	if s.StateSet {
		return statedir.Env + "= "
	}
	return ""
}

func (s *Supervisor) command(verb string) string { return s.commandFor(s.PrivateHome, verb) }

func (s *Supervisor) lookHere() string {
	return sentences("Look at the daemon with:" + s.toCopy(s.command("status")))
}

// lookAt is the sentence with the command that looks at the daemon of l, in the folder that its
// record names. Without a folder there is none.
func (s *Supervisor) lookAt(l AccountLock) string {
	if l.PrivateHome == "" {
		return ""
	}
	return ". " + sentences("See what it is:"+s.toCopy(s.commandFor(l.PrivateHome, "status")))
}

// installedUnit is what the installed service file names, as far as it has the form in which
// herdsman writes it. What a person wrote in another form is "", and so is all of a file that is
// missing or cannot be read. A file without a folder has "" too: the daemon then takes it from
// the environment of the service manager, which the file does not tell. HERDSMAN_STATE_DIR goes
// before the folder of the file.
type installedUnit struct{ program, folder string }

func (s *Supervisor) installedUnit() (u installedUnit) {
	text, err := readSmall(s.UnitPath(), maxUnit)
	if err != nil || strings.Contains(string(text), "HERDSMAN_STATE_DIR") {
		return u
	}
	if s.goos() == "darwin" {
		_, words, _ := strings.Cut(string(text), "<key>ProgramArguments</key>")
		_, words, _ = strings.Cut(words, "<array>")
		_, folder, _ := strings.Cut(words, "<string>--private-home</string>")
		u.folder = plistWord(folder)
		// Another program before herdsman, such as env, is not the one that runs.
		if _, rest, _ := strings.Cut(words, "</string>"); strings.HasPrefix(strings.Join(strings.Fields(rest), ""), "<string>daemon</string><string>run</string>") && filepath.IsAbs(plistWord(words)) {
			u.program = plistWord(words)
		}
		return u
	}
	line, _ := fieldText(string(text), "ExecStart=")
	_, folder, _ := strings.Cut(line, " --private-home ")
	u.folder = systemdWord(folder)
	if word := systemdWord(line); strings.HasPrefix(line, systemdArg(word)+" daemon run ") && filepath.IsAbs(word) {
		u.program = word
	}
	return u
}

// plistWord is the string element with which text begins, or "".
func plistWord(text string) (word string) {
	text, found := strings.CutPrefix(strings.TrimSpace(text), "<string>")
	text, _, ended := strings.Cut(text, "</string>")
	if !found || !ended || xml.Unmarshal([]byte("<string>"+text+"</string>"), &word) != nil {
		return ""
	}
	return word
}

// systemdWord is the quoted word with which text begins, or "".
func systemdWord(text string) string {
	text, quoted := strings.CutPrefix(text, `"`)
	for i := 0; quoted && i < len(text); i++ {
		switch text[i] {
		case '\\':
			i++
		case '"':
			return systemdPlain.Replace(text[:i])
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

// runs reports whether the unit surely runs program in folder, and whether it surely runs
// another program there.
func (u installedUnit) runs(program, folder string) (this, another bool) {
	if u.program == "" || u.folder == "" || !sameFolder(u.folder, folder) {
		return false, false
	}
	this = sameExecutable(u.program, program)
	return this, !this
}

// noOtherService reports whether there is no service file, or surely one for this folder. A stop
// and a restart of a daemon by hand turn the service off, which must not be somebody else's.
func (s *Supervisor) noOtherService() bool {
	if _, err := os.Lstat(s.UnitPath()); errors.Is(err, os.ErrNotExist) {
		return true
	}
	u := s.installedUnit()
	return u.folder != "" && sameFolder(u.folder, s.PrivateHome)
}

// replaces says what an install does to the file that is there.
func (s *Supervisor) replaces() string {
	return fmt.Sprintf("It replaces the service file %s, also your own changes in it", s.UnitPath())
}

// exportFirst goes before each command that can put this herdsman in the place of an earlier one
// that does not run. Another path does not say which of the two is older.
const exportFirst = "If an earlier herdsman ran here last, first start that one again and make an export with it, because this one can convert its data for good"

const exportCommand = "herdsman export <new folder>"

// exportFrom is that sentence, or a sure one when the data is surely older, or "" when no daemon
// has left anything in folder.
func exportFrom(folder string) string {
	if _, err := os.Lstat(filepath.Join(folder, "daemon")); errors.Is(err, os.ErrNotExist) {
		return ""
	}
	if errors.Is(convertsNothing(folder), store.ErrSchemaOlder) {
		return "The data in " + folder + " is from an earlier herdsman, and starting this version would convert it for good. For a way back, first start that one again and make an export with it: " + exportCommand
	}
	return exportFirst
}

// exportBefore is exportFrom for a service of this program, which can have been replaced at its
// place. Data of this version, or of a newer one, says that there is nothing to export.
func exportBefore(folder string) string {
	if err := convertsNothing(folder); err == nil || errors.Is(err, store.ErrSchemaNewer) {
		return ""
	}
	return exportFrom(folder)
}

// way is one command for a person: why it is this one, what to do before it, the words that
// lead to it, and what it takes. Without a command it is only the reason.
type way struct{ why, before, lead, command, warning string }

// say is p as a text.
func (s *Supervisor) say(p way) string { return sentences(s.parts(p)...) }

// parts are the sentences of p, for a text that goes on behind them.
func (s *Supervisor) parts(p way) []string {
	if before, ok := strings.CutSuffix(p.before, " "+exportCommand); ok {
		p.before = before + s.toCopy(exportCommand)
	}
	if p.command != "" {
		p.command = p.lead + ":" + s.toCopy(p.command)
	}
	return []string{p.why, p.before, p.command, p.warning}
}

// toCopy is a command behind a colon: in the same line, or whole in one of its own.
func (s *Supervisor) toCopy(command string) string {
	if s.rows {
		return "\n  " + command + "\n"
	}
	return " " + command
}

// inSentence is a command that a sentence has without a colon, unless it gets a line of its own.
func (s *Supervisor) inSentence(command string) string {
	if s.rows {
		return ":" + s.toCopy(command)
	}
	return s.toCopy(command)
}

// goingOn is inSentence for a sentence that has more to say behind the command.
func (s *Supervisor) goingOn(command, more string) string {
	if s.rows {
		return s.inSentence(command) + more
	}
	return s.inSentence(command) + " " + more
}

// byHand is the way to run the daemon of folder without a service.
func (s *Supervisor) byHand(folder, why, lead string) way {
	return way{why: why, before: exportFrom(folder), lead: lead, command: s.commandFor(folder, "run")}
}

// warned is p for a text that already has what to do before it.
func (p way) warned() way {
	p.before = ""
	return p
}

// sentences joins those that are there. One that ends with its line has no full stop.
func sentences(texts ...string) string {
	all := ""
	for _, text := range texts {
		if all != "" && text != "" && !strings.HasSuffix(all, "\n") {
			all += ". "
		}
		all += text
	}
	return strings.TrimSuffix(all, "\n")
}

// serviceAdvice is what a person can do about a service that this herdsman did not start, by the
// service file that is there. verb is for a file that is surely for this program and folder: it
// keeps what a person changed in it. An install puts the service into this folder and writes the
// file anew, so it is named only when there is none, or when it is surely another program's here.
func (s *Supervisor) serviceAdvice(verb string) way {
	if _, err := os.Lstat(s.UnitPath()); errors.Is(err, os.ErrNotExist) {
		return way{before: exportFrom(s.PrivateHome), lead: "To install and start it", command: s.command("install")}
	}
	u := s.installedUnit()
	this, another := u.runs(s.Binary, s.PrivateHome)
	switch {
	case this:
		return way{before: exportBefore(s.PrivateHome), lead: "To " + verb + " it with the service file that is there", command: s.command(verb)}
	case another:
		return way{"The service file is for another program, " + u.program, exportFrom(s.PrivateHome), "To have a service for this one", s.command("install"), s.replaces() + ", and restarts the daemon"}
	case u.folder != "" && !sameFolder(u.folder, s.PrivateHome):
		return way{why: fmt.Sprintf("The service file %s is for the private home %s", s.UnitPath(), u.folder), lead: "Look at that daemon with", command: s.commandFor(u.folder, "status")}
	}
	return way{why: fmt.Sprintf("It is not known what the service file %s is for, so look at it before you change anything", s.UnitPath()), lead: "Look at the daemon with", command: s.command("status")}
}

// otherFolder is an error when the installed unit surely runs the daemon in another private home
// than this one. A start or restart would change that service, look at the locks of the wrong
// folder and wait here for an answer that never comes. verb is advised for that folder.
func (s *Supervisor) otherFolder(verb string) error {
	u := s.installedUnit()
	if u.folder == "" || sameFolder(u.folder, s.PrivateHome) {
		return nil
	}
	that := way{lead: "For that service", command: s.commandFor(u.folder, "status")}
	if this, _ := u.runs(s.Binary, u.folder); this && s.decided() {
		that.before, that.command = exportBefore(u.folder), s.commandFor(u.folder, verb)
	}
	reason := fmt.Sprintf("the service file %s is for the private home %s and not for %s, so nothing was changed", s.UnitPath(), u.folder, s.PrivateHome)
	this := way{before: exportFrom(s.PrivateHome), lead: "To have a service for this folder in its place", command: s.command("install"), warning: s.replaces() + ", and ends what that service does now"}
	return errors.New(sentences(slices.Concat([]string{reason}, s.parts(that), s.parts(this))...))
}

// beforeChange goes before each command that puts this herdsman in the place of an older one.
const beforeChange = " To change to this one, first let running work finish and make an export with the herdsman that runs now, because this one can convert the data for good. Then run: "

// changeOver says how to change the service that found runs to this program, or "" when no
// command surely does that in this folder.
func (s *Supervisor) changeOver(found running) string {
	if !found.held || found.manual() || !sameFolder(found.lock.PrivateHome, s.PrivateHome) {
		return ""
	}
	switch this, another := s.installedUnit().runs(s.Binary, s.PrivateHome); {
	case this:
		return s.command("restart")
	case another:
		return s.command("install") + ". " + s.replaces() + ", and restarts the daemon"
	}
	return ""
}

// backToTheService is the advice after a restart that turned the service off, and started the
// daemon outside it when ok.
func (s *Supervisor) backToTheService(ok bool) string {
	u := s.installedUnit()
	this, another := u.runs(s.Binary, s.PrivateHome)
	switch {
	case ok && this:
		return "To return to the service, run " + s.command("stop") + ", then " + s.command("start")
	case ok && another:
		return fmt.Sprintf("It is for another program, %s. To have a service for this one, run %s, then %s. %s", u.program, s.command("stop"), s.command("install"), s.replaces())
	}
	return s.lookHere()
}

// answering is what is known about the daemon that answered in this folder with version. Its
// process is in the lock inside the folder, which it holds while it runs. The record of the
// account can be about another daemon, or about one that has ended.
func (s *Supervisor) answering(version string) AccountLock {
	l, path, err := s.holdsFolder(0)
	if err != nil || path == "" || l.Version != version || !sameFolder(l.PrivateHome, s.PrivateHome) {
		l = AccountLock{}
	}
	l.Version, l.PrivateHome, l.Socket = version, s.PrivateHome, SocketPath(s.PrivateHome)
	return l
}

// olderDaemon says in status what helps when the daemon is too old for this client. e is that
// refusal, with what the daemon answered. overridden is a folder of HERDSMAN_STATE_DIR, which
// has no service.
func (s *Supervisor) olderDaemon(e *APIError, overridden bool) string {
	const byHand = ". Let running work finish and make an export with the herdsman that runs now, because this one can convert the data for good. Then end the daemon where it was started, and start it there again with this herdsman"
	what := strings.TrimSuffix(e.Message, ".")
	if overridden {
		return what + byHand + ": " + s.command("run")
	}
	s.begin()
	found, err := s.look()
	if err == nil {
		err = s.refusal(found)
	}
	if err != nil {
		return fmt.Sprintf("%s, and %s cannot replace it yet: %v", what, s.command("restart"), err)
	}
	if found.manual() && sameFolder(found.lock.PrivateHome, s.PrivateHome) && s.noOtherService() {
		return what + "." + beforeChange + s.command("restart")
	}
	if next := s.changeOver(found); next != "" {
		return what + "." + beforeChange + next
	}
	if _, err := os.Lstat(s.UnitPath()); errors.Is(err, os.ErrNotExist) && !found.loaded {
		return what + byHand // Such as one with HERDSMAN_STATE_DIR: no restart ends it.
	}
	return fmt.Sprintf("%s. The service file %s does not surely run this herdsman (%s) in the folder %s, so look at the file before you change anything", what, s.UnitPath(), s.Binary, s.PrivateHome)
}

// notInstalled is what start says when there is no service to start. The manager's own error,
// such as "Input/output error", says nothing about it.
func (s *Supervisor) notInstalled() error {
	return errors.New(sentences("the daemon is not installed", s.say(s.serviceAdvice("start"))))
}
