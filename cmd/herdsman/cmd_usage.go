package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"strings"
	"time"

	"github.com/arafathusayn/herdsman/internal/approvals"
	"github.com/arafathusayn/herdsman/internal/usage/doctor"
	"github.com/arafathusayn/herdsman/sdk/client"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
)

const usageHelp = `usage: herdsman usage show [--org <name>] [--json]
       herdsman usage status [--org <name>] [--json]
       herdsman usage personal on|off <service> [--org <name>]
       herdsman usage doctor [--json]
       herdsman usage report --events <file> --staff <file.csv> --week <yyyy-Www>
           [--near <percent>] [--low <percent>] [--json]

Shows what herdsman reports to your organisation about how you use it, and
whether that works. Nothing is reported unless you set it up with
herdsman auth setup.

  show      prints the reports that wait to be sent, as they will be sent
  status    says what is on, who is signed in, how each address does, and how
            much of your limits you have used
  personal  says whether the use of your own account is reported too
  doctor    looks for what is in the way, and says which command to run next
  report    for the organisation: makes a weekly report from its Collector's file

exit codes:
  0  done
  1  it did not work; the message says why. For status and doctor: something is
     in the way
  2  bad usage
`

const usageShowHelp = `usage: herdsman usage show [--org <name>] [--json]

Prints every report that waits to be sent: for which organisation, to which
address, and all that is in it. With each request goes the token of your sign-in,
which says who you are. --org shows one organisation alone, and --json prints one
JSON object for each report, on a line of its own.

exit codes:
  0  done, also when nothing waits
  1  it did not work; the message says why
  2  bad usage
`

const usageStatusHelp = `usage: herdsman usage status [--org <name>] [--json]

Says whether usage is reported, and for each organisation who is signed in and
how much of your limits you had used at the last look. For each address it says
when it last took a report, how many wait, and what to do when something is in
the way. When an address refuses a sign-in that is still good, herdsman tries again
by itself, normally in about an hour: look again then, and do not sign in to hurry
it, because a new sign-in deletes the reports about your own account that wait.
Then it names the sessions that are counted, but whose tool has sent no
numbers yet, and at the end which sessions are not counted, and why. Those are
all Claude Code and Codex sessions in the herdr app, and any other one that
cannot report safely. The sessions go on over a restart of the daemon. When it did
not end properly, as after a crash, what it had not handed over yet is lost and
those sessions are not counted any more: the status then says since when counts
may be missing. --org shows one organisation alone. In the JSON,
"settings_changed" stands beside a sign-in that has "ended" when the saved sign-in no
longer matches the provider, client or required claims, such as the domain, in the
current settings. An older daemon does not say that.

exit codes:
  0  the reports go out, or usage is not reported at all
  1  something is in the way, or the daemon is not running
  2  bad usage
`

const usagePersonalHelp = `usage: herdsman usage personal on|off <service> [--org <name>]

Your organisation gets nothing about how much you use your own account, unless
you switch it on here. The service is claude, codex or another one from the
settings. It shows what will be sent and where, and asks you to type yes, at a
terminal. The yes is for that sign-in and those addresses. A new sign-in deletes
the reports about it that still wait. After one, or for an address that is added
later, nothing is sent until you say yes again; herdsman usage status tells you so.
Off needs no question, and also deletes the reports about it that still wait.
--org says which organisation, when there is more than one. Off without it counts
for all of them.

exit codes:
  0  done
  1  it did not work, or the answer was not yes
  2  bad usage, or on without a terminal
`

func init() {
	register(command{name: "usage", summary: "Show what is reported about your usage, and switch your own account on or off.", help: usageHelp,
		subHelp: map[string]string{"show": usageShowHelp, "status": usageStatusHelp, "personal": usagePersonalHelp, "doctor": usageDoctorHelp, "report": usageReportHelp},
		run:     runUsage})
}

// dialUsage reaches the daemon through the SDK; tests replace it.
var dialUsage = func() (daemonv1.UsageService, func(), error) {
	sdk, err := client.Dial(client.Options{})
	if err != nil {
		return nil, nil, err
	}
	return sdk.Usage, sdk.Close, nil
}

