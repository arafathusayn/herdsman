package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/arafathusayn/herdsman/sdk/config"
)

const authSetupHelp = `usage: herdsman auth setup --domain <domain> --client-id <id> --endpoint <url> [options]

Sets up usage reporting in one line, and signs you in with your work account:

  herdsman auth setup --domain example.org --client-id 123.apps.example --endpoint https://otel.example.org

A required option that is missing is asked for at the terminal. Then the whole
line is printed, so that others can use the same one.

required:
  --domain <domain>          the domain of the work accounts that can sign in
  --client-id <id>           the id of herdsman's client at the sign-in provider
  --endpoint <url>           the address that receives the reports

options:
  --services <a,b>           the tools to report (default claude,codex,antigravity)
  --company-accounts <a,b>   accounts of the organisation, as claude:<organisation id>
  --issuer <url>             the sign-in provider (default https://accounts.google.com)

No option takes a secret.

exit codes:
  0  set up and signed in
  1  it did not work; the message says why
  2  bad usage, or a required option is missing and there is no terminal
`

const defaultIssuer = "https://accounts.google.com"

// domainClaim is the claim of Google for the domain of an organisation's account.
const domainClaim = "hd"

type authSetup struct {
	domain, clientID, endpoint, issuer string
	services, accounts                 []string
}

// setupQuestion is a required option.
type setupQuestion struct {
	flag, ask string
	value     *string
	key       string // the setting that it becomes
}

func (s *authSetup) required() []setupQuestion {
	return []setupQuestion{
		{"domain", "Work domain, such as example.org", &s.domain, "usage.required_claims." + domainClaim},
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
func parseAuthSetup(args []string, open func() (io.ReadWriteCloser, error)) (s authSetup, asked bool, err error) {
	fs := flag.NewFlagSet("auth setup", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	for _, q := range s.required() {
		fs.StringVar(q.value, q.flag, "", "")
	}
	services, accounts := "", ""
	fs.StringVar(&services, "services", "claude,codex,antigravity", "")
	fs.StringVar(&accounts, "company-accounts", "", "")
	fs.StringVar(&s.issuer, "issuer", defaultIssuer, "")
	if err := fs.Parse(args); err != nil {
		return s, false, err
	}
	if fs.NArg() > 0 {
		return s, false, fmt.Errorf("%q is not an option; each value needs its option, such as --domain", fs.Arg(0))
	}
	s.services, s.accounts = commaList(services), commaList(accounts)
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
	if len(missing) == 0 {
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
	return s, true, nil
}

type authSetting struct{ key, value string }

// settings is what the setup writes.
func (s authSetup) settings() []authSetting {
	out := []authSetting{
		{"usage.required_claims." + domainClaim, s.domain}, {"usage.client_id", s.clientID}, {"usage.endpoint", s.endpoint},
		{"usage.issuer", s.issuer}, {"usage.services", strings.Join(s.services, ",")},
	}
	if len(s.accounts) > 0 {
		out = append(out, authSetting{"usage.company_accounts", strings.Join(s.accounts, ",")})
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
	if got := strings.Join(s.services, ","); got != "claude,codex,antigravity" {
		words = append(words, "--services "+shellWord(got))
	}
	if len(s.accounts) > 0 {
		words = append(words, "--company-accounts "+shellWord(strings.Join(s.accounts, ",")))
	}
	if s.issuer != defaultIssuer {
		words = append(words, "--issuer "+shellWord(s.issuer))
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
