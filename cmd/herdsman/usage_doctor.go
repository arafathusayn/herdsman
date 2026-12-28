package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/arafathusayn/herdsman/internal/approvals"
	"github.com/arafathusayn/herdsman/internal/daemon"
	"github.com/arafathusayn/herdsman/internal/identity/keyring"
	"github.com/arafathusayn/herdsman/internal/identity/oidc"
	"github.com/arafathusayn/herdsman/internal/routedb"
	"github.com/arafathusayn/herdsman/internal/usage/doctor"
	"github.com/arafathusayn/herdsman/internal/usage/doctor/checks"
	"github.com/arafathusayn/herdsman/sdk/config"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
	"github.com/arafathusayn/herdsman/sdk/rpc"
)

const usageDoctorHelp = `usage: herdsman usage doctor [--json]

Looks whether usage reporting works on this machine, and says for each thing that
is in the way which command to run next. It changes nothing.

  settings   they are there, whole, and hold no secret
  keychain   it is open, and can keep a sign-in
  receiver   the daemon runs and has its port
  provider   the sign-in provider of each organisation answers
  sign-in    somebody is signed in for each organisation
  collector  each address takes the reports of the person who is signed in
  tools      the tools of the reported services are there and new enough
  sandbox    the programs in usage.sandbox_programs exist, and Docker's sandbox
             lets an agent reach the receiver
  queue      no report waits for more than a day, and none was refused

Each address gets an empty request with the token of your sign-in, and no report.
An address that you did not agree to gets nothing. A line begins with ok, failed
or skipped. --json prints one object {"ok","checks"}; a check has "check",
"state", "detail", and "org", "address" and "next" when there is one.

exit codes:
  0  nothing is in the way
  1  a check failed
  2  bad usage
`

// How long each part has. No one part holds up the others, and doctorLimit is the end
// of all.
const (
	doctorLimit  = 25 * time.Second
	factsLimit   = 5 * time.Second
	testLimit    = 20 * time.Second // the daemon gives an address 15 seconds
	programLimit = 10 * time.Second
)

// usageChecks are the checks of this machine; tests replace them.
var usageChecks = systemUsageChecks

type usageDoctorReport struct {
	OK     bool             `json:"ok"`
	Checks []doctor.Finding `json:"checks"`
}

