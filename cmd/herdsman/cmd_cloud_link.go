package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/origin"
	"github.com/arafathusayn/herdsman/internal/statedir"
	"github.com/arafathusayn/herdsman/sdk/client"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
	daemonv1beta1 "github.com/arafathusayn/herdsman/sdk/daemon/v1beta1"
	"github.com/arafathusayn/herdsman/sdk/rpc"
)

// cloudLinkBeta goes to stderr with every run.
const cloudLinkBeta = "herdsman: the sign-in at a Herdsman Cloud is a beta (cloud-link/0.1.0) and can change between minor releases\n"

const cloudLinkHelp = `usage: herdsman cloud login --url <url> [--client-file <path>]
       herdsman cloud whoami [--json]
       herdsman cloud logout

Signs you in to the Herdsman Cloud of your organisation. This is a beta: it can
change between minor releases. The daemon keeps the sign-in in the keychain of
the system. Until you sign in it opens no connection to a Cloud, and everything
else in herdsman works without one.

  login   signs you in with your work account at Google
  whoami  says who is signed in, where, and until when
  logout  signs you out

exit codes:
  0  done
  1  it did not work; the message says why. For whoami: nobody is signed in
  2  bad usage
`

const cloudLoginHelp = `usage: herdsman cloud login --url <url> [--client-file <path>]

Signs you in to a Herdsman Cloud (beta). Your browser opens at Google, and the
command waits until you have signed in, for five minutes at most. If somebody
else is signed in on this computer, or a sign-out is not finished, use herdsman
cloud logout first.

The sign-in ends 24 hours after Google last vouched for you. While this computer
is awake, the daemon asks Google again before that. Otherwise you sign in again.
A computer is signed in to one Cloud at a time.

When the daemon is not running, this command starts it. When it is not installed
either, this command installs it as herdsman daemon install does. It says so
first, and says what it did when that comes out otherwise. The daemon then goes
on with recorded work and starts at each login. What this command installed
stays, also when the sign-in fails or you stop this command. Undo it with
herdsman daemon stop or herdsman daemon uninstall. Nothing is started for a
folder of your own (HERDSMAN_STATE_DIR, HERDSMAN_PRIVATE_HOME), from a service
file that this herdsman would not write, or when the data of the daemon is from
another version or cannot be checked. A daemon that runs is never restarted.

  --url <url>
      the Cloud's address, like https://cloud.example.com
  --client-file <path>
      the client's file from Google's console. You need it only when Google
      demands the client's secret and the Cloud does not give it. Its secret, or
      your answer when it has none, is then used in place of the Cloud's. Without
      the file you are asked for the secret only when the Cloud gives none

exit codes:
  0  signed in
  1  it did not work; the message says why
  2  bad usage
`

const cloudWhoamiHelp = `usage: herdsman cloud whoami [--json]

Asks the Cloud (beta) who is signed in on this computer, and says until when. If
the Cloud cannot be reached, it says what the daemon knows, and why.

exit codes:
  0  somebody is signed in
  1  nobody is, the sign-in has ended, or the daemon is not running
  2  bad usage
`

const cloudLogoutHelp = `usage: herdsman cloud logout

Deletes the sign-in at the Cloud (beta) from this computer and tells the Cloud.
If the Cloud cannot be reached, the daemon tries that again. The Cloud ends the
session by itself 24 hours after Google last vouched for you. What is needed to
tell it, and nothing else, stays in the keychain, once that has taken the change,
until the daemon has cleaned up. The sign-in for usage reports is another one
and stays; see herdsman auth.

exit codes:
  0  signed out here, or nobody was signed in. The Cloud may still have to be
     told; the message says so
  1  it did not work, or the keychain can still have the whole sign-in. The
     message says which, and whether the sign-in can come back
  2  bad usage
`

// Each command ends by itself. A person has five minutes at Google.
const (
	cloudLoginLimit = 7 * time.Minute
	cloudCallLimit  = 90 * time.Second
	cloudHelloLimit = 10 * time.Second
)

// cloudLinkVerbs are those of a person. The others are for a server.
var cloudLinkVerbs = map[string]string{"login": cloudLoginHelp, "whoami": cloudWhoamiHelp, "logout": cloudLogoutHelp}

