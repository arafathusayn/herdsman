package route

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/arafathusayn/herdsman/internal/herdr"
	"github.com/arafathusayn/herdsman/internal/herdrapp"
	"github.com/arafathusayn/herdsman/internal/inbox"
	"github.com/arafathusayn/herdsman/internal/launch"
	"github.com/arafathusayn/herdsman/internal/ops"
	"github.com/arafathusayn/herdsman/internal/policy"
	"github.com/arafathusayn/herdsman/internal/profile"
	"github.com/arafathusayn/herdsman/internal/routename"
	"github.com/arafathusayn/herdsman/internal/runtime"
	"github.com/arafathusayn/herdsman/internal/runtime/core"
	"github.com/arafathusayn/herdsman/internal/runtime/coreconfig"
	"github.com/arafathusayn/herdsman/internal/runtime/legacytui"
	"github.com/arafathusayn/herdsman/internal/secrets"
)

// OperationKind names a route's start in the journal.
const OperationKind = "route.up"

// TopicStarted is the outbox topic of a route whose start has finished.
const TopicStarted = "route.started"

// StepsOperation is the marker folder of a route's start. It is a fixed name,
// not the operation's id: a later operation of the same route must read the
// markers of the earlier one, or a step that ran would look as if it never did.
const StepsOperation = "up"

// DefaultAgentTimeout bounds one agent start; herdr accepts at most five minutes.
const DefaultAgentTimeout = 2 * time.Minute

// The effect names.
const (
	effectFolder    = "route.folder"
	effectInbox     = "route.inbox"
	effectWorkspace = "route.workspace"
	effectPane      = "route.pane"
	effectPrelude   = "route.prelude"
	effectAgent     = "route.agent"
	effectTargets   = "route.targets"
	effectAttach    = "route.attach"
	effectPropose   = "route.propose"
	effectApprove   = "route.approve"
	effectService   = "route.service"
	effectHandshake = "route.handshake"
	effectBrief     = "route.brief"
	effectClone     = "route.clone"
)

// The pane labels of a route.
const (
	roleAdjutant     = "adjutant"
	roleOrchestrator = "orchestrator"
	labelCourier     = "courier"
	labelCardWatch   = "card-watch"
	labelCheckpoint  = "checkpointer"
)

var routeNameRe = routename.New

// UpRequest is everything a route's start depends on.
type UpRequest struct {
	Route, Repo, Prompt                  string
	AdjutantCommand, OrchestratorCommand string
	AdjutantKind, OrchestratorKind       string
	AdjutantProbe                        string // a probe for the adjutant's first prelude step, shell words
	AdjutantOnce                         bool   // the adjutant's prelude steps never rerun
	NoAdjutant, PairManual               bool
	ConfigPath, HerdrSocket, PrivateHome string
	Executable                           string
	Date                                 string // the date in the route folder's name, YYYY-MM-DD
	PolicyFiles, Kinds                   []string
	// Launch, from the configuration, starts the role that has no command line.
	Launch *launch.Spec
	// Policy is the composed policy for this repository.
	Policy policy.Policy
	// SecretRefs lists the keychain references for the coordinators' panes.
	SecretRefs string
	// Protected names paths a sandbox root may not hold.
	Protected []string
	// Backend is the resolved execution backend (runtime.Resolve). Empty is
	// the Herdr TUI, as every start journaled before backends existed.
	Backend string
	// Core configures a start on herdr-core; the daemon fills it.
	Core *CoreLaunch
	// Named are the names the route's journaled start gave, which a route
	// keeps; nil when there is none.
	Named *Names
	// Held are the names that other routes have, which this one must not take.
	Held []Names
}

// UpPlan is the computed start: the journal's operation and what to print.
type UpPlan struct {
	Key                            string
	Folder, Inbox, Workspace       string
	AdjutantName, OrchestratorName string
	Spec                           ops.Spec
	Text                           string
	// Prelude maps a step number to its launch step.
	Prelude map[int]launch.Step
}

// stepData is the part of a plan an effect needs. It is written into each
// journal step, so a restarted daemon needs nothing else.
type stepData struct {
	Key          string            `json:"key"`
	Route        string            `json:"route"`
	Repo         string            `json:"repo"`
	Folder       string            `json:"folder"`
	Inbox        string            `json:"inbox,omitempty"`
	Workspace    string            `json:"workspace"`
	Socket       string            `json:"socket"`
	Executable   string            `json:"executable"`
	Label        string            `json:"label,omitempty"`
	Group        string            `json:"group,omitempty"`
	Env          map[string]string `json:"env,omitempty"`
	Prompt       string            `json:"prompt,omitempty"`
	Config       string            `json:"config,omitempty"`
	PolicyFiles  []string          `json:"policy_files,omitempty"`
	N            int               `json:"n,omitempty"`
	Launch       *launch.Step      `json:"launch,omitempty"`
	TimeoutMS    int64             `json:"timeout_ms,omitempty"`
	Name         string            `json:"name,omitempty"`
	Kind         string            `json:"kind,omitempty"`
	Args         []string          `json:"args,omitempty"`
	Role         string            `json:"role,omitempty"`
	Adjutant     string            `json:"adjutant,omitempty"`
	Orchestrator string            `json:"orchestrator,omitempty"`
	Line         string            `json:"line,omitempty"`
	Manual       bool              `json:"manual,omitempty"`
	Peers        []string          `json:"peers,omitempty"`
	// Enrollment is the generation of the pair for agents that replace others
	// under the same names: those a resume of a stopped route starts, or those
	// a start puts in the place of a failed one's that ended. It is journaled
	// before any of them is launched, so a retry enrolls in the same one. A
	// step of a first start, or of an earlier version, has none.
	Enrollment int `json:"enrollment,omitempty"`
	// Cwd is the folder a coordinator's pane opens in; empty means the repository.
	Cwd string `json:"cwd,omitempty"`
	// SecretRefs holds references only, so a value never enters the journal.
	SecretRefs string       `json:"secret_refs,omitempty"`
	Clone      string       `json:"clone,omitempty"`
	Branch     string       `json:"branch,omitempty"`
	Sandbox    *sandboxData `json:"sandbox,omitempty"`
	// Op is the running operation's id, filled in when a step is decoded.
	Op string `json:"-"`
	// Start is the start whose records in the route folder the step reads and
	// writes, since a kept folder also holds those of earlier starts: its own,
	// or for a retry those of the first start that failed (Retry). A start's
	// own steps are journaled before its id exists, with ownStart. A step
	// journaled before records had an owner has none and keeps their old place.
	Start string `json:"start,omitempty"`
	// Tag says which delivery a prompt step is, for its record.
	Tag string `json:"tag,omitempty"`
	// Control is set on the steps of a pause, resume, stop or delete.
	Control *controlData `json:"control,omitempty"`
	// Backend is the execution backend the route runs on. A step journaled
	// before backends existed has none and reads as the Herdr TUI.
	Backend string `json:"backend,omitempty"`
	// Core is set on the steps of a herdr-core launch.
	Core *coreData `json:"core,omitempty"`
	// Unapproved, on the resume step of an agent, is its launch when the journal
	// showed that the start still waits for the approval of its pair, so that
	// the agent was given no work. A step journaled before it existed has none.
	Unapproved string `json:"unapproved,omitempty"`
}

// ownStart as a step's Start is the operation the step belongs to.
const ownStart = "self"

// stepRecord is where a start's step keeps a record of what it did.
func stepRecord(d stepData, name string) string {
	return filepath.Join(d.Folder, ".steps", d.Start, name)
}

// sandboxData is what confines one agent, resolved when the agent starts
// because its folders do not exist when the route is planned.
type sandboxData struct {
	Root      string   `json:"root"`
	Grants    []string `json:"grants,omitempty"`
	Protected []string `json:"protected,omitempty"`
}

