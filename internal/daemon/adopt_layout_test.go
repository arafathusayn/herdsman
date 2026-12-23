package daemon

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/herdr"
	"github.com/arafathusayn/herdsman/internal/herdr/herdrtest"
	"github.com/arafathusayn/herdsman/internal/inbox"
	"github.com/arafathusayn/herdsman/internal/message"
)

// fileChannel is a file-mode inbox that the commands of `herdsman message`
// write, so its files have the names and the bytes that a real one has.
type fileChannel struct {
	t    *testing.T
	h    *harness
	dir  string
	now  time.Time
	pane map[string]string // a name to the pane of its agent
}

func newFileChannel(t *testing.T, h *harness) *fileChannel {
	t.Helper()
	c := &fileChannel{t: t, h: h, dir: filepath.Join(h.ph, "repo-old"), now: time.Unix(1700000000, 0), pane: map[string]string{}}
	if err := os.Mkdir(c.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	entry := func(p string) any {
		sum, err := inbox.DigestFile(p)
		if err != nil {
			t.Fatal(err)
		}
		return obj("path", p, "checksum", sum)
	}
	c.write("setup.json", prettyJSON(obj("inbox", c.dir, "policy_verified", true, "rules", []any{entry(h.rules)}, "binary", entry(inbox.RunningExecutable()))))
	return c
}

func (c *fileChannel) write(rel string, b []byte) {
	c.t.Helper()
	if err := os.WriteFile(filepath.Join(c.dir, rel), b, 0o600); err != nil {
		c.t.Fatal(err)
	}
}

func (c *fileChannel) read(rel string) []byte {
	c.t.Helper()
	b, err := os.ReadFile(filepath.Join(c.dir, rel))
	if err != nil {
		c.t.Fatal(err)
	}
	return b
}

// noEvents is a Herdr with no event stream: the services poll.
type noEvents struct{}

func (noEvents) Open(context.Context, []map[string]any) (message.Stream, error) {
	return nil, errors.New("no event stream")
}

// run runs one command in pane and returns what it printed.
func (c *fileChannel) run(pane string, run func(*message.Env, []string) int, args ...string) string {
	c.t.Helper()
	env := map[string]string{"HERDSMAN_INBOX": c.dir, "HERDSMAN_PREFLIGHT": filepath.Join(c.dir, "setup.json"), "HERDR_PANE_ID": pane,
		"WATCH_REQUIRED": "0", "RUN_FOR": "1", "INTERVAL": "1"}
	var out bytes.Buffer
	e := &message.Env{Getenv: func(k string) string { return env[k] }, Stdout: &out, Stderr: &out, Client: herdr.New(c.h.srv.Socket),
		Now: func() time.Time { return c.now }, Sleep: func(d time.Duration) { c.now = c.now.Add(d) }, Events: noEvents{}}
	if code := run(e, args); code != 0 {
		c.t.Fatalf("%v: exit %d: %s", args, code, out.String())
	}
	return out.String()
}

func (c *fileChannel) digest(rel string) string {
	c.t.Helper()
	sum, err := inbox.DigestFile(filepath.Join(c.dir, rel))
	if err != nil {
		c.t.Fatal(err)
	}
	return sum
}

func (c *fileChannel) enroll(name, role, pane string) {
	c.t.Helper()
	c.pane[name] = pane
	c.h.fx.SetAgent(pane, herdrtest.Agent(pane, "session-"+name))
	c.run(pane, (*message.Env).Register, "propose", name, role)
}

func (c *fileChannel) approve() {
	c.t.Helper()
	c.run("human", (*message.Env).Register, "approve", c.digest("peers"))
}

func (c *fileChannel) retire(name string) {
	c.t.Helper()
	c.run("human", (*message.Env).Register, "retire", name, c.digest("peers"))
}

func (c *fileChannel) send(from, to, body string) {
	c.t.Helper()
	p := filepath.Join(c.h.dir, "body.txt")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		c.t.Fatal(err)
	}
	c.run(c.pane[from], (*message.Env).Send, from, to, p, "brief")
}

