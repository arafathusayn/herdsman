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

	"github.com/arafathusayn/herdsman/internal/daemon"
	"github.com/arafathusayn/herdsman/internal/identity/keyring"
	"github.com/arafathusayn/herdsman/internal/identity/oidc"
	"github.com/arafathusayn/herdsman/internal/routedb"
	"github.com/arafathusayn/herdsman/internal/usage/doctor"
	"github.com/arafathusayn/herdsman/internal/usage/doctor/checks"
	"github.com/arafathusayn/herdsman/internal/usage/send/otlphttp"
	"github.com/arafathusayn/herdsman/sdk/config"
	configv1 "github.com/arafathusayn/herdsman/sdk/config/v1"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
	"github.com/arafathusayn/herdsman/sdk/rpc"
	"google.golang.org/protobuf/reflect/protoreflect"
)

const usageDoctorHelp = `usage: herdsman usage doctor [--json]

Looks whether usage reporting works on this machine, and says for each thing that
is in the way which command to run next. It changes nothing.

  settings   they are there, whole, and hold no secret
  keychain   it is open, and can keep a sign-in
  receiver   the daemon runs and has its port
  provider   the sign-in provider of each organisation answers
  sign-in    somebody is signed in for each organisation
  collector  each address answers, and takes your reports
  tools      a tool of the reported services is there, and each is new enough
  sandbox    the programs in usage.sandbox_programs exist; the sessions that
             they start in a container are not counted
  queue      no report waits for more than a day, and none was refused

Each address gets one empty request, without your sign-in and without a report. That
shows only that it answers. Whether it takes your reports, and why not, is what the
daemon knows from the last ones that it sent. Of an address only the first part is
shown.

A line begins with ok, failed or skipped. --json prints one object {"ok","checks"};
a check has "check", "state", "detail", and "org", "address" and "next" when there
is one.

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
		fmt.Fprintf(&out, "%-7s  %s: %s\n", f.State, about, f.Detail)
		if f.Next != "" {
			fmt.Fprintf(&out, "         next: %s\n", f.Next)
		}
	}
	return out.String()
}

// systemUsageChecks joins the checks with this machine, in the order of the help.
func systemUsageChecks() []doctor.Check {
	facts := checks.Facts{
		Settings: checks.Once(factsLimit, func(context.Context) (checks.Settings, error) {
			return usageSettings(config.Options{RepoRoot: repoRoot(), Environ: os.Environ()})
		}),
		Daemon: checks.Once(factsLimit, func(ctx context.Context) (*daemonv1.UsageServiceStatusResponse, error) {
			return askUsageStatus(ctx, dialUsage, daemonInstalled)
		}),
	}
	facts.Status, facts.Start, facts.Note = daemonAdvice().Commands()
	packages := checks.Packages{OS: runtime.GOOS, LookPath: exec.LookPath}
	return []doctor.Check{
		checks.SettingsCheck{Facts: facts},
		checks.KeychainCheck{OS: runtime.GOOS, Probe: probeKeychain(systemKeychain), Packages: packages},
		checks.ReceiverCheck{Facts: facts, FreePort: freeReceiverPort},
		checks.ProviderCheck{Facts: facts, Reach: reachProvider},
		checks.SignInCheck{Facts: facts},
		checks.CollectorCheck{Facts: facts, Ask: askCollector},
		checks.ToolsCheck{Facts: facts, LookPath: exec.LookPath, Packages: packages, Version: func(ctx context.Context, program string) (string, error) {
			return programOutput(ctx, program, "--version")
		}},
		checks.SandboxCheck{Facts: facts, LookPath: exec.LookPath},
		checks.QueueCheck{Facts: facts, Now: time.Now},
	}
}

// usageSettings reads what the checks need from the settings.
func usageSettings(opts config.Options) (checks.Settings, error) {
	path, _, err := config.UserFile(opts)
	if err != nil {
		return checks.Settings{}, &checks.SettingsError{Why: config.SafeError(err)}
	}
	read, err := config.Load(opts)
	if err != nil {
		return checks.Settings{}, whyNoSettings(opts, path, err)
	}
	usage := read.Config.GetUsage()
	out := checks.Settings{Path: path, Files: map[string]string{}, Digest: config.UsageDigest(usage), Enabled: usage.GetEnabled(), Port: int(cmp.Or(usage.GetReceiverPort(), config.DefaultUsageReceiverPort)), Containers: usage.GetSandboxPrograms()}
	for key, source := range read.Sources {
		switch {
		case !strings.HasPrefix(key, "usage."):
		case source == config.SourceProject:
			out.Files[key], out.Named = read.ProjectPath, true
		case source == config.SourceUser:
			out.Files[key] = read.UserPath
		}
	}
	if out.Named { // The sources name only the last file of a list that two of them set.
		environ := slices.DeleteFunc(slices.Clone(opts.Environ), func(pair string) bool { return strings.HasPrefix(pair, "HERDSMAN_CONFIG=") })
		own, err := config.Load(config.Options{UserDir: opts.UserDir, Environ: environ})
		if err != nil {
			return checks.Settings{}, whyNoSettings(opts, path, err)
		}
		out.Joined = map[string]bool{}
		for key, source := range own.Sources {
			if source == config.SourceUser && read.Sources[key] == config.SourceProject {
				out.Joined[key] = true
			}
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
	out := &checks.SettingsError{Path: path, Secret: errors.Is(err, config.ErrUsageSecret), Why: config.SafeError(err)}
	if place, ok := errors.AsType[*config.UsagePlaceError](err); ok {
		out.Path = place.Path
		return out
	}
	if project, findErr := config.ProjectFile(opts); findErr == nil && project != "" && strings.HasPrefix(err.Error(), project+":") {
		out.Path = project
		return out
	}
	if !strings.HasPrefix(err.Error(), path+":") {
		keys := (&configv1.Usage{}).ProtoReflect().Descriptor().Fields()
		for _, pair := range opts.Environ {
			name, _, _ := strings.Cut(pair, "=")
			key, ok := strings.CutPrefix(name, "HERDSMAN_USAGE__")
			switch {
			case !ok:
			case keys.ByName(protoreflect.Name(strings.ToLower(key))) != nil:
				out.Variables = append(out.Variables, name)
			default: // A part of it is somebody's own text.
				out.Unnamed = true
			}
		}
		if out.Unnamed {
			out.Variables = nil
		}
		slices.Sort(out.Variables)
	}
	return out
}

// askUsageStatus asks the daemon what it knows. Whether it is installed is only looked
// up when it does not run.
func askUsageStatus(ctx context.Context, dial func() (daemonv1.UsageService, func(), error), installed func() bool) (*daemonv1.UsageServiceStatusResponse, error) {
	service, closeIt, err := dial()
	var got *daemonv1.UsageServiceStatusResponse
	if err == nil {
		defer closeIt()
		got, err = service.Status(ctx, &daemonv1.UsageServiceStatusRequest{})
	}
	_, down := errors.AsType[*rpc.NotRunningError](err)
	answer, _ := errors.AsType[*rpc.Error](err)
	switch {
	case down && installed():
		return nil, checks.ErrDown
	case down:
		return nil, checks.ErrNotInstalled
	case answer != nil && answer.Code == rpc.Unimplemented, err == nil && got.GetSettingsDigest() == "":
		return nil, checks.ErrOtherVersion
	case ctx.Err() != nil:
		return nil, checks.ErrStuck
	}
	return got, err
}

func daemonInstalled() bool {
	home, err := os.UserHomeDir()
	return err == nil && (&daemon.Supervisor{Home: home}).Installed()
}

// askCollector asks an address without a token. An address that cannot be one has no
// answer either.
func askCollector(ctx context.Context, address string) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, programLimit)
	defer cancel()
	to, err := otlphttp.New(address, time.Now)
	if err != nil {
		return 0, err
	}
	status, err := to.Probe(ctx)
	if errors.Is(err, otlphttp.ErrCertificate) {
		return 0, checks.ErrCertificate
	}
	return status, err
}

func probeKeychain(open func() (keyring.Store, error)) func(context.Context) error {
	return func(ctx context.Context) error {
		store, err := open()
		if err == nil {
			err = store.Probe(ctx)
		}
		for from, to := range map[error]error{keyring.ErrLocked: checks.ErrLocked, keyring.ErrNoTool: checks.ErrNoTool, keyring.ErrNoSession: checks.ErrNoSession, keyring.ErrNoKeyring: checks.ErrNoKeyring, keyring.ErrUnknown: checks.ErrUnknown} {
			if errors.Is(err, from) {
				return to
			}
		}
		return err
	}
}

func systemKeychain() (keyring.Store, error) {
	private, err := routedb.PrivateHome("", os.Getenv)
	return keyring.System(private), err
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
	return out.String(), err
}
