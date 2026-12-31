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
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/access"
	"github.com/arafathusayn/herdsman/internal/cloud/adapter/googleid"
	"github.com/arafathusayn/herdsman/internal/cloud/adapter/kinds"
	"github.com/arafathusayn/herdsman/internal/cloud/adapter/peoplechange"
	"github.com/arafathusayn/herdsman/internal/cloud/clients"
	"github.com/arafathusayn/herdsman/internal/cloud/directory"
	"github.com/arafathusayn/herdsman/internal/cloud/figures"
	"github.com/arafathusayn/herdsman/internal/cloud/grants"
	"github.com/arafathusayn/herdsman/internal/cloud/guard"
	"github.com/arafathusayn/herdsman/internal/cloud/installation"
	"github.com/arafathusayn/herdsman/internal/cloud/intake"
	"github.com/arafathusayn/herdsman/internal/cloud/limit"
	"github.com/arafathusayn/herdsman/internal/cloud/ontology"
	"github.com/arafathusayn/herdsman/internal/cloud/origin"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
	"github.com/arafathusayn/herdsman/internal/cloud/projects"
	"github.com/arafathusayn/herdsman/internal/cloud/server"
	"github.com/arafathusayn/herdsman/internal/cloud/sqlite"
	"github.com/arafathusayn/herdsman/internal/cloud/surface/mcp"
	"github.com/arafathusayn/herdsman/internal/cloud/surface/oauth"
	"github.com/arafathusayn/herdsman/internal/cloud/surface/rpc"
	"github.com/arafathusayn/herdsman/internal/cloud/surface/web"
	cloudusage "github.com/arafathusayn/herdsman/internal/cloud/usage"
	"github.com/arafathusayn/herdsman/internal/sys"
)

// cloudBeta goes to stderr with every run.
const cloudBeta = "herdsman: Herdsman Cloud is a beta (cloud/0.1.0) and can change between minor releases\n"

const cloudHelp = `usage: herdsman cloud init --folder <folder> [options]
       herdsman cloud serve --folder <folder> [options]
       herdsman cloud backup --folder <folder> --out <new file> [options]
       herdsman cloud restore --from <file> --folder <new folder> --admin <email> [options]
       herdsman cloud open --folder <folder> [options]
       herdsman cloud export --folder <folder> --out <new file> [options]

Sets up and runs a server of Herdsman Cloud for one organisation. This is a
beta: it can change between minor releases. People can sign in with Google, and
an admin can look after them with herdsman cloud people. It has projects, with
their people and repositories, and takes usage reports. To see usage there is no
command so far, only the Go SDK. Nothing else in herdsman starts it or needs it.

  init     makes an installation in an empty folder
  serve    runs the server until it is stopped
  backup   writes an encrypted copy of an installation into a new file
  restore  makes an installation from such a copy, in a new folder
  export   writes the definitions of an installation into a new file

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
` + cloudKeyHelp + `  --url <url>
      public address of the Cloud, like https://cloud.example.com
  --client-id <id>
      your own OAuth client at Google, of the type Desktop app. Do not give its
      secret: it is not needed here
  --domain <domain>
      primary domain of your Google Workspace. Only its accounts can sign in
  --first-admin <email>
      who becomes an admin at their first sign-in

Nothing makes a backup by itself. When the disk with the folder is lost, only a
file of herdsman cloud backup that lies elsewhere brings the installation back.
Keep the receipt key: without it neither the installation nor a backup of it can
be opened.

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

A usage report can get a 401 in the first minute after herdsman cloud init,
after a restore or after an end of access: the token of the computer has to be
surely newer than that. Herdsman keeps the report and sends it again with a
newer token, at the latest after about an hour.

After herdsman cloud restore the installation is closed. The server says so when
it starts. Only the admin that was named there can sign in then, and usage
reports get a 503, so that the computers keep them. herdsman cloud open ends it.

  --folder <folder>
      folder of the installation
` + cloudKeyHelp + `  --listen <ip:port>
      where to listen (default 127.0.0.1:7881)
  --terminal-client-file <path>
      lets people sign in with herdsman cloud login --url <url> alone. Google
      wants a secret also from a program on a computer, and with this option the
      Cloud gives it to them. EVERYBODY WHO CAN REACH THIS CLOUD CAN THEN READ
      THAT SECRET, without a sign-in, and with it a fake program can show people
      your organisation's real Google page and get in as whoever signs in there.
      Tell them to sign in at Google only when they started it themselves.
      The path is that of a private file (chmod 600) outside the folder of the
      installation: the JSON file that Google's console gives for the client of
      the type Desktop app whose id the settings have. Use that client for this
      Cloud alone, with the audience Internal. A file of a web client is refused.
      Without the option each person needs the file, or types the secret
  --web-client-file <path>
      lets people sign in with a browser too, at /sign-in. Without it the server
      has no page. The path is that of a private file (chmod 600) outside the
      folder of the installation: the JSON file that Google's console gives for
      a second OAuth client of yours, of the type Web application. Its
      authorised redirect URI is the public address with /sign-in/callback
      behind it. The address has to be an https:// one, or http://127.0.0.1 for
      a try on one computer. Some browsers, such as Safari, keep no cookie for
      that and cannot sign in there
  --mcp
      lets AI tools read for a person, at /mcp, after the person said yes in a
      browser. They see the people and projects that the person may see, and
      change nothing. An admin registers each tool first, with herdsman cloud
      ai-tools add. It needs --web-client-file
  --behind-proxy
      allow an address that is not a loopback one. The server speaks plain
      HTTP, so use this only when a proxy with HTTPS is in front of it and
      nothing else can reach it. With --mcp the proxy has to add the address of
      the caller to X-Forwarded-For, for the limits of calls. The last address
      there counts
  --caller-header <name>
      takes the address of the caller from this header instead, like X-Real-IP.
      It is for a proxy that puts another address behind the one of the caller.
      It matters only with --mcp, and needs --behind-proxy. The proxy has to set
      the header itself, to one address, and throw away what a caller sends in
      it. Otherwise each caller chooses who they are. Requests without one
      address in it share one limit, and the log says so

exit codes:
  0  stopped
  1  it did not work or it ended by itself; the message says why
  2  bad usage
`