func (c *fileChannel) courier() { c.t.Helper(); c.run("services", (*message.Env).Courier) }

// claim reads name's mailbox and returns the token of its claim.
func (c *fileChannel) claim(name string) string {
	c.t.Helper()
	c.run(c.pane[name], (*message.Env).Read, name)
	return c.token(name)
}

func (c *fileChannel) token(name string) string {
	c.t.Helper()
	return strings.TrimSpace(string(c.read(name + "/claim/token")))
}

func (c *fileChannel) ack(name, token, id string) {
	c.t.Helper()
	p := filepath.Join(c.h.dir, "record.txt")
	if err := os.WriteFile(p, []byte("done\n"), 0o600); err != nil {
		c.t.Fatal(err)
	}
	c.run(c.pane[name], (*message.Env).Ack, name, token, id, p)
}

// used is an inbox that a route worked in for a while. Its orchestrator was
// replaced twice and its adjutant once, each by an agent with a fresh name,
// and there is mail of every state in the mailboxes of the old names and of
// the present ones.
func (c *fileChannel) used() {
	c.t.Helper()
	c.enroll("adj-1", "adjutant", "p1")
	c.enroll("orch-1", "orchestrator", "p2")
	c.approve()
	c.send("adj-1", "orch-1", "acknowledged") // m1
	c.send("adj-1", "orch-1", "claimed")      // m2
	c.courier()
	token := c.claim("orch-1")
	c.ack("orch-1", token, "m000000000001")
	c.send("orch-1", "adj-1", "an answer") // m3
	c.courier()
	token = c.claim("adj-1")
	c.ack("adj-1", token, "m000000000003")
	c.run(c.pane["adj-1"], (*message.Env).Read, "adj-1", token, "--release")
	c.run(c.pane["adj-1"], (*message.Env).Hold, "adj-1", "hold", "orch-1", "wait")
	c.retire("orch-1")

	c.enroll("orch-2", "orchestrator", "p3")
	c.approve()
	c.send("adj-1", "orch-2", "changed on its way") // m4
	c.write("orch-2/new/m000000000004.md", append(c.read("orch-2/new/m000000000004.md"), '\n'))
	c.courier()
	c.retire("orch-2")
	c.retire("adj-1")

	c.enroll("adj-2", "adjutant", "p4")
	c.enroll("orch-3", "orchestrator", "p5")
	c.approve()
	c.send("adj-2", "orch-3", "acknowledged") // m5
	c.send("adj-2", "orch-3", "claimed")      // m6
	c.courier()
	token = c.claim("orch-3")
	c.ack("orch-3", token, "m000000000005")
	c.send("adj-2", "orch-3", "delivered") // m7
	c.courier()
	c.run(c.pane["adj-2"], (*message.Env).Hold, "adj-2", "hold", "orch-3", "review")
	// The targets and the record of the approval, as `herdsman up` writes them.
	c.write("watch-targets.json", []byte(`[{"pane":"p5","session":{"agent":"claude","kind":"id","source":"hook","value":"session-orch-3"}}]`))
	c.write("resume-targets.json", []byte("{}"))
	c.write("pair-approval.json", []byte(`{"by":"herdsman up","manual":true,"checksum":"1-1"}`))
	c.h.fx.SetScreen("p5", "✦ Heads up · a finding\n")
	c.run("services", (*message.Env).CardWatch)
	c.send("adj-2", "orch-3", "queued") // the last one: no courier ran after it
}

// files lists the inbox's files.
func (c *fileChannel) files() []string {
	c.t.Helper()
	var out []string
	if err := filepath.WalkDir(c.dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(c.dir, p)
			out = append(out, rel)
		}
		return err
	}); err != nil {
		c.t.Fatal(err)
	}
	return out
}