// UpKey is the idempotency key of a route's start.
func UpKey(repo, name string) string { return "up:" + repo + ":" + name }

// Facts is what the journal says about a route's start.
type Facts struct{ Route, Folder, Inbox, Workspace, Socket string }

// Describe reads a start's facts from its first step.
func Describe(op *ops.Operation) Facts {
	if len(op.Steps) == 0 {
		return Facts{}
	}
	d, err := decode(op.Steps[0])
	if err != nil {
		return Facts{}
	}
	// On herdr-core the first step is made before the inbox has its name.
	return Facts{Route: d.Route, Folder: d.Folder, Inbox: cmp.Or(d.Inbox, journaledInbox(op)), Workspace: d.Workspace, Socket: d.Socket}
}

// BackendOf is the execution backend a journaled start runs on. A start
// journaled before backends existed is a Herdr TUI start.
func BackendOf(op *ops.Operation) string {
	if len(op.Steps) == 0 {
		return runtime.BackendTUI
	}
	d, err := decode(op.Steps[0])
	if err != nil {
		return runtime.BackendTUI
	}
	return runtime.LegacyBackend(d.Backend)
}

// Agent is one coordinator a journaled start launches.
type Agent struct {
	Name, Role, Kind, Socket, Backend string
}

// AgentsOf lists the agents a journaled start launches, in start order.
func AgentsOf(op *ops.Operation) []Agent {
	var out []Agent
	for _, st := range op.Steps {
		if st.Effect != effectAgent {
			continue
		}
		d, err := decode(st)
		if err != nil {
			continue
		}
		out = append(out, Agent{Name: d.Name, Role: d.Label, Kind: d.Kind, Socket: d.Socket, Backend: runtime.LegacyBackend(d.Backend)})
	}
	return out
}

// PlanOf rebuilds a plan from a journaled start, so a resume needs none of the
// original flags and cannot differ from what was journaled.
func PlanOf(op *ops.Operation) (*UpPlan, error) {
	p := &UpPlan{Prelude: map[int]launch.Step{}, Text: op.Plan}
	spec := ops.Spec{Kind: op.Kind, Plan: op.Plan, Preconditions: op.Preconditions}
	for _, st := range op.Steps {
		d, err := decode(st)
		if err != nil {
			return nil, fmt.Errorf("step %d: %w", st.Ordinal, err)
		}
		p.Key, p.Folder, p.Inbox, p.Workspace = d.Key, d.Folder, d.Inbox, d.Workspace
		if d.Launch != nil {
			p.Prelude[d.N] = *d.Launch
		}
		spec.Steps = append(spec.Steps, st.StepSpec)
	}
	spec.Key = p.Key
	p.Spec = spec
	return p, nil
}

// SamePlan reports whether the steps of spec, a new plan, do what the start op
// was journaled to do. It compares the data of the steps, because the text of a
// plan holds neither the prompt nor the value of a variable. Every field counts,
// also one that this version does not know, except those that plainSteps names.
func SamePlan(spec ops.Spec, op *ops.Operation) bool {
	journaled := make([]ops.StepSpec, 0, len(op.Steps))
	for _, st := range op.Steps {
		journaled = append(journaled, st.StepSpec)
	}
	was, retry, err := plainSteps(journaled)
	if err != nil {
		return false
	}
	planned := spec.Steps
	if retry && !slices.ContainsFunc(journaled, isCoreRestart) {
		planned = slices.DeleteFunc(slices.Clone(planned), isCoreRestart) // Retry left it out.
	}
	is, _, err := plainSteps(planned)
	return err == nil && reflect.DeepEqual(is, was)
}

func isCoreRestart(st ops.StepSpec) bool { return st.Effect == effectCoreRestart }

// plainSteps is steps as plain data without what differs between two plans of
// one request: the ids that each plan generates, and what Retry adds to a start
// that follows a failed one, which retry reports. An id that is missing stays
// missing.
func plainSteps(steps []ops.StepSpec) (out []map[string]any, retry bool, err error) {
	for _, st := range steps {
		data, err := plainData(st.Spec)
		if err != nil {
			return nil, false, fmt.Errorf("%s: %w", st.Name, err)
		}
		if start, _ := data["start"].(string); start != "" && start != ownStart {
			retry = true
			data["start"] = ownStart
			delete(data, "enrollment")
			if st.Effect == effectPropose {
				delete(data, "peers")
			}
		}
		if coreStep, ok := data["core"].(map[string]any); ok {
			withoutIDs(coreStep)
		}
		raw, err := json.Marshal(st)
		if err != nil {
			return nil, false, err
		}
		step, err := plainData(string(raw))
		if err != nil {
			return nil, false, err
		}
		step["spec"] = data
		out = append(out, step)
	}
	return out, retry, nil
}

// withoutIDs puts one word in the place of each id that planCore generates in a
// step's core data: the execution of a launch and what is derived from it.
func withoutIDs(coreStep map[string]any) {
	const generated = "generated"
	replace := func(in any, keys ...string) {
		fields, _ := in.(map[string]any)
		for _, key := range keys {
			if id, _ := fields[key].(string); id != "" {
				fields[key] = generated
			}
		}
	}
	if intents, ok := coreStep["intents"].([]any); ok {
		for i := range intents {
			intents[i] = generated
		}
	}
	l, ok := coreStep["launch"].(map[string]any)
	if !ok {
		return
	}
	replace(l, "execution", "intent", "name")
	replace(l["placement"], "tab")
	replace(l["descriptor"], "execution", "intent")
	wrapper, _ := l["wrapper"].([]any)
	if i := slices.Index(wrapper, any("--intent")); i >= 0 && i+1 < len(wrapper) {
		wrapper[i+1] = generated
	}
}

// plainData reads a JSON object without losing a field or a digit.
func plainData(text string) (map[string]any, error) {
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	var data map[string]any
	err := dec.Decode(&data)
	if err == nil && data == nil {
		err = errors.New("no object")
	}
	return data, err
}

// Retry makes spec the start that follows failed, whose agents and services can
// still run. The records of what failed sent, and of a failed start before it,
// stay in force under their owner, so nothing is sent again. An agent that ended
// is started again, and the pair is then enrolled as its next generation. The
// phase that an earlier delete left is ended only if failed never got to it and
// no verb has acted on the route since: the hold can then be a person's.
func Retry(spec ops.Spec, failed *ops.Operation, acted bool) (ops.Spec, error) {
	if len(failed.Steps) == 0 {
		return spec, errors.New("the failed start has no steps")
	}
	first, err := decode(failed.Steps[0])
	if err != nil {
		return spec, fmt.Errorf("the failed start: %w", err)
	}
	restart := !acted && slices.ContainsFunc(failed.Steps, func(st ops.Step) bool {
		return st.Effect == effectCoreRestart && st.State != ops.StepDone
	})
	pair, enrollment, err := nextPair(spec)
	if err != nil {
		return spec, err
	}
	var steps []ops.StepSpec
	for _, st := range spec.Steps {
		if st.Effect == effectCoreRestart && !restart {
			continue
		}
		var d stepData
		if err := json.Unmarshal([]byte(st.Spec), &d); err != nil {
			return spec, fmt.Errorf("%s: %w", st.Name, err)
		}
		d.Start = first.Start
		switch st.Effect {
		case effectPropose:
			d.Enrollment, d.Peers = enrollment, pair
		case effectHandshake, effectCoreEnroll, effectCoreHandshake, effectCoreBrief:
			d.Enrollment = enrollment
		}
		raw, err := json.Marshal(d)
		if err != nil {
			return spec, err
		}
		st.Spec = string(raw)
		steps = append(steps, st)
	}
	spec.Steps = steps
	return spec, nil
}