// withCloudLink adds login, whoami and logout to the command for the Cloud.
func withCloudLink(c command) command {
	c.help = strings.TrimPrefix(c.help+"\n"+cloudLinkHelp, "\n")
	subHelp := maps.Clone(cloudLinkVerbs)
	maps.Copy(subHelp, c.subHelp)
	c.subHelp = subHelp
	others, help := c.run, c.help
	c.run = func(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
		switch {
		case len(args) == 0 || subHelp[args[0]] == "":
			fmt.Fprint(stderr, help)
			return 2
		case cloudLinkVerbs[args[0]] != "":
			return systemCloudLink().run(context.Background(), args[0], args[1:], stdout, stderr)
		}
		return others(args, stdin, stdout, stderr)
	}
	return c
}

// dialCloudLink reaches the daemon, which alone has the session. The tests put another in
// its place.
var dialCloudLink = func() (daemonv1beta1.CloudLinkService, func(), error) {
	return client.DialCloudLink(client.Options{})
}

// helloDaemon asks whether a daemon answers, on the socket that dialCloudLink takes. No
// daemon there is a *rpc.NotRunningError.
var helloDaemon = func(ctx context.Context) error { return helloAt(ctx, client.Options{}) }

func helloAt(ctx context.Context, options client.Options) error {
	sdk, err := client.Dial(options)
	if err != nil {
		return err
	}
	defer sdk.Close()
	_, err = sdk.Message.Hello(ctx, &daemonv1.HelloRequest{})
	return err
}

// ensureDaemon starts the daemon, and installs it when it is not installed.
var ensureDaemon = func(ctx context.Context, stderr io.Writer) error {
	return daemonEnv(nil, io.Discard, stderr).EnsureRunning(ctx)
}

// cloudLinkCLI is what the commands need from the machine.
type cloudLinkCLI struct {
	hello  func(context.Context) error
	ensure func(ctx context.Context, stderr io.Writer) error
	dial   func() (daemonv1beta1.CloudLinkService, func(), error)
	browse func(address string)
	secret func(ctx context.Context) (string, error)
}

func systemCloudLink() cloudLinkCLI {
	return cloudLinkCLI{hello: helloDaemon, ensure: ensureDaemon, dial: dialCloudLink, browse: openBrowser, secret: askHidden}
}

func (c cloudLinkCLI) run(ctx context.Context, verb string, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("cloud "+verb, flag.ContinueOnError)
	fs.SetOutput(io.Discard) // Its messages repeat what was given, which could be a secret.
	var address, file string
	asJSON, limit := false, cloudCallLimit
	switch verb {
	case "login":
		fs.StringVar(&address, "url", "", "")
		fs.StringVar(&file, "client-file", "", "")
		limit = cloudLoginLimit
	case "whoami":
		fs.BoolVar(&asJSON, "json", false, "")
	}
	if fs.Parse(args) != nil || fs.NArg() > 0 || verb == "login" && address == "" {
		fmt.Fprintf(stderr, "herdsman cloud %s: unknown or missing options; see herdsman cloud %s --help\n", verb, verb)
		return 2
	}
	if err := namedFiles(fs, "client-file"); err != nil {
		fmt.Fprintf(stderr, "herdsman cloud %s: %v\n", verb, err)
		return 2
	}
	fmt.Fprint(stderr, cloudLinkBeta)
	fail := func(err error) int {
		fmt.Fprintf(stderr, "herdsman cloud %s: %s\n", verb, daemonWords(err))
		return 1
	}
	begin := &daemonv1beta1.BeginLoginRequest{Address: address}
	if verb == "login" { // What is wrong here starts no daemon.
		if _, err := origin.Parse(address); err != nil {
			return fail(err)
		}
	}
	if file != "" {
		id, secret, err := readClientFile(file)
		if err != nil {
			return fail(err)
		}
		begin.ClientId = id // The secret goes to no other client.
		if secret != "" {
			c.secret = func(context.Context) (string, error) { return secret, nil }
		}
	}
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt)
	defer stop()
	if verb == "login" {
		if err := c.reach(ctx, stderr); err != nil {
			return fail(err)
		}
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	service, done, err := c.dial()
	if err != nil {
		return fail(err)
	}
	defer done()
	switch verb {
	case "login":
		link, err := c.login(ctx, service, begin, stdout)
		if err != nil {
			return fail(err)
		}
		return showCloudLink(link, stdout)
	case "whoami":
		got, err := service.WhoAmI(ctx, &daemonv1beta1.WhoAmIRequest{})
		if err != nil {
			return fail(hintDaemon(err, true))
		}
		if asJSON {
			return encodeCloudLink(got.GetLink(), stdout)
		}
		return showCloudLink(got.GetLink(), stdout)
	}
	got, err := service.Logout(ctx, &daemonv1beta1.LogoutRequest{})
	switch {
	case err != nil:
		return fail(hintDaemon(err, false))
	case got.GetStillKept():
		return fail(fmt.Errorf("the sign-in at %s is not used any more, but it is not deleted from this computer yet; the daemon tries again: %s", got.GetAddress(), got.GetUnfinished()))
	case got.GetAddress() == "":
		fmt.Fprintln(stdout, "Nobody was signed in to a Cloud.")
		return 0
	}
	fmt.Fprintf(stdout, "Signed out of %s.\n", printable(got.GetAddress()))
	if got.GetUnfinished() != "" {
		fmt.Fprintf(stderr, "herdsman cloud logout: not everything is done yet, and the daemon tries again: %s\n", printable(got.GetUnfinished()))
	}
	return 0
}

