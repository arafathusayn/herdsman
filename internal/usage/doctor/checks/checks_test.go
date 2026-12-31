package checks_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/usage/doctor"
	"github.com/arafathusayn/herdsman/internal/usage/doctor/checks"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
)

const (
	home      = "/home/ada/config.toml"
	collector = "https://collector.example.org/v1/PRIVATE"
	issuer    = "https://id.example.org/PRIVATE"
)

var now = time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)

// machine is one on which everything works, until a test changes it.
type machine struct {
	os       string
	settings checks.Settings
	broken   error // of the settings
	daemon   *daemonv1.UsageServiceStatusResponse
	gone     error // of the daemon
	keychain error
	answers  map[string]int // the status of each address, 200 without one
	away     error          // of every address
	provider map[string]error
	programs map[string]string // what each says to --version
	noPort   bool
}

func good() *machine {
	return &machine{os: "darwin",
		settings: checks.Settings{Path: home, Digest: "d", Enabled: true, Port: 14318, Orgs: []checks.Org{{Name: "acme", Issuer: issuer, ClientID: "c", Claims: map[string]string{"hd": "example.org"},
			Endpoints: []string{collector}, Services: []string{"claude", "codex", "antigravity"}}}},
		daemon: &daemonv1.UsageServiceStatusResponse{SettingsDigest: "d", Enabled: true, ReceiverPort: 14318, Orgs: []*daemonv1.UsageOrgStatus{{Org: "acme", SignIn: "signed_in",
			Addresses: []*daemonv1.UsageAddressStatus{{Address: collector, Waiting: 3, WaitingSince: now.Add(-23 * time.Hour).Unix(), LastSuccess: now.Add(-24 * time.Hour).Unix()}}}}},
		programs: map[string]string{"claude": "2.1.358 (Claude Code)", "codex": "codex-cli 0.180.0", "agy": "1.10.0", "jq": "", "curl": ""},
	}
}

func (m *machine) org() *daemonv1.UsageOrgStatus { return m.daemon.GetOrgs()[0] }

func (m *machine) address() *daemonv1.UsageAddressStatus { return m.org().GetAddresses()[0] }

func (m *machine) lookPath(name string) (string, error) {
	if _, ok := m.programs[name]; !ok {
		return "", errors.New("not found")
	}
	return "/bin/" + name, nil
}

func (m *machine) all() []doctor.Check {
	ask := func(context.Context) (*daemonv1.UsageServiceStatusResponse, error) { return m.daemon, m.gone }
	facts := checks.Facts{Settings: func(context.Context) (checks.Settings, error) { return m.settings, m.broken }, Daemon: ask,
		Status: "herdsman daemon status", Start: "herdsman daemon start", Note: "It replaces the file"}
	packages := checks.Packages{OS: m.os, LookPath: m.lookPath}
	return []doctor.Check{
		checks.SettingsCheck{Facts: facts},
		checks.KeychainCheck{OS: m.os, Probe: func(context.Context) error { return m.keychain }, Packages: packages},
		checks.ReceiverCheck{Facts: facts, FreePort: func() (int, error) {
			if m.noPort {
				return 0, errors.New("none")
			}
			return 14319, nil
		}},
		checks.ProviderCheck{Facts: facts, Reach: func(_ context.Context, issuer string) error { return m.provider[issuer] }},
		checks.SignInCheck{Facts: facts},
		checks.CollectorCheck{Facts: facts, Ask: func(_ context.Context, address string) (int, error) {
			if status := m.answers[address]; status != 0 {
				return status, m.away
			}
			return 200, m.away
		}},
		checks.ToolsCheck{Facts: facts, LookPath: m.lookPath, Packages: packages, Version: func(_ context.Context, program string) (string, error) { return m.programs[program], nil }},
		checks.SandboxCheck{Facts: facts, LookPath: m.lookPath},
		checks.QueueCheck{Facts: facts, Now: func() time.Time { return now }},
	}
}

func (m *machine) look(t *testing.T) []doctor.Finding {
	t.Helper()
	return doctor.Run(t.Context(), time.Minute, m.all()...)
}

func TestNothingIsInTheWay(t *testing.T) {
	m := good()
	m.settings.Containers = []string{"box"}
	m.programs["box"] = ""
	var names []string
	for _, f := range m.look(t) {
		names = append(names, f.Check)
		if f.State != doctor.OK || f.Detail == "" || f.Next != "" {
			t.Errorf("%+v", f)
		}
	}
	if got, want := slices.Compact(names), []string{"settings", "keychain", "receiver", "provider", "sign-in", "collector", "tools", "sandbox", "queue"}; !slices.Equal(got, want) {
		t.Errorf("checks %q, want %q", got, want)
	}
}