// nextPair is the pair that a planned start enrolls and the generation after
// every one its names had, or zero for a pair that was never enrolled.
func nextPair(spec ops.Spec) ([]string, int, error) {
	for _, st := range spec.Steps {
		if st.Effect != effectHandshake && st.Effect != effectCoreHandshake {
			continue
		}
		var d stepData
		if err := json.Unmarshal([]byte(st.Spec), &d); err != nil {
			return nil, 0, fmt.Errorf("%s: %w", st.Name, err)
		}
		pair := []string{d.Adjutant, d.Orchestrator}
		n, err := (&inbox.Root{Dir: d.Inbox}).NextGeneration(pair...)
		if err != nil {
			return nil, 0, fmt.Errorf("the pair's enrollments: %w", err)
		}
		if n == 1 {
			n = 0
		}
		return pair, n, nil
	}
	return nil, 0, nil
}

// AdmitJournaled refuses to go on with a journaled start that p would not let
// begin: the repository can have become restricted after the start was planned.
func AdmitJournaled(p policy.Policy, op *ops.Operation) error {
	for _, st := range op.Steps {
		d, err := decode(st)
		if err != nil {
			return fmt.Errorf("step %d: %w", st.Ordinal, err)
		}
		if err := admitStep(p, st, d); err != nil {
			return err
		}
	}
	return nil
}

// policySteps are the steps of a start that the profile governs. On herdr-core
// the spawn step only opens the terminal: the register step lets the wrapper
// in it run the prelude and the harness.
var policySteps = map[string]bool{effectPrelude: true, effectAgent: true, effectApprove: true, effectCoreSpawn: true, effectCoreRegister: true, effectCoreEnroll: true}

// admitStep refuses one journaled step that p would not let a start hold.
func admitStep(p policy.Policy, st ops.Step, d stepData) error {
	if !policySteps[st.Effect] || profile.ShapeFor(p) != profile.ShapeOwnClone {
		return nil
	}
	lacks := ""
	switch st.Effect {
	case effectPrelude:
		lacks = "holds a prelude"
	case effectApprove, effectCoreEnroll:
		if !d.Manual {
			lacks = "approves the pair without asking"
		}
	default:
		env := d.Env
		if d.Core != nil {
			env = d.Core.Launch.Descriptor.Env
		}
		switch {
		case d.Sandbox == nil:
			lacks = "has no sandbox"
		case d.Core != nil && len(d.Core.Launch.Descriptor.Prelude) > 0:
			lacks = "holds a prelude"
		case !onlyChannelEnv(env):
			lacks = "holds an environment"
		}
	}
	if lacks == "" {
		return nil
	}
	return fmt.Errorf("profile restricted: the start was planned under another profile, and its step %q %s; %s", st.Name, lacks, BeginAgain(d.Route))
}

// onlyChannelEnv reports whether env holds no name but those herdsman itself
// gives a coordinator, so that nothing in it came from the agent's command.
func onlyChannelEnv(env map[string]string) bool {
	for name := range env {
		switch name {
		case "HERDSMAN_ROUTE_FOLDER", "HERDSMAN_INBOX", "HERDSMAN_PREFLIGHT", "HERDSMAN_ORCHESTRATOR", "HERDSMAN_ADJUTANT", "HERDSMAN_NAME", secrets.RefsVariable:
		default:
			return false
		}
	}
	return true
}

// HarnessNames lists the programs that count as a coding agent when found
// among a caller's ancestors.
var HarnessNames = []string{"pi", "claude", "codex", "gemini", "cursor", "cursor-agent", "devin", "agy", "cline", "omp", "mastracode", "opencode", "copilot", "kimi", "kiro", "droid", "amp", "grok", "hermes", "kilo", "qodercli", "qwen", "letta", "maki", "muse"}

// DateOf returns the date in a start's route folder, so that a later call
// lands in the same folder even on another day.
func DateOf(op *ops.Operation) string {
	folder := filepath.Base(Describe(op).Folder)
	if len(folder) < 10 {
		return ""
	}
	return folder[len(folder)-10:]
}

// compiled is one coordinator's launch.
type compiled struct {
	role, name, kind, line string
	spec                   launch.Spec
}