// reach makes sure that a daemon answers. Only one that is not there is started: any other
// failure is that of a daemon that runs, and it can have work under way.
func (c cloudLinkCLI) reach(ctx context.Context, stderr io.Writer) error {
	asked, cancel := context.WithTimeout(ctx, cloudHelloLimit)
	defer cancel()
	err := c.hello(asked)
	if _, missing := errors.AsType[*rpc.NotRunningError](err); missing {
		return c.ensure(ctx, stderr)
	}
	return hintOlderDaemon(err)
}

// daemonPlace says which daemon the environment names. The one of HERDSMAN_STATE_DIR is ownRun:
// the service commands refuse it. Only that of the usual folder is started by a sign-in, see
// daemon.AdminEnv.EnsureRunning.
func daemonPlace() (ownRun, usual bool) {
	if os.Getenv(statedir.Env) != "" {
		return true, false
	}
	dir, err := statedir.Resolve("", os.Getenv)
	if err != nil {
		return false, false
	}
	home, err := statedir.Resolve("", func(string) string { return "" })
	return false, err == nil && filepath.Clean(dir.Root) == home.Root
}

// runItYourself is the way to a daemon that no service runs.
const runItYourself = "in another terminal, with the same environment: herdsman daemon run"

// hintOlderDaemon says what to do about a daemon that does not take a call. Its age is the
// likely cause and not a proven one.
func hintOlderDaemon(err error) error {
	failure, ok := errors.AsType[*rpc.Error](err)
	if !ok || failure.Code != rpc.Unimplemented {
		return err
	}
	restart := "restart it with herdsman daemon restart, or with herdsman daemon install when its service is of an older herdsman"
	if ownRun, _ := daemonPlace(); ownRun {
		restart = "stop it where it runs, and start it again " + runItYourself
	}
	return errors.New("the daemon does not support this request. It may be older than this command. It was left alone, because it can have work under way. If it is older, " + restart)
}

// hintDaemon is for a command that starts no daemon. It cannot tell a stopped one from one
// that is not installed, so it names the way out of both. With signIn it also names the
// sign-in, for somebody who wants one.
func hintDaemon(err error, signIn bool) error {
	down, missing := errors.AsType[*rpc.NotRunningError](err)
	if !missing {
		return hintOlderDaemon(err)
	}
	ownRun, usual := daemonPlace()
	text := down.Error() + ". If it is not installed: herdsman daemon install"
	if ownRun {
		text = "the daemon is not running (socket " + down.Socket + "). Start it " + runItYourself
	}
	switch {
	case !signIn:
	case usual:
		text += ". If you want to sign in: herdsman cloud login --url <url>, which starts it, or installs it first"
	default:
		text += ". If you want to sign in, do that first, and then: herdsman cloud login --url <url>"
	}
	return errors.New(text)
}