// Each failure is made on purpose, and has its own next step.
func TestEachFailureHasItsOwnNextStep(t *testing.T) {
	linux := func(change func(*machine)) func(*machine) {
		return func(m *machine) { m.os = "linux"; m.programs["dnf"] = ""; change(m) }
	}
	for name, c := range map[string]struct {
		change func(m *machine)
		check  string
		state  doctor.State
		next   string
		says   string
	}{
		"nothing is set up": {func(m *machine) { m.settings.Orgs = nil }, "settings", doctor.Failed, "herdsman auth setup", "not set up"},
		"it is off":         {func(m *machine) { m.settings.Enabled = false }, "settings", doctor.Failed, "herdsman config set usage.enabled true -c " + home, "switched off"},
		"a key is missing":  {func(m *machine) { m.settings.Orgs[0].ClientID = "" }, "settings", doctor.Failed, `"${EDITOR:-vi}" ` + home, "usage.orgs.acme has no client_id"},
		"not valid":         {func(m *machine) { m.broken = &checks.SettingsError{Path: home, Why: "unknown key"} }, "settings", doctor.Failed, `"${EDITOR:-vi}" ` + home, "unknown key"},
		"a secret": {func(m *machine) {
			m.broken = &checks.SettingsError{Path: home, Secret: true, Why: "no secret here"}
		}, "settings", doctor.Failed, `"${EDITOR:-vi}" ` + home, "replace it at the provider"},
		"in a repository": {func(m *machine) {
			m.broken = &checks.SettingsError{Path: "/a b/herdsman.config.toml", Why: "inside a Git checkout"}
		}, "settings", doctor.Failed, `"${EDITOR:-vi}" '/a b/herdsman.config.toml'`, "Git checkout"},
		"from the environment": {func(m *machine) {
			m.broken = &checks.SettingsError{Path: home, Variables: []string{"HERDSMAN_USAGE__ENABLED"}, Why: "the environment"}
		}, "settings", doctor.Failed, "unset HERDSMAN_USAGE__ENABLED", "environment"},
		"from a variable with a name of its own": {func(m *machine) {
			m.broken = &checks.SettingsError{Path: home, Variables: []string{"HERDSMAN_USAGE__ENABLED"}, Unnamed: true, Why: "the environment"}
		}, "settings", doctor.Failed, "herdsman usage doctor", "take each variable out that begins with HERDSMAN_USAGE__"},
		"the file does not open": {func(m *machine) { m.broken = checks.ErrStuck }, "settings", doctor.Failed, "herdsman usage doctor", "does not answer"},

		"macOS, locked":          {func(m *machine) { m.keychain = checks.ErrLocked }, "keychain", doctor.Failed, "security unlock-keychain", "locked"},
		"macOS, something else":  {func(m *machine) { m.keychain = errors.New("x") }, "keychain", doctor.Failed, "security default-keychain", "does not work"},
		"Linux, locked":          {linux(func(m *machine) { m.keychain = checks.ErrLocked }), "keychain", doctor.Failed, "seahorse", "locked"},
		"Linux, no secret-tool":  {linux(func(m *machine) { m.keychain = checks.ErrNoTool }), "keychain", doctor.Failed, "sudo dnf install libsecret", "secret-tool is missing"},
		"Linux, no session bus":  {linux(func(m *machine) { m.keychain = checks.ErrNoSession }), "keychain", doctor.Failed, "systemctl --user start dbus.socket", "session bus"},
		"Linux, no keyring":      {linux(func(m *machine) { m.keychain = checks.ErrNoKeyring }), "keychain", doctor.Failed, "sudo dnf install gnome-keyring", "no keyring"},
		"Linux, something else":  {linux(func(m *machine) { m.keychain = errors.New("x") }), "keychain", doctor.Failed, "busctl --user status org.freedesktop.secrets", "does not work"},
		"Linux, nobody can tell": {linux(func(m *machine) { m.keychain = checks.ErrUnknown }), "keychain", doctor.Skipped, "seahorse", "whether it is locked"},

		"macOS, no daemon":       {func(m *machine) { m.gone = checks.ErrDown }, "receiver", doctor.Failed, "herdsman daemon start", "the daemon is not running. It replaces the file"},
		"Linux, no daemon":       {linux(func(m *machine) { m.gone = checks.ErrDown }), "receiver", doctor.Failed, "herdsman daemon start", "the daemon is not running. It replaces the file"},
		"macOS, not installed":   {func(m *machine) { m.gone = checks.ErrNotInstalled }, "receiver", doctor.Failed, "herdsman daemon start", "the daemon is not installed. It replaces the file"},
		"an older daemon":        {func(m *machine) { m.gone = checks.ErrOtherVersion }, "receiver", doctor.Failed, "herdsman daemon status", "another version"},
		"a daemon with an error": {func(m *machine) { m.gone = errors.New("PRIVATE") }, "receiver", doctor.Failed, "herdsman usage status", "the command shows why"},
		"a daemon that hangs":    {func(m *machine) { m.gone = checks.ErrStuck }, "receiver", doctor.Failed, "herdsman daemon status", "does not answer"},
		"the port is taken":      {func(m *machine) { m.daemon.PortTaken, m.daemon.ReceiverPort = true, 0 }, "receiver", doctor.Failed, "herdsman config set usage.receiver_port 14319 -c " + home, "port 14318"},
		"and none is free":       {func(m *machine) { m.noPort, m.daemon.PortTaken = true, true }, "receiver", doctor.Failed, `"${EDITOR:-vi}" ` + home, "port 14318"},
		"another problem": {func(m *machine) {
			m.daemon.Problem = "the receiver cannot open its port, so nothing is reported: listen tcp"
		}, "receiver", doctor.Failed, "herdsman daemon status", "the receiver cannot open its port, so nothing is reported"},
		"other settings":       {func(m *machine) { m.daemon.SettingsDigest = "e" }, "receiver", doctor.Failed, "herdsman daemon status", "it reads them when it is restarted"},
		"a file of its own":    {func(m *machine) { m.daemon.SettingsDigest, m.settings.Named = "e", true }, "receiver", doctor.Failed, "unset HERDSMAN_CONFIG", "other usage settings"},
		"it only inspects":     {func(m *machine) { m.daemon.Inspecting, m.daemon.ReceiverPort = true, 0 }, "receiver", doctor.Failed, "herdsman daemon status", "only inspects"},
		"it moved just now":    {func(m *machine) { m.daemon.ReceiverPort = 14320 }, "receiver", doctor.Failed, "herdsman usage doctor", "port 14320"},
		"so no sign-in":        {func(m *machine) { m.daemon.SettingsDigest = "e" }, "sign-in", doctor.Skipped, "herdsman daemon status", "other usage settings"},
		"and no queue":         {func(m *machine) { m.daemon.SettingsDigest = "e" }, "queue", doctor.Skipped, "herdsman daemon status", "other usage settings"},
		"closed, nobody there": {func(m *machine) { m.daemon.ReceiverPort = 0 }, "receiver", doctor.Skipped, "herdsman auth login --org acme", "signed in"},

		"no provider":      {func(m *machine) { m.provider = map[string]error{issuer: errors.New("it does not answer")} }, "provider", doctor.Failed, "curl -sSv https://id.example.org", "does not answer"},
		"another issuer":   {func(m *machine) { m.provider = map[string]error{issuer: checks.ErrOtherIssuer} }, "provider", doctor.Failed, `"${EDITOR:-vi}" ` + home, "usage.orgs.acme.issuer"},
		"no issuer at all": {func(m *machine) { m.settings.Orgs[0].Issuer = "" }, "provider", doctor.Skipped, `"${EDITOR:-vi}" ` + home, "no provider"},
		"nobody signed in": {func(m *machine) { m.org().SignIn = "signed_out" }, "sign-in", doctor.Failed, "herdsman auth login --org acme", "nobody"},
		"it ended":         {func(m *machine) { m.org().SignIn = "ended" }, "sign-in", doctor.Failed, "herdsman auth login --org acme", "ended"},
		"the wrong domain": {func(m *machine) { m.org().SignIn, m.org().OtherSettings = "ended", true }, "sign-in", doctor.Failed, "herdsman auth login --org acme", "the sign-in does not match the provider, client or required claims, such as the domain, in the settings; sign in with an account of example.org"},
		"not compared":     {func(m *machine) { m.org().Unchecked = true }, "sign-in", doctor.Failed, "herdsman daemon status", "keychain"},
		"it left the file": {func(m *machine) { m.org().SignIn = "not_set_up" }, "sign-in", doctor.Skipped, "herdsman auth logout --org acme", "any more"},
		"it does not know": {func(m *machine) { m.gone = checks.ErrDown }, "sign-in", doctor.Skipped, "herdsman daemon start", "it gave no answer. It replaces the file"},
		"it hangs":         {func(m *machine) { m.gone = checks.ErrStuck }, "sign-in", doctor.Skipped, "herdsman daemon status", "it gave no answer"},
		"not reachable":    {func(m *machine) { m.away = errors.New("the address did not answer in time") }, "collector", doctor.Failed, "curl -sSv https://collector.example.org", "the address did not answer in time"},
		"a certificate":    {func(m *machine) { m.away = checks.ErrCertificate }, "collector", doctor.Failed, "openssl s_client -connect collector.example.org:443 -servername collector.example.org </dev/null", "shows it"},
		"identity refused": {func(m *machine) { m.address().Fix = "access" }, "collector", doctor.Failed, "herdsman usage status --org acme", "did not accept your sign-in"},
		"no token":         {func(m *machine) { m.address().Fix = "sign_in" }, "collector", doctor.Failed, "herdsman usage status --org acme", "found no sign-in"},
		"reports stopped":  {func(m *machine) { m.address().Fix, m.address().Stopped = "address", true }, "collector", doctor.Failed, `"${EDITOR:-vi}" ` + home, "entry 1 of usage.orgs.acme.endpoints"},
		"no address":       {func(m *machine) { m.settings.Orgs[0].Endpoints = nil }, "collector", doctor.Skipped, `"${EDITOR:-vi}" ` + home, "no organisation has an address"},
		"nor a queue":      {func(m *machine) { m.settings.Orgs[0].Endpoints = nil }, "queue", doctor.Skipped, `"${EDITOR:-vi}" ` + home, "no organisation has an address"},
		"a wrong address":  {func(m *machine) { m.answers = map[string]int{collector: 404} }, "collector", doctor.Failed, `"${EDITOR:-vi}" ` + home, "usage.orgs.acme.endpoints"},
		"a redirect":       {func(m *machine) { m.answers = map[string]int{collector: 302} }, "collector", doctor.Failed, `"${EDITOR:-vi}" ` + home, "status 302"},
		"busy":             {func(m *machine) { m.answers = map[string]int{collector: 503} }, "collector", doctor.Failed, "herdsman usage doctor", "few minutes"},
		"without a daemon": {func(m *machine) { m.gone = checks.ErrDown }, "collector", doctor.Skipped, "herdsman daemon start", "whether it takes your reports is not known: only the daemon knows this, and it gave no answer. It replaces the file"},
		"not asked, off":   {func(m *machine) { m.settings.Enabled = false }, "collector", doctor.Skipped, "herdsman config set usage.enabled true -c " + home, "off"},

		"no service":     {func(m *machine) { m.settings.Orgs[0].Services = nil }, "tools", doctor.Skipped, `"${EDITOR:-vi}" ` + home, "no service"},
		"no claude":      {func(m *machine) { delete(m.programs, "claude") }, "tools", doctor.Skipped, "", "claude is not installed"},
		"none at all":    {func(m *machine) { m.programs = nil }, "tools", doctor.Failed, "npm install -g @anthropic-ai/claude-code", "none of the tools"},
		"only agy, away": {func(m *machine) { m.programs, m.settings.Orgs[0].Services = nil, []string{"antigravity"} }, "tools", doctor.Failed, `"${EDITOR:-vi}" ` + home, "none of the tools"},
		"an old claude":  {func(m *machine) { m.programs["claude"] = "2.1.99 (Claude Code)" }, "tools", doctor.Failed, "claude update", "older than 2.1.358"},
		"an old codex":   {func(m *machine) { m.programs["codex"] = "codex-cli 0.99.0" }, "tools", doctor.Failed, "codex update", "older"},
		"an old agy":     {func(m *machine) { m.programs["agy"] = "1.6.3" }, "tools", doctor.Failed, "agy update", "older"},
		"no version":     {func(m *machine) { m.programs["codex"] = "help" }, "tools", doctor.Skipped, "codex --version", "version"},
		"macOS, no jq":   {func(m *machine) { delete(m.programs, "jq") }, "tools", doctor.Failed, "brew install jq", "jq is missing"},
		"agy, no jq":     {func(m *machine) { m.programs = map[string]string{"agy": "1.10.0", "curl": ""} }, "tools", doctor.Failed, "brew install jq", "jq is missing, and without it Antigravity sends no numbers"},
		"agy, no curl":   {func(m *machine) { m.programs = map[string]string{"agy": "1.10.0", "jq": ""} }, "tools", doctor.Failed, "brew install curl", "curl is missing, and without it Antigravity"},
		"Linux, no curl": {linux(func(m *machine) { delete(m.programs, "curl") }), "tools", doctor.Failed, "sudo dnf install curl", "curl is missing"},

		"no such program": {func(m *machine) { m.settings.Containers = []string{"boxx"} }, "sandbox", doctor.Failed, `"${EDITOR:-vi}" ` + home, "entry 1 of usage.sandbox_programs"},
		"one of two":      {func(m *machine) { m.settings.Containers = []string{"curl", "boxx"} }, "sandbox", doctor.Failed, `"${EDITOR:-vi}" ` + home, "entry 2 of usage.sandbox_programs"},
		"they are there":  {func(m *machine) { m.settings.Containers = []string{"curl", "jq"} }, "sandbox", doctor.OK, "", "run, but they are not counted"},
		"none is named":   {func(m *machine) {}, "sandbox", doctor.Skipped, "", "names no program"},

		"it waits too long": {func(m *machine) { m.address().WaitingSince = now.Add(-25 * time.Hour).Unix() }, "queue", doctor.Failed, "herdsman usage status --org acme", "3 reports wait"},
		"it is full":        {func(m *machine) { m.address().Full, m.address().Waiting = true, 10_000 }, "queue", doctor.Failed, "herdsman usage status --org acme", "10000 reports wait. " + doctor.QueueFull},
		"refused":           {func(m *machine) { m.address().Refused, m.address().LastRefusal = 2, "status 400" }, "queue", doctor.Failed, "herdsman usage status --org acme", "status 400"},
	} {
		m := good()
		c.change(m)
		i := slices.IndexFunc(m.look(t), func(f doctor.Finding) bool { return f.Check == c.check && f.State == c.state })
		if i < 0 {
			t.Errorf("%s: no %s %s", name, c.check, c.state)
			continue
		}
		if f := m.look(t)[i]; f.Next != c.next || !strings.Contains(f.Detail, c.says) {
			t.Errorf("%s: %+v\nwant %q, %q", name, f, c.next, c.says)
		}
		for _, f := range m.look(t) {
			if strings.Contains(f.Address+f.Detail+f.Next, "PRIVATE") {
				t.Errorf("%s: a part of an address or an error that can hold a key: %+v", name, f)
			}
			if f.State == doctor.Failed && f.Next == "" {
				t.Errorf("%s: no next step: %+v", name, f)
			}
		}
	}
}