// PlanUp computes a route's start without touching anything.
func PlanUp(q UpRequest) (*UpPlan, error) {
	if !routeNameRe.MatchString(q.Route) {
		return nil, fmt.Errorf("the route name %q must be lower-case letters, digits and hyphens", q.Route)
	}
	if !filepath.IsAbs(q.Repo) {
		return nil, fmt.Errorf("the repository path %q is not absolute", q.Repo)
	}
	if q.Prompt == "" {
		return nil, errors.New("the route has no prompt")
	}
	if strings.ContainsFunc(q.Prompt, func(r rune) bool { return r == 0 }) {
		return nil, errors.New("the prompt holds a NUL byte")
	}
	if q.Launch != nil && q.OrchestratorCommand == "" && !q.NoAdjutant && q.AdjutantCommand == "" {
		return nil, errors.New("[launch] describes one agent; give the other coordinator its command with -a or -o")
	}
	repoName := filepath.Base(q.Repo)
	names, err := q.names()
	if err != nil {
		return nil, err
	}
	p := &UpPlan{
		Key:              UpKey(q.Repo, q.Route),
		Folder:           filepath.Join(q.Repo, ".herdsman", q.Route+"-"+q.Date),
		Workspace:        names.Workspace,
		OrchestratorName: names.Orchestrator,
		Prelude:          map[int]launch.Step{},
	}
	stepsDir, err := launch.StepsDir(p.Folder, StepsOperation)
	if err != nil {
		return nil, err
	}
	base := stepData{Key: p.Key, Route: q.Route, Repo: q.Repo, Folder: p.Folder, Workspace: p.Workspace, Socket: q.HerdrSocket, Executable: q.Executable, Backend: q.Backend, Start: ownStart}
	var coordinators []compiled
	if !q.NoAdjutant {
		p.AdjutantName = names.Adjutant
		p.Inbox = filepath.Join(q.PrivateHome, p.Workspace)
		base.Inbox = p.Inbox
		c, err := compileRole(roleAdjutant, p.AdjutantName, q.AdjutantCommand, q.AdjutantKind, "--adjutant-kind", q)
		if err != nil {
			return nil, err
		}
		if err := applyAdjutantOptions(&c, q); err != nil {
			return nil, err
		}
		coordinators = append(coordinators, c)
	}
	orchestrator, err := compileRole(roleOrchestrator, p.OrchestratorName, q.OrchestratorCommand, q.OrchestratorKind, "--orchestrator-kind", q)
	if err != nil {
		return nil, err
	}
	coordinators = append(coordinators, orchestrator)
	if err := admit(q, coordinators); err != nil {
		return nil, err
	}
	if _, err := secrets.ParseRefs(q.SecretRefs); err != nil {
		return nil, err
	}
	if runtime.LegacyBackend(q.Backend) == runtime.BackendCore {
		var text strings.Builder
		fmt.Fprintf(&text, "route: %s\nfolder: %s\nspace: %s\n", q.Route, p.Folder, p.Workspace)
		if p.Inbox != "" {
			fmt.Fprintf(&text, "inbox: %s\n", p.Inbox)
		}
		if q.ConfigPath != "" {
			fmt.Fprintf(&text, "config: %s\n", q.ConfigPath)
		}
		steps, err := planCore(q, p, coordinators, &text)
		if err != nil {
			return nil, err
		}
		announceStarted(steps, p, q)
		p.Spec = ops.Spec{Key: p.Key, Kind: OperationKind, Plan: text.String(), Steps: steps}
		p.Text = text.String()
		return p, nil
	}
	channelEnv := map[string]string{"HERDSMAN_ROUTE_FOLDER": p.Folder}
	if !q.NoAdjutant {
		channelEnv["HERDSMAN_INBOX"] = p.Inbox
		channelEnv["HERDSMAN_PREFLIGHT"] = filepath.Join(p.Inbox, "setup.json")
		channelEnv["HERDSMAN_ORCHESTRATOR"] = p.OrchestratorName
		channelEnv["HERDSMAN_ADJUTANT"] = p.AdjutantName
	}

	var steps []ops.StepSpec
	add := func(name, effect, key string, retry ops.Retry, d stepData) {
		b, err := json.Marshal(d)
		if err != nil {
			panic(err) // the struct holds only strings, numbers and maps
		}
		steps = append(steps, ops.StepSpec{Name: name, Effect: effect, Key: key, Spec: string(b), Retry: retry})
	}
	with := func(edit func(*stepData)) stepData {
		d := base
		edit(&d)
		return d
	}

	var text strings.Builder
	fmt.Fprintf(&text, "route: %s\nfolder: %s\nworkspace: %s\n", q.Route, p.Folder, p.Workspace)
	if p.Inbox != "" {
		fmt.Fprintf(&text, "inbox: %s\n", p.Inbox)
	}
	if q.ConfigPath != "" {
		fmt.Fprintf(&text, "config: %s\n", q.ConfigPath)
	}

	add("create the route folder", effectFolder, "folder:"+p.Folder, ops.RetryIdempotent, with(func(d *stepData) {
		d.Prompt, d.Config, d.Adjutant, d.Orchestrator = q.Prompt, q.ConfigPath, p.AdjutantName, p.OrchestratorName
	}))
	if !q.NoAdjutant {
		add("create the private inbox", effectInbox, "inbox:"+p.Inbox, ops.RetryIdempotent, with(func(d *stepData) { d.PolicyFiles = q.PolicyFiles }))
	}
	secretEnv(channelEnv, q)
	firstEnv := mergeEnv(channelEnv, coordinators[0].spec.Env)
	sandboxes := map[string]*sandboxData{}
	if profile.ShapeFor(q.Policy) == profile.ShapeOwnClone {
		fmt.Fprintf(&text, "profile: restricted\n")
		for _, c := range coordinators {
			clone := filepath.Join(filepath.Dir(q.Repo), repoName+".worktrees", q.Route+"-"+c.role)
			fmt.Fprintf(&text, "%s clone: %s\n", c.role, clone)
			add("clone the repository for the "+c.role, effectClone, "clone:"+c.role, ops.RetryIdempotent, with(func(d *stepData) {
				d.Clone, d.Branch = clone, q.Route+"-"+c.role
			}))
			sandbox := &sandboxData{Root: clone, Grants: []string{p.Folder}, Protected: slices.Concat([]string{filepath.Join(q.Repo, ".git")}, q.Protected, q.PolicyFiles)}
			if p.Inbox != "" {
				sandbox.Grants = append(sandbox.Grants, p.Inbox)
			}
			sandboxes[c.role] = sandbox
		}
	}
	add("create the workspace", effectWorkspace, "workspace:"+p.Workspace, ops.RetryIdempotent, with(func(d *stepData) { d.Env, d.SecretRefs, d.Cwd = firstEnv, q.SecretRefs, coordinators[0].spec.Cwd }))
	for _, c := range coordinators {
		add("open the "+c.role+" pane", effectPane, "pane:"+c.role, ops.RetryIdempotent, with(func(d *stepData) {
			d.Label, d.Group, d.Env, d.SecretRefs, d.Cwd = c.role, "coordinators", mergeEnv(channelEnv, c.spec.Env), q.SecretRefs, c.spec.Cwd
		}))
	}
	n := 0
	for _, c := range coordinators {
		plan, err := launch.NewPlan(c.spec, stepsDir)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", c.role, err)
		}
		fmt.Fprintf(&text, "\n%s: %s (kind %s)\ncommand: %s\n", c.role, c.name, c.kind, c.line)
		for i, step := range c.spec.Prelude {
			n++
			step := step
			retry := ops.RetryNever
			if step.RetryPolicy() == launch.RetryIdempotent {
				retry = ops.RetryIdempotent
			}
			p.Prelude[n] = step
			fmt.Fprintf(&text, "step %d: %s\n  retry: %s\n", n, plan.Steps[i].Command, plan.Steps[i].Retry)
			add(fmt.Sprintf("run prelude step %d", n), effectPrelude, "prelude:"+strconv.Itoa(n), retry, with(func(d *stepData) {
				d.N, d.Launch, d.TimeoutMS, d.Label, d.Group, d.Env, d.SecretRefs, d.Cwd = n, &step, c.spec.Timeout().Milliseconds(), c.role, "coordinators", mergeEnv(channelEnv, c.spec.Env), q.SecretRefs, c.spec.Cwd
			}))
		}
		for _, e := range plan.Env {
			fmt.Fprintf(&text, "env: %s\n", e.Name)
		}
		fmt.Fprintf(&text, "agent: %s\n", plan.Agent)
		add("start "+c.name, effectAgent, "agent:"+c.name, ops.RetryNever, with(func(d *stepData) {
			d.Name, d.Kind, d.Args, d.Label, d.Group, d.Env, d.SecretRefs, d.Sandbox, d.Cwd = c.name, c.kind, c.spec.Command[1:], c.role, "coordinators", mergeEnv(channelEnv, c.spec.Env), q.SecretRefs, sandboxes[c.role], c.spec.Cwd
		}))
	}

	orchestratorKind := coordinators[len(coordinators)-1].kind
	if q.NoAdjutant {
		add("send the first brief", effectBrief, "brief:"+p.OrchestratorName, ops.RetryNever, with(func(d *stepData) {
			d.Name, d.Tag, d.Prompt = p.OrchestratorName, tagBrief, skillPrefix(orchestratorKind)+"herdsman run "+shellQuote(q.Prompt)
		}))
		addCheckpointer(add, with, orchestratorKind, p, channelEnv, q)
		announceStarted(steps, p, q)
		p.Spec = ops.Spec{Key: p.Key, Kind: OperationKind, Plan: text.String(), Steps: steps}
		p.Text = text.String()
		return p, nil
	}

	identities := []string{p.AdjutantName, p.OrchestratorName}
	add("write the channel targets", effectTargets, "targets:"+p.Inbox, ops.RetryIdempotent, with(func(d *stepData) { d.Peers = identities }))
	adjutantKind := coordinators[0].kind
	add("attach the adjutant", effectAttach, "attach:"+p.AdjutantName, ops.RetryNever, with(func(d *stepData) {
		d.Name, d.Tag, d.Prompt = p.AdjutantName, tagAttach, skillPrefix(adjutantKind)+"herdsman adjutant --name "+p.AdjutantName+" --orchestrator "+p.OrchestratorName+" --inbox "+p.Inbox
	}))
	add("attach the orchestrator", effectAttach, "attach:"+p.OrchestratorName, ops.RetryNever, with(func(d *stepData) {
		d.Name, d.Tag, d.Prompt = p.OrchestratorName, tagAttach, skillPrefix(orchestratorKind)+"herdsman orchestrator --adjutant "+p.AdjutantName+" --name "+p.OrchestratorName+" --inbox "+p.Inbox
	}))
	for _, c := range coordinators {
		add("enroll "+c.name, effectPropose, "propose:"+c.name, ops.RetryIdempotent, with(func(d *stepData) {
			d.Name, d.Role, d.Label = c.name, c.role, c.role
		}))
	}
	add("approve the pair", effectApprove, "approve:"+p.Inbox, ops.RetryNever, with(func(d *stepData) { d.Manual = q.PairManual }))
	for _, svc := range []struct{ label, line string }{
		{labelCourier, shellQuote(q.Executable) + " message courier"},
		{labelCardWatch, shellQuote(q.Executable) + " message card-watch"},
	} {
		add("start "+svc.label, effectService, "service:"+svc.label, ops.RetryIdempotent, with(func(d *stepData) {
			d.Label, d.Group, d.Env, d.Line = svc.label, "services", channelEnv, svc.line
		}))
	}
	addCheckpointer(add, with, orchestratorKind, p, channelEnv, q)
	add("seed the handshake", effectHandshake, "handshake:"+p.Inbox, ops.RetryIdempotent, with(func(d *stepData) {
		d.Adjutant, d.Orchestrator = p.AdjutantName, p.OrchestratorName
	}))
	add("send the first brief", effectBrief, "brief:"+p.AdjutantName, ops.RetryNever, with(func(d *stepData) {
		d.Name, d.Tag, d.Prompt = p.AdjutantName, tagBrief, q.Prompt
	}))
	announceStarted(steps, p, q)
	p.Spec = ops.Spec{Key: p.Key, Kind: OperationKind, Plan: text.String(), Steps: steps}
	p.Text = text.String()
	return p, nil
}

