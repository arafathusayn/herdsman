package route

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/arafathusayn/herdsman/internal/herdr"
	"github.com/arafathusayn/herdsman/internal/inbox"
	"github.com/arafathusayn/herdsman/internal/ops"
)

type proofEntry struct {
	Path     string `json:"path"`
	Checksum string `json:"checksum"`
}

type setupProof struct {
	Inbox          string       `json:"inbox"`
	PolicyVerified bool         `json:"policy_verified"`
	Rules          []proofEntry `json:"rules"`
	Binary         proofEntry   `json:"binary"`
}

func applyInbox(_ context.Context, _ Deps, _ *herdr.Client, d stepData) error {
	if err := checkInboxPlace(d); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(d.Inbox), 0o700); err != nil {
		return err
	}
	if err := os.Mkdir(d.Inbox, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	if err := os.Chmod(d.Inbox, 0o700); err != nil {
		return err
	}
	proof := setupProof{Inbox: d.Inbox}
	for _, path := range d.PolicyFiles {
		entry, err := proofOf(path)
		if err != nil {
			return fmt.Errorf("policy file: %w", err)
		}
		proof.Rules = append(proof.Rules, entry)
	}
	if len(proof.Rules) == 0 {
		return errors.New("no sandbox policy file found to prove; the setup proof needs at least one")
	}
	binary, err := proofOf(d.Executable)
	if err != nil {
		return fmt.Errorf("herdsman binary: %w", err)
	}
	proof.Binary = binary
	proof.PolicyVerified = true
	b, err := json.Marshal(proof)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(d.Inbox, "setup.json"), b, 0o600); err != nil {
		return err
	}
	for name, content := range map[string]string{"watch-targets.json": "[]", "resume-targets.json": "{}"} {
		if err := writeOnce(filepath.Join(d.Inbox, name), []byte(content), 0o600); err != nil {
			return err
		}
	}
	return nil
}

// checkInboxPlace is the probe behind policy_verified: the inbox must lie
// outside the repository, the only tree an implementer can always write.
func checkInboxPlace(d stepData) error {
	rel, err := filepath.Rel(d.Repo, d.Inbox)
	if err != nil {
		return err
	}
	if rel == "." || !strings.HasPrefix(rel, "..") {
		return fmt.Errorf("the inbox %s lies inside the repository", d.Inbox)
	}
	return nil
}

func proofOf(path string) (proofEntry, error) {
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return proofEntry{}, err
	}
	sum, err := inbox.DigestFile(real)
	if err != nil {
		return proofEntry{}, err
	}
	return proofEntry{Path: real, Checksum: sum}, nil
}

// lacksPolicyFile reports whether a step makes the inbox's setup proof, was planned without a
// policy file to prove, and finds no setup.json. One that is there, or that cannot be looked
// at, is for the step itself to judge.
func lacksPolicyFile(st ops.StepSpec) bool {
	if st.Effect != effectInbox && st.Effect != effectCoreChannel {
		return false
	}
	d, err := decode(ops.Step{StepSpec: st})
	if err != nil || len(d.PolicyFiles) > 0 {
		return false
	}
	_, err = os.Lstat(filepath.Join(d.Inbox, "setup.json"))
	return errors.Is(err, fs.ErrNotExist)
}

// LacksPolicyFile reports whether a start with these steps would fail at its inbox, because
// it has no sandbox policy file to prove.
func LacksPolicyFile(spec ops.Spec) bool { return slices.ContainsFunc(spec.Steps, lacksPolicyFile) }

// StoppedWithoutPolicyFile reports whether a start ended at the step of its inbox and has no
// sandbox policy file to prove, so that the same plan ends there again. A start that got
// further ended for another reason.
func StoppedWithoutPolicyFile(op *ops.Operation) bool {
	at := slices.IndexFunc(op.Steps, func(st ops.Step) bool { return st.State != ops.StepDone })
	return at >= 0 && lacksPolicyFile(op.Steps[at].StepSpec)
}

func probeInbox(_ context.Context, _ Deps, _ *herdr.Client, d stepData) (ops.Verdict, string, error) {
	if _, err := os.Stat(filepath.Join(d.Inbox, "setup.json")); err == nil {
		return ops.Matches, "", nil
	}
	return ops.Absent, "", nil
}

type peerIdentity struct {
	Pane    string `json:"pane"`
	Session any    `json:"session"`
}