const cloudExportHelp = `usage: herdsman cloud export --folder <folder> --receipt-key-file <path> --out <new file>

Writes the definitions of an installation (beta) as JSON: its projects, its
repositories and the links between them. They name no people and hold no
secrets. They are for a person who has to set up a new installation by hand:
no command reads them, so this is not a backup. For that there is
herdsman cloud backup.

It cannot run beside a server, because one process at a time can use an
installation. Stop herdsman cloud serve first, and start it again afterwards.

  --folder <folder>
      folder of the installation
` + cloudKeyHelp + `  --out <new file>
      where to write. It has to lie outside the folder of the installation, and
      nothing with this name may be there. Only you can read the new file

exit codes:
  0  the file is written
  1  it did not work; the message says why
  2  bad usage
`

const cloudBackupHelp = `usage: herdsman cloud backup --folder <folder> --backup-key-file <path> --out <new file>

Writes a copy of an installation (beta) into one new file, encrypted. It has the
people, their roles, the projects, the usage and the settings. No sign-in and no
other secret is in it. The server can run meanwhile: the copy has the state of
one moment. Run it on the computer of the server, as the same user.

While it works, the copy lies without encryption in a private folder for
temporary files (TMPDIR). It is removed at the end, also after an error. If the
program was killed, the next backup removes it. The disk of that folder needs
room for twice the data and 128 MiB more, and the disk of the new file for the
data and 128 MiB more. When it is one disk, the first amount is enough.

Each backup looks for room only for itself. So a second one of the same
installation is refused while one works. On disks that they share, do not run
the backups of two installations, or a backup and a restore, at the same time.

There has to be an admin of the whole Cloud, or nobody could put the backup
back. So the first admin has to sign in once before the first backup.

When the backup has a date that has not come yet, the command warns and says
what a restore will need. The clock of the server was ahead then, or is wrong.

A backup is tried only by a restore. Keep the last good one until
herdsman cloud restore has worked with the new one.

A backup keeps what it has: whoever is purged later is still in it. Delete old
backups, for example after 30 days. herdsman does not do that.

  --folder <folder>
      folder of the installation
  --backup-key-file <path>
      private file (chmod 600) with the key for backups. It has to lie outside
      the folder of the installation. openssl rand -base64 32 makes a key. Do
      not use the receipt key. Without this key nobody can read the backup
  --out <new file>
      where to write. It has to lie outside the folder of the installation, and
      nothing with this name may be there. Only you can read the new file

exit codes:
  0  the backup is written
  1  it did not work; the message says why
  2  bad usage
`