// admit refuses a start the profile could not hold to its promises.
func admit(q UpRequest, coordinators []compiled) error {
	// herdr-core enrolls a lone orchestrator too, and that is an approval.
	if !q.NoAdjutant || runtime.LegacyBackend(q.Backend) == runtime.BackendCore {
		mode := "auto"
		if q.PairManual {
			mode = profile.PairManual
		}
		if err := profile.CheckPair(q.Policy, mode); err != nil {
			return err
		}
	}
	for _, c := range coordinators {
		if err := profile.Admit(q.Policy, c.kind); err != nil {
			return err
		}
		if err := profile.CheckHarnessArgs(q.Policy, c.spec.Command[1:]); err != nil {
			return err
		}
		// The prelude runs in the pane's shell, outside the sandbox, and an
		// environment can name another configuration for the harness.
		if profile.ShapeFor(q.Policy) == profile.ShapeOwnClone && (len(c.spec.Prelude) > 0 || len(c.spec.Env) > 0) {
			return fmt.Errorf("profile restricted: the %s's command may hold no prelude and no environment", c.role)
		}
	}
	return nil
}

// announceStarted makes the last step publish that the route has started. The
// outbox holds it in the same transaction that records the step, so a crash
// cannot lose it or announce a start that did not finish.
func announceStarted(steps []ops.StepSpec, p *UpPlan, q UpRequest) {
	payload, err := json.Marshal(map[string]any{
		"project": q.Repo,
		"values":  map[string]string{"route": q.Route, "workspace": p.Workspace, "folder": p.Folder},
	})
	if err != nil {
		panic(err) // only strings
	}
	steps[len(steps)-1].Events = []ops.Event{{Topic: TopicStarted, Payload: string(payload)}}
}

// secretEnv names the secret references for the herdsman commands an agent
// runs, so that they hide the values. A confined agent goes without: its
// sandbox can keep the keychain from a command, which then refuses to run.
func secretEnv(env map[string]string, q UpRequest) {
	if q.SecretRefs != "" && profile.ShapeFor(q.Policy) != profile.ShapeOwnClone {
		env[secrets.RefsVariable] = q.SecretRefs
	}
}

// addCheckpointer adds the checkpointer pane when the orchestrator's kind has
// a transcript the checkpointer can read.
func addCheckpointer(add func(string, string, string, ops.Retry, stepData), with func(func(*stepData)) stepData, kind string, p *UpPlan, env map[string]string, q UpRequest) {
	if kind != "claude" && kind != "codex" {
		return
	}
	add("start the checkpointer", effectService, "service:"+labelCheckpoint, ops.RetryIdempotent, with(func(d *stepData) {
		d.Label, d.Group, d.Env, d.Name, d.Line = labelCheckpoint, "coordinators", env, p.OrchestratorName, shellQuote(q.Executable)+" checkpointer"
	}))
}

func compileRole(role, name, line, kind, flag string, q UpRequest) (compiled, error) {
	if line == "" && q.Launch != nil {
		spec := *q.Launch
		resolved, err := resolveKind(spec, kind, flag, role, q.Kinds)
		if err != nil {
			return compiled{}, err
		}
		if err := ownProgram(q, role, resolved, spec); err != nil {
			return compiled{}, err
		}
		return compiled{role: role, name: name, kind: resolved, line: launch.Command{Argv: spec.Command}.String(), spec: spec}, nil
	}
	spec, err := launch.Compile(line, launch.Options{})
	if err != nil {
		var refused *launch.RefusedError
		if errors.As(err, &refused) {
			return compiled{}, fmt.Errorf("%s: %w\nwrite it in the config instead:\n%s", role, err, refused.Hint())
		}
		return compiled{}, fmt.Errorf("%s: %w", role, err)
	}
	spec.Cwd = q.Repo
	resolved, err := resolveKind(spec, kind, flag, role, q.Kinds)
	if err != nil {
		return compiled{}, err
	}
	if err := ownProgram(q, role, resolved, spec); err != nil {
		return compiled{}, err
	}
	return compiled{role: role, name: name, kind: resolved, line: line, spec: spec}, nil
}

// ownProgram refuses a program given by its path on the Herdr TUI: herdr takes a
// kind and starts its own program of that kind, never the one at the path.
func ownProgram(q UpRequest, role, kind string, spec launch.Spec) error {
	if runtime.LegacyBackend(q.Backend) != runtime.BackendTUI || !strings.ContainsRune(spec.Command[0], filepath.Separator) {
		return nil
	}
	return fmt.Errorf("%s: herdr starts its own %s and cannot start %s; write the program's name without a path, or use --backend %s", role, kind, spec.Command[0], runtime.BackendCore)
}

// resolveKind reads the harness kind from the agent command, the last program
// of the line. Only a kind herdr knows counts; anything else asks for the flag
// rather than guessing.
func resolveKind(spec launch.Spec, kind, flag, role string, kinds []string) (string, error) {
	if kind != "" {
		if len(kinds) > 0 && !slices.Contains(kinds, kind) {
			return "", fmt.Errorf("%s: herdr has no agent kind %q", role, kind)
		}
		return kind, nil
	}
	program := filepath.Base(spec.Command[0])
	if slices.Contains(kinds, program) {
		return program, nil
	}
	return "", fmt.Errorf("%s: %q is not an agent kind herdr lists; name one with %s <kind>", role, program, flag)
}

func applyAdjutantOptions(c *compiled, q UpRequest) error {
	if q.AdjutantProbe == "" && !q.AdjutantOnce {
		return nil
	}
	if len(c.spec.Prelude) == 0 {
		return errors.New("adjutant: the launch line has no prelude step to attach options to")
	}
	if q.AdjutantOnce {
		for i := range c.spec.Prelude {
			c.spec.Prelude[i].Once = true
		}
	}
	if q.AdjutantProbe != "" {
		c.spec.Prelude[0].Probe = &launch.Command{Argv: []string{"/bin/sh", "-c", q.AdjutantProbe}}
	}
	return nil
}

func mergeEnv(maps_ ...map[string]string) map[string]string {
	out := map[string]string{}
	for _, m := range maps_ {
		for k, v := range m {
			out[k] = v
		}
	}
	return out
}

