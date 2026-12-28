package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"time"

	"github.com/arafathusayn/herdsman/internal/sys"
	"github.com/arafathusayn/herdsman/sdk/client"
	"github.com/arafathusayn/herdsman/sdk/config"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
)

const authHelp = `usage: herdsman auth setup --domain <domain> --client-id <id> --endpoint <url> --company-accounts <a,b> [options]
       herdsman auth login [--client-file <path>]
       herdsman auth status [--json]
       herdsman auth logout

Signs you in with your work account, for an organisation that wants to see how
herdsman is used. Everything else in herdsman works without it.

  setup   sets up usage reporting in one line and signs you in
  login   signs you in again, with the settings that are there
  status  says who is signed in
  logout  signs you out and deletes the reports that wait to be sent

exit codes:
  0  done
  1  it did not work; the message says why. For status: nobody is signed in
  2  bad usage
`

const authLoginHelp = `usage: herdsman auth login [--client-file <path>]

Opens your browser at the provider that the settings name, and waits until you
have signed in, for five minutes at most. --client-file names the client's file
from the provider's console, for a provider that demands the client's secret.
Without it you are asked for the secret, and only then.

exit codes:
  0  signed in
  1  it did not work; the message says why
  2  bad usage
`

const authStatusHelp = `usage: herdsman auth status [--json]

Says who is signed in.

exit codes:
  0  somebody is signed in
  1  nobody is, or has to sign in again, or the daemon is not running
  2  bad usage
`

const authLogoutHelp = `usage: herdsman auth logout

Signs you out on this machine and at the provider, and deletes the reports that
wait to be sent.

exit codes:
  0  signed out
  1  it did not work; the message says why
  2  bad usage
`

func init() {
	register(command{name: "auth", summary: "Set up usage reporting and sign in with a work account.", help: authHelp,
		subHelp: map[string]string{"setup": authSetupHelp, "login": authLoginHelp, "status": authStatusHelp, "logout": authLogoutHelp},
		run: func(args []string, _ io.Reader, stdout, stderr io.Writer) int {
			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
			defer stop()
			return systemAuth().run(ctx, args, stdout, stderr)
		}})
}

// authCLI is what the auth commands need from the machine.
type authCLI struct {
	dial   func() (daemonv1.AuthService, func(), error)
	tty    func() (io.ReadWriteCloser, error)
	browse func(address string)
	secret func() (string, error)
	claude func() (claudeAccount, bool)
	file   func() (string, error) // the person's own settings
}

func systemAuth() authCLI {
	return authCLI{
		dial: func() (daemonv1.AuthService, func(), error) {
			sdk, err := client.Dial(client.Options{})
			if err != nil {
				return nil, nil, err
			}
			return sdk.Auth, sdk.Close, nil
		},
		tty: openTTY, browse: openBrowser, secret: askHidden, claude: claudeHere,
		file: func() (string, error) {
			path, _, err := config.UserFile(config.Options{})
			return path, err
		},
	}
}

func (a authCLI) run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	verb := ""
	if len(args) > 0 {
		verb, args = args[0], args[1:]
	}
	saved := false
	fail := func(err error) int {
		fmt.Fprintf(stderr, "herdsman auth %s: %v\n", verb, err)
		if saved {
			fmt.Fprintln(stderr, "The settings are saved, and nobody is signed in with them yet. Sign in with: herdsman auth login")
		}
		return 1
	}
	asJSON := false
	switch verb {
	case "setup":
		secret, code := a.setup(args, stdout, stderr)
		if code != 0 {
			return code
		}
		a.keep(secret)
		saved = true
		verb = "login"
	case "login", "status", "logout":
		fs := flag.NewFlagSet("auth "+verb, flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		file := ""
		switch verb {
		case "status":
			fs.BoolVar(&asJSON, "json", false, "")
		case "login":
			fs.StringVar(&file, "client-file", "", "")
		}
		if fs.Parse(args) != nil || fs.NArg() > 0 {
			fmt.Fprintf(stderr, "herdsman auth %s: it takes no such option; see herdsman auth %s --help\n", verb, verb)
			return 2
		}
		if file != "" {
			_, secret, err := readClientFile(file)
			if err != nil {
				return fail(err)
			}
			a.keep(secret)
		}
	default:
		fmt.Fprint(stderr, authHelp)
		return 2
	}
	service, closeIt, err := a.dial()
	if err != nil {
		return fail(err)
	}
	defer closeIt()
	switch verb {
	case "status":
		got, err := service.Status(ctx, &daemonv1.AuthServiceStatusRequest{})
		if err != nil {
			return fail(err)
		}
		return showAuthStatus(got, asJSON, stdout)
	case "logout":
		got, err := service.Logout(ctx, &daemonv1.AuthServiceLogoutRequest{})
		if err != nil {
			return fail(err)
		}
		fmt.Fprintln(stdout, "Signed out.")
		if got.GetWarning() != "" {
			fmt.Fprintf(stderr, "herdsman auth logout: the provider was not told: %s\n", got.GetWarning())
		}
		return 0
	}
	email, err := a.login(ctx, service, stdout)
	if err != nil {
		return fail(err)
	}
	fmt.Fprintf(stdout, "Signed in as %s.\n", email)
	return 0
}

