package main

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/arafathusayn/herdsman/internal/doctor"
	"github.com/arafathusayn/herdsman/internal/herdr"
	"github.com/arafathusayn/herdsman/internal/repoconfig"
	"github.com/arafathusayn/herdsman/internal/secrets"
	"github.com/arafathusayn/herdsman/internal/weblink"
	"github.com/arafathusayn/herdsman/sdk/client"
	"github.com/arafathusayn/herdsman/sdk/config"
	configv1 "github.com/arafathusayn/herdsman/sdk/config/v1"
	corev1 "github.com/arafathusayn/herdsman/sdk/core/v1"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
	"github.com/arafathusayn/herdsman/sdk/rpc"
)

func init() {
	register(command{name: "up", summary: "Start a route: workspace, private inbox, both coordinators, the pair and the first brief.", help: upHelp, run: runUp})
}

const upUsage = `usage: herdsman up <route> -p <prompt> -a <command> -o <command> [-c <config>]
                   [--adjutant-kind <kind>] [--orchestrator-kind <kind>] [--no-adjutant]
                   [--pair auto|manual] [--web] [--no-attach] [--dry-run]
                   [--backend herdr-core|herdr-tui] [--no-tui]
       herdsman up [<route>] --continue [--step <n>=done|rerun]...
       herdsman up [--plain]
`

const upHelp = upUsage + `
-a and -o are the commands that launch each coordinator's harness, typed as you
would type them: "claude doctor && claude --model opus".
-c names a config file. Its [launch] section starts the coordinator that has
no -a or -o; a command given on the line wins. Its [policy] section does not
govern the route: a file that states a stricter policy than the repository's
configuration is refused, and so are HERDSMAN_CONFIG and HERDSMAN_POLICY__
variables that do.
--dry-run prints the whole plan and starts nothing.
--web also starts the web app on the route.
With no arguments, up opens a form on a terminal; --plain asks with line
prompts instead. --no-tui never opens it, for a script.
--pair manual asks on the terminal before the pair is approved. Under the
restricted profile it is the default and auto is refused.
--backend picks where a new route's agents run; the route keeps the choice.
Without it the config file's [runtime] backend decides, then the installation
default (herdsman runtime default). A route that exists keeps its own backend.
A second up on the same route picks up where the first stopped.
A new installation starts on herdr-core on a Mac with Apple silicon and on
herdr-tui on any other machine; [runtime.core] experimental is accepted
without effect. On herdr-core, up runs no herdr command and types
into no terminal. Before it starts, it prints each agent's steps that will
need a person, as runtime doctor reports each harness. It stops for a person,
exits 1 and says "waiting for a person": until the herdr app has shown the
core once (waiting_for_visibility), and for each harness's start line, which
a person submits in the agent's pane (needs_attention). Then run up
--continue. The restricted profile runs only Codex, the harness it can
confine.
When usage is reported and nobody is signed in for an organisation, a warning
names it and the sign-in command. The start goes on.

up starts the installed service when the daemon is down. If the format of the
account data is then older or not sure, up exits 1 and says what to do next,
because a start converts older data for good. It does the same when it is not
sure that the service runs this herdsman in this folder. It asks no question.

exit codes:
  0  the route is up, --dry-run printed the plan, or the form was canceled
  1  the start was refused or failed, or waits for a person; also when the
     route is up but the web app or the attach to herdr failed
  2  bad usage
`

// upDiskMinimum is the free space a route's folders and logs need to start.
const upDiskMinimum = 1 << 30

type upFlags struct {
	pairSet                                       bool
	route, prompt, adjutant, orchestrator, config string
	adjutantKind, orchestratorKind, pair          string
	noAdjutant, web, noAttach, dryRun, resume     bool
	noTUI                                         bool
	backend                                       string
	steps                                         []*daemonv1.StepVerdict
}

type stepFlag struct{ into *[]*daemonv1.StepVerdict }

func (s stepFlag) String() string { return "" }

