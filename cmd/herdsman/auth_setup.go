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
)

const authSetupHelp = `usage: herdsman auth setup --domain <domain> --client-id <id> --endpoint <url> [options]

Sets up usage reporting in one line, and signs you in with your work account:

  herdsman auth setup --domain example.org --client-id 123.apps.example \
    --endpoint https://otel.example.org --company-accounts claude:<organisation id>

A required option that is missing is asked for at the terminal. Then the whole
line is printed, so that others can use the same one.

required:
  --domain <domain>          the domain of the work accounts that can sign in
  --client-id <id>           the id of herdsman's client at the sign-in provider
  --endpoint <url>           the address that receives the reports
  --company-accounts <a,b>   the organisation's accounts, as claude:<organisation id>,
                             or none. Only these report how much of a limit is used.
                             The id is orgId in: claude auth status --json

options:
  --client-file <path>       the client's file from the provider's console, in place of
                             --client-id. Its secret goes only to the system's keychain
  --services <a,b>           the tools to report (default claude,codex,antigravity)
  --issuer <url>             the sign-in provider (default https://accounts.google.com)
  --domain-claim <name>      the claim that has the domain, for another provider than Google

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

func claimKey(name string) string { return "usage.required_claims." + name }

const accountsKey = "usage.company_accounts"

type authSetup struct {
	domain, clientID, endpoint, issuer, claim string
	services, accounts                        []string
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

func (s *authSetup) required() []setupQuestion {
	return []setupQuestion{
		{"domain", "Work domain, such as example.org", &s.domain, claimKey(s.claim)},
		{"client-id", "Client id at the sign-in provider", &s.clientID, "usage.client_id"},
		{"endpoint", "Address that receives the reports", &s.endpoint, "usage.endpoint"},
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
		fs.StringVar(q.value, q.flag, "", "")
	}
	services, accounts := "", ""
	fs.StringVar(&services, "services", "claude,codex,antigravity", "")
	fs.StringVar(&accounts, "company-accounts", "", "")
	fs.StringVar(&s.issuer, "issuer", defaultIssuer, "")
	fs.StringVar(&s.claim, "domain-claim", "", "")
	file := fs.String("client-file", "", "")
	if err := fs.Parse(args); err != nil {
		return s, false, err
	}
	if fs.NArg() > 0 {
		return s, false, errors.New("there is a value without its option; each one needs its own, such as --domain")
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
	s.services = commaList(services)
	s.setAccounts(accounts)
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
	if askAccounts {
		if err := s.askAccounts(tty, in, claude); err != nil {
			return s, true, err
		}
	}
	return s, true, nil
}

func (s *authSetup) setAccounts(text string) {
	s.accounts = commaList(text)
	if s.noAccounts = strings.EqualFold(strings.TrimSpace(text), "none"); s.noAccounts {
		s.accounts = nil
	}
}

// askAccounts offers the account that is in use here. It never takes it without
// a yes, because it can be the person's own.
func (s *authSetup) askAccounts(tty io.Writer, in *bufio.Reader, claude func() (claudeAccount, bool)) error {
	stopped := errors.New("the setup was stopped; nothing was changed")
	if here, ok := claude(); ok && config.CheckValue(accountsKey, "claude:"+here.id) == nil {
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
		s.setAccounts(text)
		if s.noAccounts {
			return nil
		}
		if err := config.CheckValue(accountsKey, strings.Join(s.accounts, ",")); err != nil || len(s.accounts) == 0 {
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
		{claimKey(s.claim), s.domain}, {"usage.client_id", s.clientID}, {"usage.endpoint", s.endpoint},
		{"usage.issuer", s.issuer}, {"usage.services", strings.Join(s.services, ",")},
	}
	if len(s.accounts) > 0 {
		out = append(out, authSetting{accountsKey, strings.Join(s.accounts, ",")})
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
	if got := strings.Join(s.services, ","); got != "claude,codex,antigravity" {
		words = append(words, "--services "+shellWord(got))
	}
	if s.issuer != defaultIssuer {
		words = append(words, "--issuer "+shellWord(s.issuer), "--domain-claim "+s.claim)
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