func skillPrefix(kind string) string {
	if kind == "codex" {
		return "$"
	}
	return "/"
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// The channel actions.
const (
	ChannelRegister = "register"
	ChannelSend     = "send"
)

// ChannelCall is one action on a route's message channel, made as Pane.
type ChannelCall struct {
	Inbox, Socket, Executable, Pane, Action string
	Args                                    []string
	// Generation is the one an enrollment is for; zero keeps the name's own.
	Generation int
}

// Deps is what the effects reach outside the journal.
type Deps struct {
	// Channel performs a channel action.
	Channel func(context.Context, ChannelCall) error
	// Callers holds who asked, for the pair's attestation.
	Callers *Callers
	// PollEvery is the wait between marker reads (default 200 ms).
	PollEvery time.Duration
	// Poll, when set, runs once per wait; tests use it to stop a run.
	Poll func()
	// AgentTimeout bounds one agent start.
	AgentTimeout time.Duration
	// ShellWait is how long an agent waits for the shell of its pane (default 10 s).
	ShellWait time.Duration
	// Keychain reads secrets; nil is the system keychain.
	Keychain secrets.Keychain
	// Recovery makes a delete undoable; without it a delete refuses.
	Recovery Recovery
	// Down frees a route's tasks and worktrees, given the repo and route folder.
	Down func(ctx context.Context, repo, folder string) error
	// Teardown stops a route's task processes, given the repo and route folder.
	Teardown func(ctx context.Context, repo, folder string) error
	// Runtime holds the providers of the backends this build runs (nil: the
	// Herdr TUI only). A step of a backend it lacks fails with a diagnostic
	// that names the TUI; nothing falls back.
	Runtime runtime.Registry
	// Executions records the execution a launch step adopted or created (nil:
	// nothing is recorded).
	Executions func(context.Context, runtime.Execution) error
	// Services runs the supporting services of a route on herdr-core as the
	// daemon's own (nil: a core start that needs one fails by name).
	Services Services
	// CoreChannel is the daemon's pair channel for routes on herdr-core
	// (nil: a core start with an adjutant fails by name).
	CoreChannel CoreChannel
	// Launches are the launch intents of a route's starts since its last
	// delete that holds, and of their verbs, before the given resume (nil: a
	// resume of an earlier version that needs them waits for a person).
	Launches func(ctx context.Context, resume string) ([]string, error)
	// Channels is the daemon's registry of route channels, which a delete
	// tells to forget the route once its inbox is gone (nil: nothing is
	// registered, and nothing is forgotten).
	Channels ChannelRegistry
	// CoreApp is the app a herdr-core step shows its agents in, from the
	// route's [runtime.app] (nil: the provider's own).
	CoreApp func(coreconfig.App) *herdrapp.App
	// Policy reads what governs a repository now. A step that starts an agent
	// or approves a pair asks it each time it runs, since a journaled start can
	// go on long after it was planned (nil: nothing is asked).
	Policy func(repo string) (policy.Policy, error)

	// rt is the provider of the step being applied or probed.
	rt runtime.Provider
}

// DefaultRuntime is the registry of this build: the Herdr TUI only, until the
// herdr-core provider lands.
func DefaultRuntime() runtime.Registry {
	r := runtime.Registry{}
	legacytui.Register(r)
	return r
}

// open is the provider of a step's backend on the step's endpoint.
func (deps Deps) open(d stepData) (runtime.Provider, error) {
	reg := deps.Runtime
	if reg == nil {
		reg = DefaultRuntime()
	}
	p, err := reg.Open(runtime.LegacyBackend(d.Backend), d.Socket)
	if err != nil {
		return nil, err
	}
	// A core step runs with its route's app and connect timeout, as
	// journaled with the launch.
	if cp, ok := p.(*core.Provider); ok && d.Core != nil {
		if d.Core.App != nil && deps.CoreApp != nil {
			if app := deps.CoreApp(*d.Core.App); app != nil {
				cp.App = app
			}
		}
		cp.Options.ConnectTimeout = d.Core.Timeouts.ConnectTimeout()
	}
	return p, nil
}

// provider is the step's provider; a test that calls an effect directly
// gets the Herdr TUI on c.
func (deps Deps) provider(c *herdr.Client) runtime.Provider {
	if deps.rt != nil {
		return deps.rt
	}
	return legacytui.New("", c)
}

// tui is the step's provider as the Herdr TUI, for the steps that are still
// TUI-only; another backend is refused by name.
func (deps Deps) tui(c *herdr.Client) (*legacytui.Provider, error) {
	if t, ok := deps.provider(c).(*legacytui.Provider); ok {
		return t, nil
	}
	return nil, runtime.Unavailable(deps.rt.Backend(), "for this step yet")
}

// verifier is the identity check of the step's backend.
func (deps Deps) verifier(c *herdr.Client) inbox.Verifier {
	if t, ok := deps.provider(c).(*legacytui.Provider); ok {
		return t.Verifier()
	}
	// No other backend verifies through the TUI; its references stay unknown.
	return inbox.TUIVerifier{Client: c}
}

type effect struct {
	deps  Deps
	apply func(context.Context, Deps, *herdr.Client, stepData) error
	probe func(context.Context, Deps, *herdr.Client, stepData) (ops.Verdict, string, error)
}

func decode(s ops.Step) (stepData, error) {
	var d stepData
	err := json.Unmarshal([]byte(s.Spec), &d)
	d.Op = s.OpID
	if d.Start == ownStart {
		d.Start = s.OpID
	}
	return d, err
}

// Apply runs the step on its backend's provider.
func (e effect) Apply(ctx context.Context, s ops.Step) error {
	d, err := decode(s)
	if err != nil {
		return err
	}
	deps := e.deps
	if deps.Policy != nil && policySteps[s.Effect] {
		governing, err := deps.Policy(d.Repo)
		if err != nil {
			return fmt.Errorf("the configuration of %s cannot be read, so its policy is unknown: %w", d.Repo, err)
		}
		if err := admitStep(governing, s, d); err != nil {
			return err
		}
	}
	if deps.rt, err = deps.open(d); err != nil {
		return err
	}
	return e.apply(ctx, deps, legacytui.ClientOf(deps.rt), d)
}

// Probe looks for the step's effect on its backend's provider.
func (e effect) Probe(ctx context.Context, s ops.Step) (ops.Verdict, string, error) {
	d, err := decode(s)
	if err != nil {
		return ops.Unknown, "", err
	}
	deps := e.deps
	if deps.rt, err = deps.open(d); err != nil {
		return ops.Unknown, err.Error(), nil
	}
	return e.probe(ctx, deps, legacytui.ClientOf(deps.rt), d)
}

// Effects returns every effect a route's start uses.
func Effects(deps Deps) map[string]ops.Effect {
	if deps.PollEvery == 0 {
		deps.PollEvery = 200 * time.Millisecond
	}
	if deps.AgentTimeout == 0 {
		deps.AgentTimeout = DefaultAgentTimeout
	}
	if deps.ShellWait == 0 {
		deps.ShellWait = 10 * time.Second
	}
	if deps.Callers == nil {
		deps.Callers = NewCallers()
	}
	effects := controlEffects(deps)
	maps.Copy(effects, map[string]ops.Effect{
		effectFolder:    effect{deps, applyFolder, probeFolder},
		effectInbox:     effect{deps, applyInbox, probeInbox},
		effectWorkspace: effect{deps, applyWorkspace, probeWorkspace},
		effectPane:      effect{deps, applyPane, probePane},
		effectPrelude:   effect{deps, applyPrelude, probePrelude},
		effectAgent:     effect{deps, applyAgent, probeAgent},
		effectTargets:   effect{deps, applyTargets, probeTargets},
		effectAttach:    effect{deps, applyPrompt, probeSent},
		effectPropose:   effect{deps, applyPropose, probePropose},
		effectApprove:   effect{deps, applyApprove, probeApprove},
		effectService:   effect{deps, applyService, probeService},
		effectHandshake: effect{deps, applyHandshake, probeHandshake},
		effectBrief:     effect{deps, applyPrompt, probeSent},
		effectClone:     effect{deps, applyClone, probeClone},
	})
	maps.Copy(effects, coreEffects(deps))
	return effects
}

func applyPrelude(ctx context.Context, deps Deps, c *herdr.Client, d stepData) error {
	stepsDir, err := launch.StepsDir(d.Folder, StepsOperation)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(stepsDir, 0o700); err != nil {
		return err
	}
	step := *d.Launch
	marker, err := launch.ReadStepMarker(stepsDir, d.N, d.place(), step)
	if err != nil {
		return err
	}
	decision := launch.Decide(step, d.N, false, marker)
	for {
		switch decision.Action {
		case launch.ActionDone:
			return nil
		case launch.ActionFail, launch.ActionStop:
			return errors.New(decisionText(decision))
		case launch.ActionRun:
			if err := launch.PrepareStep(stepsDir, d.N, d.place(), step); err != nil {
				return err
			}
			line, err := launch.Wrap(stepsDir, d.N, step)
			if err != nil {
				return err
			}
			marker, err = submitAndWait(ctx, deps, c, d, line, func() (launch.Marker, error) { return launch.ReadStepMarker(stepsDir, d.N, d.place(), step) })
			if err != nil {
				return err
			}
			decision = launch.Decide(step, d.N, false, marker)
			if decision.Action == launch.ActionRun {
				return fmt.Errorf("step %d left no markers", d.N)
			}
		case launch.ActionProbe:
			if err := launch.ClearProbeMarkers(stepsDir, d.N); err != nil {
				return err
			}
			line, err := launch.WrapProbe(stepsDir, d.N, step)
			if err != nil {
				return err
			}
			marker, err = submitAndWait(ctx, deps, c, d, line, func() (launch.Marker, error) { return launch.ReadProbeMarker(stepsDir, d.N) })
			if err != nil {
				return err
			}
			decision = launch.DecideProbe(step, d.N, marker)
			if decision.Action == launch.ActionProbe {
				return fmt.Errorf("the probe of step %d gave no result", d.N)
			}
		default:
			return fmt.Errorf("step %d: unexpected decision %s", d.N, decision.Action)
		}
	}
}

func decisionText(d launch.Decision) string {
	if len(d.Resume) == 0 {
		return d.Reason
	}
	return d.Reason + "; resume with: " + strings.Join(d.Resume, " or ")
}

// submitAndWait types one marked line into the coordinator's pane and waits
// for its status file.
func submitAndWait(ctx context.Context, deps Deps, c *herdr.Client, d stepData, line string, read func() (launch.Marker, error)) (launch.Marker, error) {
	pane, err := ensurePane(ctx, deps, c, d)
	if err != nil {
		return launch.Marker{}, err
	}
	if err := sendLine(ctx, c, pane, line); err != nil {
		return launch.Marker{}, err
	}
	deadline := time.Now().Add(time.Duration(d.TimeoutMS) * time.Millisecond)
	for {
		marker, err := read()
		if err != nil {
			return launch.Marker{}, err
		}
		if marker.State == launch.MarkerFinished {
			return marker, nil
		}
		if time.Now().After(deadline) {
			return marker, fmt.Errorf("step %d timed out after %s", d.N, time.Duration(d.TimeoutMS)*time.Millisecond)
		}
		if deps.Poll != nil {
			deps.Poll()
		}
		select {
		case <-ctx.Done():
			return marker, ctx.Err()
		case <-time.After(deps.PollEvery):
		}
	}
}

// probePrelude tells the engine what the markers prove. It reports Absent for
// a step that may safely reach Apply again, since Apply decides from the same
// markers and never repeats what they forbid.
func probePrelude(_ context.Context, _ Deps, _ *herdr.Client, d stepData) (ops.Verdict, string, error) {
	stepsDir, err := launch.StepsDir(d.Folder, StepsOperation)
	if err != nil {
		return ops.Unknown, "", err
	}
	step := *d.Launch
	marker, err := launch.ReadStepMarker(stepsDir, d.N, d.place(), step)
	if err != nil {
		return ops.Unknown, err.Error(), nil
	}
	decision := launch.Decide(step, d.N, false, marker)
	switch decision.Action {
	case launch.ActionDone:
		return ops.Matches, decision.Reason, nil
	case launch.ActionFail:
		return ops.Different, decisionText(decision), nil
	case launch.ActionStop:
		return ops.Unknown, decisionText(decision), nil
	case launch.ActionProbe:
		// A probe that already found nothing on a once step cannot be retried.
		if m, err := launch.ReadProbeMarker(stepsDir, d.N); err == nil {
			if pd := launch.DecideProbe(step, d.N, m); pd.Action == launch.ActionStop {
				return ops.Unknown, decisionText(pd), nil
			}
		}
	}
	return ops.Absent, decision.Reason, nil
}

// applyAgent reconciles the agent's launch intent through the provider: an
// agent already there is adopted, otherwise its pane is readied and the agent
// started. The execution is then recorded.
func applyAgent(ctx context.Context, deps Deps, c *herdr.Client, d stepData) error {
	rt := deps.provider(c)
	got, err := startWhenReady(ctx, deps, rt, d, runtime.Intent{
		ID: launchIntent(d), Name: d.Name, Kind: d.Kind, Role: d.Label, Cwd: d.paneFolder(), Timeout: deps.AgentTimeout,
		Place: func(ctx context.Context) (string, []string, error) {
			args, err := confinedArgs(d)
			if err != nil {
				return "", nil, err
			}
			if err := forgetSent(ctx, rt, d); err != nil {
				return "", nil, err
			}
			pane, err := ensurePane(ctx, deps, c, d)
			return pane, args, err
		},
	})
	if err != nil {
		return err
	}
	return recordExecution(ctx, deps, rt, d, got)
}

// startWhenReady starts an agent, and tries again for a while when Herdr says that the shell of
// its pane is not ready, as that of a new pane is for some milliseconds. With this answer Herdr
// has started nothing. No other answer says that so surely, so none of them is tried again.
// Every try makes all checks anew: Herdr can have been restarted in between, or a file of the
// route can be gone.
func startWhenReady(ctx context.Context, deps Deps, rt runtime.Provider, d stepData, in runtime.Intent) (runtime.Ensured, error) {
	began := time.Now()
	for {
		if d.Control != nil {
			if err := inPlace(d); err != nil {
				return runtime.Ensured{}, err
			}
		}
		got, err := rt.EnsureExecution(ctx, in)
		var he *herdr.Error
		if !errors.As(err, &he) || he.Code != "agent_pane_busy" {
			return got, err
		}
		select {
		case <-ctx.Done():
			return got, fmt.Errorf("%w; %w", err, ctx.Err())
		case <-time.After(min(deps.PollEvery, deps.AgentTimeout-time.Since(began))):
		}
		if in.Timeout = deps.AgentTimeout - time.Since(began); in.Timeout < time.Millisecond || time.Since(began) >= deps.ShellWait {
			look, cancel := context.WithTimeout(ctx, in.Timeout)
			defer cancel()
			return got, fmt.Errorf("%w. When the pane of the %s shows a prompt, %s", err, d.Label, againAfterBusy(look, rt, d))
		}
	}
}

// againAfterBusy is the way on after a shell that stayed busy. A resume is refused while another
// agent of the route runs, so a stop has to end that one first. No answer counts as running.
func againAfterBusy(ctx context.Context, rt runtime.Provider, d stepData) string {
	if d.Control != nil {
		for _, name := range d.Control.Agents {
			if name == d.Name {
				continue
			}
			if other, err := rt.Inspect(ctx, runtime.Target{Name: name}); err != nil || other.Exists {
				return "run: herdsman stop " + d.Route + ", then resume again"
			}
		}
	}
	return "run the same command again"
}

// The tags of the texts that a start sends to an agent.
const (
	tagAttach = "attach"
	tagBrief  = "brief"
)

// forgetSent drops the records of what a start sent to an agent of this name,
// right before a new one is started: they are of an agent that is gone. A
// resume tells its new agents what they need under its own records.
func forgetSent(ctx context.Context, rt runtime.Provider, d stepData) error {
	if d.Control != nil {
		return nil
	}
	got, err := rt.Inspect(ctx, runtime.Target{Name: d.Name})
	if err != nil {
		return fmt.Errorf("look for %s before its start: %w", d.Name, err)
	}
	if got.Exists {
		return nil
	}
	for _, d.Tag = range []string{tagAttach, tagBrief} {
		if err := removeFile(sentStamp(d)); err != nil {
			return err
		}
	}
	return nil
}

// launchIntent names one agent's launch. On the Herdr TUI an agent is its
// name in its route; the pane it gets tells its generations apart.
func launchIntent(d stepData) string {
	return "up:" + d.Repo + ":" + d.Route + ":" + d.Name
}

// recordExecution writes the execution a launch adopted or created, when the
// caller keeps records.
func recordExecution(ctx context.Context, deps Deps, rt runtime.Provider, d stepData, got runtime.Ensured) error {
	if deps.Executions == nil || (got.Outcome != runtime.OutcomeAdopted && got.Outcome != runtime.OutcomeCreated) {
		return nil
	}
	now := time.Now()
	ins := got.Execution
	obs := ins.Observation
	if obs.ObservedAt.IsZero() {
		obs.ObservedAt = now
	}
	e := runtime.Execution{
		SchemaVersion: runtime.SchemaVersion, ID: runtime.NewExecutionID(), Repo: d.Repo, Route: d.Route, Agent: d.Name, Role: d.Label,
		LaunchIntent: launchIntent(d) + ":" + ins.Pane, Backend: rt.Backend(), EndpointID: d.Socket, Pane: ins.Pane,
		TerminalAddress: ins.TerminalAddress, Evidence: ins.Evidence, Cwd: d.paneFolder(), HarnessKind: d.Kind,
		Conversation: ins.Conversation, Desired: runtime.DesiredRunning, Observation: obs, Created: now, Updated: now,
	}
	if rt.Backend() == runtime.BackendTUI {
		e.TUI = &runtime.TUIBinding{Socket: d.Socket, Pane: ins.Pane}
	}
	return deps.Executions(ctx, e)
}

func probeAgent(ctx context.Context, deps Deps, c *herdr.Client, d stepData) (ops.Verdict, string, error) {
	if d.Control != nil {
		if err := inPlace(d); err != nil {
			return ops.Absent, err.Error(), nil
		}
	}
	got, err := deps.provider(c).Inspect(ctx, runtime.Target{Name: d.Name})
	if err != nil {
		return ops.Unknown, "", err
	}
	if !got.Exists {
		return ops.Absent, "no agent named " + d.Name, nil
	}
	if got.Kind != "" && got.Kind != d.Kind {
		return ops.Different, fmt.Sprintf("an agent named %s runs %s, not %s", d.Name, got.Kind, d.Kind), nil
	}
	return ops.Matches, "", nil
}

func isNotFound(err error) bool { return legacytui.IsNotFound(err) }

// sentStamp is written after a text reached an agent, the only record that a
// prompt was delivered.
func sentStamp(d stepData) string {
	return stepRecord(d, "sent-"+d.Tag+"-"+strings.ReplaceAll(d.Name, "/", "-"))
}

func applyPrompt(ctx context.Context, deps Deps, c *herdr.Client, d stepData) error {
	if _, err := os.Stat(sentStamp(d)); err == nil {
		return nil
	}
	if _, err := deps.provider(c).Deliver(ctx, runtime.Target{Name: d.Name}, runtime.Delivery{Text: d.Prompt, Tag: d.Tag}); err != nil {
		return err
	}
	return writeFileNew(sentStamp(d), nil)
}

func probeSent(_ context.Context, _ Deps, _ *herdr.Client, d stepData) (ops.Verdict, string, error) {
	if _, err := os.Stat(sentStamp(d)); err == nil {
		return ops.Matches, "", nil
	}
	return ops.Unknown, "no record that the prompt reached " + d.Name, nil
}

func writeFileNew(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o600)
}

