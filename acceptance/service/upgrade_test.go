//go:build acceptance

package service

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/acceptance/internal/account"
	"github.com/arafathusayn/herdsman/acceptance/internal/pty"
	"github.com/arafathusayn/herdsman/internal/agenttest"
	"github.com/arafathusayn/herdsman/internal/herdr/herdrtest"
	"github.com/arafathusayn/herdsman/internal/update"
)

const (
	// published is the latest published release, which the gate upgrades from.
	published = "0.8.0"
	// checkout is the version of the binary built from this checkout. It is
	// above every release, as a build without a version counts as older.
	checkout = "999.0.0"

	releases = "https://github.com/arafathusayn/herdsman/releases/download/v"

	adjutant     = "harbor-adjutant"
	orchestrator = "harbor-orchestrator"
	letter       = "written before the upgrade"
	draft        = "not committed"
)

// The daemon as a service, from the published release to this checkout, on a
// throwaway account.
func TestTheServiceSurvivesAnUpgrade(t *testing.T) {
	acct, err := account.Current(runtime.GOOS)
	if err != nil {
		t.Fatal(err)
	}
	// Before anything else: what follows is not undone on a person's account.
	if err := acct.Disposable(); err != nil {
		t.Fatal(err)
	}
	m := newMachine(t, acct)

	m.byLink(published)
	m.must("daemon", "install")
	m.serves(published, 0)
	m.work()
	before := m.view()
	m.must("daemon", "stop")
	saved := filepath.Join(m.root, "saved")
	m.copy(acct.PrivateHome(), saved)
	m.must("daemon", "start")

	// The link moves, as Homebrew's does.
	m.upgrade(m.byLink)
	m.setup()
	m.same("after the link moved", before)
	m.readLetter()

	// The same upgrade once more, with the file itself replaced.
	m.must("daemon", "uninstall")
	m.remove(acct.PrivateHome())
	m.copy(saved, acct.PrivateHome())
	m.byFile(published)
	m.must("daemon", "install")
	m.setup()
	m.upgrade(m.byFile)
	m.setup()
	m.same("after the file was replaced", before)

	// The service file that this checkout writes.
	m.must("daemon", "install")
	last := m.serves(checkout, 0)
	for range crashes() {
		last = m.crash(checkout, last)
	}
	m.same("after the crashes", before)

	m.must("daemon", "stop")
	m.stays("stopped", func(s account.Service) bool { return s.PID == 0 && !s.Enabled })
	if out, code := m.herdsman("daemon", "status"); code != 1 || !strings.Contains(out, "daemon down") {
		t.Fatalf("status of a stopped daemon: exit %d: %s", code, out)
	}
	m.must("daemon", "start")
	last = m.serves(checkout, last)
	m.must("daemon", "restart")
	m.serves(checkout, last)
	m.same("after stop, start and restart", before)
	m.readLetter()

	m.must("daemon", "uninstall")
	m.stays("uninstalled", func(s account.Service) bool { return !s.Known && s.PID == 0 })
	if _, err := os.Lstat(acct.UnitFile()); !os.IsNotExist(err) {
		t.Fatalf("the service file after uninstall: %v", err)
	}
}

// crashes is how often in a row the daemon is killed. systemd starts it again
// at once and by default would give up on the sixth start within ten seconds.
// launchd waits until ten seconds after the last start, so fewer have to do.
func crashes() int {
	if runtime.GOOS == "darwin" {
		return 3
	}
	return 8
}

// back is how long the service manager may take to bring the daemon back.
func back() time.Duration {
	if runtime.GOOS == "darwin" {
		return 30 * time.Second
	}
	return 10 * time.Second
}

type machine struct {
	t        *testing.T
	acct     account.Account
	root     string
	bin      string // first on PATH, holds the herdsman that a person calls
	link     string
	path     string
	socket   string
	repo     string
	tree     string
	versions map[string]string // version to the binary's file
}

