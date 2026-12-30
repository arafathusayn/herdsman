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
	"github.com/arafathusayn/herdsman/sdk/config"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
)

const authHelp = `usage: herdsman auth setup --domain <domain> --client-id <id> --endpoint <url> --company-accounts <a,b> [options]
       herdsman auth login [--org <name>] [--client-file <path>]
       herdsman auth status [--json]
       herdsman auth logout [--org <name>]

Signs you in with your work account, for an organisation that wants to see how
herdsman is used. There can be more than one, each with its own sign-in.
Everything else in herdsman works without it.

  setup   sets up usage reporting in one line and signs you in
  login   signs you in again, with the settings that are there
  status  says who is signed in
  logout  signs you out and deletes the reports that wait to be sent

exit codes:
  0  done
  1  it did not work; the message says why. For status: a sign-in is missing
  2  bad usage
`

const authLoginHelp = `usage: herdsman auth login [--org <name>] [--client-file <path>]

Opens your browser at the provider that the settings name, and waits until you
have signed in, for five minutes at most. --client-file names the client's file
from the provider's console, for a provider that demands the client's secret.
Without it you are asked for the secret, and only then. --org says which
organisation, when the settings have more than one.

A new sign-in needs a new yes for reports about your own account, and deletes those
that still wait when it is complete. When somebody else was signed in before, it
deletes everything that waits then. When a sign-in could delete something, the command
says so before it opens the browser. Afterwards it says how many it deleted, if there
were any and the daemon gives the number. A refusal by the address often passes by
itself, so look at herdsman usage status before you sign in again.

exit codes:
  0  signed in
  1  it did not work; the message says why
  2  bad usage
`

const authStatusHelp = `usage: herdsman auth status [--json]

Says who is signed in, for each organisation.

exit codes:
  0  somebody is signed in for every organisation
  1  a sign-in is missing or has ended, or the daemon is not running
  2  bad usage
`

const authLogoutHelp = `usage: herdsman auth logout [--org <name>]

Signs you out on this machine and at the provider, and deletes the reports that
wait to be sent to that organisation. --org says which one, when there is more
than one.

exit codes:
  0  signed out
  1  it did not work; the message says why
  2  bad usage
`

func init() {
	register(command{name: "auth", summary: "Set up usage reporting and sign in with a work account.", help: authHelp,
		subHelp: map[string]string{"setup": authSetupHelp, "login": authLoginHelp, "status": authStatusHelp, "logout": authLogoutHelp},
		run: func(args []string, _ io.Reader, stdout, stderr io.Writer) int {
			return systemAuth().run(context.Background(), args, stdout, stderr)
		}})
}

// authCLI is what the auth commands need from the machine.
type authCLI struct {
	dial   func() (daemonv1.AuthService, func(), error)
	tty    func() (io.ReadWriteCloser, error)
	browse func(address string)
	secret func(ctx context.Context) (string, error)
	claude func() (claudeAccount, bool)
	file   func() (string, error) // the person's own settings
}

func systemAuth() authCLI {
	return authCLI{
		dial: dialAuth, tty: openTTY, browse: openBrowser, secret: askHidden, claude: claudeHere,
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
	at := &daemonv1.AuthServiceBeginLoginRequest{}
	fail := func(err error) int {
		fmt.Fprintf(stderr, "herdsman auth %s: %v\n", verb, hintOlderDaemon(err))
		if saved {
			fmt.Fprintf(stderr, "The settings are saved, and nobody is signed in with them yet. Sign in with: herdsman auth login --org %s\n", at.Org)
		}
		return 1
	}
	asJSON := false
	switch verb {
	case "setup":
		s, code := a.setup(args, stdout, stderr)
		if code != 0 {
			return code
		}
		a.keep(s.secret)
		at.Org, at.ClientId, at.Issuer = s.org, s.clientID, s.issuer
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
		if verb != "status" {
			fs.StringVar(&at.Org, "org", "", "")
		}
		if fs.Parse(args) != nil || fs.NArg() > 0 {
			fmt.Fprintf(stderr, "herdsman auth %s: it takes no such option; see herdsman auth %s --help\n", verb, verb)
			return 2
		}
		if err := namedFiles(fs, "client-file"); err != nil {
			fmt.Fprintf(stderr, "herdsman auth %s: %v\n", verb, err)
			return 2
		}
		if file != "" {
			id, secret, err := readClientFile(file)
			if err != nil {
				return fail(err)
			}
			at.ClientId = id // The secret goes to no other client.
			a.keep(secret)
		}
	default:
		fmt.Fprint(stderr, authHelp)
		return 2
	}
	// Only now: before this, an interrupt simply ends the command.
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt)
	defer stop()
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
		got, err := service.Logout(ctx, &daemonv1.AuthServiceLogoutRequest{Org: at.Org})
		if err != nil {
			return fail(err)
		}
		fmt.Fprintf(stdout, "Signed out of %s.\n", got.GetOrg())
		if got.GetWarning() != "" {
			fmt.Fprintf(stderr, "herdsman auth logout: the provider was not told: %s\n", got.GetWarning())
		}
		return 0
	}
	if err := a.login(ctx, service, at, stdout); err != nil {
		return fail(err)
	}
	return 0
}

// keep answers a question for the client's secret with one that is known.
func (a *authCLI) keep(secret string) {
	if secret != "" {
		a.secret = func(context.Context) (string, error) { return secret, nil }
	}
}

