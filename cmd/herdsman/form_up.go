package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/arafathusayn/herdsman/internal/secrets"
	"github.com/arafathusayn/herdsman/internal/tui"
	"github.com/arafathusayn/herdsman/internal/tui/forms"
	"github.com/arafathusayn/herdsman/sdk/config"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
	"github.com/arafathusayn/herdsman/sdk/rpc"
)

// planTimeout bounds the run that fills a form's last screen.
const planTimeout = 60 * time.Second

// knownHarnesses are the programs the up form offers when they are installed.
var knownHarnesses = []string{"claude", "codex", "opencode", "muse"}

// These are replaced by tests.
var (
	lookHarness   = exec.LookPath
	openForm      = forms.Open
	selfPath      = os.Executable
	projectFile   = config.ProjectFile
	execVerb      = defaultExecVerb
	planProgram   = defaultPlanProgram
	formTerminals = defaultFormTerminals
)

// defaultExecVerb replaces this process with the command the form built. A form
// leaves a goroutine reading the terminal, and a verb that asks a question or
// attaches to a session needs the terminal to itself.
func defaultExecVerb(argv []string) error {
	self, err := selfPath()
	if err != nil {
		return err
	}
	return syscall.Exec(self, append([]string{"herdsman"}, argv...), os.Environ())
}

// terminalUnder is the terminal a redacted stream writes to, for a form or a
// program that draws on it; any other stream is returned as it is.
func terminalUnder(w io.Writer) io.Writer {
	if redacted, ok := w.(*secrets.Writer); ok {
		if f, ok := redacted.Under().(*os.File); ok && isTerminal(f) {
			return f
		}
	}
	return w
}

func defaultFormTerminals(stdin io.Reader, stdout io.Writer) (*os.File, *os.File, bool) {
	in, isFile := stdin.(*os.File)
	out, outIsFile := terminalUnder(stdout).(*os.File)
	if !isFile || !outIsFile || !tui.IsTerminal(in) || !tui.IsTerminal(out) {
		return nil, nil, false
	}
	return in, out, true
}

// addFormFlags lets a verb accept the form's flags beside its other arguments,
// where they have no effect because a form opens only with no arguments.
func addFormFlags(fs *flag.FlagSet) {
	fs.Bool("plain", false, "ask with line prompts")
	fs.Bool("no-tui", false, "never open the form")
}

// formMode reads a command line that is empty except for the form's own flags,
// and removes those flags, since most verbs do not define them.
func formMode(args *[]string) (open, plain bool) {
	open = true
	for _, arg := range *args {
		switch arg {
		case "--plain", "-plain":
			plain = true
		case "--no-tui", "-no-tui":
			open = false
		default:
			return false, false
		}
	}
	*args = nil
	return open, plain
}

// presentForm opens a form when the command has no arguments and a terminal,
// then replaces this process with the command the answers describe. The second
// result is false when the command should go on down its scripted path.
func presentForm(args *[]string, stdin io.Reader, stdout, stderr io.Writer, build func() (forms.Spec, bool)) (int, bool) {
	open, plain := formMode(args)
	if !open {
		return 0, false
	}
	in, out, ok := formTerminals(stdin, stdout)
	if !ok {
		return 0, false
	}
	spec, ok := build()
	if !ok {
		return 0, false
	}
	argv, submitted, err := openForm(context.Background(), spec, in, out, plain || os.Getenv("TERM") == "dumb")
	if err != nil {
		return fail(stderr, err), true
	}
	if !submitted {
		fmt.Fprintln(stdout, "canceled, nothing ran")
		return 0, true
	}
	if err := execVerb(argv); err != nil {
		return fail(stderr, err), true
	}
	return 0, true
}

// planOutput runs a command with no terminal and returns what it printed, and
// whether that is a plan. A verb that wants consent prints its plan and exits 2
// at the question, so its error line is noise then; any other failure says why
// the plan cannot run.
func planOutput(program string, argv []string) (text string, planned bool) {
	ctx, cancel := context.WithTimeout(context.Background(), planTimeout)
	defer cancel()
	var out, errOut bytes.Buffer
	cmd := exec.CommandContext(ctx, program, argv...)
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err := cmd.Run()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return out.String(), true
	case !errors.As(err, &exit):
		return "could not build the plan: " + err.Error(), false
	case exit.ExitCode() == 2 && out.Len() > 0:
		return out.String(), true
	}
	return out.String() + errOut.String(), false
}

func defaultPlanProgram(argv []string) (text string, planned bool) {
	self, err := selfPath()
	if err != nil {
		return "could not build the plan: " + err.Error(), false
	}
	return planOutput(self, argv)
}

func formCommon() forms.Common {
	return forms.Common{Style: tui.NewStyle(os.Getenv), Plan: func(argv []string) string {
		text, _ := planProgram(argv)
		return strings.TrimRight(text, "\n")
	}}
}

// foundHarnesses lists the known programs that are installed.
func foundHarnesses() []string {
	var found []string
	for _, name := range knownHarnesses {
		if _, err := lookHarness(name); err == nil {
			found = append(found, name)
		}
	}
	return found
}