// An inbox is adopted as file mode leaves it, with everything that it holds.
func TestAdoptAnInboxThatFileModeWrote(t *testing.T) {
	h := newHarness(t)
	c := newFileChannel(t, h)
	c.used()
	files := c.files()
	for _, f := range []string{"enrolled/orch-1.json", "enrolled/orch-1.retired", "enrolled/orch-2.json", "enrolled/orch-2.retired", "enrolled/orch-3.json",
		"adj-1/notices/m000000000004.md.json", "orch-1/claim/token", "orch-3/new/m000000000008.md", "state/hold-orch-3", "state/allocations/m000000000008"} {
		if !slices.Contains(files, f) {
			t.Fatalf("the inbox has no %s: %v", f, files)
		}
	}
	oldClaim, claim := c.token("orch-1"), c.token("orch-3")
	var res AdoptResult
	h.do("POST", "/v1/routes/old/adopt", AdoptRequest{Inbox: c.dir, ConfirmPairSHA256: sha256Hex(c.read("peers.approved"))}, &res)
	db := adoptDB(t, h, "old")
	for _, k := range []struct{ kind, query, want string }{
		{"parties", `SELECT name||' '||role||' '||pane||' '||generation||' '||state FROM parties ORDER BY name`,
			"adj-1 adjutant p1 1 retired; adj-2 adjutant p4 1 approved; orch-1 orchestrator p2 1 retired; orch-2 orchestrator p3 1 retired; orch-3 orchestrator p5 1 approved"},
		{"messages", `SELECT id||' '||sender||' '||recipient||' '||state||' '||coalesce(claim_token, '-') FROM messages ORDER BY id`,
			"1 adj-1 orch-1 handled -; 2 adj-1 orch-1 cur " + oldClaim + "; 3 orch-1 adj-1 handled -; 4 adj-1 orch-2 quarantined -; " +
				"5 adj-2 orch-3 handled -; 6 adj-2 orch-3 cur " + claim + "; 7 adj-2 orch-3 ready -"},
		{"claims", `SELECT box||' '||token||' '||state FROM claims ORDER BY box`, "orch-1 " + oldClaim + " active; orch-3 " + claim + " active"},
		{"acks", `SELECT id||'' FROM acks ORDER BY id`, "1; 3; 5"},
		{"terminals", `SELECT id||' '||state FROM terminals`, "4 quarantined"},
		{"notices", `SELECT id||' '||recipient||' '||state FROM notices`, "4 adj-1 quarantined"},
		{"holds", `SELECT target||' '||owner||' '||reason FROM holds ORDER BY target`, "orch-1 adj-1 wait; orch-3 adj-2 review"},
		{"the last id", `SELECT v FROM meta WHERE k = 'last_message_id'`, "m000000000008"},
	} {
		if got := strings.Join(rowsOf(t, db, k.query), "; "); got != k.want {
			t.Errorf("%s:\n%s\nwant\n%s", k.kind, got, k.want)
		}
	}
	logged := rowsOf(t, db, `SELECT path FROM import_log`)
	for _, f := range files {
		if !slices.Contains(logged, f) {
			t.Errorf("%s has no import_log row", f)
		}
	}
	if res.Route != "old" || res.LastMessageID != "m000000000008" {
		t.Errorf("adopted as %+v", res)
	}
}

// enrollmentBytes is a record under enrolled/, as `register propose` writes it.
func enrollmentBytes(role, pane, session string) []byte {
	id := inbox.Identity{Pane: pane, Session: inbox.Session{Agent: "claude", Kind: "id", Source: "hook", Value: session}}
	return prettyJSON(obj("role", role, "identity", identityObj(id)))
}