// Each organisation and each address has a line of its own, with its name.
func TestSeveralOrganisationsAreNamed(t *testing.T) {
	m := good()
	other := m.settings.Orgs[0]
	other.Name, other.Issuer = "other", "https://login.example.net"
	other.Endpoints = []string{"https://a.example.net/x", "https://b.example.net/PRIVATE", "https://a.example.net/y"}
	m.settings.Orgs = append(m.settings.Orgs, other)
	m.provider = map[string]error{other.Issuer: errors.New("away")}
	m.daemon.Orgs = append(m.daemon.Orgs, &daemonv1.UsageOrgStatus{Org: "other", SignIn: "signed_out", Addresses: []*daemonv1.UsageAddressStatus{{Address: "https://a.example.net/x"}, {Address: "https://b.example.net/PRIVATE", Refused: 1}, {Address: "https://a.example.net/y", Refused: 2}}})
	var bad []string
	for _, f := range m.look(t) {
		if f.State != doctor.OK && f.Org != "" {
			bad = append(bad, strings.TrimSpace(f.Check+" "+f.Org+" "+f.Address))
		}
	}
	if want := []string{"provider other", "sign-in other",
		"collector other https://a.example.net (address 1)", "collector other https://b.example.net", "collector other https://a.example.net (address 3)",
		"queue other https://b.example.net", "queue other https://a.example.net (address 3)"}; !slices.Equal(bad, want) {
		t.Errorf("%q\nwant %q", bad, want)
	}
}