func runUsage(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	verb := ""
	if len(args) > 0 {
		verb, args = args[0], args[1:]
	}
	if verb == "doctor" {
		return runUsageDoctor(args, stdout, stderr)
	}
	if verb == "report" {
		return runUsageReport(args, stdout, stderr)
	}
	if !slices.Contains([]string{"show", "status", "personal"}, verb) {
		fmt.Fprint(stderr, usageHelp)
		return 2
	}
	bad := func() int {
		fmt.Fprintf(stderr, "herdsman usage %s: it does not take that; see herdsman usage %s --help\n", verb, verb)
		return 2
	}
	fs := flag.NewFlagSet("usage "+verb, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	org, asJSON := fs.String("org", "", ""), false
	if verb != "personal" {
		fs.BoolVar(&asJSON, "json", false, "")
	}
	words, rest, err := parseVerb(fs, args)
	if err != nil || len(rest) > 0 {
		return bad()
	}
	if verb == "personal" {
		if len(words) != 2 || words[0] != "on" && words[0] != "off" {
			return bad()
		}
	} else if len(words) > 0 {
		return bad()
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	service, closeIt, err := dialUsage()
	code := 0
	if err == nil {
		defer closeIt()
		switch verb {
		case "show":
			err = showUsage(ctx, service, *org, asJSON, stdout)
		case "status":
			var got *daemonv1.UsageServiceStatusResponse
			if got, err = service.Status(ctx, &daemonv1.UsageServiceStatusRequest{Org: *org}); err == nil {
				code, err = showUsageStatus(got, asJSON, stdout)
			}
		case "personal":
			code, err = switchPersonal(ctx, service, words[0] == "on", words[1], *org, stdin, stdout, stderr)
		}
	}
	if err != nil {
		fmt.Fprintf(stderr, "herdsman usage %s: %v\n", verb, hintOlderDaemon(err))
		return 1
	}
	return code
}

// showUsage prints all pages. With JSON each report is one line, so that a long
// list needs no memory.
func showUsage(ctx context.Context, service daemonv1.UsageService, org string, asJSON bool, stdout io.Writer) error {
	req, none := &daemonv1.UsageServiceShowRequest{Org: org}, true
	for {
		got, err := service.Show(ctx, req)
		if err != nil {
			return err
		}
		for _, r := range got.GetReports() {
			none = false
			facts := json.RawMessage(r.GetAttributesJson())
			if len(facts) == 0 || string(facts) == "null" {
				facts = json.RawMessage("{}")
			}
			if asJSON {
				err = json.NewEncoder(stdout).Encode(struct {
					Org        string          `json:"org"`
					Address    string          `json:"address"`
					Name       string          `json:"name"`
					Time       string          `json:"time"`
					Attributes json.RawMessage `json:"attributes"`
				}{r.GetOrg(), r.GetAddress(), r.GetName(), r.GetTime(), facts})
			} else {
				_, err = fmt.Fprintf(stdout, "%s, to %s\n  %s  %s\n  %s\n", r.GetOrg(), approvals.Shown(r.GetAddress()), r.GetTime(), r.GetName(), facts)
			}
			if err != nil {
				return err
			}
		}
		if req.Page = got.GetNextPage(); req.Page == "" {
			break
		}
	}
	if none && !asJSON {
		_, err := fmt.Fprintln(stdout, "Nothing waits to be sent.")
		return err
	}
	return nil
}

type usageLimitJSON struct {
	Service       string     `json:"service"`
	Plan          string     `json:"plan,omitempty"`
	Limit         string     `json:"limit,omitempty"`
	WindowSeconds int64      `json:"window_seconds,omitempty"`
	UsedPercent   float64    `json:"used_percent"`
	ResetsAt      *time.Time `json:"resets_at,omitempty"`
	ObservedAt    *time.Time `json:"observed_at,omitempty"`
}

type usageAddressJSON struct {
	Address     string     `json:"address"`
	Waiting     int64      `json:"waiting"`
	LastSuccess *time.Time `json:"last_success,omitempty"`
	Problem     string     `json:"problem,omitempty"`
	Advice      string     `json:"advice,omitempty"`
	Stopped     bool       `json:"stopped"`
	Refused     int64      `json:"refused"`
	LastRefusal string     `json:"last_refusal,omitempty"`
	Full        bool       `json:"full"`
}

type usageOrgJSON struct {
	Org      string   `json:"org"`
	SignIn   string   `json:"sign_in"`
	Email    string   `json:"email,omitempty"`
	Services []string `json:"services"`
	Personal []string `json:"personal"`
	// OwnWaiting is how many reports about the own account wait. A new sign-in deletes them.
	OwnWaiting *int64             `json:"personal_waiting,omitempty"`
	Changed    bool               `json:"settings_changed,omitempty"` // since the sign-in that has "ended"
	Unasked    []string           `json:"personal_unconfirmed,omitempty"`
	Addresses  []usageAddressJSON `json:"addresses"`
	Limits     []usageLimitJSON   `json:"limits"`
}

type usageUncountedJSON struct {
	Service string `json:"service"`
	Agent   string `json:"agent,omitempty"`
	Reason  string `json:"reason"`
}

type usageSilentJSON struct {
	Service string `json:"service"`
	Agent   string `json:"agent"`
}

func timeOrNil(unix int64) *time.Time {
	if unix == 0 {
		return nil
	}
	at := time.Unix(unix, 0).UTC()
	return &at
}

func showUsageStatus(got *daemonv1.UsageServiceStatusResponse, asJSON bool, stdout io.Writer) (int, error) {
	code := 0
	if got.GetEnabled() && (got.GetProblem() != "" || len(got.GetOrgs()) == 0) {
		code = 1
	}
	orgs := []usageOrgJSON{}
	for _, o := range got.GetOrgs() {
		org := usageOrgJSON{Org: o.GetOrg(), SignIn: o.GetSignIn(), Email: o.GetEmail(), Services: append([]string{}, o.GetServices()...), Personal: append([]string{}, o.GetPersonal()...), Unasked: o.GetPersonalUnconfirmed(), OwnWaiting: o.PersonalWaiting, Changed: o.GetOtherSettings(),
			Addresses: []usageAddressJSON{}, Limits: []usageLimitJSON{}}
		if got.GetEnabled() && o.GetSignIn() != "not_set_up" && (o.GetSignIn() != "signed_in" || len(o.GetAddresses()) == 0) {
			code = 1
		}
		for _, a := range o.GetAddresses() {
			if got.GetEnabled() && a.GetProblem() != "" {
				code = 1
			}
			org.Addresses = append(org.Addresses, usageAddressJSON{a.GetAddress(), a.GetWaiting(), timeOrNil(a.GetLastSuccess()), a.GetProblem(), a.GetAdvice(), a.GetStopped(), a.GetRefused(), a.GetLastRefusal(), a.GetFull()})
		}
		for _, l := range o.GetLimits() {
			org.Limits = append(org.Limits, usageLimitJSON{l.GetService(), l.GetPlan(), l.GetLimit(), l.GetWindowSeconds(), l.GetUsedPercent(), timeOrNil(l.GetResetsAt()), timeOrNil(l.GetObservedAt())})
		}
		orgs = append(orgs, org)
	}
	var uncounted []usageUncountedJSON
	for _, n := range got.GetNotCounted() {
		uncounted = append(uncounted, usageUncountedJSON{n.GetService(), n.GetAgent(), n.GetReason()})
	}
	var silent []usageSilentJSON
	for _, n := range got.GetNoNumbersYet() {
		silent = append(silent, usageSilentJSON{n.GetService(), n.GetAgent()})
	}
	if asJSON {
		return code, json.NewEncoder(stdout).Encode(struct {
			Enabled    bool                 `json:"enabled"`
			Problem    string               `json:"problem,omitempty"`
			Orgs       []usageOrgJSON       `json:"orgs"`
			NotCounted []usageUncountedJSON `json:"not_counted,omitempty"`
			Silent     []usageSilentJSON    `json:"no_numbers_yet,omitempty"`
			Missing    *time.Time           `json:"counts_missing_since,omitempty"`
		}{got.GetEnabled(), got.GetProblem(), orgs, uncounted, silent, timeOrNil(got.GetCountsMissingSince())})
	}
	var b strings.Builder
	switch {
	case !got.GetEnabled():
		b.WriteString("Usage is not reported. Nothing is recorded and nothing is sent.\n")
	case len(orgs) == 0:
		b.WriteString("Usage reporting is on, but no organisation is set up. Set one up with: herdsman auth setup\n")
	default:
		b.WriteString("Usage reporting is on.\n")
	}
	if got.GetProblem() != "" {
		fmt.Fprintf(&b, "Something is in the way: %s\n", got.GetProblem())
	}
	if since := timeOrNil(got.GetCountsMissingSince()); since != nil {
		fmt.Fprintf(&b, "Counts may be missing since %s, the last contact with a daemon that did not end properly.\n", since.Format(time.RFC3339))
	}
	for _, o := range orgs {
		writeUsageOrg(&b, o)
	}
	if len(silent) > 0 {
		b.WriteString("\nCounted, but no numbers yet (if that lasts, run: herdsman usage doctor):\n")
	}
	for _, n := range silent {
		fmt.Fprintf(&b, "  %s (%s)\n", approvals.Shown(n.Agent), n.Service)
	}
	if len(uncounted) > 0 {
		b.WriteString("\nNot counted:\n")
	}
	for _, n := range uncounted {
		who := n.Service + " "
		if n.Agent != "" {
			who = approvals.Shown(n.Agent) + " (" + n.Service + "): "
		}
		fmt.Fprintf(&b, "  %s%s.\n", who, approvals.Shown(n.Reason))
	}
	_, err := io.WriteString(stdout, b.String())
	return code, err
}

func writeUsageOrg(b *strings.Builder, o usageOrgJSON) {
	local := func(at *time.Time) string { return at.Local().Format("2006-01-02 15:04") }
	fmt.Fprintf(b, "\n%s\n", o.Org)
	switch o.SignIn {
	case "signed_in":
		fmt.Fprintf(b, "  Signed in as %s.\n", o.Email)
	case "ended":
		costs := ""
		if o.OwnWaiting != nil {
			costs = doctor.SignInCosts(*o.OwnWaiting)
		}
		if costs != "" {
			costs = " Mind that " + costs + "."
		}
		what := "The sign-in of " + o.Email + " has ended"
		if o.Changed {
			what = "The settings changed: the saved sign-in of " + o.Email + " no longer matches the provider, client or required claims, such as the domain, in the current settings"
		}
		fmt.Fprintf(b, "  %s, so nothing is recorded.%s Sign in again with: herdsman auth login --org %s\n", what, costs, o.Org)
	case "not_set_up":
		fmt.Fprintf(b, "  %s is still signed in, but the settings do not have it any more, so nothing is recorded. Sign out with: herdsman auth logout --org %s\n", o.Email, o.Org)
	default:
		fmt.Fprintf(b, "  Nobody is signed in, so nothing is recorded. Sign in with: herdsman auth login --org %s\n", o.Org)
	}
	if len(o.Services) > 0 {
		own := "no service"
		if len(o.Personal) > 0 {
			own = strings.Join(o.Personal, ", ")
		}
		fmt.Fprintf(b, "  Services: %s. Your own account: %s.\n", strings.Join(o.Services, ", "), own)
	}
	if o.SignIn == "signed_in" {
		for _, service := range o.Unasked {
			fmt.Fprintf(b, "  You said yes to reports about your own %s account in another sign-in or for other addresses. What is new since then gets nothing about it. To say yes again: herdsman usage personal on %s --org %s\n", approvals.Shown(service), approvals.Shown(service), o.Org)
		}
	}
	if len(o.Addresses) == 0 && o.SignIn != "not_set_up" {
		fmt.Fprintf(b, "  There is no address, so nothing is recorded. Set usage.orgs.%s.endpoints.\n", o.Org)
	}
	for _, a := range o.Addresses {
		last := "no report was taken since the daemon started or you signed in"
		if a.LastSuccess != nil {
			last = "the last report was taken at " + local(a.LastSuccess)
		}
		fmt.Fprintf(b, "  %s: %s; %d waiting.\n", approvals.Shown(a.Address), last, a.Waiting)
		if a.Full {
			fmt.Fprintf(b, "    %s.\n", doctor.QueueFull)
		}
		if a.Problem != "" {
			fmt.Fprintf(b, "    In the way: %s\n", a.Problem)
			if a.Advice != "" {
				fmt.Fprintf(b, "    What to do: %s\n", a.Advice)
			}
		}
		if a.Refused > 0 {
			fmt.Fprintf(b, "    The address turned down %d reports, which are not sent again. The last reason: %s\n", a.Refused, a.LastRefusal)
		}
	}
	for _, l := range o.Limits {
		name := l.Service
		for _, part := range []string{l.Plan, l.Limit} {
			if part != "" {
				name += " " + part
			}
		}
		if l.Limit == "" && l.WindowSeconds > 0 {
			name += " " + (time.Duration(l.WindowSeconds) * time.Second).String()
		}
		fmt.Fprintf(b, "  Used of %s: %.4g%%", approvals.Shown(name), l.UsedPercent)
		if l.ObservedAt != nil {
			fmt.Fprintf(b, " in the hour from %s", local(l.ObservedAt))
		}
		if l.ResetsAt != nil {
			fmt.Fprintf(b, "; it begins anew at %s", local(l.ResetsAt))
		}
		b.WriteString(".\n")
	}
}

// personalCovers says for each service whose use a yes reports.
var personalCovers = map[string]string{
	"claude": `It covers every Claude account that is in none of the company_accounts lists in
your settings, also one of another employer or client.`,
	"codex": `It covers every Codex session that reports, also one with a company account,
because Codex does not say which account it uses.`,
	"antigravity": `It covers every Antigravity session that reports, also one with a company
account, because Antigravity does not say which account it uses.`,
}

// switchPersonal asks a person before anything about their own account is sent.
func switchPersonal(ctx context.Context, service daemonv1.UsageService, on bool, name, org string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	req := &daemonv1.UsageServiceSetPersonalRequest{Org: org, Service: name, On: on}
	if on {
		out, attended := approvalTerminal(stdin, stdout)
		if !attended {
			return usageError(stderr, "nothing was switched on, because only a person at a terminal does that and standard input and output are not both one"), nil
		}
		at, err := personalTarget(ctx, service, name, org)
		if err != nil {
			return 0, err
		}
		req.Org, req.Revision = at.GetOrg(), at.GetRevision()
		var to strings.Builder
		for _, a := range at.GetAddresses() {
			fmt.Fprintf(&to, "  %s\n", approvals.Shown(a.GetAddress()))
		}
		yes, err := approvals.Ask(stdin, out, fmt.Sprintf(`This also reports how you use your own account at %s to %s.
%s

For each session and day it sends how many tokens of each kind you used, your
plan, the day, the time of the last use, and whether the count is complete. It
sends no prompt, no answer, no code, and no name of a file, project or account.

It goes to:
%sWith it goes your work sign-in, %s, so they see that it is you.
Your yes is for this sign-in and these addresses only. After a new sign-in or
for another address you are asked again.
You can stop it at any time with: herdsman usage personal off %s --org %s
`, approvals.Shown(name), at.GetOrg(), personalCovers[name], to.String(), at.GetEmail(), approvals.Shown(name), at.GetOrg()))
		if err != nil {
			return 0, err
		}
		if !yes {
			fmt.Fprintln(stderr, "herdsman: nothing was switched on")
			return 1, nil
		}
	}
	got, err := service.SetPersonal(ctx, req)
	if err != nil {
		return 0, err
	}
	if on {
		_, err = fmt.Fprintf(stdout, "Your own %s account is now reported to %s.\n", name, strings.Join(got.GetOrgs(), ", "))
	} else {
		_, err = fmt.Fprintf(stdout, "Your own %s account is not reported to %s. What still waited about it is deleted.\n", name, strings.Join(got.GetOrgs(), ", "))
	}
	return 0, err
}

// personalTarget is the one organisation that a yes is for.
func personalTarget(ctx context.Context, service daemonv1.UsageService, name, org string) (*daemonv1.UsageOrgStatus, error) {
	got, err := service.Status(ctx, &daemonv1.UsageServiceStatusRequest{Org: org})
	if err != nil {
		return nil, err
	}
	orgs := slices.DeleteFunc(got.GetOrgs(), func(o *daemonv1.UsageOrgStatus) bool { return o.GetSignIn() == "not_set_up" })
	switch {
	case len(orgs) == 0:
		return nil, errors.New("no organisation is set up; set one up with: herdsman auth setup")
	case len(orgs) > 1:
		var names []string
		for _, o := range orgs {
			names = append(names, o.GetOrg())
		}
		return nil, fmt.Errorf("say which organisation with --org: %s", strings.Join(names, ", "))
	}
	at := orgs[0]
	switch {
	case at.GetSignIn() != "signed_in":
		return nil, fmt.Errorf("nobody is signed in for %s; sign in first with: herdsman auth login --org %s", at.GetOrg(), at.GetOrg())
	case len(at.GetAddresses()) == 0:
		return nil, fmt.Errorf("the settings of %s have no address, so nothing would be sent", at.GetOrg())
	case !slices.Contains(at.GetServices(), name):
		return nil, fmt.Errorf("the settings of %s do not have this service; they have: %s", at.GetOrg(), strings.Join(at.GetServices(), ", "))
	}
	return at, nil
}