const cloudRestoreHelp = `usage: herdsman cloud restore --from <file> --folder <new folder> --admin <email> --backup-key-file <path> --receipt-key-file <path>

Makes an installation (beta) from a file of herdsman cloud backup, in a folder
that is not there yet. It starts nothing.

Everybody has to sign in again: nothing that was given to people before counts
any more. The installation is as it was when the backup was made. Whoever was
removed or purged later IS BACK, and roles are as they were. herdsman cannot
tell whether there was such a change, so you have to know, and repeat it. The
command prints from when on. If the clock of the server was wrong when the
backup was made, this date is wrong too, and so it is with --time: see there.

So the new installation is CLOSED: only the admin that you name can sign in.
They repeat what is missing, and then herdsman cloud open lets everybody in.
A backup of a closed installation has a new date and still misses the same.

The service and the job that makes backups have to name the new folder. A job
with the old one goes on without an error, and saves nothing that is new.

Stop the old server first, for good. Two servers of one installation would each
take reports and orders, and nothing joins them again.

  --from <file>
      the backup
  --folder <new folder>
      where to make the installation. The folder above it has to be there. Its
      disk needs room for twice the backup and 128 MiB more. If the program is
      killed, a folder .herdsman-cloud-restore-* stays beside it, with the data
      without encryption. The next restore there names such a folder and
      removes nothing. Delete it only when it is from your own restore, and
      no restore uses it any more
  --admin <email>
      who can sign in while it is closed. It has to be somebody who was an
      admin of the whole Cloud when the backup was made, and still may be one
  --backup-key-file <path>
      private file (chmod 600) with the key that the backup was made with
  --time <time>
      only when the restore asks for it: the time now, with its zone, such as
      2026-12-31T10:05:00Z. A restore asks when the clock of the Cloud was once
      ahead, so that the backup has a date that has not come yet. Read the time
      from another clock, and do not let this computer fill it in: it is there
      to notice a wrong clock here. It may be 5 minutes behind the clock of this
      computer, and 1 minute ahead of it. With --time, do not go by the
      dates that the restore prints. Use a record from another clock of
      when this backup job started, or an earlier time that you know, and repeat
      what was changed since then. The file may have arrived elsewhere later: if
      you know only that time, compare the lists with what you know
` + cloudKeyHelp + `
exit codes:
  0  the installation is there, and nothing runs yet
  1  it did not work; the message says why
  2  bad usage
`

const cloudOpenHelp = `usage: herdsman cloud open --folder <folder> --receipt-key-file <path>

Opens an installation (beta) that herdsman cloud restore has made, so that
everybody can sign in again. Do this when each removal, purge and change of a
role that came after the backup is repeated. Nothing can check that for you.

It cannot run beside a server. Stop herdsman cloud serve first, and start it
again afterwards. An installation that is open stays as it is.

  --folder <folder>
      folder of the installation
` + cloudKeyHelp + `
exit codes:
  0  the installation is open
  1  it did not work; the message says why
  2  bad usage
`

func init() {
	register(withCloudThings(withCloudLink(command{name: "cloud", summary: "Sign in to a Herdsman Cloud, or run one (beta).", help: cloudHelp,
		subHelp: map[string]string{"init": cloudInitHelp, "serve": cloudServeHelp, "export": cloudExportHelp, "backup": cloudBackupHelp, "restore": cloudRestoreHelp, "open": cloudOpenHelp}, run: runCloud})))
}