func (s stepFlag) Set(v string) error {
	n, verdict, ok := strings.Cut(v, "=")
	step, err := strconv.ParseInt(n, 10, 32) // a step is an int32 in the request
	if !ok || err != nil || (verdict != "done" && verdict != "rerun") {
		return errors.New("want <n>=done or <n>=rerun")
	}
	*s.into = append(*s.into, &daemonv1.StepVerdict{Step: int32(step), Verdict: verdict})
	return nil
}

func parseUp(args []string, stderr io.Writer) (upFlags, bool) {
	var f upFlags
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		f.route, args = args[0], args[1:]
	}
	fs := upFlagSet(&f, stderr)
	if err := fs.Parse(args); err != nil {
		return f, false
	}
	fs.Visit(func(set *flag.Flag) { f.pairSet = f.pairSet || set.Name == "pair" })
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "unexpected argument %q\n%s", fs.Arg(0), upUsage)
		return f, false
	}
	if f.pair != "auto" && f.pair != "manual" {
		fmt.Fprintf(stderr, "--pair must be auto or manual\n%s", upUsage)
		return f, false
	}
	if f.config != "" {
		// The daemon runs in its own folder; a relative path is the caller's.
		absolute, err := filepath.Abs(f.config)
		if err != nil {
			fmt.Fprintf(stderr, "herdsman up: %v\n", err)
			return f, false
		}
		f.config = absolute
	}
	if f.resume {
		return f, true
	}
	var missing []string
	for _, field := range []struct{ name, value string }{{"<route>", f.route}, {"-p", f.prompt}} {
		if field.value == "" {
			missing = append(missing, field.name)
		}
	}
	// With a config, its [launch] section can start one coordinator; the daemon
	// refuses the request if nothing starts the other.
	if f.orchestrator == "" && f.config == "" {
		missing = append(missing, "-o")
	}
	if f.adjutant == "" && !f.noAdjutant && f.config == "" {
		missing = append(missing, "-a")
	}
	if len(missing) > 0 {
		fmt.Fprintf(stderr, "herdsman up: missing %s\n%s", strings.Join(missing, ", "), upUsage)
		return f, false
	}
	return f, true
}

