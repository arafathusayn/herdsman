package daemon

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/inbox"
	"github.com/arafathusayn/herdsman/internal/route"
	"github.com/arafathusayn/herdsman/internal/runtime"
)

const execAdj3, execOrc3 = "1a2b3c4d-0000-4000-8000-00000000000e", "1a2b3c4d-0000-4000-8000-00000000000f"

// mailRoute is a core route whose agents are replaced under the same names. The
// first orchestrator has claimed one message, two are ready, and one is in new/.
type mailRoute struct {
	*testing.T
	h                       *harness
	root                    *inbox.Root
	pairs                   [][]runtime.Execution
	party                   func(e runtime.Execution) *Client
	keys                    int
	claimed, ready1, ready2 string
	queued                  string
}

func newMailRoute(t *testing.T) *mailRoute {
	h, w := newCoreHarness(t)
	repo, box := filepath.Join(h.ph, "proj"), filepath.Join(h.ph, "proj-harbor")
	if err := os.MkdirAll(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	m := &mailRoute{T: t, h: h, root: &inbox.Root{Dir: box}}
	for i, ids := range [][2]string{{execAdj, execOrc}, {execAdj2, execOrc2}, {execAdj3, execOrc3}} {
		m.pairs = append(m.pairs, []runtime.Execution{
			coreParty(t, h, w, repo, ids[0], "proj-harbor-adjutant", "adjutant", int64(i+1)),
			coreParty(t, h, w, repo, ids[1], "proj-harbor-orchestrator", "orchestrator", int64(i+1)),
		})
	}
	m.party = func(e runtime.Execution) *Client {
		as(w, e.Evidence.PID)
		c := NewClient(SocketPath(h.ph), testVersion)
		c.Name = e.Agent
		t.Cleanup(func() { c.Close() })
		return c
	}
	if err := m.ch().Open(context.Background(), route.ChannelOpen{Route: "harbor", Repo: repo, Inbox: box, PolicyFiles: []string{h.rules}}); err != nil {
		t.Fatal(err)
	}
	m.enroll(0, 0)
	m.approve(0)
	m.claimed = m.send(0, "one\n")
	if got, err := m.read(0); err != nil || len(got.Manifest) != 1 {
		t.Fatalf("%+v %v", got, err)
	}
	m.ready1, m.ready2, m.queued = m.send(0, "two\n"), m.send(0, "three\n"), m.send(0, "four\n")
	h.restart() // a file that is moved before the checkpoint comes back
	m.move(m.queued, "ready", "new")
	return m
}

// The daemon is started again in a test, so each use takes the one of now.
func (m *mailRoute) ch() coreChannel { return coreChannel{m.h.d} }

func (m *mailRoute) enroll(pair, generation int) {
	m.Helper()
	for _, e := range m.pairs[pair] {
		if err := m.ch().Enroll(context.Background(), "harbor", e.Agent, e.Role, e, generation); err != nil {
			m.Fatal(err)
		}
	}
}

func (m *mailRoute) approve(pair int) {
	m.Helper()
	if err := m.ch().Approve(context.Background(), "harbor", m.pairs[pair]); err != nil {
		m.Fatal(err)
	}
}

func (m *mailRoute) stop(pair int) {
	m.Helper()
	for _, e := range m.pairs[pair] {
		e.Desired = runtime.DesiredStopped
		if err := m.h.d.recordExecution(context.Background(), e); err != nil {
			m.Fatal(err)
		}
	}
}

func (m *mailRoute) key() string {
	m.keys++
	return fmt.Sprintf("%032x", m.keys)
}

func (m *mailRoute) send(pair int, body string) string {
	m.Helper()
	res, err := m.party(m.pairs[pair][0]).Send(context.Background(), "harbor", SendRequest{To: m.pairs[pair][1].Agent, Kind: "observation", Body: body, Key: m.key()})
	if err != nil {
		m.Fatal(err)
	}
	return res.ID
}

func (m *mailRoute) read(pair int) (ClaimResult, error) {
	return m.party(m.pairs[pair][1]).Claim(context.Background(), "harbor", ClaimRequest{ReadKey: m.key()})
}

func (m *mailRoute) box(p ...string) string {
	return m.root.Path(append([]string{"proj-harbor-orchestrator"}, p...)...)
}

func (m *mailRoute) record(generation int) string {
	return m.root.Path("enrolled", inbox.EnrollmentFile("proj-harbor-orchestrator", generation))
}

func (m *mailRoute) move(id, from, to string) {
	m.Helper()
	if err := os.Rename(m.box(from, id+".md"), m.box(to, id+".md")); err != nil {
		m.Fatal(err)
	}
}

// asEarlierVersion leaves the enrollments as a version without generations
// does: it wrote the present agent's over the one of the agent before it.
func (m *mailRoute) asEarlierVersion(generation int) {
	m.Helper()
	for _, name := range []string{"proj-harbor-adjutant", "proj-harbor-orchestrator"} {
		dir := m.root.Path("enrolled")
		if err := os.Rename(filepath.Join(dir, inbox.EnrollmentFile(name, generation)), filepath.Join(dir, inbox.EnrollmentFile(name, 1))); err != nil {
			m.Fatal(err)
		}
	}
}

// only checks that a pair's orchestrator reads one message, acknowledges it and
// releases its claim, and that the first one's messages are where they were.
func (m *mailRoute) only(pair int, id string) {
	m.Helper()
	got, err := m.read(pair)
	if err != nil || len(got.Manifest) != 1 || got.Manifest[0].ID != id {
		m.Fatalf("the orchestrator reads %+v, not only %s: %v", got, id, err)
	}
	c := m.party(m.pairs[pair][1])
	if err := c.Release(context.Background(), "harbor", got.Claim); err == nil {
		m.Error("a claim with unacknowledged work is released")
	}
	if _, err := c.Ack(context.Background(), "harbor", got.Claim, AckRequest{ID: id, Record: "done"}); err != nil {
		m.Error(err)
	}
	if err := c.Release(context.Background(), "harbor", got.Claim); err != nil {
		m.Errorf("the mail of an ended agent keeps the claim: %v", err)
	}
	m.stays()
}

func (m *mailRoute) stays() {
	m.Helper()
	for _, p := range []string{m.box("cur", m.claimed+".md"), m.box("ready", m.ready1+".md"), m.box("ready", m.ready2+".md"), m.box("new", m.queued+".md")} {
		if _, err := os.Stat(p); err != nil {
			m.Errorf("a message of the ended agent was moved: %v", err)
		}
	}
}

// A version without generations kept one enrollment, the last. The mail of the
// agent before it is then to a recipient that no record knows, and it is no less
// left behind.
func TestMailOfAnAgentWithoutAnEnrollmentGoesToNoOther(t *testing.T) {
	m := newMailRoute(t)
	m.stop(0)
	// That version removed the record of the agent before, and left its claim.
	m.withoutEnrollment(0)
	m.enroll(1, 0)
	m.approve(1)
	if got, err := m.read(1); err != nil || len(got.Manifest) != 0 {
		t.Fatalf("the claim of the first agent is in the way: %+v %v", got, err)
	}
	m.stop(1)
	m.enroll(2, 2)
	m.approve(2)
	fresh := m.send(2, "five\n")
	m.h.restart() // the daemon looks through new/ when it starts
	left, err := m.root.LeftBehind("proj-harbor-orchestrator")
	if want := []string{m.claimed, m.ready1, m.ready2, m.queued}; err != nil || !slices.Equal(left, want) {
		t.Errorf("left behind: %v %v, want %v", left, err, want)
	}
	m.only(2, fresh)
}

func (m *mailRoute) withoutEnrollment(pair int) {
	m.Helper()
	for _, e := range m.pairs[pair] {
		if err := os.Remove(m.root.Path("enrolled", e.Agent+".json")); err != nil {
			m.Fatal(err)
		}
	}
}

// Without an enrollment, a claim goes only when the approved agent is recorded
// as ended. One that runs, or that no record knows, keeps it.
func TestAClaimWithoutAnEnrollmentStaysUnlessItsAgentEnded(t *testing.T) {
	for _, c := range []struct {
		name           string
		ended, unknown bool
	}{
		{name: "runs"},
		{name: "unknown", unknown: true},
		{name: "ended", ended: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := newMailRoute(t)
			m.withoutEnrollment(0)
			token := readText(m.box("claim", "token"))
			if token == "" {
				t.Fatal("the first agent has no claim")
			}
			rt, ae := m.h.d.route("harbor")
			if ae != nil {
				t.Fatal(ae)
			}
			var asked []string
			next := m.pairs[1][1]
			if err := errOf(rt.do(context.Background(), func() *APIError {
				_, e := rt.enrollExecution(next.Agent, next.Role, inbox.ExecutionIdentity(next.HarnessKind, next.ID), 0, func(id string) (bool, bool) {
					asked = append(asked, id)
					return c.ended && id == execOrc, c.unknown
				})
				return e
			})); err != nil {
				t.Fatal(err)
			}
			if !slices.Contains(asked, execOrc) {
				t.Errorf("asked about %v, not the approved agent", asked)
			}
			want := token
			if c.ended {
				want = ""
			}
			if got := readText(m.box("claim", "token")); got != want {
				t.Errorf("the claim is %q, want %q", got, want)
			}
			m.stays()
		})
	}
}