func runCloud(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	verbs := map[string]func([]string, io.Reader, io.Writer, io.Writer) error{"init": cloudInit, "serve": cloudServe, "export": cloudExport, "backup": cloudBackup, "restore": cloudRestore, "open": cloudOpen}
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

// cloudFlags are those of the verbs that need the receipt key.
func cloudFlags(verb string) (fs *flag.FlagSet, folder *string, key *installation.Key) {
	fs, key = cloudFlagSet(verb), &installation.Key{}
	fs.StringVar(&key.File, "receipt-key-file", "", "")
	fs.IntVar(&key.Descriptor, "receipt-key-fd", 0, "")
	return fs, fs.String("folder", "", ""), key
}

// cloudFlagSet refuses in its own words: those of flag repeat what was given, which could be
// a secret in the wrong place.
func cloudFlagSet(verb string) *flag.FlagSet {
	fs := flag.NewFlagSet("cloud "+verb, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	return fs
}

func parseCloudFolder(fs *flag.FlagSet, args []string, folder *string) error {
	if err := fs.Parse(args); err != nil || fs.NArg() > 0 {
		return badArgument("unknown or incomplete options; see herdsman %s --help", fs.Name())
	}
	if *folder == "" {
		return badArgument("--folder is needed")
	}
	return nil
}

func parseCloud(fs *flag.FlagSet, args []string, folder *string, key *installation.Key) error {
	if err := parseCloudFolder(fs, args, folder); err != nil {
		return err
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
	fs.StringVar(&s.Address, "url", "", "")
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
	clock, _, err := cloudOutside()
	if err != nil {
		return err
	}
	ctx, stop := signalContext()
	defer stop()
	st, err := installation.Folder(*folder).Make(ctx, s, *key, cloudStore(clock))
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, `The installation is made in %s.
%s
Make a backup often, also while the server runs, and take it to another disk or computer:
  herdsman cloud backup --folder <folder> --backup-key-file <path> --out <new file>
Keep the receipt key: without it neither the installation nor a backup of it can be opened.
Nothing runs yet. Start the server with herdsman cloud serve.
`, *folder, st.Recovery)
	return err
}

func cloudExport(args []string, _ io.Reader, stdout, _ io.Writer) error {
	fs, folder, key := cloudFlags("export")
	out := fs.String("out", "", "")
	if err := parseCloud(fs, args, folder, key); err != nil {
		return err
	}
	if *out == "" {
		return badArgument("--out is needed")
	}
	clock, _, err := cloudOutside()
	if err != nil {
		return err
	}
	ctx, stop := signalContext()
	defer stop()
	options := cloudStore(clock)
	options.Wait = 2 * time.Second // A server does not end by itself, and a short command does.
	if err := installation.Folder(*folder).Export(ctx, *key, options, *out); err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "The definitions are in %s. They are not a backup.\n", *out)
	return err
}

func cloudBackup(args []string, _ io.Reader, stdout, stderr io.Writer) error {
	fs := cloudFlagSet("backup")
	folder := fs.String("folder", "", "")
	var key installation.Key
	fs.StringVar(&key.File, "backup-key-file", "", "")
	out := fs.String("out", "", "")
	if err := parseCloudFolder(fs, args, folder); err != nil {
		return err
	}
	if key.File == "" {
		return badArgument("--backup-key-file is needed")
	}
	if *out == "" {
		return badArgument("--out is needed")
	}
	clock, _, err := cloudOutside()
	if err != nil {
		return err
	}
	ctx, stop := signalContext()
	defer stop()
	ahead, err := installation.Folder(*folder).Backup(ctx, key, cloudStore(clock), *out)
	if err != nil {
		return err
	}
	if !ahead.IsZero() {
		fmt.Fprintf(stderr, `WARNING: the last date in this backup is %[1]s, and the clock of this computer is behind it.
Look at another clock. If the clock of this computer is wrong now, set it right and start the server again.
If it is right, it was once ahead. The backup is good. While that date is more than a minute ahead, herdsman cloud restore needs --time with the time of another clock. Before that date, the Cloud takes no work in projects.
`, cloudDate(ahead))
	}
	_, err = fmt.Fprintf(stdout, `The backup is in %s, encrypted.
It is of use only with the backup key and the receipt key. Keep both elsewhere, and not beside the backup.
Take it to another disk or computer: here it is lost together with the installation.
`, *out)
	return err
}

func cloudRestore(args []string, _ io.Reader, stdout, stderr io.Writer) error {
	fs, folder, receipts := cloudFlags("restore")
	var key installation.Key
	fs.StringVar(&key.File, "backup-key-file", "", "")
	from, admin := fs.String("from", "", ""), fs.String("admin", "", "")
	now := fs.String("time", "", "")
	if err := parseCloud(fs, args, folder, receipts); err != nil {
		return err
	}
	given := false
	fs.Visit(func(f *flag.Flag) { given = given || f.Name == "time" })
	written, err := time.Parse(time.RFC3339, *now)
	if given && err != nil {
		return badArgument("--time has to look like 2026-12-31T10:05:00Z, or 2026-12-31T11:05:00+01:00")
	}
	if key.File == "" {
		return badArgument("--backup-key-file is needed")
	}
	if *from == "" {
		return badArgument("--from is needed")
	}
	if *admin == "" {
		return badArgument("--admin is needed: the email of the admin who repeats what the backup does not have")
	}
	clock, _, err := cloudOutside()
	if err != nil {
		return err
	}
	options := cloudStore(clock)
	if given {
		// First of all: what follows can take longer than such a time is good for.
		if options.Written, err = sqlite.CheckWritten(clock, written); err != nil {
			return err
		}
	}
	ctx, stop := signalContext()
	defer stop()
	nameRestores := cloudRestores(installation.Folder(*folder), stderr)
	nameRestores()
	r, err := installation.Folder(*folder).Restore(ctx, *receipts, key, options, *from, *admin)
	nameRestores() // Another one can have ended meanwhile.
	if err != nil {
		return err
	}
	is, missing := restoredText(r, given)
	_, err = fmt.Fprintf(stdout, `The installation is in %[1]s. Nothing runs yet.
%[2]s
IT IS CLOSED: only the admin that you named can sign in. Start it with herdsman cloud serve --folder %[1]s, which says that it is closed. If it does not, it runs on another folder.
GIVE THE NEW FOLDER TO THE JOB THAT MAKES BACKUPS TOO. With the old one it goes on without an error, and saves nothing that is new.

%[3]s
So this admin has to repeat what you know of:
  - WHOEVER WAS REMOVED LATER IS BACK, and can sign in as soon as it is open: herdsman cloud people remove
  - Whoever was purged later is back with their email and usage: remove them, then herdsman cloud people purge
  - Roles that were taken away later are there again: herdsman cloud people dismiss-admin, herdsman cloud members dismiss-admin, herdsman cloud members remove
  - Repositories that were taken out later are there again: herdsman cloud repositories remove
  - AI tools that were removed later are registered again: herdsman cloud ai-tools remove
Then stop the server, run herdsman cloud open, and start it again. Only then everybody else can sign in, and usage reports are taken.
Whatever was added later is lost, and so is the usage that only the old server had.
Everybody has to sign in again. Never start a server on the old folder again.
Then make a backup of the new folder and try it with herdsman cloud restore, before you delete an older one.
`, *folder, is, missing)
	return err
}

// restoredText says of when the restored state is, and how the admin finds what is missing in
// it. The dates come from the clock of the server. Whoever gives the time does not trust that
// clock, and repeating changes from a wrong date on would leave some out. That stays so when
// the last date has come meanwhile, so it does not depend on the pause.
func restoredText(r installation.Restored, timeGiven bool) (is, missing string) {
	made, last := cloudDate(r.Made), cloudDate(r.LastChange)
	is = fmt.Sprintf("It is as it was on %s, when the backup was made. The last change in it is from %s; its last receipt has the number %d.\n", made, last, r.LastReceipt)
	missing = fmt.Sprintf(`herdsman cannot tell what was changed after %s. Write this date down: a backup that you make while it is closed has a later one, and misses the same.
If the clock of the server was wrong when the backup was made, this date is wrong too. Then use a record from another clock of when this backup job started, or an earlier time that you know. The file may have arrived elsewhere later.`, made)
	if timeGiven {
		is = fmt.Sprintf("The clock of the server showed %s when the backup was made, and %s at the last change in it. BOTH DATES CAN BE WRONG. The last receipt has the number %d.\n", made, last, r.LastReceipt)
		missing = `herdsman cannot tell what was changed after the backup, and the dates above may not say when it was really made. Use a record from another clock of when this backup job started, or an earlier time that you know, and repeat what was changed since then. The name of the file and a log on the server can have the wrong time too.
The file may have arrived elsewhere later. If you know only when it arrived, or nothing, compare the people, the roles, the projects with their repositories and the AI tools with what you know, before you open the Cloud. A backup that you make while it is closed misses the same.`
	}
	if !r.PausedUntil.IsZero() {
		is += fmt.Sprintf(`
This Cloud has dates up to %s, because the clock of the server was once ahead:
  - Before that date it takes no work in projects, as on the old server. The computers keep it for a while, and not all of it will count.
  - While that date is more than a minute ahead, a backup of the new folder needs --time for a restore too.
  - Whoever was signed out everywhere while the clock was ahead cannot sign in. An admin removes them and takes them back. If it is the admin that you named, nobody can sign in while the Cloud is closed: make the restore again with another admin.
Sign-ins of everybody else and changes of rights work. No command repairs these dates.
`, cloudDate(r.PausedUntil))
	}
	return is, missing
}

func cloudDate(at time.Time) string { return at.UTC().Format(time.DateTime + " UTC") }

// cloudRestores gives a function that names what other restores have left beside the folder,
// each one once.
func cloudRestores(folder installation.Folder, stderr io.Writer) func() {
	named := map[string]bool{}
	return func() {
		for _, path := range folder.Restores() {
			if !named[path] {
				named[path] = true
				fmt.Fprintf(stderr, "%q may contain unencrypted Cloud data. Remove it only after confirming that it belongs to an abandoned restore and is no longer in use.\n", path)
			}
		}
	}
}

func cloudOpen(args []string, _ io.Reader, stdout, _ io.Writer) error {
	fs, folder, key := cloudFlags("open")
	if err := parseCloud(fs, args, folder, key); err != nil {
		return err
	}
	clock, _, err := cloudOutside()
	if err != nil {
		return err
	}
	ctx, stop := signalContext()
	defer stop()
	options := cloudStore(clock)
	options.Wait = 2 * time.Second // As for an export.
	closed, err := installation.Folder(*folder).LetIn(ctx, *key, options)
	if err != nil {
		return err
	}
	text := "The installation is open. Start the server with herdsman cloud serve, and everybody can sign in again.\n"
	if !closed {
		text = "The installation was open already. Nothing was changed.\n"
	}
	_, err = io.WriteString(stdout, text)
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
		{"--url", "Public address of the Cloud (https://...)", &s.Address},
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

func cloudStore(clock sqlite.Clock) sqlite.Options {
	return sqlite.Options{
		Kinds: kinds.Of(ontology.Builtin()), Actions: slices.Concat(peoplechange.Actions(), projects.Actions(), clients.Actions()), Clock: clock,
		Program: cloudVersion(), Wait: 30 * time.Second,
	}
}

func cloudVersion() string { return cmp.Or(version, "dev") }

func cloudServe(args []string, _ io.Reader, stdout, stderr io.Writer) error {
	fs, folder, key := cloudFlags("serve")
	listen := fs.String("listen", "127.0.0.1:7881", "")
	proxy := fs.Bool("behind-proxy", false, "")
	var files clientFiles
	fs.StringVar(&files.terminals, "terminal-client-file", "", "")
	fs.StringVar(&files.browsers, "web-client-file", "", "")
	mcp := fs.Bool("mcp", false, "")
	callerHeader := fs.String("caller-header", "", "")
	if err := parseCloud(fs, args, folder, key); err != nil {
		return err
	}
	if err := namedFiles(fs, "terminal-client-file", "web-client-file"); err != nil {
		return err
	}
	if *mcp && files.browsers == "" {
		return badArgument("--mcp needs --web-client-file, because a person lets an AI tool in with a browser")
	}
	if err := checkCallerHeader(fs, *callerHeader, *proxy); err != nil {
		return err
	}
	ctx, stop := signalContext()
	defer stop()
	return serveCloud(ctx, installation.Folder(*folder), *key, files, cloudTools{on: *mcp, behindProxy: *proxy, callerHeader: *callerHeader}, slog.New(slog.NewJSONHandler(stderr, nil)), func(closed bool) (net.Listener, error) {
		ln, err := server.Listen(*listen, *proxy)
		if errors.Is(err, server.ErrListen) || errors.Is(err, server.ErrPlain) {
			return nil, badArgument("%v", err)
		}
		if err == nil {
			fmt.Fprintf(stdout, "Herdsman Cloud (beta) listens on http://%s\n", ln.Addr())
		}
		if err == nil && closed {
			fmt.Fprint(stdout, cloudClosed)
		}
		return ln, err
	})
}

// clientFiles are the files of the installation's clients at Google. Each can be empty, and
// then the server does without what it is for.
type clientFiles struct{ terminals, browsers string }

// namedFiles refuses an option with an empty name. Somebody who gave one wanted what it is for,
// and should not get a server without it.
func namedFiles(fs *flag.FlagSet, options ...string) (err error) {
	fs.Visit(func(f *flag.Flag) {
		if slices.Contains(options, f.Name) && f.Value.String() == "" {
			err = badArgument("--%s needs a path", f.Name)
		}
	})
	return err
}

// checkCallerHeader refuses a header that would tell nobody apart. An empty name counts as
// given: it can come from a variable that is not set.
func checkCallerHeader(fs *flag.FlagSet, name string, behindProxy bool) error {
	given := false
	fs.Visit(func(f *flag.Flag) { given = given || f.Name == "caller-header" })
	if !given {
		return nil
	}
	if err := server.CheckCallerHeader(name); err != nil {
		return badArgument("--caller-header: %v", err)
	}
	if !behindProxy {
		return badArgument("--caller-header needs --behind-proxy, because without a proxy the callers write the header themselves")
	}
	return nil
}

const cloudClosed = `IT IS CLOSED after a restore: only the admin that was named there can sign in, and usage reports have to wait.
When everything that the backup does not have is repeated, stop the server and run herdsman cloud open.
`

// serveCloud joins the parts of the Cloud. It listens last: whatever has to be settled before
// the first call stands between the check of the health and the guard.
func serveCloud(ctx context.Context, folder installation.Folder, key installation.Key, files clientFiles, ai cloudTools, log *slog.Logger, listen func(closed bool) (net.Listener, error)) (err error) {
	clock, keys, err := cloudOutside()
	if err != nil {
		return err
	}
	now := people.StartTime(clock)
	settings, store, err := folder.Open(ctx, key, cloudStore(now))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, store.Close()) }()
	paused := pausedWork(log)
	health := server.NewHealth(func(ctx context.Context) error {
		st, err := store.Status(ctx)
		return paused(st.LastDate, now.Now(), errors.Join(now.Right(), err))
	}, log)
	if err := health.Check(ctx); err != nil {
		return err
	}
	verifiers := googleid.NewKeys(keys, now.Now)
	browsers, err := cloudBrowsers(folder, settings, files.browsers, verifiers, now)
	if err != nil {
		return err
	}
	var terminals installation.TerminalClient
	if files.terminals != "" {
		if terminals, err = folder.TerminalClient(files.terminals, settings); err != nil {
			return err
		}
	}
	work, err := startUsage(ctx, store, now, clock.Elapsed(), sys.BootName, log)
	if err != nil {
		return err
	}
	g, signIns, err := cloudGuard(ctx, settings, store, now, verifiers, terminals, browsers, ai, work, health, log)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, signIns.Close()) }()
	closed := settings.ClosedFor != ""
	ln, err := listen(closed)
	if err != nil {
		return err
	}
	if closed {
		log.Warn("the installation is closed after a restore: one admin can sign in, and usage reports have to wait, until herdsman cloud open")
	}
	return server.Run(ctx, ln, g, health, log)
}