func newMachine(t *testing.T, acct account.Account) *machine {
	t.Helper()
	root, err := os.MkdirTemp("", "svc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	if root, err = filepath.EvalSymlinks(root); err != nil {
		t.Fatal(err)
	}
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	m := &machine{t: t, acct: acct, root: root, bin: filepath.Join(root, "bin"), repo: filepath.Join(root, "app"), versions: map[string]string{}}
	m.link = filepath.Join(m.bin, "herdsman")
	m.path = strings.Join([]string{m.bin, filepath.Dir(git), "/usr/bin", "/bin", "/usr/sbin", "/sbin"}, ":")
	for _, dir := range []string{m.bin, m.repo} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, tool := range []string{"gh", "claude", "codex", "herdr"} {
		m.write(filepath.Join(m.bin, tool), "#!/bin/sh\nexit 0\n", 0o755)
	}
	for _, version := range []string{published, checkout} {
		dir := filepath.Join(root, version)
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		m.versions[version] = filepath.Join(dir, "herdsman")
	}
	m.write(m.versions[published], string(release(t)), 0o755)
	build := exec.Command("go", "build", "-ldflags", "-X main.version="+checkout, "-o", m.versions[checkout], "github.com/arafathusayn/herdsman/cmd/herdsman")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	srv := herdrtest.Start(t)
	m.socket = filepath.Join(acct.Home, ".config", "herdr", "herdr.sock")
	fix := herdrtest.Serve(srv)
	for _, name := range []string{adjutant, orchestrator} {
		fix.SetAgent(name, herdrtest.Agent(name, "session-"+name))
	}
	// The service has no HERDR_SOCKET_PATH, so Herdr is where it always is.
	if err := os.MkdirAll(filepath.Dir(m.socket), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(srv.Socket, m.socket); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.cleanup)
	return m
}

// cleanup leaves the account as Disposable found it.
func (m *machine) cleanup() {
	if m.t.Failed() {
		log, _ := os.ReadFile(filepath.Join(m.acct.PrivateHome(), "daemon", "daemon.log"))
		lines := strings.Split(strings.TrimSpace(string(log)), "\n")
		service, err := m.acct.Service()
		m.t.Logf("the service: %+v %v; the end of the daemon's log:\n%s", service, err, strings.Join(lines[max(0, len(lines)-10):], "\n"))
	}
	if out, code := m.herdsman("daemon", "uninstall"); code != 0 {
		m.t.Errorf("uninstall at the end: exit %d: %s", code, out)
	}
	for _, path := range []string{m.acct.PrivateHome(), m.acct.LockFile(), m.socket} {
		if err := os.RemoveAll(path); err != nil {
			m.t.Error(err)
		}
	}
}

// release is the published binary, checked the way herdsman update does.
func release(t *testing.T) []byte {
	t.Helper()
	keys, err := update.TrustedKeys()
	if err != nil {
		t.Fatal(err)
	}
	list := fetch(t, "checksums.txt")
	if err := update.VerifySignature(keys, list, fetch(t, "checksums.txt.sig")); err != nil {
		t.Fatal(err)
	}
	sums, err := update.ParseChecksums(list)
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("herdsman_%s_%s_%s.tar.gz", published, runtime.GOOS, runtime.GOARCH)
	archive := fetch(t, name)
	if err := update.VerifyArchive(sums, name, archive); err != nil {
		t.Fatal(err)
	}
	binary, err := update.ExtractBinary(archive, 1<<30)
	if err != nil {
		t.Fatal(err)
	}
	return binary
}

func fetch(t *testing.T, name string) []byte {
	t.Helper()
	client := http.Client{Timeout: time.Minute}
	var last error
	for range 3 {
		var body []byte
		res, err := client.Get(releases + published + "/" + name)
		if err == nil {
			body, err = io.ReadAll(res.Body)
			res.Body.Close()
			if err == nil && res.StatusCode == http.StatusOK {
				return body
			}
			err = fmt.Errorf("%s: %s %v", name, res.Status, err)
		}
		last = err
		time.Sleep(2 * time.Second)
	}
	t.Fatalf("download the published release: %v", last)
	return nil
}

func (m *machine) write(path, text string, mode os.FileMode) {
	m.t.Helper()
	if err := os.WriteFile(path, []byte(text), mode); err != nil {
		m.t.Fatal(err)
	}
}

func (m *machine) copy(from, to string) {
	m.t.Helper()
	if out, err := exec.Command("cp", "-Rp", from, to).CombinedOutput(); err != nil {
		m.t.Fatalf("copy: %v\n%s", err, out)
	}
}

func (m *machine) remove(dir string) {
	m.t.Helper()
	if err := os.RemoveAll(dir); err != nil {
		m.t.Fatal(err)
	}
}