func (c cloudLinkCLI) login(ctx context.Context, service daemonv1beta1.CloudLinkService, begin *daemonv1beta1.BeginLoginRequest, stdout io.Writer) (link *daemonv1beta1.CloudLink, err error) {
	began, err := service.BeginLogin(ctx, begin)
	if err != nil {
		return nil, hintOlderDaemon(err)
	}
	defer func() {
		if err != nil { // Nobody finishes it any more, so its port closes now.
			ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			_, _ = service.CancelLogin(ctx, &daemonv1beta1.CancelLoginRequest{Attempt: began.GetAttempt()})
		}
	}()
	fmt.Fprintf(stdout, "Sign in to %s in your browser. If none opens, go to:\n  %s\n", printable(began.GetAddress()), began.GetSignInAddress())
	c.browse(began.GetSignInAddress())
	req := &daemonv1beta1.FinishLoginRequest{Attempt: began.GetAttempt()}
	for {
		got, err := service.FinishLogin(ctx, req)
		switch {
		case err != nil:
			return nil, err
		case got.GetNeedsClientSecret() && req.ClientSecret == "":
			if req.ClientSecret, err = c.secret(ctx); err != nil {
				return nil, err
			}
			if req.ClientSecret == "" {
				return nil, errors.New("the provider demands the client's secret, and there was none")
			}
		case got.GetLink() != nil:
			return got.GetLink(), nil
		default:
			return nil, errors.New("the daemon gave an answer that this command does not know")
		}
	}
}

var cloudLinkStates = map[daemonv1beta1.CloudLinkState]string{
	daemonv1beta1.CloudLinkState_CLOUD_LINK_STATE_SIGNED_OUT: "signed_out",
	daemonv1beta1.CloudLinkState_CLOUD_LINK_STATE_SIGNED_IN:  "signed_in",
	daemonv1beta1.CloudLinkState_CLOUD_LINK_STATE_ENDED:      "ended",
}

func cloudLinkCode(link *daemonv1beta1.CloudLink) int {
	if link.GetState() == daemonv1beta1.CloudLinkState_CLOUD_LINK_STATE_SIGNED_IN {
		return 0
	}
	return 1
}

func encodeCloudLink(link *daemonv1beta1.CloudLink, stdout io.Writer) int {
	out := map[string]any{"experimental": "cloud-link/0.1.0", "state": cloudLinkStates[link.GetState()], "address": link.GetAddress(), "email": link.GetEmail()}
	if link.GetSessionEndsAtMs() != 0 {
		out["session_ends_at"] = time.UnixMilli(link.GetSessionEndsAtMs()).UTC().Format(time.RFC3339)
	}
	if link.GetUnconfirmed() != "" {
		out["unconfirmed"] = link.GetUnconfirmed()
	}
	_ = json.NewEncoder(stdout).Encode(out)
	return cloudLinkCode(link)
}

func showCloudLink(link *daemonv1beta1.CloudLink, stdout io.Writer) int {
	address, email := printable(link.GetAddress()), printable(link.GetEmail())
	switch link.GetState() {
	case daemonv1beta1.CloudLinkState_CLOUD_LINK_STATE_SIGNED_IN:
		fmt.Fprintf(stdout, "Signed in to %s as %s until %s.\n", address, email, time.UnixMilli(link.GetSessionEndsAtMs()).Local().Format("Mon 2 Jan 2006 15:04 MST"))
	case daemonv1beta1.CloudLinkState_CLOUD_LINK_STATE_ENDED:
		fmt.Fprintf(stdout, "The sign-in at %s has ended. Sign in again with: herdsman cloud login --url %s\n", address, address)
	default:
		fmt.Fprintln(stdout, "Nobody is signed in to a Cloud. Sign in with: herdsman cloud login --url <url>")
	}
	switch {
	case link.GetUnconfirmed() == "":
	case link.GetState() == daemonv1beta1.CloudLinkState_CLOUD_LINK_STATE_SIGNED_OUT:
		fmt.Fprintf(stdout, "At %s: %s\n", address, printable(link.GetUnconfirmed()))
	default:
		fmt.Fprintf(stdout, "That is what this computer knows, because %s.\n", printable(link.GetUnconfirmed()))
	}
	return cloudLinkCode(link)
}