// A version without generations can start a route again that has them. Its new
// agent has the first record then, and it is the approved one all the same.
func TestTheApprovedAgentIsThePresentOneWhateverItsRecord(t *testing.T) {
	m := newMailRoute(t)
	m.stop(0)
	m.enroll(1, 2)
	m.approve(1)
	second := m.send(1, "to the second\n")
	m.stop(1)
	m.enroll(2, 3)
	m.approve(2)
	m.asEarlierVersion(3)
	fresh := m.send(2, "to the third\n")
	m.only(2, fresh)
	if _, err := os.Stat(m.box("ready", second+".md")); err != nil {
		t.Errorf("the second agent's message was moved: %v", err)
	}
}

// Without the record of an earlier agent its mail is still not the present
// one's. Without the present one's record nothing is handed out.
func TestAMissingEnrollmentHandsNoMailToAnother(t *testing.T) {
	for _, missing := range []int{1, 2} {
		t.Run(inbox.EnrollmentFile("generation", missing), func(t *testing.T) {
			m := newMailRoute(t)
			m.stop(0)
			m.enroll(1, 2)
			m.approve(1)
			fresh := m.send(1, "five\n")
			m.h.restart()
			aside := m.record(missing) + ".aside"
			if err := os.Rename(m.record(missing), aside); err != nil {
				t.Fatal(err)
			}
			m.h.restart()
			if missing == 1 {
				m.only(1, fresh)
				return
			}
			got, err := m.read(1)
			if err == nil || !strings.Contains(err.Error(), "enrolled/proj-harbor-orchestrator.json") {
				t.Fatalf("a read without the present enrollment: %+v %v", got, err)
			}
			m.stays()
			if err := os.Rename(aside, m.record(missing)); err != nil {
				t.Fatal(err)
			}
			m.only(1, fresh)
		})
	}
}

// A claim that a version without the check gave the mail of an earlier agent
// is read again without it, and can be released.
func TestAClaimWithMailOfAnEarlierAgentIsReadWithoutIt(t *testing.T) {
	m := newMailRoute(t)
	m.stop(0)
	m.enroll(1, 2)
	m.approve(1)
	got, err := m.read(1)
	if err != nil || len(got.Manifest) != 0 {
		t.Fatalf("%+v %v", got, err)
	}
	if err := os.WriteFile(m.root.Path("ids", m.ready1, "claim"), []byte(got.Claim+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	m.move(m.ready1, "ready", "cur")
	c := m.party(m.pairs[1][1])
	again, err := c.Claim(context.Background(), "harbor", ClaimRequest{Token: got.Claim, ExtendKey: m.key()})
	if err != nil || len(again.Manifest) != 0 {
		t.Errorf("the present agent reads %+v: %v", again, err)
	}
	if err := c.Release(context.Background(), "harbor", got.Claim); err != nil {
		t.Error(err)
	}
}