// byLink puts a version in place by moving the link.
func (m *machine) byLink(version string) {
	m.t.Helper()
	if err := os.Symlink(m.versions[version], m.link+".new"); err != nil {
		m.t.Fatal(err)
	}
	m.put()
}

// byFile puts a version in place by replacing the file.
func (m *machine) byFile(version string) {
	m.t.Helper()
	m.copy(m.versions[version], m.link+".new")
	m.put()
}

func (m *machine) put() {
	m.t.Helper()
	if err := os.Rename(m.link+".new", m.link); err != nil {
		m.t.Fatal(err)
	}
}

// command is herdsman as a person types it: found on PATH, with the account's
// own home.
func (m *machine) command(env []string, args ...string) *exec.Cmd {
	cmd := exec.Command(m.link, args...)
	cmd.Args[0] = "herdsman"
	cmd.Dir = m.repo
	cmd.Env = append([]string{"HOME=" + m.acct.Home, "PATH=" + m.path, "TMPDIR=" + os.TempDir(),
		"XDG_RUNTIME_DIR=" + os.Getenv("XDG_RUNTIME_DIR")}, append(agenttest.GitSettings(), env...)...)
	return cmd
}

// herdsman returns what the command printed and its exit code.
func (m *machine) herdsman(args ...string) (string, int) { return m.as(nil, args...) }

func (m *machine) as(env []string, args ...string) (string, int) {
	cmd := m.command(env, args...)
	out, _ := cmd.CombinedOutput()
	return string(out), cmd.ProcessState.ExitCode()
}

func (m *machine) must(args ...string) string { m.t.Helper(); return m.mustAs(nil, args...) }

func (m *machine) mustAs(env []string, args ...string) string {
	m.t.Helper()
	cmd := m.command(env, args...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		m.t.Fatalf("herdsman %s: %v\n%s%s", strings.Join(args, " "), err, out, stderr.String())
	}
	return string(out)
}

// decode runs a command with --json and reads its answer.
func (m *machine) decode(into any, args ...string) {
	m.t.Helper()
	out := m.must(append(args, "--json")...)
	if err := json.Unmarshal([]byte(out), into); err != nil {
		m.t.Fatalf("herdsman %s: %v\n%s", strings.Join(args, " "), err, out)
	}
}

func (m *machine) service() account.Service {
	m.t.Helper()
	s, err := m.acct.Service()
	if err != nil {
		m.t.Fatal(err)
	}
	return s
}