// pausedWork gives a function for each check of the server, which gives back the error of that
// check. It logs once when a date that has not come yet begins to keep the Cloud from taking
// work in projects, and once when the clock has caught up. After an error it says nothing: the
// clock can be wrong. Something else can still keep the Cloud from such work.
func pausedWork(log *slog.Logger) func(last, now time.Time, err error) error {
	paused := false
	return func(last, now time.Time, err error) error {
		switch {
		case err != nil:
		case !paused && sqlite.Ahead(last, now):
			paused = true
			log.Warn("work in projects is paused: the clock of this Cloud was once ahead, or is behind now, and it takes no such work before its last date. Computers keep it for a while, and not all of it will count", "until", cloudDate(last))
		case paused && !last.After(now):
			paused = false
			log.Info("the clock has caught up with the last date of this Cloud")
		}
		return err
	}
}

// cloudTools says whether AI tools can read here, and how their callers are told apart.
type cloudTools struct {
	on, behindProxy bool
	callerHeader    string
}

// callers tells apart who calls without a sign-in, and gives the limit of each.
func (ai cloudTools) callers(now func() time.Time, log *slog.Logger) (*limit.Limit, func(*http.Request) string) {
	calls := limit.New(callsAtOnce, callsPerSecond, now)
	if ai.callerHeader == "" {
		return calls, server.Caller(ai.behindProxy)
	}
	calls.Reserve(server.Unnamed)
	return calls, server.CallerIn(ai.callerHeader, server.Seldom(time.Hour, now, func(count int) {
		log.Warn("the header of --caller-header did not hold one address, and all such requests share one limit", "requests", count)
	}))
}