// keep answers a question for the client's secret with one that is known.
func (a *authCLI) keep(secret string) {
	if secret != "" {
		a.secret = func() (string, error) { return secret, nil }
	}
}

// setup writes the settings of the options. It returns the client's secret, if a
// file had one.
func (a authCLI) setup(args []string, stdout, stderr io.Writer) (secret string, code int) {
	s, asked, err := parseAuthSetup(args, a.tty, a.claude)
	if err != nil {
		fmt.Fprintf(stderr, "herdsman auth setup: %v\n", err)
		return "", 2
	}
	path, err := a.file()
	if err == nil {
		set := []config.KeyValue{{Key: "usage.enabled", Value: "true"}}
		for _, v := range s.settings() {
			set = append(set, config.KeyValue{Key: v.key, Value: v.value})
		}
		err = config.EditAll(path, []string{"usage.required_claims", accountsKey}, set)
	}
	if err != nil {
		fmt.Fprintf(stderr, "herdsman auth setup: %v\n", err)
		return "", 1
	}
	fmt.Fprintf(stdout, "Reports go to %s. The settings are in %s.\n", s.endpoint, path)
	if asked {
		fmt.Fprintf(stdout, "The same in one line, for others too:\n  %s\n", s.line())
	}
	return s.secret, 0
}

func (a authCLI) login(ctx context.Context, service daemonv1.AuthService, stdout io.Writer) (string, error) {
	began, err := service.BeginLogin(ctx, &daemonv1.AuthServiceBeginLoginRequest{})
	if err != nil {
		return "", err
	}
	fmt.Fprintf(stdout, "Sign in in your browser. If none opens, go to:\n  %s\n", began.GetAddress())
	a.browse(began.GetAddress())
	req := &daemonv1.AuthServiceFinishLoginRequest{Attempt: began.GetAttempt()}
	got, err := service.FinishLogin(ctx, req)
	if err == nil && got.GetNeedsClientSecret() {
		if req.ClientSecret, err = a.secret(); err != nil {
			return "", err
		}
		got, err = service.FinishLogin(ctx, req)
	}
	return got.GetEmail(), err
}

func showAuthStatus(got *daemonv1.AuthServiceStatusResponse, asJSON bool, stdout io.Writer) int {
	if asJSON {
		_ = json.NewEncoder(stdout).Encode(map[string]string{"state": got.GetState(), "email": got.GetEmail(), "issuer": got.GetIssuer()})
	} else {
		switch got.GetState() {
		case "signed_in":
			fmt.Fprintf(stdout, "Signed in as %s at %s.\n", got.GetEmail(), got.GetIssuer())
		case "ended":
			fmt.Fprintf(stdout, "The sign-in of %s has ended. Sign in again with herdsman auth login.\n", got.GetEmail())
		default:
			fmt.Fprintln(stdout, "Nobody is signed in.")
		}
	}
	if got.GetState() != "signed_in" {
		return 1
	}
	return 0
}

// askHidden reads the client's secret from the terminal and does not show it.
func askHidden() (string, error) {
	tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return "", errors.New("the provider demands the client's secret, and there is no terminal to ask at")
	}
	defer tty.Close()
	fmt.Fprint(tty, "The provider demands the client's secret (it is not shown): ")
	restore, err := sys.HideInput(int(tty.Fd()))
	if err != nil {
		return "", errors.New("the terminal cannot hide what is typed")
	}
	defer func() { _ = restore(); fmt.Fprintln(tty) }()
	text, err := bufio.NewReader(tty).ReadString('\n')
	if text = strings.TrimSpace(text); text == "" {
		return "", errors.Join(errors.New("no secret was given"), err)
	}
	return text, nil
}

// claudeHere asks Claude Code which account it uses.
func claudeHere() (claudeAccount, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	raw, err := exec.CommandContext(ctx, "claude", "auth", "status", "--json").Output()
	var got struct {
		ID   string `json:"orgId"`
		Name string `json:"orgName"`
	}
	if err != nil || json.Unmarshal(raw, &got) != nil || got.ID == "" {
		return claudeAccount{}, false
	}
	return claudeAccount{id: got.ID, name: got.Name}, true
}