// serves waits until the service manager runs one daemon of this version that
// answers, in another process than the last one, and returns its process.
func (m *machine) serves(version string, last int) int {
	m.t.Helper()
	start := time.Now()
	for {
		s := m.service()
		out, _ := m.herdsman("daemon", "status", "--json")
		var status struct {
			Daemon struct {
				PID     int    `json:"pid"`
				Version string `json:"version"`
			} `json:"daemon"`
		}
		_ = json.Unmarshal([]byte(out), &status)
		if s.Enabled && s.PID > 1 && s.PID != last && status.Daemon.PID == s.PID && status.Daemon.Version == version && slices.Equal(m.daemons(), []int{s.PID}) {
			return s.PID
		}
		if time.Since(start) > back() {
			m.t.Fatalf("no daemon of version %s after %s (the last one was %d): the service is %+v, these daemons run: %v; status: %s", version, back(), last, s, m.daemons(), out)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

var daemonLine = regexp.MustCompile(`(?m)^\s*(\d+)\s+\S*herdsman daemon run( |$)`)

// daemons are the processes of every daemon on the machine.
func (m *machine) daemons() []int {
	m.t.Helper()
	out, err := exec.Command("ps", "-axww", "-o", "pid=,args=").Output()
	if err != nil {
		m.t.Fatal(err)
	}
	var pids []int
	for _, match := range daemonLine.FindAllStringSubmatch(string(out), -1) {
		var pid int
		_, _ = fmt.Sscan(match[1], &pid)
		pids = append(pids, pid)
	}
	return pids
}

// crash kills the daemon and waits for the next one.
func (m *machine) crash(version string, pid int) int {
	m.t.Helper()
	start := time.Now()
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		m.t.Fatal(err)
	}
	next := m.serves(version, pid)
	m.t.Logf("killed %d; %d answered after %s", pid, next, time.Since(start).Round(100*time.Millisecond))
	return next
}

// stays checks that the last daemon ends, and that none runs either after the
// time in which the service manager would have started one again.
func (m *machine) stays(what string, want func(account.Service) bool) {
	m.t.Helper()
	wait := 3 * time.Second
	if runtime.GOOS == "darwin" {
		wait = 12 * time.Second
	}
	// The process may outlive its lock by a moment.
	start, settled := time.Now(), time.Time{}
	for settled.IsZero() || time.Since(settled) < wait {
		s, all := m.service(), m.daemons()
		if ok := want(s) && len(all) == 0; ok && settled.IsZero() {
			settled = time.Now()
		} else if !ok && (!settled.IsZero() || time.Since(start) > 5*time.Second) {
			m.t.Fatalf("%s, and the service is %+v with these daemons: %v", what, s, all)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

var named = regexp.MustCompile(`herdsman (daemon [a-z]+)`)

// upgrade replaces the published version under its running service, and does
// what daemon status then tells a person to do.
func (m *machine) upgrade(put func(version string)) {
	m.t.Helper()
	pid := m.crash(published, m.serves(published, 0))
	put(checkout)
	if now := m.service().PID; now != pid {
		m.t.Fatalf("the upgrade alone changed the daemon from %d to %d", pid, now)
	}
	out, code := m.herdsman("daemon", "status")
	if code != 2 || !strings.Contains(out, published) || !strings.Contains(out, checkout) {
		m.t.Fatalf("status after the upgrade: exit %d: %s", code, out)
	}
	commands := named.FindAllStringSubmatch(out, -1)
	if len(commands) == 0 {
		m.t.Fatalf("status names no command: %s", out)
	}
	m.must(strings.Fields(commands[len(commands)-1][1])...)
	m.serves(checkout, pid)
}

func (m *machine) inbox() string { return filepath.Join(m.acct.PrivateHome(), "harbor") }

// party is the environment of one side of the route, in its pane.
func (m *machine) party(name string) []string {
	return []string{"HERDSMAN_NAME=" + name, "HERDR_PANE_ID=" + name, "HERDSMAN_INBOX=" + m.inbox(), "HERDSMAN_PREFLIGHT=" + filepath.Join(m.inbox(), "setup.json"), "HERDSMAN_ROUTE=harbor"}
}

func (m *machine) rules() string { return filepath.Join(m.root, "sandbox.toml") }

// work makes a task with a worktree and a file that only the worktree holds,
// and a route of the daemon with one letter that nobody has read.
func (m *machine) work() {
	m.t.Helper()
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"commit", "-q", "--allow-empty", "-m", "chore: start"}} {
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.invalid"}, args...)...)
		cmd.Dir = m.repo
		if out, err := cmd.CombinedOutput(); err != nil {
			m.t.Fatalf("git: %v\n%s", err, out)
		}
	}
	m.must("project", "create", "demo", "--repo", "app="+m.repo)
	m.must("task", "create", "Paint the boat", "--project", "demo", "--id", "boat", "--repo", "app")
	var made struct {
		Path string `json:"path"`
	}
	m.decode(&made, "new", "boat")
	m.tree = made.Path
	m.write(filepath.Join(m.tree, "draft.txt"), draft, 0o600)

	m.write(m.rules(), "sandbox_mode = \"workspace-write\"\n", 0o600)
	if err := os.Mkdir(m.inbox(), 0o700); err != nil {
		m.t.Fatal(err)
	}
	entry := func(path string) map[string]string {
		path, err := filepath.EvalSymlinks(path)
		if err != nil {
			m.t.Fatal(err)
		}
		out, err := exec.Command("cksum", path).Output()
		if err != nil {
			m.t.Fatal(err)
		}
		sum := strings.Fields(string(out))
		return map[string]string{"path": path, "checksum": sum[0] + "-" + sum[1]}
	}
	proof, err := json.Marshal(map[string]any{"inbox": m.inbox(), "policy_verified": true, "rules": []any{entry(m.rules())}, "binary": entry(m.link)})
	if err != nil {
		m.t.Fatal(err)
	}
	m.write(filepath.Join(m.inbox(), "setup.json"), string(proof), 0o600)
	// The pair enrolls in the folder first; then the daemon takes it over.
	inFolder := func(name string) []string { return m.party(name)[:4] }
	m.mustAs(inFolder(adjutant), "message", "register", "propose", adjutant, "adjutant")
	pending := strings.Fields(m.mustAs(inFolder(orchestrator), "message", "register", "propose", orchestrator, "orchestrator"))
	m.terminal(inFolder(adjutant), "message", "register", "approve", pending[len(pending)-1])
	peers, err := os.ReadFile(filepath.Join(m.inbox(), "peers.approved"))
	if err != nil {
		m.t.Fatal(err)
	}
	digest := sha256.Sum256(peers)
	m.must("daemon", "route", "adopt", "--inbox", m.inbox(), "--route", "harbor", "--confirm", hex.EncodeToString(digest[:]))
	m.setup()
	body := filepath.Join(m.root, "letter.md")
	m.write(body, letter+"\n", 0o600)
	m.mustAs(m.party(adjutant), "message", "send", orchestrator, body, "brief")
}

// setup records the route's setup proof, which every new binary needs.
func (m *machine) setup() {
	m.t.Helper()
	if out := m.terminal(nil, "daemon", "setup", "harbor", "--rule", m.rules()); !strings.Contains(out, "setup recorded") {
		m.t.Fatalf("daemon setup: %s", out)
	}
	if out, code := m.herdsman("daemon", "status"); code != 0 {
		m.t.Fatalf("status after the setup: exit %d: %s", code, out)
	}
}

// terminal runs a command that wants a person, and answers y to each question.
func (m *machine) terminal(env []string, args ...string) string {
	m.t.Helper()
	screen, err := pty.Yes(m.command(env, args...), time.Minute)
	if err != nil {
		m.t.Fatalf("herdsman %s: %v\n%s", strings.Join(args, " "), err, screen)
	}
	return screen
}

// view is the part of the account that an upgrade must not change.
type view struct {
	Tasks  []task
	Trees  []tree
	Routes []string
	Box    string // the counts of the orchestrator's mailbox
	Draft  string
}

type task struct {
	Slug   string `json:"slug"`
	Title  string `json:"title"`
	Status string `json:"status"`
}

type tree struct {
	Task   string `json:"task"`
	Branch string `json:"branch"`
	Path   string `json:"path"`
	Head   string `json:"head"`
}

func (m *machine) view() view {
	m.t.Helper()
	var v view
	var tasks struct{ Tasks []task }
	m.decode(&tasks, "task", "list", "--project", "demo", "--all")
	var trees struct{ Rows []tree }
	m.decode(&trees, "ls")
	v.Tasks, v.Trees = tasks.Tasks, trees.Rows
	for line := range strings.Lines(m.must("daemon", "route", "list")) {
		v.Routes = append(v.Routes, strings.Join(strings.Fields(line)[:2], " "))
	}
	for line := range strings.Lines(m.mustAs(m.party(orchestrator), "message", "status")) {
		if strings.HasPrefix(line, "box "+orchestrator+" ") {
			v.Box = strings.TrimSpace(line)
		}
	}
	text, err := os.ReadFile(filepath.Join(m.tree, "draft.txt"))
	if err != nil {
		m.t.Fatal(err)
	}
	v.Draft = string(text)
	if len(v.Tasks) != 1 || v.Tasks[0].Title != "Paint the boat" || len(v.Trees) != 2 || !slices.Equal(v.Routes, []string{"harbor ok"}) || v.Box == "" || v.Draft != draft {
		m.t.Fatalf("the account holds %+v", v)
	}
	return v
}

func (m *machine) same(when string, before view) {
	m.t.Helper()
	if now := m.view(); fmt.Sprintf("%+v", now) != fmt.Sprintf("%+v", before) {
		m.t.Fatalf("%s the account holds\n%+v\nand held\n%+v", when, now, before)
	}
}

// readLetter reads the old version's letter whole, and acknowledges it.
func (m *machine) readLetter() {
	m.t.Helper()
	out := m.mustAs(m.party(orchestrator), "message", "read")
	var token, id, path string
	for line := range strings.Lines(out) {
		var row struct{ Type, Token, ID, Path string }
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			m.t.Fatalf("%v: %s", err, out)
		}
		switch row.Type {
		case "claim":
			token = row.Token
		case "manifest":
			id, path = row.ID, row.Path
		}
	}
	text, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(text), letter) {
		m.t.Fatalf("the letter: %v %q\n%s", err, text, out)
	}
	record := filepath.Join(m.root, "record.md")
	m.write(record, "read\n", 0o600)
	m.mustAs(m.party(orchestrator), "message", "ack", token, id, record)
	m.mustAs(m.party(orchestrator), "message", "release", token)
}