// applyTargets records every enrolled pane as a card-watch target.
func applyTargets(ctx context.Context, deps Deps, c *herdr.Client, d stepData) error {
	targets := make([]peerIdentity, 0, len(d.Peers))
	for _, name := range d.Peers {
		record, err := c.AgentGet(ctx, name)
		if err != nil {
			return fmt.Errorf("agent %s: %w", name, err)
		}
		id, code, note := deps.verifier(c).Live(ctx, inbox.Ref{Backend: deps.provider(c).Backend(), Pane: record.PaneID})
		if code != inbox.LiveOK {
			return fmt.Errorf("agent %s has no live identity: %s", name, note)
		}
		targets = append(targets, peerIdentity{Pane: id.Pane, Session: map[string]any{"agent": id.Session.Agent, "kind": id.Session.Kind, "source": id.Session.Source, "value": id.Session.Value}})
	}
	b, err := json.Marshal(targets)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(d.Inbox, "watch-targets.json"), b, 0o600)
}

func probeTargets(_ context.Context, _ Deps, _ *herdr.Client, d stepData) (ops.Verdict, string, error) {
	b, err := os.ReadFile(filepath.Join(d.Inbox, "watch-targets.json"))
	if err != nil || bytes.Equal(b, []byte("[]")) {
		return ops.Absent, "", nil
	}
	return ops.Matches, "", nil
}

func runChannel(ctx context.Context, deps Deps, d stepData, pane, action string, args ...string) error {
	if deps.Channel == nil {
		return errors.New("this build has no channel runner")
	}
	return deps.Channel(ctx, ChannelCall{Inbox: d.Inbox, Socket: d.Socket, Executable: d.Executable, Pane: pane, Action: action, Args: args, Generation: d.Enrollment})
}

func applyPropose(ctx context.Context, deps Deps, c *herdr.Client, d stepData) error {
	record, err := c.AgentGet(ctx, d.Name)
	if err != nil {
		return fmt.Errorf("agent %s: %w", d.Name, err)
	}
	if d.Enrollment, err = enrollmentFor(ctx, deps, c, d); err != nil {
		return err
	}
	if err := runChannel(ctx, deps, d, record.PaneID, ChannelRegister, "propose", d.Name, d.Role); err != nil {
		return fmt.Errorf("enroll %s: %w", d.Name, err)
	}
	return nil
}

// enrollmentFor is the generation to enroll a party in: the recorded one, or
// zero for the one its name has. A start that follows a failed one can find
// both agents of the pair (Peers) still at work, and then no other is begun.
func enrollmentFor(ctx context.Context, deps Deps, c *herdr.Client, d stepData) (int, error) {
	if d.Enrollment == 0 || len(d.Peers) == 0 {
		return d.Enrollment, nil
	}
	for _, name := range d.Peers {
		all, err := (&inbox.Root{Dir: d.Inbox}).Enrollments(name)
		if err != nil {
			return 0, err
		}
		if len(all) == 0 {
			continue
		}
		newest := all[len(all)-1]
		if newest.Generation >= d.Enrollment {
			return d.Enrollment, nil // the other party of the pair began it
		}
		id, err := liveIdentity(ctx, deps, c, name)
		if err != nil {
			return 0, err
		}
		if !id.Same(newest.Identity) {
			return d.Enrollment, nil
		}
	}
	return 0, nil
}

// liveIdentity is the pane and the session of the agent that runs under name.
func liveIdentity(ctx context.Context, deps Deps, c *herdr.Client, name string) (inbox.Identity, error) {
	record, err := c.AgentGet(ctx, name)
	if err != nil {
		return inbox.Identity{}, fmt.Errorf("agent %s: %w", name, err)
	}
	id, code, note := deps.verifier(c).Live(ctx, inbox.PaneRef(record.PaneID))
	if code != inbox.LiveOK {
		return inbox.Identity{}, fmt.Errorf("agent %s has no live identity: %s", name, note)
	}
	return id, nil
}

// probePropose looks for the agent that runs now, in the generation it is to
// have: after a stop the pending pair still names the one that ended.
func probePropose(ctx context.Context, deps Deps, c *herdr.Client, d stepData) (ops.Verdict, string, error) {
	b, err := os.ReadFile(filepath.Join(d.Inbox, "peers"))
	if err != nil {
		return ops.Absent, "", nil
	}
	peers, _ := inbox.ValidRegistry(b)
	at := slices.IndexFunc(peers, func(p inbox.Peer) bool { return p.Name == d.Name })
	if at < 0 {
		return ops.Absent, "", nil
	}
	id, err := liveIdentity(ctx, deps, c, d.Name)
	if err != nil {
		return ops.Unknown, "", err
	}
	if !id.Same(peers[at].Identity) {
		return ops.Absent, d.Name + " is enrolled with another pane or session", nil
	}
	n, err := enrollmentFor(ctx, deps, c, d)
	if err != nil {
		return ops.Unknown, "", err
	}
	if n > 0 && !enrolledAt(d, d.Name, n) {
		return ops.Absent, d.Name + " is enrolled in an earlier generation", nil
	}
	return ops.Matches, "", nil
}