// Without settings, everything that needs them points to the one thing to do first.
func TestOneMissingPartIsOneFailure(t *testing.T) {
	m := good()
	m.settings = checks.Settings{Path: home}
	for _, f := range m.look(t) {
		if f.Check != "keychain" && f.Check != "receiver" && f.Next != "herdsman auth setup" || f.State == doctor.Failed && f.Check != "settings" {
			t.Errorf("%+v", f)
		}
	}
}

// A tool that is not there is no failure while another one is.
func TestOneToolIsEnough(t *testing.T) {
	m := good()
	m.programs = map[string]string{"codex": "0.180.0"} // And no jq, which codex does not need.
	if got := m.look(t); doctor.AnyFailed(got) {
		t.Errorf("%+v", got)
	}
}

// Of the claims only the domain is shown, and of a list only the place.
func TestNoValueOfTheSettingsIsShown(t *testing.T) {
	for _, claims := range []map[string]string{
		{"email": "HIDDEN@example.org", "aud": "https://a.example/HIDDEN", "pin": "HIDDEN"},
		{"hd": "HIDDEN"}, {"hd": "HIDDEN@example.org"}, {"hd": "https://a.example/HIDDEN"},
	} {
		for _, inOrder := range []bool{true, false} {
			m := good()
			m.settings.Orgs[0].Claims = claims
			m.settings.Containers = []string{"HIDDEN", "HIDDEN@example.org"}
			if inOrder {
				m.programs["HIDDEN"], m.programs["HIDDEN@example.org"] = "", ""
			} else {
				m.org().OtherSettings, m.org().SignIn = true, "ended"
			}
			for _, f := range m.look(t) {
				if strings.Contains(f.Org+f.Address+f.Detail+f.Next, "HIDDEN") {
					t.Errorf("%v: %+v", claims, f)
				}
			}
		}
	}
}

