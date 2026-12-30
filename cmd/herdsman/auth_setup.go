package main

import (
	"bufio"
	"cmp"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/arafathusayn/herdsman/sdk/config"
	configv1 "github.com/arafathusayn/herdsman/sdk/config/v1"
)

const authSetupHelp = `usage: herdsman auth setup --domain <domain> --client-id <id> --endpoint <url> [options]

Sets up usage reporting in one line, and signs you in with your work account:

  herdsman auth setup --domain example.org --client-id 123.apps.example \
    --endpoint https://otel.example.org --company-accounts claude:<organisation id>

A required option that is missing is asked for at the terminal. Then the whole
line is printed, so that others can use the same one.

Run it once for each organisation that you report to. Each has its own addresses,
accounts and sign-in, and none gets anything of another one's accounts.

required:
  --domain <domain>          the domain of the work accounts that can sign in
  --client-id <id>           the id of herdsman's client at the sign-in provider. With
                             Google, give the client the audience Internal: External
                             lets others sign in too, and is only for a trial
  --endpoint <a,b>           the addresses that receive the reports; each gets all of them
  --company-accounts <a,b>   the organisation's accounts, as claude:<organisation id>,
                             or none. Only these report how much of a limit is used.
                             The id is orgId in: claude auth status --json

options:
  --org <name>               a short name for the organisation in the settings (default:
                             from the domain, such as example-org). It is needed when
                             the domain gives none, or one that another domain has
  --client-file <path>       the client's file from the provider's console, in place of
                             --client-id. Its secret goes only to the system's keychain
  --services <a,b>           the tools to report (default claude,codex,antigravity)
  --issuer <url>             the sign-in provider (default https://accounts.google.com)
  --domain-claim <name>      the claim that has the domain, for another provider than Google

An option with a list can also be given more than once.

No option takes a secret. When the provider demands one, it is read from
--client-file, or you are asked for it.

exit codes:
  0  set up and signed in
  1  it did not work; the message says why
  2  bad usage, or a required option is missing and there is no terminal
`

const defaultIssuer = "https://accounts.google.com"

// domainClaim is the claim of Google for the domain of an organisation's account.
const domainClaim = "hd"