// Continue applies a person's verdicts to a halted start, so the next Drive
// goes on from there. A pair left pending is put back to run, since a fresh
// call brings a fresh attestation.
func Continue(e *ops.Engine, callers *Callers, p *UpPlan, op *ops.Operation, overrides map[int]string) error {
	for n, verdict := range overrides {
		step, ok := p.Prelude[n]
		if !ok {
			return fmt.Errorf("the route has no prelude step %d", n)
		}
		if _, err := launch.ApplyOverride(step, n, launch.Override(verdict)); err != nil {
			return err
		}
		st, ok := findStep(op, "prelude:"+strconv.Itoa(n))
		if !ok {
			return fmt.Errorf("the operation has no prelude step %d", n)
		}
		if st.State != ops.StepIntended && st.State != ops.StepConflict {
			return fmt.Errorf("step %d is %s; only a halted step takes a verdict", n, st.State)
		}
		decision := ops.ResolveDone
		if launch.Override(verdict) == launch.OverrideRerun {
			decision = ops.ResolveRerun
			stepsDir, err := launch.StepsDir(p.Folder, StepsOperation)
			if err != nil {
				return err
			}
			d, err := decode(st)
			if err != nil {
				return err
			}
			if err := launch.ForgetStep(stepsDir, n, d.place(), *d.Launch); err != nil {
				return err
			}
		}
		if err := e.Resolve(op.ID, st.Ordinal, decision); err != nil {
			return err
		}
	}
	if len(overrides) == 0 && (op.State == ops.OpStopped || op.State == ops.OpConflict) {
		if BackendOf(op) == runtime.BackendCore {
			return continueCore(e, op)
		}
		for _, st := range op.Steps {
			if st.Effect == effectApprove && st.State == ops.StepIntended {
				return e.Resolve(op.ID, st.Ordinal, ops.ResolveRerun)
			}
		}
	}
	return nil
}