// An address that asks for a sign-in answers the empty request with 401, whoever is signed
// in here. What the person needs to know is what became of their own reports.
func TestAnAnswerIsNotYetAnAcceptance(t *testing.T) {
	const signIn, wait = "herdsman auth login --org acme", "herdsman usage status --org acme"
	took := now.Add(-24 * time.Hour).Local().Format("2006-01-02 15:04")
	for name, c := range map[string]struct {
		change func(m *machine)
		state  doctor.State
		next   string
		says   string
	}{
		"accepted":            {func(*machine) {}, doctor.OK, "", "it answers, and took a report of yours at " + took},
		"nobody is signed in": {func(m *machine) { m.org().SignIn = "signed_out" }, doctor.Failed, signIn, "it answers, but nobody is signed in"},
		"other settings": {func(m *machine) { m.org().SignIn, m.org().OtherSettings = "ended", true }, doctor.Failed, signIn,
			"it answers, but the sign-in does not match the provider, client or required claims, such as the domain, in the settings"},
		"the sign-in ended":   {func(m *machine) { m.org().SignIn = "ended" }, doctor.Failed, signIn, "it answers, but the sign-in has ended"},
		"refused, then ended": {func(m *machine) { m.org().SignIn, m.address().Fix = "ended", "access" }, doctor.Failed, signIn, "it answers, but the sign-in has ended"},
		"no new token":        {func(m *machine) { m.address().Fix = "sign_in" }, doctor.Failed, wait, "the last try found no sign-in"},
		"not compared yet":    {func(m *machine) { m.org().Unchecked = true }, doctor.Skipped, "herdsman daemon status", "keychain"},
		"no access any more":  {func(m *machine) { m.address().Fix = "access" }, doctor.Failed, wait, "did not accept your sign-in. It last took a report at " + took + ". herdsman tries again by itself, normally in about an hour"},
		"never had access":    {func(m *machine) { m.address().Fix, m.address().LastSuccess = "access", 0 }, doctor.Failed, wait, "it answers, but it did not accept your sign-in. herdsman tries again by itself, normally in about an hour"},
		"all refused": {func(m *machine) {
			m.address().LastSuccess, m.address().Refused, m.address().LastRefusal = 0, 4, "status 422"
		}, doctor.Failed, "herdsman usage status --org acme", "it answers, but the daemon knows of no report of this account that it took, and of 4 that it refused: status 422"},
		"the last try failed": {func(m *machine) { m.address().Problem = "the address did not answer in time" }, doctor.Failed, "herdsman usage doctor",
			"it answers, but the last send did not finish cleanly: the address did not answer in time; herdsman tries again by itself. It last took a report at " + took},
		"not noted": {func(m *machine) { m.address().Problem = "the answer to a report cannot be noted: disk full" }, doctor.Failed, "herdsman usage doctor",
			"did not finish cleanly: the answer to a report cannot be noted; herdsman"},
		"never got through": {func(m *machine) {
			m.address().LastSuccess, m.address().Problem = 0, "the address cannot take reports now (status 503)"
		}, doctor.Failed, "herdsman usage doctor",
			"did not finish cleanly: the address cannot take reports now; herdsman tries again by itself"},
		"a problem without a report": {func(m *machine) {
			m.address().LastSuccess, m.address().Waiting, m.address().Problem = 0, 0, "the address did not answer in time"
		}, doctor.Skipped, "herdsman usage status --org acme", "it is not known whether it accepts you; 0 reports wait"},
		"a refusal and a problem": {func(m *machine) {
			m.address().LastSuccess, m.address().Waiting, m.address().Refused, m.address().Problem = 0, 0, 1, "the address did not answer in time"
		}, doctor.Failed, "herdsman usage doctor", "the address did not answer in time"},
		"accepted and refused": {func(m *machine) { m.address().Refused, m.address().LastRefusal = 2, "status 422" }, doctor.OK, "",
			"it answers. The daemon knows of reports of this account that it took, the last one at " + took + ", and of 2 that it refused"},
		"never tried": {func(m *machine) { m.address().LastSuccess = 0 }, doctor.Skipped, "herdsman usage status --org acme",
			"it answers, but the daemon knows of no report of this account that it took or refused, so it is not known whether it accepts you; 3 reports wait"},
		"unknown to the daemon": {func(m *machine) { m.org().Addresses = nil }, doctor.Skipped, "herdsman usage status --org acme", "it is not known"},
	} {
		for _, status := range []int{200, 401, 403} {
			m := good()
			m.answers = map[string]int{collector: status}
			c.change(m)
			for _, f := range m.look(t) {
				if all := m.org().GetAddresses(); len(all) > 0 && all[0].LastSuccess == 0 && strings.Contains(f.Detail, "took a report at") {
					t.Errorf("%s: a success that there was not: %+v", name, f)
				}
				if f.Check == "collector" && (f.State != c.state || f.Next != c.next || !strings.Contains(f.Detail, c.says)) {
					t.Errorf("%s, status %d: %+v", name, status, f)
				}
			}
		}
	}
}