// upFlagSet defines up's flags; parseUp reads them.
func upFlagSet(f *upFlags, stderr io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet("up", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { fmt.Fprint(stderr, upUsage) }
	for _, name := range []string{"p", "prompt"} {
		fs.StringVar(&f.prompt, name, "", "the request that becomes the first brief")
	}
	for _, name := range []string{"a", "adjutant"} {
		fs.StringVar(&f.adjutant, name, "", "the command that launches the adjutant")
	}
	for _, name := range []string{"o", "orchestrator"} {
		fs.StringVar(&f.orchestrator, name, "", "the command that launches the orchestrator")
	}
	for _, name := range []string{"c", "config"} {
		fs.StringVar(&f.config, name, "", "the config file")
	}
	fs.StringVar(&f.adjutantKind, "adjutant-kind", "", "the adjutant's harness kind")
	fs.StringVar(&f.orchestratorKind, "orchestrator-kind", "", "the orchestrator's harness kind")
	fs.StringVar(&f.pair, "pair", "auto", "auto or manual")
	fs.BoolVar(&f.noAdjutant, "no-adjutant", false, "talk to the orchestrator directly")
	fs.BoolVar(&f.web, "web", false, "also start the web app")
	fs.BoolVar(&f.noAttach, "no-attach", false, "print the attach line instead of attaching")
	fs.BoolVar(&f.dryRun, "dry-run", false, "print what would run and stop")
	fs.BoolVar(&f.resume, "continue", false, "pick up a halted start")
	fs.BoolVar(&f.noTUI, "no-tui", false, "never open the form")
	fs.StringVar(&f.backend, "backend", "", "herdr-core or herdr-tui; the route keeps the choice")
	fs.Bool("plain", false, "ask with line prompts")
	fs.Var(stepFlag{&f.steps}, "step", "a verdict on a halted prelude step")
	return fs
}

func runUp(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if code, opened := openUpForm(&args, stdin, stdout, stderr); opened {
		return code
	}
	f, ok := parseUp(args, stderr)
	if !ok {
		return 2
	}
	repo, err := upRepo()
	if err != nil {
		fmt.Fprintln(stderr, "herdsman up:", err)
		return 1
	}
	warnInactive(stderr, upInactive(f, repo)...)
	ctx := context.Background()
	// The daemon picks the backend before anything is started: a start on
	// herdr-core never runs herdr, its server or its doctor.
	sdk, err := upDaemon(ctx, f.dryRun)
	if err != nil {
		fmt.Fprintln(stderr, "herdsman up:", err)
		return 1
	}
	defer sdk.Close()
	if err := admitStated(ctx, sdk, repo, f.config); err != nil {
		fmt.Fprintln(stderr, "herdsman up:", err)
		return 1
	}
	if f.route == "" {
		if f.route, err = upHaltedRoute(ctx, sdk, repo); err != nil {
			fmt.Fprintln(stderr, "herdsman up:", err)
			return 1
		}
	}
	report, err := upBackend(ctx, sdk, repo, f)
	if err != nil {
		fmt.Fprintln(stderr, "herdsman up:", err)
		return 1
	}
	backend, experiment := report.GetSelection().GetBackend(), report.GetSelection().GetExperiment()
	if unchosen, unavailable := upUnchosen(report); unchosen != "" {
		fmt.Fprintln(stderr, "herdsman up:", unchosen)
		if unavailable != "" && !f.dryRun {
			// A route keeps the backend it started on, so one that cannot
			// start is not recorded.
			fmt.Fprintln(stderr, "herdsman up: nothing was started:", unavailable)
			return 1
		}
	}
	if experiment != "" {
		// Said once per run, as every experimental surface is.
		fmt.Fprintln(stderr, "herdsman:", experiment)
	}
	onCore := backend == backendCore
	socket, kinds := "", []string(nil)
	if !onCore {
		if socket, err = upHerdr(ctx, f.dryRun); err != nil {
			fmt.Fprintln(stderr, "herdsman up:", err)
			return 1
		}
		if !f.dryRun && !f.resume {
			if err := upDoctor(ctx, repo, socket, stdout); err != nil {
				fmt.Fprintln(stderr, "herdsman up:", err)
				return 1
			}
		}
		kinds = upKinds(ctx)
	}
	req := &daemonv1.UpRequest{
		Route: &corev1.RouteId{Value: f.route}, Repo: repo, Prompt: f.prompt, AdjutantCommand: f.adjutant, OrchestratorCommand: f.orchestrator,
		AdjutantKind: f.adjutantKind, OrchestratorKind: f.orchestratorKind, NoAdjutant: f.noAdjutant, ConfigPath: f.config,
		HerdrSocket: socket, PairManual: upPairMode(f, repo) == "manual", SecretRefs: os.Getenv(secrets.RefsVariable), DryRun: f.dryRun, Continue: f.resume, Verdicts: f.steps,
		Caller: upCaller(), Kinds: kinds, Date: now().Format("2006-01-02"), Backend: f.backend,
	}
	if !f.dryRun {
		warn(stderr, missingSignIns())
	}
	res, err := sdk.Route.Up(ctx, req)
	if err != nil {
		fmt.Fprintln(stderr, "herdsman up:", err)
		return 1
	}
	if f.dryRun {
		fmt.Fprint(stdout, res.GetStart().GetPlan())
		return 0
	}
	if onCore && !f.resume {
		// Before anything waits, the steps of this run that need a person:
		// each raises needs_attention on the event stream when it is due.
		fmt.Fprint(stdout, upPersonSteps(res.GetStart().GetPlan()))
	}
	start, code := upFollow(ctx, sdk, req, stdout, stderr)
	if code != 0 {
		return code
	}
	if f.web {
		if err := upWeb(start, stdout); err != nil {
			fmt.Fprintln(stderr, "herdsman up:", err)
			return 1
		}
	}
	if onCore {
		fmt.Fprintln(stdout, "the agents run in herdr-core; the herdr app shows them")
		return 0
	}
	return upAttach(ctx, f.noAttach, stdout, stderr)
}

// backendCore is the herdr-core backend's name, as the daemon reports it.
const backendCore = "herdr-core"

// upBackend asks the daemon which backend this start runs on: the flag, the
// config file, the installation default, or the backend the route has. The
// report it returns names one.
func upBackend(ctx context.Context, sdk *client.Client, repo string, f upFlags) (*daemonv1.RuntimeServiceDoctorResponse, error) {
	report, err := sdk.Runtime.Doctor(ctx, &daemonv1.RuntimeServiceDoctorRequest{Repo: repo, ConfigPath: f.config, Backend: f.backend, Route: &corev1.RouteId{Value: f.route}})
	if err != nil {
		return nil, err
	}
	if report.GetSelection().GetBackend() == "" {
		for _, c := range report.GetChecks() {
			if c.GetName() == "selection" {
				return nil, errors.New(c.GetDetail())
			}
		}
		return nil, errors.New("the daemon selected no backend")
	}
	return report, nil
}

// upUnchosen is the doctor's line when this start takes its backend from an
// installation default that nobody chose and this machine does not support,
// and why the backend cannot run when it does not answer either.
func upUnchosen(report *daemonv1.RuntimeServiceDoctorResponse) (line, unavailable string) {
	if report.GetSelection().GetSource() != "installation" {
		return "", ""
	}
	for _, c := range report.GetChecks() {
		if c.GetName() == "installation-default" && c.GetState() == "warn" {
			line = c.GetDetail()
		}
		if c.GetName() == "backend" && c.GetState() == "fail" {
			unavailable = c.GetDetail()
		}
	}
	return line, unavailable
}

// admitStated refuses a start in repo that would run under a looser policy
// than this command's environment, or the file at configPath, states. The
// daemon checks the file as well; asking here stops before anything is started.
func admitStated(ctx context.Context, sdk *client.Client, repo, configPath string) error {
	governing := func() (repoconfig.Limits, error) {
		shown, err := sdk.Config.Show(ctx, &configv1.ShowRequest{Target: &configv1.Target{RepoRoot: repo}})
		if err != nil {
			return repoconfig.Limits{}, err
		}
		return shownLimits(shown.GetValues())
	}
	if configPath != "" {
		held, err := governing()
		if err != nil {
			return err
		}
		if err := repoconfig.AdmitFile(repo, configPath, held); err != nil {
			return err
		}
	}
	return repoconfig.AdmitEnvironment(config.Options{ConfigPath: configPath, RepoRoot: repo}, governing)
}

// shownLimits reads the limits among the values the daemon shows. It writes a
// list as JSON.
func shownLimits(values []*configv1.ShownValue) (repoconfig.Limits, error) {
	var limits repoconfig.Limits
	for _, value := range values {
		var err error
		switch value.GetKey() {
		case "policy.profile":
			limits.Profile = value.GetValue()
		case "policy.deny":
			err = json.Unmarshal([]byte(value.GetValue()), &limits.Deny)
		case "policy.roots":
			limits.NamesRoots = true
			err = json.Unmarshal([]byte(value.GetValue()), &limits.Roots)
		}
		if err != nil {
			return limits, fmt.Errorf("the daemon's %s: %w", value.GetKey(), err)
		}
	}
	return limits, nil
}

// upPersonSteps is the plan's "needs a person" sections, one per agent: the
// steps of a run on herdr-core that only a person can take.
func upPersonSteps(plan string) string {
	var out strings.Builder
	in := false
	for _, line := range strings.Split(plan, "\n") {
		switch {
		case strings.HasPrefix(line, "needs a person"):
			in = true
		case in && strings.HasPrefix(line, "  "):
		default:
			in = false
		}
		if in {
			out.WriteString(line + "\n")
		}
	}
	return out.String()
}

// upWaitCodes are the waits for a person a start on herdr-core stops at.
var upWaitCodes = []string{"needs_attention", "waiting_for_visibility", "visibility_missing"}

// upPersonWait reports whether a halted start waits for a person rather than
// for a fix.
func upPersonWait(reason string) bool {
	for _, code := range upWaitCodes {
		if strings.Contains(reason, code+":") {
			return true
		}
	}
	return false
}

func upRepo() (string, error) {
	out, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return "", errors.New("run herdsman up inside a git repository")
	}
	return filepath.EvalSymlinks(strings.TrimSpace(string(out)))
}