// namedCommand is a command to copy in the daemon's advice, up to the end of its sentence. In the
// form it stands on a line of its own, which is not wrapped at a space.
var namedCommand = regexp.MustCompile(`(:|\brun) ((?:[A-Z_]+=(?:'[^']*'|\S)* )*(?:'[^']*herdsman[^']*'|[^\s']*herdsman[^\s']*|systemctl) (?:daemon|export|--user) (?:'[^']*'|[^'])*?)(?:\. |$)`)

// upPlan is the plan of a dry run of up. When there is none because the daemon,
// which makes it, is not running, it says what the form does then. The dry run
// asked whether the daemon could be started, and its text has the answer.
func upPlan(argv []string) string {
	text, planned := planProgram(argv)
	text = strings.TrimRight(text, "\n")
	const said = "herdsman up: "
	at := strings.LastIndex("\n"+text, "\n"+said)
	if planned || at < 0 {
		return text
	}
	// Warnings can stand before it.
	before, why := text[:at], text[at+len(said):]
	refusal, _, refused := strings.Cut(why, "), "+notStarted)
	switch {
	case refused && strings.HasPrefix(refusal, "the daemon is not running (socket ") && !strings.Contains(refusal, "\n"):
		return before + "There is no plan to show, and the route cannot start yet:\n" + strings.TrimRight(namedCommand.ReplaceAllString(why, "$1\n  $2\n"), "\n") + "\n" +
			"Once that is fixed, confirm to try again. The command looks again before it starts anything."
	case strings.HasPrefix(why, rpc.NotRunning+" (socket ") && strings.HasSuffix(why, ")") && !strings.Contains(why, "\n"):
		return before + "There is no plan to show, because the daemon is not running.\n" +
			"If you confirm, herdsman tries to start the installed service and then the route, without showing a plan.\n" +
			"To see the plan first, cancel, and try again when the daemon runs."
	}
	return text
}

func openUpForm(args *[]string, stdin io.Reader, stdout, stderr io.Writer) (int, bool) {
	return presentForm(args, stdin, stdout, stderr, func() (forms.Spec, bool) {
		path, err := projectFile(config.Options{RepoRoot: repoRoot()})
		if err != nil {
			path = ""
		}
		backend, note := formBackend(repoRoot(), path)
		common := formCommon()
		common.Plan = upPlan
		return forms.Up(forms.UpDefaults{Common: common, Harnesses: foundHarnesses(), Config: path, Backend: backend, BackendNote: note}), true
	})
}

// formBackend prefills the up form's backend field from what up would do
// without --backend: the daemon's doctor resolves the config file, the
// installation default and the experiment marker, and says whether the
// backend can run here. A backend the doctor says cannot run is not
// offered first; the other one is, and the label says why. Without a
// daemon, the config file's own [runtime] backend is shown as it stands.
func formBackend(repo, configPath string) (backend, note string) {
	service, closeService, err := dialRuntime()
	if err == nil {
		defer closeService()
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		report, derr := service.Doctor(ctx, &daemonv1.RuntimeServiceDoctorRequest{Repo: repo, ConfigPath: configPath})
		if derr == nil {
			return backendFromDoctor(report)
		}
		err = derr
	}
	if configPath != "" {
		if file, ferr := config.ReadFile(configPath); ferr == nil {
			if b := file.Config.GetRuntime().GetBackend(); b != "" {
				return b, "from the config file; the daemon did not answer"
			}
		}
	}
	var down *rpc.NotRunningError
	if errors.As(err, &down) {
		return "", "the daemon is not running" // The form starts it, so there is nothing to do.
	}
	return "", "the daemon did not answer: " + firstLine(err.Error())
}

// backendFromDoctor is the form's prefill from a doctor report.
func backendFromDoctor(report *daemonv1.RuntimeServiceDoctorResponse) (backend, note string) {
	sel := report.GetSelection()
	if sel.GetBackend() == "" {
		for _, c := range report.GetChecks() {
			if c.GetName() == "selection" {
				return backendTUIName, "the doctor refused the selection: " + firstLine(c.GetDetail())
			}
		}
		return backendTUIName, "the doctor selected no backend"
	}
	note = "from " + sel.GetSource()
	if sel.GetConfigPath() != "" {
		note += " " + sel.GetConfigPath()
	}
	if sel.GetConfigSection() != "" {
		note += " " + sel.GetConfigSection()
	}
	for _, b := range report.GetBackends() {
		if b.GetBackend() == sel.GetBackend() && !b.GetAvailable() {
			other := backendTUIName
			if sel.GetBackend() == backendTUIName {
				other = backendCore
			}
			return other, fmt.Sprintf("%s %s cannot run here: %s", sel.GetBackend(), note, firstLine(b.GetReason()))
		}
	}
	if sel.GetExperiment() != "" {
		note += ", an experiment"
	}
	return sel.GetBackend(), note
}

// backendTUIName is the Herdr TUI backend's name, as the daemon reports it.
const backendTUIName = "herdr-tui"

func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return line
}