// Each line that leads to a new sign-in says what that deletes, when something about the own
// account waits. One that has time names the wait first, and who can help before the sign-in.
func TestTheDoctorSaysWhatANewSignInDeletes(t *testing.T) {
	const signIn, deletes = "herdsman auth login --org acme", "a new sign-in deletes the 3 reports about your own account that wait"
	for name, c := range map[string]struct {
		change func(m *machine)
		lines  map[string]string // of each check that says it, its next step
	}{
		"ended":          {func(m *machine) { m.org().SignIn, m.daemon.ReceiverPort = "ended", 0 }, map[string]string{"receiver": signIn, "sign-in": signIn, "collector": signIn}},
		"other settings": {func(m *machine) { m.org().SignIn, m.org().OtherSettings = "ended", true }, map[string]string{"sign-in": signIn, "collector": signIn}},
		"refused":        {func(m *machine) { m.address().Fix = "access" }, map[string]string{"collector": "herdsman usage status --org acme"}},
		"refused always": {func(m *machine) { m.address().Fix, m.address().LastSuccess = "access", 0 }, map[string]string{"collector": "herdsman usage status --org acme"}},
		"no new token":   {func(m *machine) { m.address().Fix = "sign_in" }, map[string]string{"collector": "herdsman usage status --org acme"}},
		"not compared":   {func(m *machine) { m.org().Unchecked = true }, nil},
		"it works":       {func(*machine) {}, nil},
	} {
		for _, waiting := range []*int64{new(int64(3)), new(int64(0)), nil} {
			m := good()
			m.org().PersonalWaiting = waiting
			c.change(m)
			for _, f := range m.look(t) {
				next, wanted := c.lines[f.Check]
				if waiting == nil || *waiting == 0 {
					wanted = false
				}
				if strings.Contains(f.Detail, deletes) != wanted || wanted && f.Next != next || !wanted && strings.Contains(f.Detail, "deletes") {
					t.Errorf("%s: %+v", name, f)
				}
				if f.Check != "collector" || !strings.HasPrefix(name, "refused") {
					continue
				}
				wait, ask, again := strings.Index(f.Detail, "tries again by itself"), strings.Index(f.Detail, "ask whoever runs it"), strings.LastIndex(f.Detail, "sign in again")
				if wait < 0 || ask < wait || again < ask {
					t.Errorf("%s: the steps are not in their order: %s", name, f.Detail)
				}
			}
		}
	}
}

