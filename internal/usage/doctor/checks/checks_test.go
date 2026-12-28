package checks_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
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
	sbx      map[string]string // what it answers, by the end of its arguments
	noPort   bool
	ranMu    sync.Mutex
	ran      []string // of sbx
}

func good() *machine {
	return &machine{os: "darwin",
		settings: checks.Settings{Path: home, Digest: "d", Enabled: true, Port: 14318, Orgs: []checks.Org{{Name: "acme", Issuer: issuer, ClientID: "c", Claims: map[string]string{"hd": "example.org"},
			Endpoints: []string{collector}, Services: []string{"claude", "codex", "antigravity"}}}},
		daemon: &daemonv1.UsageServiceStatusResponse{SettingsDigest: "d", Enabled: true, ReceiverPort: 14318, Orgs: []*daemonv1.UsageOrgStatus{{Org: "acme", SignIn: "signed_in",
			Addresses: []*daemonv1.UsageAddressStatus{{Address: collector, Waiting: 3, WaitingSince: now.Add(-23 * time.Hour).Unix()}}}}},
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
	facts := checks.Facts{Settings: func(context.Context) (checks.Settings, error) { return m.settings, m.broken }, Daemon: ask}
	packages := checks.Packages{OS: m.os, LookPath: m.lookPath}
	return []doctor.Check{
		checks.SettingsCheck{Facts: facts},
		checks.KeychainCheck{OS: m.os, Probe: func(context.Context) error { return m.keychain }, Packages: packages},
		checks.ReceiverCheck{Facts: facts, OS: m.os, FreePort: func() (int, error) {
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
		checks.SandboxCheck{Facts: facts, LookPath: m.lookPath, Output: func(_ context.Context, program string, args ...string) (string, error) {
			line := strings.Join(args, " ")
			m.ranMu.Lock()
			m.ran = append(m.ran, program+" "+line)
			m.ranMu.Unlock()
			for end, answer := range m.sbx {
				if strings.HasSuffix(line, end) {
					if strings.HasPrefix(answer, "error ") {
						return strings.TrimPrefix(answer, "error "), errors.New("exit status 1")
					}
					return answer, nil
				}
			}
			return "", errors.New("no answer")
		}},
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
	m.programs["box"], m.programs["sbx"] = "", ""
	m.sbx = map[string]string{"localhost:14318": `{"decision":"allow"}`, "ls --quiet": "work"}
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
	sbx := func(says map[string]string) func(*machine) {
		return func(m *machine) {
			m.settings.Containers, m.programs["sbx"], m.sbx = []string{"sbx"}, "", says
		}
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
		"not valid":         {func(m *machine) { m.broken = &checks.SettingsError{Path: home, Err: errors.New("unknown key")} }, "settings", doctor.Failed, `"${EDITOR:-vi}" ` + home, "unknown key"},
		"a secret": {func(m *machine) {
			m.broken = &checks.SettingsError{Path: home, Secret: true, Err: errors.New("no secret here")}
		}, "settings", doctor.Failed, `"${EDITOR:-vi}" ` + home, "replace it at the provider"},
		"in a repository": {func(m *machine) {
			m.broken = &checks.SettingsError{Path: "/a b/herdsman.config.toml", Err: errors.New("inside a Git checkout")}
		}, "settings", doctor.Failed, `"${EDITOR:-vi}" '/a b/herdsman.config.toml'`, "Git checkout"},
		"from the environment": {func(m *machine) {
			m.broken = &checks.SettingsError{Path: home, Variables: []string{"HERDSMAN_USAGE__ENABLED"}, Err: errors.New("the environment")}
		}, "settings", doctor.Failed, "unset HERDSMAN_USAGE__ENABLED", "environment"},
		"the file does not open": {func(m *machine) { m.broken = checks.ErrStuck }, "settings", doctor.Failed, "herdsman usage doctor", "does not answer"},

		"macOS, locked":          {func(m *machine) { m.keychain = checks.ErrLocked }, "keychain", doctor.Failed, "security unlock-keychain", "locked"},
		"macOS, something else":  {func(m *machine) { m.keychain = errors.New("x") }, "keychain", doctor.Failed, "security default-keychain", "does not work"},
		"Linux, locked":          {linux(func(m *machine) { m.keychain = checks.ErrLocked }), "keychain", doctor.Failed, "seahorse", "locked"},
		"Linux, no secret-tool":  {linux(func(m *machine) { m.keychain = checks.ErrNoTool }), "keychain", doctor.Failed, "sudo dnf install libsecret", "secret-tool is missing"},
		"Linux, no session bus":  {linux(func(m *machine) { m.keychain = checks.ErrNoSession }), "keychain", doctor.Failed, "systemctl --user start dbus.socket", "session bus"},
		"Linux, no keyring":      {linux(func(m *machine) { m.keychain = checks.ErrNoKeyring }), "keychain", doctor.Failed, "sudo dnf install gnome-keyring", "no keyring"},
		"Linux, something else":  {linux(func(m *machine) { m.keychain = errors.New("x") }), "keychain", doctor.Failed, "busctl --user status org.freedesktop.secrets", "does not work"},
		"Linux, nobody can tell": {linux(func(m *machine) { m.keychain = checks.ErrUnknown }), "keychain", doctor.Skipped, "seahorse", "whether it is locked"},

		"macOS, no daemon":       {func(m *machine) { m.gone = checks.ErrDown }, "receiver", doctor.Failed, "herdsman daemon start", "LaunchAgent"},
		"Linux, no daemon":       {linux(func(m *machine) { m.gone = checks.ErrDown }), "receiver", doctor.Failed, "herdsman daemon start", "systemd user unit"},
		"macOS, not installed":   {func(m *machine) { m.gone = checks.ErrNotInstalled }, "receiver", doctor.Failed, "herdsman daemon install", "LaunchAgent"},
		"an older daemon":        {func(m *machine) { m.gone = checks.ErrOtherVersion }, "receiver", doctor.Failed, "herdsman daemon restart", "another version"},
		"a daemon with an error": {func(m *machine) { m.gone = errors.New("PRIVATE") }, "receiver", doctor.Failed, "herdsman usage status", "the command shows why"},
		"a daemon that hangs":    {func(m *machine) { m.gone = checks.ErrStuck }, "receiver", doctor.Failed, "herdsman daemon restart", "does not answer"},
		"the port is taken":      {func(m *machine) { m.daemon.PortTaken, m.daemon.ReceiverPort = true, 0 }, "receiver", doctor.Failed, "herdsman config set usage.receiver_port 14319 -c " + home, "port 14318"},
		"and none is free":       {func(m *machine) { m.noPort, m.daemon.PortTaken = true, true }, "receiver", doctor.Failed, `"${EDITOR:-vi}" ` + home, "port 14318"},
		"another problem":        {func(m *machine) { m.daemon.Problem = "it cannot listen" }, "receiver", doctor.Failed, "herdsman daemon restart", "it cannot listen"},
		"other settings":         {func(m *machine) { m.daemon.SettingsDigest = "e" }, "receiver", doctor.Failed, "herdsman daemon restart", "other usage settings"},
		"a file of its own":      {func(m *machine) { m.daemon.SettingsDigest, m.settings.Named = "e", true }, "receiver", doctor.Failed, "unset HERDSMAN_CONFIG", "other usage settings"},
		"it only inspects":       {func(m *machine) { m.daemon.Inspecting, m.daemon.ReceiverPort = true, 0 }, "receiver", doctor.Failed, "herdsman daemon restart", "only inspects"},
		"it moved just now":      {func(m *machine) { m.daemon.ReceiverPort = 14320 }, "receiver", doctor.Failed, "herdsman usage doctor", "port 14320"},
		"so no sign-in":          {func(m *machine) { m.daemon.SettingsDigest = "e" }, "sign-in", doctor.Skipped, "herdsman daemon restart", "other usage settings"},
		"and no queue":           {func(m *machine) { m.daemon.SettingsDigest = "e" }, "queue", doctor.Skipped, "herdsman daemon restart", "other usage settings"},
		"closed, nobody there":   {func(m *machine) { m.daemon.ReceiverPort = 0 }, "receiver", doctor.Skipped, "herdsman auth login --org acme", "signed in"},

		"no provider":      {func(m *machine) { m.provider = map[string]error{issuer: errors.New("it does not answer")} }, "provider", doctor.Failed, "curl -sSv https://id.example.org", "does not answer"},
		"another issuer":   {func(m *machine) { m.provider = map[string]error{issuer: checks.ErrOtherIssuer} }, "provider", doctor.Failed, `"${EDITOR:-vi}" ` + home, "usage.orgs.acme.issuer"},
		"no issuer at all": {func(m *machine) { m.settings.Orgs[0].Issuer = "" }, "provider", doctor.Skipped, `"${EDITOR:-vi}" ` + home, "no provider"},
		"nobody signed in": {func(m *machine) { m.org().SignIn = "signed_out" }, "sign-in", doctor.Failed, "herdsman auth login --org acme", "nobody"},
		"it ended":         {func(m *machine) { m.org().SignIn = "ended" }, "sign-in", doctor.Failed, "herdsman auth login --org acme", "ended"},
		"the wrong domain": {func(m *machine) { m.org().SignIn, m.org().OtherSettings = "ended", true }, "sign-in", doctor.Failed, "herdsman auth login --org acme", "an account of example.org"},
		"not compared":     {func(m *machine) { m.org().Unchecked = true }, "sign-in", doctor.Failed, "herdsman daemon restart", "keychain"},
		"it left the file": {func(m *machine) { m.org().SignIn = "not_set_up" }, "sign-in", doctor.Skipped, "herdsman auth logout --org acme", "any more"},
		"it does not know": {func(m *machine) { m.gone = checks.ErrDown }, "sign-in", doctor.Skipped, "herdsman daemon start", "only the daemon"},
		"not reachable":    {func(m *machine) { m.away = errors.New("no answer in time") }, "collector", doctor.Failed, "curl -sSv https://collector.example.org", "no answer in time"},
		"a certificate":    {func(m *machine) { m.away = checks.ErrCertificate }, "collector", doctor.Failed, "openssl s_client -connect collector.example.org:443 -servername collector.example.org </dev/null", "shows it"},
		"identity refused": {func(m *machine) { m.address().Fix = "access" }, "collector", doctor.Failed, "herdsman auth login --org acme", "whoever runs"},
		"no token":         {func(m *machine) { m.address().Fix = "sign_in" }, "collector", doctor.Failed, "herdsman auth login --org acme", "not accepted"},
		"reports stopped":  {func(m *machine) { m.address().Fix, m.address().Stopped = "address", true }, "collector", doctor.Failed, `"${EDITOR:-vi}" ` + home, "entry 1 of usage.orgs.acme.endpoints"},
		"no address":       {func(m *machine) { m.settings.Orgs[0].Endpoints = nil }, "collector", doctor.Skipped, `"${EDITOR:-vi}" ` + home, "no organisation has an address"},
		"nor a queue":      {func(m *machine) { m.settings.Orgs[0].Endpoints = nil }, "queue", doctor.Skipped, `"${EDITOR:-vi}" ` + home, "no organisation has an address"},
		"a wrong address":  {func(m *machine) { m.answers = map[string]int{collector: 404} }, "collector", doctor.Failed, `"${EDITOR:-vi}" ` + home, "usage.orgs.acme.endpoints"},
		"a redirect":       {func(m *machine) { m.answers = map[string]int{collector: 302} }, "collector", doctor.Failed, `"${EDITOR:-vi}" ` + home, "status 302"},
		"busy":             {func(m *machine) { m.answers = map[string]int{collector: 503} }, "collector", doctor.Failed, "herdsman usage doctor", "few minutes"},
		"401 is an answer": {func(m *machine) { m.answers = map[string]int{collector: 401} }, "collector", doctor.OK, "", "it answers"},
		"403 is an answer": {func(m *machine) { m.answers = map[string]int{collector: 403} }, "collector", doctor.OK, "", "it answers"},
		"without a daemon": {func(m *machine) { m.gone = checks.ErrDown }, "collector", doctor.OK, "", "it answers"},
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
		"Linux, no curl": {linux(func(m *machine) { delete(m.programs, "curl") }), "tools", doctor.Failed, "sudo dnf install curl", "curl is missing"},

		"no such program": {func(m *machine) { m.settings.Containers = []string{"boxx"} }, "sandbox", doctor.Failed, `"${EDITOR:-vi}" ` + home, "entry 1 of usage.sandbox_programs"},
		"one of two":      {func(m *machine) { m.settings.Containers = []string{"curl", "boxx"} }, "sandbox", doctor.Failed, `"${EDITOR:-vi}" ` + home, "entry 2 of usage.sandbox_programs"},
		"no rule for one": {sbx(map[string]string{"ls --quiet": "work\nplay\n", "--sandbox work localhost:14318": `{"allowed":true}`, "--sandbox play localhost:14318": `error {"allowed":false}`}),
			"sandbox", doctor.Failed, "sbx policy allow network --sandbox play localhost:14318", "play"},
		"no sandbox":     {sbx(map[string]string{"ls --quiet": ""}), "sandbox", doctor.Skipped, "sbx ls", "no sandbox now"},
		"no list":        {sbx(map[string]string{"ls --quiet": "error work"}), "sandbox", doctor.Skipped, "sbx ls", "did not list"},
		"no names":       {sbx(map[string]string{"ls --quiet": "Error: sign in"}), "sandbox", doctor.Skipped, "sbx ls", "did not list"},
		"sbx is unclear": {sbx(map[string]string{"ls --quiet": "work", "localhost:14318": "blocked?"}), "sandbox", doctor.Skipped, "sbx policy check network --sandbox work localhost:14318", "plainly"},

		"it waits too long": {func(m *machine) { m.address().WaitingSince = now.Add(-25 * time.Hour).Unix() }, "queue", doctor.Failed, "herdsman usage status --org acme", "3 reports wait"},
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
		for _, line := range m.ran {
			if strings.Contains(line, "allow") {
				t.Errorf("%s: it ran %s", name, line)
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
	if want := []string{"provider other", "sign-in other", "queue other https://b.example.net", "queue other https://a.example.net (address 3)"}; !slices.Equal(bad, want) {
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
	m.programs = map[string]string{"codex": "0.180.0"} // And no jq, which only claude needs.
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