// upDoctor checks the machine, with herdr already reachable so that a stopped
// server is not reported as a failure: a failed check stops the start.
func upDoctor(ctx context.Context, repo, socket string, stdout io.Writer) error {
	probes := doctor.Default()
	probes.Herdr = herdr.New(socket)
	getenv := probes.Getenv
	probes.Getenv = func(k string) string {
		if k == "HERDSMAN_INBOX" || k == "HERDSMAN_PREFLIGHT" {
			return "" // the caller's own channel is not this route's
		}
		return getenv(k)
	}
	checks, err := doctor.Run(ctx, probes)
	if err != nil {
		return err
	}
	if doctor.Failed(checks) {
		for _, c := range checks {
			fmt.Fprintf(stdout, "%s %s %s\n", c.Level, c.Name, c.Detail)
		}
		return errors.New("doctor found a failed check; fix it and run up again")
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs(repo, &st); err != nil {
		return err
	}
	if free := uint64(st.Bavail) * uint64(st.Bsize); free < upDiskMinimum {
		return fmt.Errorf("only %d MB free on the repository's disk", free>>20)
	}
	return nil
}

// upHerdr finds the herdr server, starting it when it is down.
func upHerdr(ctx context.Context, dryRun bool) (string, error) {
	socket := os.Getenv("HERDR_SOCKET_PATH")
	if socket == "" {
		var err error
		if socket, err = herdr.SocketPath(os.Getenv("HERDR_SESSION")); err != nil {
			return "", err
		}
	}
	c := herdr.New(socket)
	if _, err := c.Check(ctx); err == nil || dryRun {
		return socket, nil
	}
	cmd := exec.Command("herdr", "server")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return "", fmt.Errorf("start the herdr server: %w", err)
	}
	go func() { _ = cmd.Wait() }()
	for range 50 {
		if _, err := c.Check(ctx); err == nil {
			return socket, nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return "", errors.New("the herdr server did not come up")
}

// upStart starts the service that is there; tests replace it.
var upStart = func(ctx context.Context) error {
	return daemonEnv(nil, io.Discard, io.Discard).StartUnasked(ctx)
}

// upPreview is why upStart would refuse, or nil; tests replace it.
var upPreview = func() error { return daemonAdvice().Preview() }

// upDaemon reaches the daemon. It starts one that is not there, but only when that surely
// converts no data of an earlier version. It asks nothing, because a script or an agent may wait.
func upDaemon(ctx context.Context, dryRun bool) (*client.Client, error) {
	sdk, err := client.Dial(client.Options{})
	if err != nil {
		return nil, err
	}
	probe := func() error {
		_, err := sdk.Route.List(ctx, &daemonv1.RouteServiceListRequest{})
		return err
	}
	down := probe()
	if down == nil {
		return sdk, nil
	}
	// A daemon that answers with an error runs, so a start is no way out.
	if _, missing := errors.AsType[*rpc.NotRunningError](down); !missing {
		return nil, down
	}
	if dryRun {
		return nil, cmp.Or(upPreview(), down)
	}
	if err := daemonAdvice().Unasked(); err != nil {
		return nil, err
	}
	if err := upStart(ctx); err != nil {
		return nil, fmt.Errorf("start the daemon: %w", err)
	}
	for range 50 {
		if probe() == nil {
			return sdk, nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return nil, errors.New("the daemon did not come up")
}

func upHaltedRoute(ctx context.Context, sdk *client.Client, repo string) (string, error) {
	list, err := sdk.Route.List(ctx, &daemonv1.RouteServiceListRequest{})
	if err != nil {
		return "", err
	}
	var names []string
	prefix := repo + string(filepath.Separator)
	for _, s := range list.GetStarts() {
		halted := s.GetState() == "stopped" || s.GetState() == "conflict"
		if halted && strings.HasPrefix(s.GetFolder(), prefix) && !slices.Contains(names, s.GetRoute().GetValue()) {
			names = append(names, s.GetRoute().GetValue())
		}
	}
	if len(names) != 1 {
		return "", fmt.Errorf("name the route: %d halted starts here", len(names))
	}
	return names[0], nil
}

// upCaller names this process and its pane. The daemon reads everything else
// about the caller from the system.
func upCaller() *daemonv1.UpCaller {
	return &daemonv1.UpCaller{Pane: os.Getenv("HERDR_PANE_ID"), Pid: int64(os.Getpid())}
}

var upKindsRe = regexp.MustCompile(`possible values: ([^\]]+)\]`)

// upKinds asks herdr which harness kinds it can start.
func upKinds(ctx context.Context) []string {
	out, err := exec.CommandContext(ctx, "herdr", "agent", "start", "--help").CombinedOutput()
	if err != nil {
		return nil
	}
	m := upKindsRe.FindSubmatch(out)
	if m == nil {
		return nil
	}
	return strings.Split(string(m[1]), ", ")
}

// upFollow prints the start's progress until it ends or halts, and asks on the
// terminal when a manual pair waits for a person.
func upFollow(ctx context.Context, sdk *client.Client, req *daemonv1.UpRequest, stdout, stderr io.Writer) (*daemonv1.RouteStart, int) {
	get := &daemonv1.RouteServiceGetRequest{Route: req.GetRoute(), Repo: req.GetRepo()}
	shown := map[int32]string{}
	asked := ""
	for {
		res, err := sdk.Route.Get(ctx, get)
		if err != nil {
			fmt.Fprintln(stderr, "herdsman up:", err)
			return nil, 1
		}
		start := res.GetStart()
		for _, st := range start.GetSteps() {
			if st.GetState() == "done" && shown[st.GetOrdinal()] == "" {
				shown[st.GetOrdinal()] = "done"
				fmt.Fprintf(stdout, "done: %s\n", st.GetName())
			}
		}
		switch start.GetState() {
		case "done":
			fmt.Fprintf(stdout, "route %s is up\nfolder: %s\n", req.GetRoute().GetValue(), start.GetFolder())
			return start, 0
		case "stopped", "conflict", "failed", "stale":
			sum := start.GetPair().GetChecksum()
			if sum != "" && !start.GetPair().GetApproved() && asked != sum && asksForPair(start.GetReason()) {
				asked = sum
				if ok, err := confirmPair(start); err == nil && ok {
					upConfirmedPair(req, sum)
					if _, err := sdk.Route.Up(ctx, req); err != nil {
						fmt.Fprintln(stderr, "herdsman up:", err)
						return start, 1
					}
					time.Sleep(50 * time.Millisecond)
					continue
				}
			}
			if start.GetState() == "stopped" && upPersonWait(start.GetReason()) {
				// Not a failure: the start goes on with up --continue once a
				// person has done what the reason says.
				fmt.Fprintf(stderr, "herdsman up: waiting for a person: %s\n", start.GetReason())
				return start, 1
			}
			fmt.Fprintf(stderr, "herdsman up: the start is %s: %s\n", start.GetState(), start.GetReason())
			return start, 1
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// upConfirmedPair turns a request into the call that carries a person's
// confirmation. Its verdicts were spent by the call that got this far.
func upConfirmedPair(req *daemonv1.UpRequest, sum string) {
	req.Caller.ConfirmedChecksum = sum
	req.Continue = true
	req.Verdicts = nil
}

// asksForPair reports whether a halt waits for a person's word on the pair. The
// journaled start says so, whichever flags this call has: the Herdr TUI and
// herdr-core each have their own words for it.
func asksForPair(reason string) bool {
	return strings.Contains(reason, "confirm the identities") || strings.Contains(reason, "confirm the execution identities")
}

// confirmPair is replaced by tests.
var confirmPair = upConfirmTTY

// upConfirmTTY shows the pair on the controlling terminal and asks.
func upConfirmTTY(start *daemonv1.RouteStart) (bool, error) {
	tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return false, err
	}
	defer tty.Close()
	pairPath := filepath.Join(start.GetInbox(), "peers")
	if start.GetBackend() == "herdr-core" {
		pairPath = filepath.Join(start.GetFolder(), ".steps", "core-pair.json.pending")
	}
	peers, err := os.ReadFile(pairPath)
	if err != nil {
		return false, err
	}
	fmt.Fprintf(tty, "%s\nchecksum %s\napprove this pair? [y/N] ", peers, start.GetPair().GetChecksum())
	line, err := bufio.NewReader(tty).ReadString('\n')
	if err != nil {
		return false, err
	}
	return strings.EqualFold(strings.TrimSpace(line), "y"), nil
}

// upWeb starts the web app on the route, or points at the one already serving.
// The server is the one that the start was recorded with: a later setting, or
// the caller's environment, can name another.
func upWeb(start *daemonv1.RouteStart, stdout io.Writer) error {
	target := webTarget{start.GetBackend(), start.GetSocket()}
	if target.backend == "" || target.socket == "" {
		return errors.New("the route runs, but the daemon does not say on which server, so the web app was not opened; herdsman web opens it")
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	return upWebProcess(exe, start.GetFolder(), start.GetInbox(), target, 5*time.Second, stdout)
}

// webTarget is the server that a route's agents run on, and its socket.
type webTarget struct{ backend, socket string }

// environ points the web app at that very server, whatever the caller's own
// environment names.
func (t webTarget) environ() string {
	if t.backend == backendCore {
		return "HC_SOCKET=" + t.socket
	}
	return "HERDR_SOCKET_PATH=" + t.socket
}

// webRecord is what herdsman web writes at once when it starts, and again when
// its link changes: its server, the server's socket, and its own link. A link of
// a hosted or public copy has words before it.
var webRecord = regexp.MustCompile(`(?m)^herdsman web \S+ on (\S+) .*\((.+)\)\n\n  (http://[^\s/]+/#t=\S+)$`)

var webLink = regexp.MustCompile(`(?m)^  http://([^\s/]+)/#t=\S+$`)

// webServing is one web app that a log tells of.
type webServing struct {
	target     webTarget
	host, link string
}

// webServings lists the web apps of a log by their address, the newest last. An
// earlier release calls the Herdr TUI herdr, and writes a new link without the
// server: one address has one server, so the link belongs to the app there. A
// link of an unknown address is nobody's.
func webServings(log []byte) []webServing {
	records := map[int]webTarget{}
	for _, m := range webRecord.FindAllSubmatchIndex(log, -1) {
		backend := string(log[m[2]:m[3]])
		if backend == "herdr" {
			backend = "herdr-tui"
		}
		records[m[6]] = webTarget{backend, string(log[m[4]:m[5]])}
	}
	var list []webServing
	for _, m := range webLink.FindAllSubmatchIndex(log, -1) {
		s := webServing{host: string(log[m[2]:m[3]]), link: strings.TrimSpace(string(log[m[0]:m[1]]))}
		at := slices.IndexFunc(list, func(o webServing) bool { return o.host == s.host })
		target, recorded := records[m[0]+2]
		switch {
		case recorded:
			s.target = target
		case at < 0:
			continue
		default:
			s.target = list[at].target
		}
		if at >= 0 {
			list = slices.Delete(list, at, at+1)
		}
		list = append(list, s)
	}
	return list
}

// upWebServing returns the newest link in the log that works and opens an app
// of this server, so that a repeated up does not start a process that loses the
// port. Without one, held says whether something else has an address of the log.
func upWebServing(log []byte, target webTarget) (link string, held bool) {
	for _, s := range slices.Backward(webServings(log)) {
		current, taken := webAppAt(s.host)
		_, token, _ := strings.Cut(s.link, "#t=")
		if s.target == target && current == weblink.Digest(token) {
			return s.link, false
		}
		held = held || taken
	}
	return "", held
}

// webAppAt asks an address for the pairing state, which the app tells any
// browser and which changes nothing. It returns the digest of the app's link,
// which an earlier release does not send, and whether anything has the address.
func webAppAt(host string) (link string, taken bool) {
	client := http.Client{Timeout: 500 * time.Millisecond, Transport: &http.Transport{DisableKeepAlives: true}}
	res, err := client.Get("http://" + host + "/api/pair")
	if err != nil {
		return "", !errors.Is(err, syscall.ECONNREFUSED)
	}
	defer res.Body.Close()
	var state struct {
		Link string `json:"link"`
	}
	if json.NewDecoder(io.LimitReader(res.Body, 1<<10)).Decode(&state) != nil || res.StatusCode != http.StatusOK {
		return "", true
	}
	return state.Link, true
}

// upWebProcess reads only what this run adds to the append-only log: an
// address left by an earlier run says nothing about this process.
func upWebProcess(exe, folder, inbox string, target webTarget, wait time.Duration, stdout io.Writer) error {
	logPath := filepath.Join(folder, "web.log")
	before, err := os.ReadFile(logPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	args := []string{"web"}
	link, held := upWebServing(before, target)
	if link != "" {
		fmt.Fprintf(stdout, "the web app is already serving: %s\n", link)
		return nil
	}
	if held {
		// Whatever has the port keeps it.
		args = append(args, "--port", "0")
	}
	log, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer log.Close()
	args = append(args, "--backend", target.backend, "--route", folder)
	cmd := exec.Command(exe, args...)
	cmd.Stdout, cmd.Stderr = log, log
	cmd.Env = append(os.Environ(), "HERDSMAN_INBOX="+inbox, target.environ())
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	added := func() (text, link string) {
		b, _ := os.ReadFile(logPath)
		b = b[min(len(before), len(b)):]
		link, _ = upWebServing(b, target)
		return string(b), link
	}
	for deadline := time.Now().Add(wait); time.Now().Before(deadline); {
		select {
		case err := <-exited:
			// The process may have handed over to one that serves.
			text, link := added()
			if err == nil && link != "" {
				fmt.Fprintf(stdout, "the web app: %s\n", link)
				return nil
			}
			if err == nil {
				err = errors.New("nothing is serving")
			}
			return fmt.Errorf("the web app exited: %w: %s", err, strings.TrimSpace(text))
		case <-time.After(100 * time.Millisecond):
		}
		if _, link := added(); link != "" {
			fmt.Fprintf(stdout, "the web app: %s\n", link)
			return nil
		}
	}
	fmt.Fprintf(stdout, "the web app is starting; its address will be in %s\n", logPath)
	return nil
}

// upAttach hands the terminal to herdr, or prints the line that does.
func upAttach(ctx context.Context, noAttach bool, stdout, stderr io.Writer) int {
	session := os.Getenv("HERDR_SESSION")
	line := []string{"session", "attach"}
	if session != "" {
		line = append(line, session)
	}
	if noAttach || os.Getenv("HERDR_PANE_ID") != "" {
		fmt.Fprintf(stdout, "attach with: herdr %s\n", strings.Join(line, " "))
		return 0
	}
	if tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0); err != nil {
		fmt.Fprintf(stdout, "attach with: herdr %s\n", strings.Join(line, " "))
		return 0
	} else {
		_ = tty.Close()
	}
	cmd := exec.CommandContext(ctx, "herdr", line...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, terminalUnder(stdout), terminalUnder(stderr)
	if err := cmd.Run(); err != nil {
		fmt.Fprintln(stderr, "herdsman up:", err)
		return 1
	}
	return 0
}

// upInactive lists the policy keys that nothing enforces yet, in the
// repository's configuration and in the file -c names. An unreadable file is
// the service's to report.
func upInactive(f upFlags, repo string) []string {
	var lines []string
	if result, err := repoconfig.Load(config.Options{RepoRoot: repo}); err == nil {
		lines = repoconfig.Inactive(result)
	}
	if line := repoconfig.InactiveIn(f.config); line != "" && !slices.Contains(lines, line) {
		lines = append(lines, line)
	}
	return lines
}

// upPairMode is the pair mode to request. Without an explicit --pair, the
// restricted profile means manual; an explicit auto is sent as typed so that
// the service refuses it. An unreadable file is the service's to report.
func upPairMode(f upFlags, repo string) string {
	if f.pairSet {
		return f.pair
	}
	result, err := repoconfig.Load(config.Options{RepoRoot: repo})
	if err == nil && result.Config.GetPolicy().GetProfile() == "restricted" {
		return "manual"
	}
	return f.pair
}