// While the sign-in is not compared with the keychain the port is closed, and a new sign-in is
// not what opens it.
func TestAClosedPortWaitsForTheKeychain(t *testing.T) {
	for _, unchecked := range []bool{true, false} {
		m := good()
		m.daemon.ReceiverPort, m.org().Unchecked, m.org().PersonalWaiting = 0, unchecked, new(int64(3))
		for _, f := range m.look(t) {
			if f.Check != "receiver" {
				continue
			}
			next, detail := "herdsman auth login --org acme", "somebody is signed in"
			if unchecked {
				next, detail = "herdsman daemon status", "keychain"
			}
			if f.State != doctor.Skipped || f.Next != next || !strings.Contains(f.Detail, detail) || unchecked == strings.Contains(f.Detail, "deletes") {
				t.Errorf("unchecked %v: %+v", unchecked, f)
			}
		}
	}
}

// A list that two files make together has no one file to correct, and its places are of
// the whole list.
func TestAListOfTwoFilesNamesNoWrongPlace(t *testing.T) {
	m := good()
	m.settings.Containers = []string{"curl", "missing"}
	m.settings.Joined = map[string]bool{"usage.sandbox_programs": true, "usage.orgs.acme.endpoints": true}
	m.answers = map[string]int{collector: 404}
	seen := 0
	for range 2 {
		for _, f := range m.look(t) {
			if f.State != doctor.Failed {
				continue
			}
			seen++
			if f.Next != "" || !strings.Contains(f.Detail, "of the list that your settings and the file in HERDSMAN_CONFIG make together") {
				t.Errorf("%+v", f)
			}
		}
		m.answers, m.address().Fix = nil, "address"
	}
	if seen != 4 {
		t.Errorf("%d failures", seen)
	}
}

// Each change goes to the file that has the key, and a new key beside its neighbours.
func TestARepairGoesToTheRightFile(t *testing.T) {
	const named = "/home/ada/named.toml"
	m := good()
	m.settings.Files = map[string]string{"usage.receiver_port": named, "usage.sandbox_programs": home, "usage.orgs.acme.issuer": home, "usage.orgs.other.issuer": named}
	other := m.settings.Orgs[0]
	other.Name, other.ClientID = "other", ""
	m.settings.Orgs[0].Services = nil
	m.settings.Orgs = append(m.settings.Orgs, other)
	m.settings.Containers = []string{"missing"}
	m.daemon.PortTaken = true
	var got []string
	for _, f := range m.look(t) {
		if f.State == doctor.Failed {
			got = append(got, f.Check+" "+f.Next)
		}
	}
	want := []string{`settings "${EDITOR:-vi}" ` + home, `settings "${EDITOR:-vi}" ` + named, "receiver herdsman config set usage.receiver_port 14319 -c " + named, `sandbox "${EDITOR:-vi}" ` + home}
	if !slices.Equal(got, want) {
		t.Errorf("%q\nwant %q", got, want)
	}
}

func TestOnceAsksOneTimeAndDoesNotHang(t *testing.T) {
	asked := make(chan bool, 9)
	ask := checks.Once(time.Minute, func(context.Context) (int, error) { asked <- true; return 7, nil })
	for range 3 {
		if got, err := ask(t.Context()); got != 7 || err != nil {
			t.Errorf("%d, %v", got, err)
		}
	}
	if len(asked) != 1 {
		t.Errorf("asked %d times", len(asked))
	}
	end := make(chan struct{})
	defer close(end)
	stuck := checks.Once(10*time.Millisecond, func(context.Context) (int, error) { <-end; return 7, nil })
	for range 2 {
		if _, err := stuck(t.Context()); !errors.Is(err, checks.ErrStuck) {
			t.Errorf("%v", err)
		}
	}
	// A keychain that waits for a password is a locked one.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer cancel()
	k := checks.KeychainCheck{OS: "darwin", Probe: func(context.Context) error { <-end; return nil }}
	if got := k.Look(ctx); got[0].Next != "security unlock-keychain" {
		t.Errorf("%+v", got)
	}
}