// claimName keeps a name to one step of a settings key.
var claimName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]*$`)

const allServices = "claude,codex,antigravity"

type authSetup struct {
	// org is what the organisation is called in the settings.
	org string
	// named says that a person chose org. Otherwise it is made from the domain.
	named                           bool
	domain, clientID, issuer, claim string
	endpoints                       string // as a list with commas
	services, accounts              []string
	// noAccounts says that the person chose to list none.
	noAccounts bool
	// secret is of --client-file. No setting and no line has it.
	secret string
}

// claudeAccount is the account that Claude Code uses on this machine.
type claudeAccount struct{ id, name string }

// setupQuestion is a required option.
type setupQuestion struct {
	flag, ask string
	value     *string
	key       string // the setting that it becomes
}

// key is a key of this organisation. Before the domain is known it has a name
// that is only good for checking a value, and is never written.
func (s *authSetup) key(name string) string {
	return "usage.orgs." + cmp.Or(s.org, "unnamed") + "." + name
}

func (s *authSetup) claimKey() string { return s.key("required_claims." + s.claim) }

// orgOf makes a name out of a domain. It can be empty, and it can be the name of
// another domain too.
func orgOf(domain string) string {
	name := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			return r
		}
		return '-'
	}, strings.ToLower(domain))
	return strings.Trim(name[:min(len(name), 40)], "-")
}

// joined is an option with a list, which can be given more than once.
type joined struct{ to *string }

func (j joined) String() string { return "" }
func (j joined) Set(text string) error {
	if *j.to != "" {
		text = *j.to + "," + text
	}
	*j.to = text
	return nil
}

func (s *authSetup) required() []setupQuestion {
	return []setupQuestion{
		{"domain", "Work domain, such as example.org", &s.domain, s.claimKey()},
		{"client-id", "Client id at the sign-in provider", &s.clientID, s.key("client_id")},
		{"endpoint", "Address that receives the reports", &s.endpoints, s.key("endpoints")},
	}
}

type missingOptions struct{ line string }

func (e missingOptions) Error() string {
	return "a required option is missing, and there is no terminal to ask at; run it like this:\n  " + e.line
}

// parseAuthSetup reads the options and asks for the required ones that are
// missing. open opens the terminal, and is not called when nothing is missing.
func parseAuthSetup(args []string, open func() (io.ReadWriteCloser, error), claude func() (claudeAccount, bool)) (s authSetup, asked bool, err error) {
	fs := flag.NewFlagSet("auth setup", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	for _, q := range s.required() {
		if q.value == &s.endpoints {
			fs.Var(joined{q.value}, q.flag, "")
			continue
		}
		fs.StringVar(q.value, q.flag, "", "")
	}
	fs.StringVar(&s.org, "org", "", "")
	services, accounts := "", ""
	fs.Var(joined{&services}, "services", "")
	fs.Var(joined{&accounts}, "company-accounts", "")
	fs.StringVar(&s.issuer, "issuer", defaultIssuer, "")
	fs.StringVar(&s.claim, "domain-claim", "", "")
	file := fs.String("client-file", "", "")
	if err := fs.Parse(args); err != nil {
		return s, false, err
	}
	if fs.NArg() > 0 {
		return s, false, errors.New("there is a value without its option; each one needs its own, such as --domain")
	}
	if err := namedFiles(fs, "client-file"); err != nil {
		return s, false, err
	}
	if *file != "" {
		id, secret, err := readClientFile(*file)
		if err != nil {
			return s, false, err
		}
		if s.clientID != "" && s.clientID != id {
			return s, false, errors.New("--client-id is not the client of --client-file")
		}
		s.clientID, s.secret = id, secret
	}
	s.services = commaList(cmp.Or(services, allServices))
	if err := s.setAccounts(accounts); err != nil {
		return s, false, err
	}
	if given := s.endpoints; given != "" {
		if s.endpoints = strings.Join(commaList(given), ","); s.endpoints == "" {
			return s, false, errors.New("--endpoint names no address")
		}
	}
	switch {
	case s.issuer == "":
		return s, false, errors.New("--issuer is empty")
	case s.claim == "" && s.issuer == defaultIssuer:
		s.claim = domainClaim
	case s.claim == "":
		return s, false, errors.New("another provider than Google needs --domain-claim: the name of the claim that has the domain")
	case !claimName.MatchString(s.claim):
		return s, false, errors.New("--domain-claim is not the name of a claim")
	}
	if len(s.services) == 0 {
		return s, false, errors.New("--services names no tool")
	}
	s.named = s.org != ""
	if err := s.settle(); err != nil {
		return s, false, err
	}
	// What was given is checked before anything is asked.
	for _, set := range s.settings() {
		if set.value == "" {
			continue
		}
		if err := config.CheckValue(set.key, set.value); err != nil {
			return s, false, err
		}
	}
	missing := slices.DeleteFunc(s.required(), func(q setupQuestion) bool { return *q.value != "" })
	askAccounts := len(s.accounts) == 0 && !s.noAccounts
	if len(missing) == 0 && !askAccounts {
		return s, false, nil
	}
	tty, err := open()
	if err != nil {
		return s, false, missingOptions{s.line()}
	}
	defer tty.Close()
	in := bufio.NewReader(tty)
	for _, q := range missing {
		for *q.value == "" {
			fmt.Fprintf(tty, "%s: ", q.ask)
			text, err := in.ReadString('\n')
			text = strings.TrimSpace(text)
			if err != nil && text == "" {
				return s, true, errors.New("the setup was stopped; nothing was changed")
			}
			if text == "" {
				continue
			}
			if err := config.CheckValue(q.key, text); err != nil {
				fmt.Fprintln(tty, err)
				continue
			}
			*q.value = text
		}
	}
	if err := s.settle(); err != nil {
		return s, true, err
	}
	// The name can come from the domain, so the keys are other ones now.
	for _, set := range s.settings() {
		if err := config.CheckValue(set.key, set.value); err != nil {
			return s, true, err
		}
	}
	if askAccounts {
		if err := s.askAccounts(tty, in, claude); err != nil {
			return s, true, err
		}
	}
	return s, true, nil
}

// settle brings the domain into the form that the provider uses, and gives the
// organisation its name when nobody chose one.
func (s *authSetup) settle() error {
	if s.claim == domainClaim {
		s.domain = strings.ToLower(s.domain)
	}
	if s.org == "" {
		s.org = orgOf(s.domain)
	}
	if s.org == "" && s.domain != "" {
		return s.wantsName("the domain gives no name for the organisation")
	}
	return nil
}

// wantsName asks for --org, and keeps what was typed until now.
func (s *authSetup) wantsName(why string) error {
	return nameError{why + "; choose a short one with --org:\n  " + s.line() + " --org <name>"}
}

// nameError says that --org is needed.
type nameError struct{ text string }

func (e nameError) Error() string { return e.text }

// freeName refuses a name from the domain that is another organisation's in the
// settings. A name that a person chose can change its domain.
func (s *authSetup) freeName(settings *configv1.Config) error {
	there, taken := settings.GetUsage().GetOrgs()[s.org]
	if s.named || !taken {
		return nil
	}
	if strings.EqualFold(there.GetRequiredClaims()[s.claim], s.domain) {
		return nil
	}
	return s.wantsName("the settings have an organisation " + s.org + " with another domain")
}

func (s *authSetup) setAccounts(text string) error {
	s.accounts, s.noAccounts = commaList(text), false
	none := slices.ContainsFunc(s.accounts, func(a string) bool { return strings.EqualFold(a, "none") })
	if none && len(s.accounts) > 1 {
		s.accounts = nil
		return errors.New("the accounts are a list or none, and not both")
	}
	if none {
		s.accounts, s.noAccounts = nil, true
	}
	return nil
}

// askAccounts offers the account that is in use here. It never takes it without
// a yes, because it can be the person's own.
func (s *authSetup) askAccounts(tty io.Writer, in *bufio.Reader, claude func() (claudeAccount, bool)) error {
	stopped := errors.New("the setup was stopped; nothing was changed")
	if here, ok := claude(); ok && config.CheckValue(s.key("company_accounts"), "claude:"+here.id) == nil {
		fmt.Fprintf(tty, "Claude Code here uses the account %q. Does it belong to the organisation? [y/N] ", here.name)
		text, err := in.ReadString('\n')
		if err != nil && text == "" {
			return stopped
		}
		if text = strings.ToLower(strings.TrimSpace(text)); text == "y" || text == "yes" {
			s.accounts = []string{"claude:" + here.id}
			return nil
		}
	}
	for {
		fmt.Fprint(tty, "The organisation's Claude accounts, as claude:<organisation id>, or none: ")
		text, err := in.ReadString('\n')
		if text = strings.TrimSpace(text); err != nil && text == "" {
			return stopped
		}
		if text == "" {
			continue
		}
		err = s.setAccounts(text)
		if s.noAccounts {
			return nil
		}
		if err == nil {
			err = config.CheckValue(s.key("company_accounts"), strings.Join(s.accounts, ","))
		}
		if err != nil || len(s.accounts) == 0 {
			s.accounts = nil
			fmt.Fprintln(tty, cmp.Or(err, errors.New("that names no account")))
			continue
		}
		return nil
	}
}

// readClientFile reads the file that a provider's console gives for a client. No
// error has anything of what is in it.
func readClientFile(path string) (id, secret string, err error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", "", err
	}
	if !info.Mode().IsRegular() || info.Size() > 64<<10 {
		return "", "", fmt.Errorf("%s is not a client file", path)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", "", err
	}
	type client struct {
		ID     string `json:"client_id"`
		Secret string `json:"client_secret"`
	}
	var got struct {
		client
		Installed client `json:"installed"` // Google's for a desktop app
	}
	if json.Unmarshal(raw, &got) != nil {
		return "", "", fmt.Errorf("%s is not a client file", path)
	}
	c := got.client
	if c.ID == "" {
		c = got.Installed
	}
	if c.ID == "" {
		return "", "", fmt.Errorf("%s has no client of a desktop app", path)
	}
	return c.ID, c.Secret, nil
}

type authSetting struct{ key, value string }

// settings is what the setup writes.
func (s authSetup) settings() []authSetting {
	out := []authSetting{
		{s.claimKey(), s.domain}, {s.key("client_id"), s.clientID}, {s.key("endpoints"), s.endpoints},
		{s.key("issuer"), s.issuer}, {s.key("services"), strings.Join(s.services, ",")},
	}
	if len(s.accounts) > 0 {
		out = append(out, authSetting{s.key("company_accounts"), strings.Join(s.accounts, ",")})
	}
	return out
}

// line is the command that does the same setup without a question.
func (s authSetup) line() string {
	words := []string{"herdsman auth setup"}
	for _, q := range s.required() {
		value := "<" + q.flag + ">"
		if *q.value != "" {
			value = shellWord(*q.value)
		}
		words = append(words, "--"+q.flag+" "+value)
	}
	switch {
	case s.noAccounts:
		words = append(words, "--company-accounts none")
	case len(s.accounts) == 0:
		words = append(words, "--company-accounts <claude:organisation-id or none>")
	default:
		words = append(words, "--company-accounts "+shellWord(strings.Join(s.accounts, ",")))
	}
	if got := strings.Join(s.services, ","); got != allServices {
		words = append(words, "--services "+shellWord(got))
	}
	if s.named {
		words = append(words, "--org "+shellWord(s.org))
	}
	if s.issuer != defaultIssuer {
		words = append(words, "--issuer "+shellWord(s.issuer))
	}
	if s.issuer != defaultIssuer || s.claim != domainClaim {
		words = append(words, "--domain-claim "+s.claim)
	}
	return strings.Join(words, " ")
}

func commaList(text string) []string {
	var out []string
	for item := range strings.SplitSeq(text, ",") {
		if item = strings.TrimSpace(item); item != "" && !slices.Contains(out, item) {
			out = append(out, item)
		}
	}
	return out
}

// shellWord quotes a value only when a shell would read it as something else.
func shellWord(s string) string {
	plain := strings.IndexFunc(s, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("-_./:@,+=%", r))
	}) < 0
	if s != "" && plain {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