// cloudBrowsers is Google for sign-ins in a browser, or nil without the file of a client.
func cloudBrowsers(folder installation.Folder, settings installation.Settings, file string, keys *googleid.Keys, now people.Time) (people.Site, error) {
	if file == "" {
		return nil, nil
	}
	redirect := settings.Address + web.Callback
	client, err := folder.WebClient(file, settings, redirect)
	if err != nil {
		return nil, err
	}
	google, err := googleid.New(client.ID, settings.Domain, keys, now.Now)
	if err != nil {
		return nil, err
	}
	return googleid.NewSite(google, client.Secret, redirect, cloudGoogle())
}

// startUsage gives the rules for work in projects. It decides whether the dates of the Cloud
// go on as before, or whether its clock has moved while it was stopped. That comes before
// anything gets a date. The time has to be that of the store. On a computer that does not
// name its boots nobody can tell, so each start is a new beginning.
func startUsage(ctx context.Context, store *sqlite.Store, now people.Time, elapsed time.Duration, bootName func() (string, error), log *slog.Logger) (*cloudusage.Projects, error) {
	boot, err := bootName()
	if err != nil {
		log.Warn("the computer does not name its boots, so work that was dated before this start may have to be dated again", "error", kindOf(err))
		boot = ""
	}
	return cloudusage.StartProjects(ctx, store.Usage(), func() (time.Time, error) { return now.Now(), now.Right() },
		cloudusage.ClockReading{Boot: boot, Wall: now.Now(), Elapsed: elapsed})
}