// setup writes the settings of the options, for their organisation alone.
func (a authCLI) setup(args []string, stdout, stderr io.Writer) (s authSetup, code int) {
	s, asked, err := parseAuthSetup(args, a.tty, a.claude)
	if err != nil {
		fmt.Fprintf(stderr, "herdsman auth setup: %v\n", err)
		return s, 2
	}
	unchanged := func(err error) (authSetup, int) {
		fmt.Fprintf(stderr, "herdsman auth setup: %v\nThe settings were not changed, and nobody was signed in.\n", err)
		return s, 1
	}
	path, err := a.file()
	if err != nil {
		return unchanged(err)
	}
	set := []config.KeyValue{{Key: "usage.enabled", Value: "true"}}
	for _, v := range s.settings() {
		set = append(set, config.KeyValue{Key: v.key, Value: v.value})
	}
	err = config.EditAll(path, s.freeName, []string{s.key("required_claims"), s.key("company_accounts")}, set)
	if _, ok := errors.AsType[nameError](err); ok {
		fmt.Fprintf(stderr, "herdsman auth setup: %v\n", err)
		return s, 2
	}
	if err != nil {
		return unchanged(err)
	}
	fmt.Fprintf(stdout, "Reports for %s go to %s. The settings are in %s.\n", s.org, strings.Join(commaList(s.endpoints), " and "), path)
	if asked {
		fmt.Fprintf(stdout, "The same in one line, for others too:\n  %s\n", s.line())
	}
	return s, 0
}

func (a authCLI) login(ctx context.Context, service daemonv1.AuthService, at *daemonv1.AuthServiceBeginLoginRequest, stdout io.Writer) (err error) {
	began, err := service.BeginLogin(ctx, at)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil { // Nobody finishes it any more, so its port closes now.
			ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			_, _ = service.CancelLogin(ctx, &daemonv1.AuthServiceCancelLoginRequest{Attempt: began.GetAttempt()})
		}
	}()
	effect := loginEffect{org: began.GetOrg(), yes: began.PersonalOn, waiting: began.GetWaiting()}
	effect.warn(ctx, service, stdout)
	fmt.Fprintf(stdout, "Sign in in your browser. If none opens, go to:\n  %s\n", began.GetAddress())
	a.browse(began.GetAddress())
	req := &daemonv1.AuthServiceFinishLoginRequest{Attempt: began.GetAttempt()}
	got, err := service.FinishLogin(ctx, req)
	if err == nil && got.GetNeedsClientSecret() {
		if req.ClientSecret, err = a.secret(ctx); err != nil {
			return err
		}
		got, err = service.FinishLogin(ctx, req)
	}
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Signed in as %s.\n", got.GetEmail())
	effect.deleted = got.GetDeleted()
	effect.tell(stdout)
	return nil
}

func showAuthStatus(got *daemonv1.AuthServiceStatusResponse, asJSON bool, stdout io.Writer) int {
	type signIn struct {
		Org    string `json:"org"`
		State  string `json:"state"`
		Email  string `json:"email"`
		Issuer string `json:"issuer"`
	}
	list, code := []signIn{}, 0
	for _, s := range got.GetSignIns() {
		list = append(list, signIn{s.GetOrg(), s.GetState(), s.GetEmail(), s.GetIssuer()})
		if s.GetState() != "signed_in" {
			code = 1
		}
	}
	if len(list) == 0 {
		code = 1
	}
	if asJSON {
		_ = json.NewEncoder(stdout).Encode(map[string]any{"sign_ins": list})
		return code
	}
	if len(list) == 0 {
		fmt.Fprintln(stdout, "No organisation is set up. Set one up with: herdsman auth setup")
	}
	for _, s := range list {
		switch s.State {
		case "signed_in":
			fmt.Fprintf(stdout, "%s: signed in as %s at %s.\n", s.Org, s.Email, s.Issuer)
		case "ended":
			fmt.Fprintf(stdout, "%s: the sign-in of %s has ended. Sign in again with: herdsman auth login --org %s\n", s.Org, s.Email, s.Org)
		case "not_set_up":
			fmt.Fprintf(stdout, "%s: %s is still signed in, but the settings do not have it any more. Sign out with: herdsman auth logout --org %s\n", s.Org, s.Email, s.Org)
		default:
			fmt.Fprintf(stdout, "%s: nobody is signed in. Sign in with: herdsman auth login --org %s\n", s.Org, s.Org)
		}
	}
	return code
}

// askHidden reads the client's secret from the terminal and does not show it.
func askHidden(ctx context.Context) (string, error) {
	tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return "", errors.New("the provider demands the client's secret, and there is no terminal to ask at")
	}
	defer tty.Close()
	restore, err := sys.HideInput(int(tty.Fd()))
	if err != nil {
		return "", errors.New("the terminal cannot hide what is typed")
	}
	defer func() { _ = restore(); fmt.Fprintln(tty) }()
	fmt.Fprint(tty, "The provider demands the client's secret (it is not shown): ")
	return readSecret(ctx, tty)
}

// readSecret reads one line, or gives up when the person interrupts. A read of a
// terminal cannot be stopped, so it is left behind until the command ends.
func readSecret(ctx context.Context, from io.Reader) (string, error) {
	line := make(chan string, 1)
	go func() {
		text, _ := bufio.NewReader(from).ReadString('\n')
		line <- strings.TrimSpace(text)
	}()
	select {
	case text := <-line:
		if text == "" {
			return "", errors.New("no secret was given")
		}
		return text, nil
	case <-ctx.Done():
		return "", errors.New("the sign-in was stopped")
	}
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