// What the daemon and the ports say can hold a text from anywhere. Only the troubles that
// the doctor knows are shown, and of them only the part that is always the same.
func TestNoForeignTextIsShown(t *testing.T) {
	const email = "HIDDEN@example.org"
	places := map[string]func(m *machine, text string){
		"the problem of an address": func(m *machine, text string) { m.address().Problem = text },
		"without a success":         func(m *machine, text string) { m.address().Problem, m.address().LastSuccess = text, 0 },
		"the problem of the daemon": func(m *machine, text string) { m.daemon.Problem = text },
		"the advice":                func(m *machine, text string) { m.address().Advice = text },
		"the reason of a refusal":   func(m *machine, text string) { m.address().Refused, m.address().LastRefusal = 1, text },
		"of a refusal of everything": func(m *machine, text string) {
			m.address().Refused, m.address().LastRefusal, m.address().LastSuccess = 1, text, 0
		},
		"the email of the sign-in":  func(m *machine, text string) { m.org().Email = text },
		"an unknown sign-in":        func(m *machine, text string) { m.org().SignIn = text },
		"an unknown fix":            func(m *machine, text string) { m.address().Fix = text },
		"no answer of the address":  func(m *machine, text string) { m.away = errors.New(text) },
		"no answer of the provider": func(m *machine, text string) { m.provider = map[string]error{issuer: errors.New(text)} },
		"no answer of the daemon":   func(m *machine, text string) { m.gone = errors.New(text) },
		"the keychain":              func(m *machine, text string) { m.keychain = errors.New(text) },
		"the version of a tool":     func(m *machine, text string) { m.programs["claude"] = text },
	}
	for name, put := range places {
		for _, text := range []string{
			email, "status " + email, "the address did not answer in time: " + email, "there is no token for the reports: this account is not " + email,
			"the sign-in cannot be read: " + email, "the provider cannot be reached: " + email, "2.1.358 " + email,
		} {
			m := good()
			put(m, text)
			for _, f := range m.look(t) {
				if strings.Contains(f.Org+f.Address+f.Detail+f.Next, "HIDDEN") {
					t.Errorf("%s: %+v", name, f)
				}
			}
		}
	}
	m := good()
	m.address().Problem = email
	for _, f := range m.look(t) {
		if f.Check == "collector" && (f.State != doctor.Failed || f.Next != "herdsman usage status --org acme" || !strings.Contains(f.Detail, "for a reason that the command shows")) {
			t.Errorf("%+v", f)
		}
	}
}

// Settings that cannot be read, for a reason that nobody has made safe to show.
func TestAnUnknownSettingsErrorIsNotShown(t *testing.T) {
	m := good()
	m.broken = errors.New("HIDDEN@example.org")
	for _, f := range m.look(t) {
		if strings.Contains(f.Detail+f.Next, "HIDDEN") || f.Check == "settings" && (f.State != doctor.Failed || f.Next != "herdsman config show") {
			t.Errorf("%+v", f)
		}
	}
}

// An address of the provider's description is not the one in the settings.
func TestAnAddressOfTheDescriptionIsNamedAsOne(t *testing.T) {
	for text, want := range map[string]string{
		"an address in the provider's description: it has to begin with https": "an address in the provider's description is not a plain one that begins with https",
		"the provider's address: it has to begin with https":                   "it has to begin with https",
	} {
		m := good()
		m.provider = map[string]error{issuer: errors.New(text)}
		for _, f := range m.look(t) {
			if f.Check == "provider" && !strings.HasPrefix(f.Detail, want+";") {
				t.Errorf("%+v", f)
			}
		}
	}
}

// The doctor knows the troubles by the words of others. Whoever changes those words has to
// change them here too.
func TestTheKnownTroublesAreStillSaidThatWay(t *testing.T) {
	var said strings.Builder
	for _, pattern := range []string{"../../send/*.go", "../../send/otlphttp/*.go", "../../../daemon/usage*.go", "../../../identity/oidc/*.go"} {
		files, err := filepath.Glob(pattern)
		if err != nil || len(files) == 0 {
			t.Fatal(pattern, err)
		}
		for _, file := range files {
			if strings.HasSuffix(file, "_test.go") {
				continue
			}
			text, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			said.Write(text)
		}
	}
	for _, trouble := range checks.Troubles() {
		if !strings.Contains(said.String(), `"`+trouble) {
			t.Errorf("nobody says %q any more", trouble)
		}
	}
}

// Of a status the number is shown, and nothing that only looks like one.
func TestOnlyAStatusIsShownAsAReason(t *testing.T) {
	for reason, want := range map[string]string{
		"status 422": ": status 422", "status 422 for HIDDEN": ": status 422", "status": ": the command shows why", "status ": ": the command shows why",
		"status 42": ": the command shows why", "status 4915112345678": ": the command shows why", "status x422": ": the command shows why", "status ٤٢٢": ": the command shows why",
	} {
		m := good()
		m.address().Refused, m.address().LastRefusal = 1, reason
		for _, f := range m.look(t) {
			if f.Check == "queue" && !strings.HasSuffix(f.Detail, want) {
				t.Errorf("%q: %+v", reason, f)
			}
		}
	}
}