// cloudProjects joins the answers about projects and those about usage.
func cloudProjects(ctx context.Context, rights *access.Policy, store *sqlite.Store, signIns *people.Service, work *cloudusage.Projects) (*projects.Projects, *figures.Figures, error) {
	p, err := projects.New(ctx, projects.Options{
		Policy: rights, Store: store.Projects(), SignIns: signIns, IsAddress: rpc.IsAddress,
		Clock: func(ctx context.Context) (projects.Sample, error) {
			now, err := work.Sample(ctx)
			return projects.Sample{At: now.Server, Run: now.Clock}, err
		},
	})
	if err != nil {
		return nil, nil, err
	}
	f, err := figures.New(ctx, figures.Options{
		Policy: rights, Store: store.Figures(), SignIns: signIns, Measure: rpc.Measure(),
		Rules: func() *cloudusage.Projects { return work },
	})
	return p, f, err
}

// cloudGuard has every route of the Cloud, with the sign-ins and the rights that they need.
// Whoever serves the routes closes the sign-ins before the store.
func cloudGuard(ctx context.Context, settings installation.Settings, store *sqlite.Store, now people.Time, keys *googleid.Keys, terminals installation.TerminalClient, browsers people.Site, ai cloudTools, work *cloudusage.Projects, health *server.Health, log *slog.Logger) (*guard.Guard, *people.Service, error) {
	organisation, err := store.Organisation(ctx)
	if errors.Is(err, sqlite.ErrOrganisation) {
		return nil, nil, fmt.Errorf("%w: an earlier build of this beta made the folder, and people cannot sign in with it; make a new installation in another folder with herdsman cloud init", err)
	}
	if err != nil {
		return nil, nil, err
	}
	changes, err := peoplechange.New(store.Joined(), organisation)
	if err != nil {
		return nil, nil, err
	}
	admins, err := peoplechange.NewAdmins(store.People(), changes)
	if err != nil {
		return nil, nil, err
	}
	signIns, err := cloudSignIns(settings, store, changes, now, keys, browsers)
	if err != nil {
		return nil, nil, err
	}
	rights, err := guard.Table()
	if err != nil {
		return nil, nil, err
	}
	answers, err := directory.New(ctx, rights, store.Directory(), signIns, admins)
	if err != nil {
		return nil, nil, err
	}
	things, used, err := cloudProjects(ctx, rights, store, signIns, work)
	if err != nil {
		return nil, nil, err
	}
	tools, err := clients.New(ctx, rights, store.Clients(), signIns)
	if err != nil {
		return nil, nil, err
	}
	status, err := store.Status(ctx)
	if err != nil {
		return nil, nil, err
	}
	routes := rpc.Routes(rpc.Options{
		About: rpc.About{
			Installation: status.Installation, Address: settings.Address, Version: cloudVersion(),
			Issuer: googleid.Issuer, ClientID: settings.ClientID, Domain: settings.Domain,
		},
		ClientSecret: terminals.SecretFor,
		SignIns:      signIns, People: answers, Projects: things, Figures: used, Clients: tools, Full: sqlite.ErrFull,
		Trouble: func(err error) { log.Error("a call was not answered", "error", kindOf(err)) },
	})
	if browsers != nil {
		pages := cloudPages(signIns, answers, things, used, log)
		if ai.on {
			allowed, err := grants.New(rights, store.Grants(), signIns, tools)
			if err != nil {
				return nil, nil, err
			}
			waiting := oauth.NewWaiting(now.Now)
			pages.Tools = waiting
			asks := cloudToolAccess(log)
			asks.Address, asks.SignIns, asks.Grants, asks.Clients, asks.People, asks.Projects = settings.Address, signIns, allowed, tools, answers, things
			asks.Waiting = waiting
			asks.Calls, asks.Caller = ai.callers(now.Now, log)
			calls := cloudToolCalls(log)
			calls.People, calls.Projects, calls.Calls = answers, things, limit.New(callsAtOnce, callsPerSecond, now.Now)
			routes = slices.Concat(routes, oauth.Routes(asks), mcp.Routes(calls))
		}
		routes = append(routes, web.Routes(pages)...)
	}
	options := guard.Options{SignIns: signIns, Rights: rights, Address: settings.Address, Log: log, Missing: rpc.Missing}
	g, err := guard.New(options, append(append(routes, intake.Route(used.Reports, log)), health.Routes()...)...)
	return g, signIns, err
}

