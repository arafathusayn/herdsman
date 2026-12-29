package main

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"strings"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/adapter/systemclock"
	"github.com/arafathusayn/herdsman/internal/cloud/graph"
	"github.com/arafathusayn/herdsman/internal/cloud/guard"
	"github.com/arafathusayn/herdsman/internal/cloud/installation"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
	"github.com/arafathusayn/herdsman/internal/cloud/server"
	"github.com/arafathusayn/herdsman/internal/cloud/sqlite"
	"github.com/arafathusayn/herdsman/internal/sys"
)

// cloudBeta goes to stderr with every run.
const cloudBeta = "herdsman: Herdsman Cloud is a beta (cloud/0.1.0) and can change between minor releases\n"

const cloudHelp = `usage: herdsman cloud init --folder <folder> [options]
       herdsman cloud serve --folder <folder> [options]

Sets up and runs a server of Herdsman Cloud for one organisation. This is a
beta: it can change between minor releases, and it has no sign-in, pages or
other uses yet. Nothing else in herdsman starts it or needs it.

  init   makes an installation in an empty folder
  serve  runs the server until it is stopped

exit codes:
  0  done, or stopped
  1  it did not work; the message says why
  2  bad usage
`

const cloudKeyHelp = `  --receipt-key-file <path>
      private file (chmod 600) with the receipt key. It has to lie outside the
      folder of the installation. openssl rand -base64 32 makes a key
  --receipt-key-fd <number>
      an open descriptor, from 3 on, that the receipt key is read from to its
      end, instead of a file
`

const cloudInitHelp = `usage: herdsman cloud init --folder <folder> --receipt-key-file <path> [options]

Makes an installation of Herdsman Cloud (beta) in a folder that is empty or not
there yet. At a terminal it asks for what is missing. If it was stopped, run it
again. It starts nothing and installs no service.

  --folder <folder>
      folder of the installation. One that is there already has to belong to
      you and be closed to everybody else. If others use it, and on a volume,
      name a new folder in it. Only people you trust may be able to replace a
      folder above it, or what a link in its path points to
` + cloudKeyHelp + `  --address <url>
      public address of the Cloud, like https://cloud.example.com
  --client-id <id>
      your own OAuth client at Google, of the type for desktop apps. Do not give
      its secret: it is not needed here
  --domain <domain>
      primary domain of your Google Workspace. Only its accounts can sign in
  --first-admin <email>
      who becomes an admin at their first sign-in

There is no backup yet. When the disk with the folder is lost, everything on it
is lost. Keep the receipt key: without it the installation cannot be opened.

exit codes:
  0  the installation is made
  1  it did not work; the message says why
  2  bad usage
`

const cloudServeHelp = `usage: herdsman cloud serve --folder <folder> --receipt-key-file <path> [options]

Runs the server of an installation (beta) until it gets SIGTERM or an
interrupt. It checks the installation before it listens. /healthz says whether
the process answers, and /readyz whether it can work. The log goes to stderr
and holds no tokens, emails or addresses of people.

  --folder <folder>
      folder of the installation
` + cloudKeyHelp + `  --listen <ip:port>
      where to listen (default 127.0.0.1:7881)
  --behind-proxy
      allow an address that is not a loopback one. The server speaks plain
      HTTP, so use this only when a proxy with HTTPS is in front of it and
      nothing else can reach it

exit codes:
  0  stopped
  1  it did not work or it ended by itself; the message says why
  2  bad usage
`

func init() {
	register(withCloudThings(withCloudLink(command{name: "cloud", summary: "Sign in to a Herdsman Cloud, or run one (beta).", help: cloudHelp,
		subHelp: map[string]string{"init": cloudInitHelp, "serve": cloudServeHelp}, run: runCloud})))
}

func runCloud(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	verbs := map[string]func([]string, io.Reader, io.Writer, io.Writer) error{"init": cloudInit, "serve": cloudServe}
	if len(args) == 0 || verbs[args[0]] == nil {
		fmt.Fprint(stderr, cloudHelp)
		return 2
	}
	fmt.Fprint(stderr, cloudBeta)
	err := verbs[args[0]](args[1:], stdin, stdout, stderr)
	if err == nil {
		return 0
	}
	fmt.Fprintf(stderr, "herdsman cloud %s: %v\n", args[0], err)
	if bad, ok := errors.AsType[*exitError](err); ok {
		return bad.code
	}
	return 1
}

// cloudFlags are those that both verbs have.
func cloudFlags(verb string) (fs *flag.FlagSet, folder *string, key *installation.Key) {
	fs, key = flag.NewFlagSet("cloud "+verb, flag.ContinueOnError), &installation.Key{}
	// Its own messages repeat what was given, which could be a secret in the wrong place.
	fs.SetOutput(io.Discard)
	fs.StringVar(&key.File, "receipt-key-file", "", "")
	fs.IntVar(&key.Descriptor, "receipt-key-fd", 0, "")
	return fs, fs.String("folder", "", ""), key
}