func runUsageDoctor(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("usage doctor", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	asJSON := fs.Bool("json", false, "")
	if err := fs.Parse(args); err != nil || fs.NArg() > 0 {
		fmt.Fprintln(stderr, "herdsman usage doctor: it does not take that; see herdsman usage doctor --help")
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	found := doctor.Run(ctx, doctorLimit, usageChecks()...)
	failed := doctor.AnyFailed(found)
	var err error
	if *asJSON {
		err = json.NewEncoder(stdout).Encode(usageDoctorReport{OK: !failed, Checks: found})
	} else {
		_, err = io.WriteString(stdout, usageDoctorText(found))
	}
	if err != nil {
		fmt.Fprintf(stderr, "herdsman usage doctor: %v\n", err)
		return 1
	}
	if failed {
		return 1
	}
	return 0
}

func usageDoctorText(found []doctor.Finding) string {
	var out strings.Builder
	for _, f := range found {
		about := strings.Join(slices.DeleteFunc([]string{f.Check, f.Org, f.Address}, func(word string) bool { return word == "" }), " ")
		fmt.Fprintf(&out, "%-7s  %s: %s\n", f.State, approvals.Shown(about), approvals.Shown(f.Detail))
		if f.Next != "" {
			fmt.Fprintf(&out, "         next: %s\n", approvals.Shown(f.Next))
		}
	}
	return out.String()
}

// systemUsageChecks joins the checks with this machine, in the order of the help.
func systemUsageChecks() []doctor.Check {
	home, _ := os.UserHomeDir()
	private, _ := routedb.PrivateHome("", os.Getenv)
	start := "herdsman daemon install"
	if (&daemon.Supervisor{Home: home, PrivateHome: private}).Installed() {
		start = "herdsman daemon start"
	}
	facts := checks.Facts{
		Settings: checks.Once(factsLimit, func(context.Context) (checks.Settings, error) {
			return usageSettings(config.Options{RepoRoot: repoRoot(), Environ: os.Environ()})
		}),
		Daemon: checks.Once(factsLimit, askUsageCheck(dialUsage, false)),
		Tested: checks.Once(testLimit, askUsageCheck(dialUsage, true)),
		Start:  start,
	}
	packages := checks.Packages{OS: runtime.GOOS, LookPath: exec.LookPath}
	return []doctor.Check{
		checks.SettingsCheck{Facts: facts},
		checks.KeychainCheck{OS: runtime.GOOS, Probe: probeKeychain(keyring.System(private)), Packages: packages},
		checks.ReceiverCheck{Facts: facts, OS: runtime.GOOS, FreePort: freeReceiverPort},
		checks.ProviderCheck{Facts: facts, Reach: reachProvider},
		checks.SignInCheck{Facts: facts},
		checks.CollectorCheck{Facts: facts},
		checks.ToolsCheck{Facts: facts, LookPath: exec.LookPath, Packages: packages, Version: func(ctx context.Context, program string) (string, error) {
			return programOutput(ctx, program, "--version")
		}},
		checks.SandboxCheck{Facts: facts, LookPath: exec.LookPath, Output: programOutput},
		checks.QueueCheck{Facts: facts, Now: time.Now},
	}
}

// usageSettings reads what the checks need from the settings.
func usageSettings(opts config.Options) (checks.Settings, error) {
	path, _, err := config.UserFile(opts)
	if err != nil {
		return checks.Settings{}, &checks.SettingsError{Err: err}
	}
	read, err := config.Load(opts)
	if err != nil {
		return checks.Settings{}, whyNoSettings(opts, path, err)
	}
	usage := read.Config.GetUsage()
	out := checks.Settings{Path: path, Enabled: usage.GetEnabled(), Port: int(cmp.Or(usage.GetReceiverPort(), config.DefaultUsageReceiverPort)), Containers: usage.GetSandboxPrograms()}
	for key, source := range read.Sources {
		if strings.HasPrefix(key, "usage.") && source == config.SourceProject {
			out.Path = read.ProjectPath // One that the person named.
		}
	}
	for _, name := range slices.Sorted(maps.Keys(usage.GetOrgs())) {
		o := usage.GetOrgs()[name]
		out.Orgs = append(out.Orgs, checks.Org{Name: name, Issuer: o.GetIssuer(), ClientID: o.GetClientId(), Claims: o.GetRequiredClaims(),
			Endpoints: o.GetEndpoints(), Services: o.GetServices()})
	}
	return out, nil
}

// whyNoSettings says where the person repairs settings that cannot be read.
func whyNoSettings(opts config.Options, path string, err error) error {
	out := &checks.SettingsError{Path: path, Secret: errors.Is(err, config.ErrUsageSecret), Err: err}
	if place, ok := errors.AsType[*config.UsagePlaceError](err); ok {
		out.Path = place.Path
		return out
	}
	if project, findErr := config.ProjectFile(opts); findErr == nil && project != "" && strings.HasPrefix(err.Error(), project+":") {
		out.Path = project
		return out
	}
	if !strings.HasPrefix(err.Error(), path+":") {
		for _, pair := range opts.Environ {
			if name, _, _ := strings.Cut(pair, "="); strings.HasPrefix(name, "HERDSMAN_USAGE__") {
				out.Variables = append(out.Variables, name)
			}
		}
		slices.Sort(out.Variables)
	}
	return out
}

// askUsageCheck asks the daemon what it knows.
func askUsageCheck(dial func() (daemonv1.UsageService, func(), error), test bool) func(context.Context) (*daemonv1.UsageServiceCheckResponse, error) {
	return func(ctx context.Context) (*daemonv1.UsageServiceCheckResponse, error) {
		service, closeIt, err := dial()
		if err != nil {
			return nil, daemonTrouble(ctx, err)
		}
		defer closeIt()
		got, err := service.Check(ctx, &daemonv1.UsageServiceCheckRequest{TestAddresses: test})
		if err != nil {
			return nil, daemonTrouble(ctx, err)
		}
		return got, nil
	}
}

func daemonTrouble(ctx context.Context, err error) error {
	if _, down := errors.AsType[*rpc.NotRunningError](err); down {
		return checks.ErrDown
	}
	if answer, ok := errors.AsType[*rpc.Error](err); ok && answer.Code == rpc.Unimplemented {
		return checks.ErrOtherVersion
	}
	if ctx.Err() != nil {
		return checks.ErrStuck
	}
	return err
}

func probeKeychain(store keyring.Store) func(context.Context) error {
	return func(ctx context.Context) error {
		err := store.Probe(ctx)
		for from, to := range map[error]error{keyring.ErrLocked: checks.ErrLocked, keyring.ErrNoTool: checks.ErrNoTool, keyring.ErrNoSession: checks.ErrNoSession, keyring.ErrNoKeyring: checks.ErrNoKeyring} {
			if errors.Is(err, from) {
				return to
			}
		}
		return err
	}
}

func reachProvider(ctx context.Context, issuer string) error {
	ctx, cancel := context.WithTimeout(ctx, programLimit)
	defer cancel()
	err := (&oidc.Provider{Issuer: issuer}).Reachable(ctx)
	if errors.Is(err, oidc.ErrOtherIssuer) {
		return checks.ErrOtherIssuer
	}
	return err
}

// freeReceiverPort finds one near the usual port, and so not one that the system
// gives to any program for a while.
func freeReceiverPort() (int, error) {
	for port := config.DefaultUsageReceiverPort + 1; port < config.DefaultUsageReceiverPort+100; port++ {
		ln, err := net.Listen("tcp4", "127.0.0.1:"+strconv.Itoa(int(port)))
		if err == nil {
			return int(port), ln.Close()
		}
	}
	return 0, errors.New("no port near the usual one is free")
}

// programOutput runs a program that only says something. It has a time limit, and gets
// nothing to read.
func programOutput(ctx context.Context, program string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, programLimit)
	defer cancel()
	cmd := exec.CommandContext(ctx, program, args...)
	var out bytes.Buffer
	cmd.Stdout, cmd.WaitDelay = &out, time.Second
	err := cmd.Run()
	if exit, ok := errors.AsType[*exec.ExitError](err); ok && exit.Exited() {
		err = nil
	}
	return out.String(), err
}
