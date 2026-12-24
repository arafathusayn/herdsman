package message

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/inbox"
)

// secondGeneration is what the step of a route that starts its agents again sets.
var secondGeneration = map[string]string{"@GENERATION": "2"}

// replaced ends the agents of the approved pair, as a stop does, and gives the
// route new ones. The pane of the old orchestrator is used again.
func (c *tc) replaced() {
	c.setAgents("receiver-pane", "new-a", "moved-pane", "new-o")
	c.write(c.in("peers.approved"), "{}\n")
}

func (c *tc) root() *inbox.Root { return &inbox.Root{Dir: c.ic.Dir} }

func (c *tc) registry(name string) []inbox.Peer {
	c.t.Helper()
	peers, ok := inbox.ValidRegistry([]byte(c.read(c.in(name))))
	if !ok {
		c.t.Fatalf("%s is not valid: %s", name, c.read(c.in(name)))
	}
	return peers
}

// The agents of a pair are replaced together. The pair is not complete, and
// cannot be approved, with one agent of each generation.
func TestAPairBeginsAGenerationTogether(t *testing.T) {
	c := newCase(t, true)
	first := map[string]string{A: c.read(c.in("enrolled", A+".json")), O: c.read(c.in("enrolled", O+".json"))}
	c.replaced()
	propose := func(pane, name, role string) {
		t.Helper()
		if out, code := c.run(pane, secondGeneration, "register", "propose", name, role); code != 0 {
			t.Fatalf("%s: %s", name, out)
		}
	}
	propose("receiver-pane", A, "adjutant")
	if peers := c.registry("peers"); len(peers) != 1 || peers[0].Name != A {
		t.Fatalf("an entry of the earlier pair is still pending: %+v", peers)
	}
	out, code := c.run("receiver-pane", nil, "register", "approve", c.digest(c.in("peers")))
	if code == 0 || !strings.Contains(out, "exactly one complete pair") {
		t.Fatalf("half a pair is approved: %s", out)
	}
	propose("receiver-pane", A, "adjutant") // what a retry after a crash does
	propose("moved-pane", O, "orchestrator")
	propose("receiver-pane", A, "adjutant")
	if peers := c.registry("peers"); len(peers) != 2 || len(c.registry("peers.approved")) != 0 {
		t.Fatalf("the pending pair is %+v; approved %+v", peers, c.registry("peers.approved"))
	}
	c.mustRun("receiver-pane", "register", "approve", c.digest(c.in("peers")))
	for _, p := range c.registry("peers.approved") {
		if want := map[string]string{A: "new-a", O: "new-o"}[p.Name]; p.Identity.Session.Value != want {
			t.Errorf("%s is approved as %+v", p.Name, p.Identity)
		}
		if got := c.read(c.in("enrolled", p.Name+".json")); got != first[p.Name] {
			t.Errorf("the first enrollment of %s changed to %s", p.Name, got)
		}
		all, err := c.root().Enrollments(p.Name)
		if err != nil || len(all) != 2 || all[1].Generation != 2 || !all[1].Identity.Same(p.Identity) {
			t.Errorf("the enrollments of %s: %+v %v", p.Name, all, err)
		}
	}
}

// Only the step of a route begins a generation, and a generation that has begun
// is as immutable as the first.
func TestAnEnrollmentOfAGenerationIsNotChanged(t *testing.T) {
	c := newCase(t, true)
	c.replaced()
	refused := func(what, pane string, env map[string]string) {
		t.Helper()
		before := c.read(c.in("peers"))
		out, code := c.run(pane, env, "register", "propose", A, "adjutant")
		if code == 0 || !strings.Contains(out, "name is immutable") || c.read(c.in("peers")) != before {
			t.Errorf("%s: %d %s", what, code, out)
		}
	}
	refused("a command moves the name", "receiver-pane", nil)
	if out, code := c.run("receiver-pane", secondGeneration, "register", "propose", A, "adjutant"); code != 0 {
		t.Fatal(out)
	}
	c.mustRun("receiver-pane", "register", "propose", A, "adjutant") // the exact one again
	refused("another agent takes the generation", "moved-pane", secondGeneration)
	refused("another agent, by a command", "moved-pane", nil)
	c.setAgents("sender-pane", "sender-session")
	refused("the first generation comes back", "sender-pane", map[string]string{"@GENERATION": "1"})
	refused("the first generation comes back by a command", "sender-pane", nil)
}