// enrolledAt reports whether a name's newest enrollment is of generation n.
func enrolledAt(d stepData, name string, n int) bool {
	all, err := (&inbox.Root{Dir: d.Inbox}).Enrollments(name)
	return err == nil && len(all) > 0 && all[len(all)-1].Generation == n
}

// leftBehind says which messages the agents before this one were sent under its
// name and did not acknowledge. They are named and not delivered: each was for
// an agent that ended, and the pair decides what still holds.
func leftBehind(d stepData) string {
	if d.Enrollment == 0 || d.Inbox == "" {
		return ""
	}
	ids, err := (&inbox.Root{Dir: d.Inbox}).LeftBehind(d.Name)
	if err != nil {
		return "Whether the agent before you left messages that it did not acknowledge is not known: " + err.Error() + "."
	}
	if len(ids) == 0 {
		return ""
	}
	more := ""
	if n := len(ids) - maxLeftBehind; n > 0 {
		ids, more = ids[n:], fmt.Sprintf(" and %d older ones", n)
	}
	return "The agent before you was sent messages that it did not acknowledge: " + strings.Join(ids, ", ") + more +
		". They are records at " + filepath.Join(d.Inbox, "ids") + "/<id>/envelope and are not delivered to you; ask the other agent of the pair before you act on one."
}

// maxLeftBehind is how many messages leftBehind names, the latest ones.
const maxLeftBehind = 20

func handshakeBody(d stepData) string { return stepRecord(d, "handshake-body") }

func handshakeText(d stepData) string {
	return fmt.Sprintf("handshake %s: adjutant %s, orchestrator %s\n", d.Route, d.Adjutant, d.Orchestrator)
}

// applyHandshake seeds the pair's first message. The nonce derives from the
// route, so a retried handshake is recognizably the same one.
func applyHandshake(ctx context.Context, deps Deps, c *herdr.Client, d stepData) error {
	if sent, err := handshakeSent(d); err != nil || sent {
		return err
	}
	record, err := c.AgentGet(ctx, d.Adjutant)
	if err != nil {
		return fmt.Errorf("agent %s: %w", d.Adjutant, err)
	}
	if err := writeFileNew(handshakeBody(d), []byte(handshakeText(d))); err != nil {
		return err
	}
	if err := runChannel(ctx, deps, d, record.PaneID, ChannelSend, d.Adjutant, d.Orchestrator, handshakeBody(d), "observation"); err != nil {
		return fmt.Errorf("seed the handshake: %w", err)
	}
	return writeFileNew(handshakeBody(d)+".sent", nil)
}

func probeHandshake(_ context.Context, _ Deps, _ *herdr.Client, d stepData) (ops.Verdict, string, error) {
	sent, err := handshakeSent(d)
	switch {
	case err != nil:
		return ops.Unknown, "", err
	case sent:
		return ops.Matches, "", nil
	}
	return ops.Absent, "", nil
}

// handshakeSent reports whether the inbox got the pair's first message. A crash
// can fall between the send and its stamp, so a message that is there without
// one, handled or not, gets it now, for a later start that finds it gone. A
// stamp of an earlier version names no start and can be of a deleted route's
// inbox: it counts only with the message, since a second handshake does no harm
// and a missing one leaves the pair without its channel. A stamp also says
// nothing once this start enrolled the orchestrator in a new generation, and a
// message to an earlier one is not this orchestrator's.
func handshakeSent(d stepData) (bool, error) {
	stamp := handshakeBody(d) + ".sent"
	renewed := d.Enrollment > 0 && enrolledAt(d, d.Orchestrator, d.Enrollment)
	if d.Start != "" && !renewed && exists(stamp) {
		return true, nil
	}
	earlier, err := (&inbox.Root{Dir: d.Inbox}).EarlierMail(d.Orchestrator)
	if err != nil {
		return false, err
	}
	for _, state := range []string{"new", "ready", "cur"} {
		for _, f := range inbox.MdFiles(filepath.Join(d.Inbox, d.Orchestrator, state)) {
			if m, ok := inbox.Envelope(d.Inbox, f); ok && m["from"] == d.Adjutant && m["body"] == handshakeText(d) && !earlier(f) {
				return true, writeFileNew(stamp, nil)
			}
		}
	}
	return false, nil
}
