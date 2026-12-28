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
	collector = "https://collector.example.org/v1/logs"
)

var now = time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)

// machine is one on which everything works, until a test changes it.
type machine struct {
	os       string
	settings checks.Settings
	broken   error // of the settings
	daemon   *daemonv1.UsageServiceCheckResponse
	gone     error // of the daemon
	keychain error
	provider map[string]error
	programs map[string]string // what each says to --version
	sbx      map[string]string // what it answers, by the end of its arguments
	noPort   bool
	ranMu    sync.Mutex
	ran      []string // of sbx
}

func good() *machine {
	return &machine{os: "darwin",
		settings: checks.Settings{Path: home, Enabled: true, Port: 14318, Orgs: []checks.Org{{Name: "acme", Issuer: "https://id.example.org", ClientID: "c", Claims: map[string]string{"hd": "example.org"},
			Endpoints: []string{collector}, Services: []string{"claude", "codex", "antigravity"}}}},
		daemon: &daemonv1.UsageServiceCheckResponse{Enabled: true, ReceiverPort: 14318, Orgs: []*daemonv1.UsageOrgCheck{{Org: "acme", SignIn: "signed_in",
			Addresses: []*daemonv1.UsageAddressCheck{{Address: collector, Result: "ok", Waiting: 3, WaitingSince: now.Add(-23 * time.Hour).Unix()}}}}},
		programs: map[string]string{"claude": "2.1.358 (Claude Code)", "codex": "codex-cli 0.180.0", "agy": "1.10.0", "jq": "", "curl": ""},
	}
}

func (m *machine) org() *daemonv1.UsageOrgCheck { return m.daemon.GetOrgs()[0] }

func (m *machine) address() *daemonv1.UsageAddressCheck { return m.org().GetAddresses()[0] }

func (m *machine) lookPath(name string) (string, error) {
	if _, ok := m.programs[name]; !ok {
		return "", errors.New("not found")
	}
	return "/bin/" + name, nil
}