// What the earlier agent was sent stays addressed to it. It is delivered to no
// other agent, and it is in the way of no new message.
func TestMailOfAnEarlierGenerationStaysAndStopsNothing(t *testing.T) {
	c := newCase(t, true)
	claimed, ready, queued := "m000000000001", "m000000000002", "m000000000003"
	c.send()
	c.courier()
	c.mustRun("receiver-pane", "read", O)
	c.send()
	c.courier()
	c.send()
	places := []string{c.ob("cur", claimed+".md"), c.ob("ready", ready+".md"), c.ob("new", queued+".md")}
	for _, p := range places {
		if c.read(p) == "" {
			t.Fatalf("the fixture has no %s", p)
		}
		old(t, p)
	}
	c.replaced()
	for _, s := range [][]string{{"receiver-pane", A, "adjutant"}, {"moved-pane", O, "orchestrator"}} {
		if out, code := c.run(s[0], secondGeneration, "register", "propose", s[1], s[2]); code != 0 {
			t.Fatalf("%s: %s", s[1], out)
		}
	}
	c.mustRun("receiver-pane", "register", "approve", c.digest(c.in("peers")))

	c.write(c.in("state", "heartbeat"), "")
	if out, _ := c.wait("moved-pane", O); !strings.Contains(out, "TICK") {
		t.Errorf("the new agent is woken for a message that is not its own: %s", out)
	}
	c.mustRun("receiver-pane", "send", A, O, c.base("body.txt"), "brief")
	fresh := "m000000000004"
	// While a record of the name does not read, whose mail it is is not known:
	// none is delivered, and none is put in quarantine.
	record := c.read(c.in("enrolled", O+".json"))
	c.write(c.in("enrolled", O+".json"), "{")
	if out, code := c.courier(); code != 0 {
		t.Fatal(out)
	}
	if out, code := c.run("moved-pane", nil, "read", O); code == 0 || !strings.Contains(out, "enrolled/"+O+".json") {
		t.Errorf("a read without the enrollments: %s", out)
	}
	for _, p := range append(slices.Clone(places), c.ob("new", fresh+".md")) {
		if c.read(p) == "" {
			t.Errorf("%s was moved while it is held", p)
		}
	}
	if n := nfiles(c.in("alerts"), "enrollment-*"); n == 0 {
		t.Error("nobody is told that the mail is held")
	}
	c.write(c.in("enrolled", O+".json"), record)
	if out, code := c.courier(); code != 0 {
		t.Fatal(out)
	}
	out := c.mustRun("moved-pane", "read", O)
	if strings.Count(out, `"manifest"`) != 1 || !strings.Contains(out, fresh) {
		t.Fatalf("the new agent reads: %s", out)
	}
	token := token(out)
	if out, code := c.run("moved-pane", nil, "ack", O, token, claimed, c.base("body.txt")); code == 0 {
		t.Errorf("the new agent acknowledged a message to the earlier one: %s", out)
	}
	// The step can run again after the approval. It leaves the new agent's claim.
	if out, code := c.run("moved-pane", secondGeneration, "register", "propose", O, "orchestrator"); code != 0 {
		t.Fatal(out)
	}
	c.mustRun("moved-pane", "ack", O, token, fresh, c.base("body.txt"))
	c.mustRun("moved-pane", "read", O, token, "--release")
	for _, p := range places {
		if c.read(p) == "" {
			t.Errorf("%s is gone", p)
		}
	}
	if got, err := c.root().LeftBehind(O); err != nil || !slices.Equal(got, []string{claimed, ready, queued}) {
		t.Errorf("left behind: %v %v", got, err)
	}
	for _, alert := range []string{"unread-*", "quarantine-*", "entry-*", "duplicate-*"} {
		if n := nfiles(c.in("alerts"), alert); n != 0 {
			t.Errorf("%d alerts %s about mail of an ended agent", n, alert)
		}
	}
	// The record of the earlier agent is not what keeps its mail from others.
	last := c.read(c.in("enrolled", O+".g2.json"))
	if err := os.Remove(c.in("enrolled", O+".g2.json")); err != nil {
		t.Fatal(err)
	}
	if out, code := c.run("moved-pane", nil, "read", O); code == 0 || !strings.Contains(out, "enrolled/"+O+".json") {
		t.Errorf("a read without the present enrollment: %s", out)
	}
	c.write(c.in("enrolled", O+".json"), last)
	if out, code := c.courier(); code != 0 {
		t.Fatal(out)
	}
	if out := c.mustRun("moved-pane", "read", O); strings.Contains(out, `"manifest"`) {
		t.Errorf("the new agent reads mail of an agent without a record: %s", out)
	}
	for _, p := range places {
		if c.read(p) == "" {
			t.Errorf("%s is gone", p)
		}
	}
	// However much was left, it does not fill the new agent's mailbox.
	left := c.read(places[0])
	for i := range 1000 {
		id := fmt.Sprintf("m%012d", 1000+i)
		c.write(c.ob("cur", id+".md"), strings.ReplaceAll(left, claimed, id))
	}
	c.mustRun("receiver-pane", "send", A, O, c.base("body.txt"), "brief")
}
