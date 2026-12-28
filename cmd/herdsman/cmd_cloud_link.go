package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"os/signal"
	"strings"
	"time"

	"github.com/arafathusayn/herdsman/sdk/client"
	daemonv1beta1 "github.com/arafathusayn/herdsman/sdk/daemon/v1beta1"
)

// cloudLinkBeta goes to stderr with every run.
const cloudLinkBeta = "herdsman: the sign-in at a Herdsman Cloud is a beta (cloud-link/0.1.0) and can change between minor releases\n"

const cloudLinkHelp = `usage: herdsman cloud login --address <url> [--client-file <path>]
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

const cloudLoginHelp = `usage: herdsman cloud login --address <url> [--client-file <path>]

Signs you in to a Herdsman Cloud (beta). Your browser opens at Google, and the
command waits until you have signed in, for five minutes at most. If somebody
else is signed in on this computer, it asks you at the terminal first.

The sign-in ends 24 hours after Google last vouched for you. While this computer
is awake, the daemon asks Google again before that. Otherwise you sign in again.
A computer is signed in to one Cloud at a time.

  --address <url>
      the Cloud's address, like https://cloud.example.com
  --client-file <path>
      the client's file from Google's console, when Google demands the client's
      secret. Without it you are asked for the secret, and only then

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
If the Cloud cannot be reached, the daemon tries that again. The sign-in for
usage reports is another one and stays; see herdsman auth.

exit codes:
  0  signed out here, or nobody was signed in
  1  it did not work; the message says why
  2  bad usage
`

// Each command ends by itself. A person has five minutes at Google.
const (
	cloudLoginLimit = 7 * time.Minute
	cloudCallLimit  = 90 * time.Second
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

// cloudLinkCLI is what the commands need from the machine.
type cloudLinkCLI struct {
	dial   func() (daemonv1beta1.CloudLinkService, func(), error)
	tty    func() (io.ReadWriteCloser, error)
	browse func(address string)
	secret func(ctx context.Context) (string, error)
}

func systemCloudLink() cloudLinkCLI {
	return cloudLinkCLI{dial: dialCloudLink, tty: openTTY, browse: openBrowser, secret: askHidden}
}

func (c cloudLinkCLI) run(ctx context.Context, verb string, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("cloud "+verb, flag.ContinueOnError)
	fs.SetOutput(io.Discard) // Its messages repeat what was given, which could be a secret.
	var address, file string
	asJSON, limit := false, cloudCallLimit
	switch verb {
	case "login":
		fs.StringVar(&address, "address", "", "")
		fs.StringVar(&file, "client-file", "", "")
		limit = cloudLoginLimit
	case "whoami":
		fs.BoolVar(&asJSON, "json", false, "")
	}
	if fs.Parse(args) != nil || fs.NArg() > 0 || verb == "login" && address == "" {
		fmt.Fprintf(stderr, "herdsman cloud %s: unknown or missing options; see herdsman cloud %s --help\n", verb, verb)
		return 2
	}
	fmt.Fprint(stderr, cloudLinkBeta)
	fail := func(err error) int {
		if errors.Is(err, context.DeadlineExceeded) {
			err = errors.New("it took too long, so it was stopped")
		}
		// A Cloud or a proxy can have written a part of the text.
		fmt.Fprintf(stderr, "herdsman cloud %s: %s\n", verb, printable(err.Error()))
		return 1
	}
	begin := &daemonv1beta1.BeginLoginRequest{Address: address}
	if file != "" {
		id, secret, err := readClientFile(file)
		if err != nil {
			return fail(err)
		}
		begin.ClientId = id // The secret goes to no other client.
		c.secret = func(context.Context) (string, error) { return secret, nil }
	}
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt)
	defer stop()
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
			return fail(err)
		}
		if asJSON {
			return encodeCloudLink(got.GetLink(), stdout)
		}
		return showCloudLink(got.GetLink(), stdout)
	}
	got, err := service.Logout(ctx, &daemonv1beta1.LogoutRequest{})
	switch {
	case err != nil:
		return fail(err)
	case got.GetStillKept():
		return fail(fmt.Errorf("the sign-in at %s is not used any more, but it is not deleted yet; the daemon tries again: %s", got.GetAddress(), got.GetUnfinished()))
	case got.GetAddress() == "":
		fmt.Fprintln(stdout, "Nobody was signed in to a Cloud.")
		return 0
	}
	fmt.Fprintf(stdout, "Signed out of %s.\n", printable(got.GetAddress()))
	if got.GetUnfinished() != "" {
		fmt.Fprintf(stderr, "herdsman cloud logout: the Cloud was not told yet, and the daemon tries again: %s\n", printable(got.GetUnfinished()))
	}
	return 0
}

func (c cloudLinkCLI) login(ctx context.Context, service daemonv1beta1.CloudLinkService, begin *daemonv1beta1.BeginLoginRequest, stdout io.Writer) (link *daemonv1beta1.CloudLink, err error) {
	began, err := service.BeginLogin(ctx, begin)
	if err != nil {
		return nil, err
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
		case got.GetReplaces() != "" && !req.Replace:
			if err := c.confirmReplace(ctx, got.GetReplaces()); err != nil {
				return nil, err
			}
			req.ClientSecret, req.Replace = "", true
		case got.GetLink() != nil:
			return got.GetLink(), nil
		default:
			return nil, errors.New("the daemon gave an answer that this command does not know")
		}
	}
}

// confirmReplace asks before somebody else is signed out. Without a terminal nobody can
// say yes.
func (c cloudLinkCLI) confirmReplace(ctx context.Context, who string) error {
	who = printable(who)
	tty, err := c.tty()
	if err != nil {
		return fmt.Errorf("%s is signed in on this computer, and there is no terminal to ask at; sign them out first with: herdsman cloud logout", who)
	}
	defer tty.Close()
	fmt.Fprintf(tty, "%s is signed in on this computer. Take their place? [y/N] ", who)
	// A read of a terminal cannot be stopped, so it is left behind until the command ends.
	line := make(chan string, 1)
	go func() {
		text, _ := bufio.NewReader(tty).ReadString('\n')
		line <- strings.TrimSpace(text)
	}()
	select {
	case text := <-line:
		if strings.EqualFold(text, "y") || strings.EqualFold(text, "yes") {
			return nil
		}
		return fmt.Errorf("nothing has changed: %s is still signed in", who)
	case <-ctx.Done():
		return ctx.Err()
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
		fmt.Fprintf(stdout, "The sign-in at %s has ended. Sign in again with: herdsman cloud login --address %s\n", address, address)
	default:
		fmt.Fprintln(stdout, "Nobody is signed in to a Cloud. Sign in with: herdsman cloud login --address <url>")
	}
	if link.GetUnconfirmed() != "" {
		fmt.Fprintf(stdout, "The Cloud could not be asked: %s\n", printable(link.GetUnconfirmed()))
	}
	return cloudLinkCode(link)
}