// A name whose agent was replaced has a record for each generation. The party
// is of the one that the registry names.
func TestImportGenerationsOfAName(t *testing.T) {
	x := newImportInbox(t)
	x.write(t, "enrolled/adj-1.json", enrollmentBytes("adjutant", "p8", "s8"))
	x.write(t, "enrolled/adj-1.g2.json", enrollmentBytes("adjutant", "p9", "s9"))
	x.write(t, "enrolled/adj-1.g10.json", enrollmentBytes("adjutant", "p1", "s1"))
	x.write(t, "enrolled/orch-0.json", enrollmentBytes("orchestrator", "p6", "s6"))
	x.write(t, "enrolled/orch-0.g2.json", enrollmentBytes("orchestrator", "p7", "s7"))
	x.write(t, "enrolled/orch-0.retired", []byte("retired\n"))
	x.write(t, "enrolled/late.json", enrollmentBytes("adjutant", "p5", "s5"))
	c, e := x.run(t)
	if e != nil {
		t.Fatal(e)
	}
	if got := strings.Join(rowsOf(t, c, `SELECT name||' '||pane||' '||generation||' '||state FROM parties ORDER BY name`), "; "); got !=
		"adj-1 p1 10 approved; orch-0 p7 2 retired; orch-1 p2 1 approved" {
		t.Fatalf("parties: %s", got)
	}
	got := strings.Join(rowsOf(t, c, `SELECT path||' '||disposition FROM import_log WHERE path LIKE 'enrolled/%' ORDER BY path`), "\n")
	if want := `enrolled/adj-1.g10.json parties
enrolled/adj-1.g2.json parties
enrolled/adj-1.json parties
enrolled/late.json legacy evidence: an enrollment that did not reach the registry
enrolled/orch-0.g2.json parties retired
enrolled/orch-0.json parties retired
enrolled/orch-0.retired parties retired`; got != want {
		t.Fatalf("import_log:\n%s\nwant\n%s", got, want)
	}
}

// Records that contradict the registry or each other, or that are none, refuse
// the import.
func TestImportEnrollmentRefusals(t *testing.T) {
	for name, c := range map[string]struct {
		file string
		b    []byte
		want string
	}{
		"another identity":        {"adj-1.json", enrollmentBytes("adjutant", "p1", "s9"), "not enrolled with"},
		"another role":            {"adj-1.json", enrollmentBytes("orchestrator", "p1", "s1"), "not enrolled with"},
		"no record":               {"adj-1.json", []byte("{}\n"), "not an enrollment"},
		"a mark in the registry":  {"adj-1.retired", []byte("retired\n"), "still in the registry"},
		"a mark without a record": {"adj-0.retired", []byte("retired\n"), "no enrollment"},
		"no generation":           {"adj-1.g1.json", enrollmentBytes("adjutant", "p1", "s1"), "no import target"},
		"no record's name":        {"adj-1", []byte("p1\n"), "no import target"},
	} {
		t.Run(name, func(t *testing.T) {
			x := newImportInbox(t)
			x.write(t, "enrolled/"+c.file, c.b)
			db, e := x.run(t)
			if e == nil || !strings.Contains(e.Message, c.want) {
				t.Fatalf("got %v", e)
			}
			if n := rowsOf(t, db, `SELECT count(*) FROM parties`); n[0] != "0" {
				t.Fatal("a refused import committed rows")
			}
		})
	}
}

// Each file that file mode writes is imported or has a listed reason, under the
// name that file mode gives it.
func TestImportFilesByTheNamesOfFileMode(t *testing.T) {
	for rel, b := range map[string][]byte{
		"enrolled/adj-1.json":                         enrollmentBytes("adjutant", "p1", "s1"),
		"state/allocations/m000000000001":             nil,
		"state/exposure-pending/12-1700000000-3.json": []byte(`{"agents":[],"time":1700000000}`),
		"pair-approval.json":                          []byte("{}"),
	} {
		t.Run(rel, func(t *testing.T) {
			x := newImportInbox(t)
			_ = os.RemoveAll(filepath.Join(x.dir, "enrolled"))
			x.write(t, rel, b)
			c, e := x.run(t)
			if e != nil {
				t.Fatal(e)
			}
			if got := rowsOf(t, c, `SELECT disposition FROM import_log WHERE path = ?`, rel); len(got) != 1 {
				t.Fatalf("import_log has %v", got)
			}
		})
	}
}