func (m *machine) all() []doctor.Check {
	ask := func(context.Context) (*daemonv1.UsageServiceCheckResponse, error) { return m.daemon, m.gone }
	facts := checks.Facts{Settings: func(context.Context) (checks.Settings, error) { return m.settings, m.broken }, Daemon: ask, Tested: ask, Start: "herdsman daemon start"}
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
		checks.CollectorCheck{Facts: facts},
		checks.ToolsCheck{Facts: facts, LookPath: m.lookPath, Packages: packages, Version: func(_ context.Context, program string) (string, error) { return m.programs[program], nil }},
		checks.SandboxCheck{Facts: facts, LookPath: m.lookPath, Output: func(_ context.Context, program string, args ...string) (string, error) {
			line := strings.Join(args, " ")
			m.ranMu.Lock()
			m.ran = append(m.ran, program+" "+line)
			m.ranMu.Unlock()
			for end, answer := range m.sbx {
				if strings.HasSuffix(line, end) {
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
	m.sbx = map[string]string{"localhost:14318": `{"decision":"allow"}`}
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
		"a key is missing":  {func(m *machine) { m.settings.Orgs[0].ClientID = "" }, "settings", doctor.Failed, "herdsman auth setup --org acme", "client_id"},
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

		"macOS, locked":         {func(m *machine) { m.keychain = checks.ErrLocked }, "keychain", doctor.Failed, "security unlock-keychain", "locked"},
		"macOS, something else": {func(m *machine) { m.keychain = errors.New("x") }, "keychain", doctor.Failed, "security default-keychain", "does not work"},
		"Linux, locked":         {linux(func(m *machine) { m.keychain = checks.ErrLocked }), "keychain", doctor.Failed, "seahorse", "locked"},
		"Linux, no secret-tool": {linux(func(m *machine) { m.keychain = checks.ErrNoTool }), "keychain", doctor.Failed, "sudo dnf install libsecret", "secret-tool is missing"},
		"Linux, no session bus": {linux(func(m *machine) { m.keychain = checks.ErrNoSession }), "keychain", doctor.Failed, "systemctl --user start dbus.socket", "session bus"},
		"Linux, no keyring":     {linux(func(m *machine) { m.keychain = checks.ErrNoKeyring }), "keychain", doctor.Failed, "sudo dnf install gnome-keyring", "no keyring"},
		"Linux, something else": {linux(func(m *machine) { m.keychain = errors.New("x") }), "keychain", doctor.Failed, "busctl --user status org.freedesktop.secrets", "does not work"},

		"macOS, no daemon":     {func(m *machine) { m.gone = checks.ErrDown }, "receiver", doctor.Failed, "herdsman daemon start", "LaunchAgent"},
		"Linux, no daemon":     {linux(func(m *machine) { m.gone = checks.ErrDown }), "receiver", doctor.Failed, "herdsman daemon start", "systemd user unit"},
		"an older daemon":      {func(m *machine) { m.gone = checks.ErrOtherVersion }, "receiver", doctor.Failed, "herdsman daemon restart", "another version"},
		"a daemon that hangs":  {func(m *machine) { m.gone = checks.ErrStuck }, "receiver", doctor.Failed, "herdsman daemon restart", "does not answer"},
		"the port is taken":    {func(m *machine) { m.daemon.PortTaken, m.daemon.ReceiverPort = true, 0 }, "receiver", doctor.Failed, "herdsman config set usage.receiver_port 14319 -c " + home, "port 14318"},
		"and none is free":     {func(m *machine) { m.noPort, m.daemon.PortTaken = true, true }, "receiver", doctor.Failed, `"${EDITOR:-vi}" ` + home, "port 14318"},
		"another problem":      {func(m *machine) { m.daemon.Problem = "it cannot listen" }, "receiver", doctor.Failed, "herdsman daemon restart", "it cannot listen"},
		"other settings":       {func(m *machine) { m.daemon.ReceiverPort = 9 }, "receiver", doctor.Failed, "herdsman daemon restart", "other settings"},
		"closed, nobody there": {func(m *machine) { m.daemon.ReceiverPort = 0 }, "receiver", doctor.Skipped, "herdsman auth login --org acme", "signed in"},

		"no provider": {func(m *machine) {
			m.provider = map[string]error{"https://id.example.org": errors.New("it does not answer")}
		}, "provider", doctor.Failed, "curl -sS https://id.example.org/.well-known/openid-configuration", "does not answer"},
		"another issuer":    {func(m *machine) { m.provider = map[string]error{"https://id.example.org": checks.ErrOtherIssuer} }, "provider", doctor.Failed, "curl -sS https://id.example.org/.well-known/openid-configuration", "usage.orgs.acme.issuer"},
		"no issuer at all":  {func(m *machine) { m.settings.Orgs[0].Issuer = "" }, "provider", doctor.Skipped, "herdsman auth setup --org acme", "no provider"},
		"nobody signed in":  {func(m *machine) { m.org().SignIn = "signed_out" }, "sign-in", doctor.Failed, "herdsman auth login --org acme", "nobody"},
		"it ended":          {func(m *machine) { m.org().SignIn = "ended" }, "sign-in", doctor.Failed, "herdsman auth login --org acme", "ended"},
		"the wrong domain":  {func(m *machine) { m.org().SignIn, m.org().OtherSettings = "ended", true }, "sign-in", doctor.Failed, "herdsman auth login --org acme", "an account of example.org"},
		"not compared":      {func(m *machine) { m.org().Unchecked = true }, "sign-in", doctor.Failed, "herdsman daemon restart", "keychain"},
		"it left the file":  {func(m *machine) { m.org().SignIn = "not_set_up" }, "sign-in", doctor.Skipped, "herdsman auth logout --org acme", "any more"},
		"it does not know":  {func(m *machine) { m.gone = checks.ErrDown }, "sign-in", doctor.Skipped, "herdsman daemon start", "only the daemon"},
		"not reachable":     {func(m *machine) { m.address().Result, m.address().Detail = "connection", "no answer" }, "collector", doctor.Failed, "curl -sSv " + collector, "no answer"},
		"a certificate":     {func(m *machine) { m.address().Result = "certificate" }, "collector", doctor.Failed, "openssl s_client -connect collector.example.org:443 -servername collector.example.org </dev/null", "shows it"},
		"identity refused":  {func(m *machine) { m.address().Result = "access" }, "collector", doctor.Failed, "herdsman auth login --org acme", "whoever runs"},
		"no token":          {func(m *machine) { m.address().Result = "sign_in" }, "collector", doctor.Failed, "herdsman auth login --org acme", ""},
		"a wrong address":   {func(m *machine) { m.address().Result = "address" }, "collector", doctor.Failed, `"${EDITOR:-vi}" ` + home, "usage.orgs.acme.endpoints"},
		"busy":              {func(m *machine) { m.address().Result = "later" }, "collector", doctor.Failed, "herdsman usage doctor", "few minutes"},
		"not agreed":        {func(m *machine) { m.address().Result, m.address().Service = "not_agreed", "claude" }, "collector", doctor.Skipped, "herdsman usage personal on claude --org acme", "yes"},
		"not tested, out":   {func(m *machine) { m.address().Result, m.org().SignIn = "off", "ended" }, "collector", doctor.Skipped, "herdsman auth login --org acme", "not tested"},
		"not tested, off":   {func(m *machine) { m.address().Result, m.settings.Enabled = "off", false }, "collector", doctor.Skipped, "herdsman config set usage.enabled true -c " + home, "not tested"},
		"not tested, moved": {func(m *machine) { m.address().Result = "off" }, "collector", doctor.Skipped, "herdsman usage doctor", "not tested"},

		"no claude":      {func(m *machine) { delete(m.programs, "claude") }, "tools", doctor.Failed, "npm install -g @anthropic-ai/claude-code", "claude is missing"},
		"no codex":       {func(m *machine) { delete(m.programs, "codex") }, "tools", doctor.Failed, "npm install -g @openai/codex", "codex is missing"},
		"no agy":         {func(m *machine) { delete(m.programs, "agy") }, "tools", doctor.Failed, "herdsman config set usage.orgs.acme.services claude,codex -c " + home, "agy is missing"},
		"an old claude":  {func(m *machine) { m.programs["claude"] = "2.1.99 (Claude Code)" }, "tools", doctor.Failed, "claude update", "older than 2.1.358"},
		"an old codex":   {func(m *machine) { m.programs["codex"] = "codex-cli 0.99.0" }, "tools", doctor.Failed, "codex update", "older"},
		"an old agy":     {func(m *machine) { m.programs["agy"] = "1.6.3" }, "tools", doctor.Failed, "agy update", "older"},
		"no version":     {func(m *machine) { m.programs["codex"] = "help" }, "tools", doctor.Skipped, "codex --version", "version"},
		"macOS, no jq":   {func(m *machine) { delete(m.programs, "jq") }, "tools", doctor.Failed, "brew install jq", "jq is missing"},
		"Linux, no curl": {linux(func(m *machine) { delete(m.programs, "curl") }), "tools", doctor.Failed, "sudo dnf install curl", "curl is missing"},

		"no such program": {func(m *machine) { m.settings.Containers = []string{"boxx"} }, "sandbox", doctor.Failed, "herdsman config unset usage.sandbox_programs -c " + home, "boxx"},
		"one of two":      {func(m *machine) { m.settings.Containers = []string{"boxx", "curl"} }, "sandbox", doctor.Failed, "herdsman config set usage.sandbox_programs curl -c " + home, "boxx"},
		"no rule for one": {func(m *machine) {
			m.settings.Containers, m.programs["sbx"] = []string{"sbx"}, ""
			m.sbx = map[string]string{"--json localhost:14318": `{"allowed":false}`, "ls --quiet": "work\nplay\n", "--sandbox work localhost:14318": `{"allowed":true}`, "--sandbox play localhost:14318": `{"allowed":false}`}
		}, "sandbox", doctor.Failed, "sbx policy allow network --sandbox play localhost:14318", "play"},
		"no rule, no sandbox": {func(m *machine) {
			m.settings.Containers, m.programs["sbx"] = []string{"sbx"}, ""
			m.sbx = map[string]string{"localhost:14318": `{"decision":"deny"}`, "ls --quiet": ""}
		}, "sandbox", doctor.Failed, "sbx policy allow network localhost:14318", "no rule"},
		"sbx is unclear": {func(m *machine) {
			m.settings.Containers, m.programs["sbx"] = []string{"sbx"}, ""
			m.sbx = map[string]string{"localhost:14318": "blocked?"}
		}, "sandbox", doctor.Skipped, "sbx policy check network localhost:14318", "plainly"},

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
	m.settings.Orgs = append(m.settings.Orgs, other)
	m.provider = map[string]error{other.Issuer: errors.New("away")}
	m.daemon.Orgs = append(m.daemon.Orgs, &daemonv1.UsageOrgCheck{Org: "other", SignIn: "signed_out", Addresses: []*daemonv1.UsageAddressCheck{{Address: "https://a.example.net"}, {Address: "https://b.example.net"}}})
	var bad []string
	for _, f := range m.look(t) {
		if f.State != doctor.OK && f.Org != "" {
			bad = append(bad, strings.TrimSpace(f.Check+" "+f.Org+" "+f.Address))
		}
	}
	if want := []string{"provider other", "sign-in other", "collector other https://a.example.net", "collector other https://b.example.net"}; !slices.Equal(bad, want) {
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

func TestNoEmailOfTheSettingsIsShown(t *testing.T) {
	m := good()
	m.settings.Orgs[0].Claims = map[string]string{"email": "ada@example.org"}
	for _, f := range m.look(t) {
		if strings.Contains(f.Detail+f.Next, "ada@") {
			t.Errorf("%+v", f)
		}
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