// The limits of one caller who is not known yet, and of all the AI tools of one person. Behind
// one address there can be a whole office, and a tool asks for a new token every few minutes.
const (
	callsAtOnce    = 100
	callsPerSecond = 5
)

func cloudPages(signIns *people.Service, answers *directory.Directory, things *projects.Projects, used *figures.Figures, log *slog.Logger) web.Options {
	return web.Options{
		SignIns: signIns, People: answers, Projects: things, Figures: used, Full: sqlite.ErrFull,
		Refused: func(why people.Reason) { log.Info("a sign-in with a browser was refused", "why", string(why)) },
		Trouble: func(err error) {
			if setup, ok := errors.AsType[googleid.SetupError](err); ok {
				log.Error("Google refuses the web client", "word", setup.Word)
				return
			}
			log.Error("a page was not answered", "error", kindOf(err))
		},
	}
}

// cloudToolAccess is what the pages and calls that let an AI tool in write to the log.
func cloudToolAccess(log *slog.Logger) oauth.Options {
	return oauth.Options{
		Refused: func(why people.Reason) { log.Info("an AI tool got no tokens", "why", string(why)) },
		Trouble: func(err error) { log.Error("a request to let an AI tool in was not answered", "error", kindOf(err)) },
	}
}

// cloudToolCalls is what the calls of AI tools need that is the same for every Cloud.
func cloudToolCalls(log *slog.Logger) mcp.Options {
	return mcp.Options{
		About: oauth.AboutResource, Version: cloudVersion(),
		Trouble: func(err error) { log.Error("a call of an AI tool was not answered", "error", kindOf(err)) },
	}
}

// kindOf says what an error is made of. Its text can have parts of a request, so it is not
// for the log.
func kindOf(err error) string {
	kind := fmt.Sprintf("%T", err)
	switch e := err.(type) {
	case interface{ Unwrap() error }:
		if inner := e.Unwrap(); inner != nil {
			kind += " of " + kindOf(inner)
		}
	case interface{ Unwrap() []error }:
		var all []string
		for _, inner := range e.Unwrap() {
			all = append(all, kindOf(inner))
		}
		kind += " of (" + strings.Join(all, ", ") + ")"
	}
	return kind
}

func cloudSignIns(settings installation.Settings, store *sqlite.Store, changes *peoplechange.Port, now people.Time, keys *googleid.Keys, browsers people.Site) (*people.Service, error) {
	address, err := origin.Parse(settings.Address)
	if err != nil {
		return nil, err
	}
	google, err := googleid.New(settings.ClientID, settings.Domain, keys, now.Now)
	if err != nil {
		return nil, err
	}
	return people.New(people.Options{
		Address: address, SignIn: google, Usage: google, Browser: browsers, Store: store.People(), Changes: changes, Admins: changes,
		Waiting: nothingWaits{}, Rights: store, Time: now, FirstAdminEmail: settings.FirstAdmin,
		OnlyPerson: settings.ClosedFor,
	})
}

// nothingWaits is for a Cloud that stores no work for later yet.
type nothingWaits struct{}

func (nothingWaits) Stop(context.Context, string) error { return nil }