// NameMarkers records which command the prelude's markers in folder are of, and
// how the route's panes were opened, for those that an earlier version left
// without a record: as the first of the route's starts that came to the step.
// A pane with a record of its own never needs the one written here.
func NameMarkers(starts []*ops.Operation, folder string) error {
	stepsDir, err := launch.StepsDir(folder, StepsOperation)
	if err != nil {
		return err
	}
	kept := exists(filepath.Join(folder, ".steps"))
	for _, op := range starts {
		for _, st := range op.Steps {
			if st.State == ops.StepPending || !slices.Contains([]string{effectPrelude, effectCoreSpawn, effectPane}, st.Effect) {
				continue
			}
			d, err := decode(st)
			if err != nil {
				return err
			}
			if d.Folder != folder {
				continue
			}
			if st.Effect == effectPane {
				if kept && !exists(olderPaneRecord(d)) {
					if err := writeFileNew(olderPaneRecord(d), []byte(opening(d))); err != nil {
						return err
					}
				}
				continue
			}
			if st.Effect == effectPrelude {
				if err := launch.NameMarkers(stepsDir, d.N, d.place(), *d.Launch); err != nil {
					return err
				}
				continue
			}
			for _, s := range d.Core.Launch.Descriptor.Prelude {
				if err := launch.NameMarkers(stepsDir, s.N, d.Core.Launch.Descriptor.Place(), s.Step); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func findStep(op *ops.Operation, key string) (ops.Step, bool) {
	for _, s := range op.Steps {
		if s.Key == key {
			return s, true
		}
	}
	return ops.Step{}, false
}