func parseCloud(fs *flag.FlagSet, args []string, folder *string, key *installation.Key) error {
	if err := fs.Parse(args); err != nil || fs.NArg() > 0 {
		return badArgument("unknown or incomplete options; see herdsman %s --help", fs.Name())
	}
	if *folder == "" {
		return badArgument("--folder is needed")
	}
	given := false
	fs.Visit(func(f *flag.Flag) { given = given || f.Name == "receipt-key-fd" })
	if given && key.Descriptor < installation.FirstDescriptor {
		return badArgument("--receipt-key-fd is a number from %d on", installation.FirstDescriptor)
	}
	if (key.File == "") == (key.Descriptor == 0) {
		return badArgument("one of --receipt-key-file and --receipt-key-fd is needed")
	}
	return nil
}

func cloudInit(args []string, stdin io.Reader, stdout, _ io.Writer) error {
	fs, folder, key := cloudFlags("init")
	var s installation.Settings
	fs.StringVar(&s.Address, "address", "", "")
	fs.StringVar(&s.ClientID, "client-id", "", "")
	fs.StringVar(&s.Domain, "domain", "", "")
	fs.StringVar(&s.FirstAdmin, "first-admin", "", "")
	if err := parseCloud(fs, args, folder, key); err != nil {
		return err
	}
	if err := completeCloud(&s, stdin, stdout, isPersonAt(stdin)); err != nil {
		return err
	}
	if _, err := s.Checked(); err != nil {
		return badArgument("%v", err)
	}
	options, _, err := cloudStore()
	if err != nil {
		return err
	}
	ctx, stop := signalContext()
	defer stop()
	st, err := installation.Folder(*folder).Make(ctx, s, *key, options)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "The installation is made in %s.\n%s\nKeep the receipt key: without it the installation cannot be opened.\nNothing runs yet. Start the server with herdsman cloud serve.\n", *folder, st.Recovery)
	return err
}

func isPersonAt(stdin io.Reader) bool {
	file, ok := stdin.(*os.File)
	return ok && sys.IsTerminal(int(file.Fd()))
}

// completeCloud asks a person for what is missing.
func completeCloud(s *installation.Settings, stdin io.Reader, stdout io.Writer, person bool) error {
	var missing []string
	lines := bufio.NewScanner(stdin)
	for _, q := range []struct {
		name, question string
		value          *string
	}{
		{"--address", "Public address of the Cloud (https://...)", &s.Address},
		{"--client-id", "Client id at Google, not its secret", &s.ClientID},
		{"--domain", "Domain of your Google Workspace", &s.Domain},
		{"--first-admin", "Email of the first admin", &s.FirstAdmin},
	} {
		if *q.value == "" && person {
			fmt.Fprint(stdout, q.question+": ")
			if lines.Scan() {
				*q.value = strings.TrimSpace(lines.Text())
			}
		}
		if *q.value == "" {
			missing = append(missing, q.name)
		}
	}
	if len(missing) > 0 {
		return badArgument("missing: %s", strings.Join(missing, ", "))
	}
	return nil
}

// noKinds is for a store whose links nothing uses yet.
type noKinds struct{}

func (noKinds) Node(string) bool               { return false }
func (noKinds) Link(string) (graph.Ends, bool) { return graph.Ends{}, false }

func cloudStore() (sqlite.Options, people.Clock, error) {
	clock, err := systemclock.New()
	return sqlite.Options{Kinds: noKinds{}, Clock: clock, Program: cmp.Or(version, "dev"), Wait: 30 * time.Second}, clock, err
}

func cloudServe(args []string, _ io.Reader, stdout, stderr io.Writer) error {
	fs, folder, key := cloudFlags("serve")
	listen := fs.String("listen", "127.0.0.1:7881", "")
	proxy := fs.Bool("behind-proxy", false, "")
	if err := parseCloud(fs, args, folder, key); err != nil {
		return err
	}
	ctx, stop := signalContext()
	defer stop()
	return serveCloud(ctx, installation.Folder(*folder), *key, slog.New(slog.NewJSONHandler(stderr, nil)), func() (net.Listener, error) {
		ln, err := server.Listen(*listen, *proxy)
		if errors.Is(err, server.ErrListen) || errors.Is(err, server.ErrPlain) {
			return nil, badArgument("%v", err)
		}
		if err == nil {
			fmt.Fprintf(stdout, "Herdsman Cloud (beta) listens on http://%s\n", ln.Addr())
		}
		return ln, err
	})
}

// serveCloud joins the parts of the Cloud. It listens last, when everything is checked.
func serveCloud(ctx context.Context, folder installation.Folder, key installation.Key, log *slog.Logger, listen func() (net.Listener, error)) (err error) {
	options, clock, err := cloudStore()
	if err != nil {
		return err
	}
	rightTime := people.WatchClock(clock)
	_, store, err := folder.Open(ctx, key, options)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, store.Close()) }()
	health := server.NewHealth(func(ctx context.Context) error {
		_, err := store.Status(ctx)
		return errors.Join(rightTime(), err)
	}, log)
	if err := health.Check(ctx); err != nil {
		return err
	}
	g, err := cloudGuard(health, log)
	if err != nil {
		return err
	}
	ln, err := listen()
	if err != nil {
		return err
	}
	return server.Run(ctx, ln, g, health, log)
}

// cloudGuard has every route of the Cloud. The sign-ins and the rights are not joined yet,
// so the guard refuses any route that is not open.
func cloudGuard(health *server.Health, log *slog.Logger) (*guard.Guard, error) {
	return guard.New(guard.Options{Log: log}, health.Routes()...)
}
