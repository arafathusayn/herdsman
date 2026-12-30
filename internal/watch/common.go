// Package watch holds the waiter and the watchers of the herdsman loop, as
// herdsman wait, herdsman watch implementers, herdsman watch reviewer and
// herdsman watch prs run them: the same environment, state files, event lines
// and poll intervals. Pane text comes through the herdr socket.
package watch

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/arafathusayn/herdsman/internal/herdr"
	"github.com/arafathusayn/herdsman/internal/inbox"

	"github.com/arafathusayn/herdsman/internal/settings"
	"github.com/arafathusayn/herdsman/internal/shglob"
	"github.com/arafathusayn/herdsman/internal/shnum"
)

// ErrStopped is the cause of a context that its caller ended for a reason of
// its own: what fails because of it is no event.
var ErrStopped = errors.New("the watcher was stopped")

func stopped(ctx context.Context) bool { return errors.Is(context.Cause(ctx), ErrStopped) }

// Env looks up one environment variable, as os.LookupEnv.
type Env func(string) (string, bool)

func (e Env) get(k string) string {
	v, _ := e(k)
	return v
}

func (e Env) or(k, d string) string {
	if v := e.get(k); v != "" {
		return v
	}
	return d
}

// Deps are what a watcher needs besides its environment.
type Deps struct {
	Client *herdr.Client
	// Agents reads the agents watched by runtime reference (herdr-core);
	// nil reads none of them.
	Agents Agents
	Now    func() time.Time
	// Sleep waits between polls; false ends the loop (tests stop there).
	Sleep  func(time.Duration) bool
	Stdout io.Writer
	Stderr io.Writer
	// Status writes a `herdsman status` snapshot for the specs (the
	// waiter's health check when HERDSMAN_STATUS_SCRIPT is not set).
	Status func(ctx context.Context, w io.Writer, specs string)
	// Gh runs the gh program with args and returns its stdout; its stderr
	// goes to Stderr.
	Gh func(ctx context.Context, env []string, args ...string) ([]byte, error)
	// GhStream runs gh and hands its stdout to read as a stream (the PR
	// watcher's paginated reads); nil reads Gh's output.
	GhStream func(ctx context.Context, env []string, read func(io.Reader) error, args ...string) error
	// WatchdogFlags reads the flags of watched commands, which the waiter
	// reports as HEALTH; nil reads none.
	WatchdogFlags func() []string

	wake  chan struct{} // a Herdr event ends the default Sleep (wakeOn)
	event *atomic.Bool  // set when the default Sleep ended on an event
	retry time.Duration // first reconnect delay; zero means one second
}

// defaults fills the clock and the sleep; the default sleep ends early, with
// false, when ctx ends, so an interrupt stops a watcher at once.
func (d *Deps) defaults(ctx context.Context) {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Sleep == nil {
		wake := make(chan struct{}, 1)
		event := new(atomic.Bool)
		d.wake, d.event = wake, event
		d.Sleep = func(t time.Duration) bool {
			timer := time.NewTimer(t)
			defer timer.Stop()
			select {
			case <-ctx.Done():
				return false
			case <-timer.C:
				return true
			case <-wake:
				event.Store(true)
				return true
			}
		}
	}
}

// defaultImplementers is the list an unset HERDSMAN_IMPLEMENTERS takes.
const defaultImplementers = "im-a im-b im-c im-d"

// watched is the implementers and the integrator: an unset
// HERDSMAN_IMPLEMENTERS takes the default list, an empty one none.
func watched(env Env) []string {
	list, ok := env("HERDSMAN_IMPLEMENTERS")
	if !ok {
		list = defaultImplementers
	}
	return strings.Fields(list + " " + env.get("HERDSMAN_INTEGRATOR"))
}

func underscore(name string) string { return strings.ReplaceAll(name, "-", "_") }

// ExecPrefix marks a watched agent's place that is a herdr-core execution's
// runtime reference, not a pane: "exec:<execution id>".
const ExecPrefix = "exec:"

// Agents reads herdr-core agents by their runtime reference, through the
// daemon: the program status core reports and the terminal's newest lines.
// It never types.
type Agents interface {
	Status(ctx context.Context, execution string) (herdr.Status, bool)
	Read(ctx context.Context, execution string, lines int) (string, bool)
}

// paneOf is the agent's place: HERDSMAN_EXEC_<name> (a herdr-core
// execution, as "exec:<id>"), else HERDSMAN_PANE_<name>, else the default
// pane of im-a to im-d.
func paneOf(env Env, name string) string {
	if v := env.get("HERDSMAN_EXEC_" + underscore(name)); v != "" {
		return ExecPrefix + v
	}
	if v := env.get("HERDSMAN_PANE_" + underscore(name)); v != "" {
		return v
	}
	switch name {
	case "im-a":
		return "w2:pA"
	case "im-b":
		return "w2:pB"
	case "im-c":
		return "w2:pC"
	case "im-d":
		return "w2:pD"
	}
	return ""
}

// readPane reads the last lines of a pane, or of a herdr-core execution
// through the runtime, "" when it cannot, without the trailing newlines (as
// the scripts' command substitution drops them).
func (d *Deps) readPane(ctx context.Context, pane string, lines int) string {
	return strings.TrimRight(d.readLines(ctx, pane, lines), "\n")
}

// lastLines is what a read of n lines gives, from the text of a longer one.
func lastLines(text string, n int) string {
	all := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	return strings.TrimRight(strings.Join(all[max(0, len(all)-n):], "\n"), "\n")
}

// readLines is readPane with the trailing newlines.
func (d *Deps) readLines(ctx context.Context, pane string, lines int) string {
	if id, ok := strings.CutPrefix(pane, ExecPrefix); ok {
		if d.Agents == nil {
			return ""
		}
		t, _ := d.Agents.Read(ctx, id, lines)
		return t
	}
	c := d.Client
	if c == nil || pane == "" {
		return ""
	}
	t, err := c.ReadText(ctx, pane, herdr.SourceRecentUnwrapped, lines)
	if err != nil {
		return ""
	}
	return t
}

// hash is the screen's POSIX cksum CRC, as the scripts store it.
func hash(text string) string {
	d := inbox.Digest([]byte(text))
	crc, _, _ := strings.Cut(d, "-")
	return crc
}

// state is a watcher's state folder. The scripts dropped every failed
// write (A26), so a watcher with no saved state reported the same events
// again on each run and lost its stall and health counts. Here the first
// failed write, touch or remove is kept (err), and the watcher stops with
// exit 1 after the pass: its events are printed first (a saved marker
// would hide them for good), and no TICK rests on unsaved state.
type state struct {
	dir string
	err error
}

// openState makes the state folder.
func openState(dir string) (*state, error) {
	s := &state{dir: dir}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *state) path(name string) string { return filepath.Join(s.dir, name) }

func (s *state) read(name string) string {
	b, err := os.ReadFile(s.path(name))
	if err != nil {
		return ""
	}
	return strings.TrimRight(string(b), "\n")
}

func (s *state) fail(err error) {
	if err != nil && s.err == nil {
		s.err = err
	}
}

func (s *state) write(name, v string) { s.fail(os.WriteFile(s.path(name), []byte(v), 0o644)) }

func (s *state) touch(name string) {
	p := s.path(name)
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE, 0o644)
	if err != nil {
		s.fail(err)
		return
	}
	s.fail(f.Close())
	now := time.Now()
	s.fail(os.Chtimes(p, now, now))
}

func (s *state) has(name string) bool {
	st, err := os.Stat(s.path(name))
	return err == nil && st.Mode().IsRegular()
}

func (s *state) remove(name string) {
	if err := os.Remove(s.path(name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		s.fail(err)
	}
}

// stateFailed prints the state error of a watcher, who, and says whether
// it must stop (exit 1).
func stateFailed(s *state, stderr io.Writer, who string) bool {
	if s.err == nil {
		return false
	}
	fmt.Fprintf(stderr, "herdsman %s: cannot save state in %s: %v\n", who, s.dir, s.err)
	return true
}

// mtime is a file's modification time in seconds, "" when it has none.
func mtime(p string) string {
	st, err := os.Stat(p)
	if err != nil {
		return ""
	}
	return strconv.FormatInt(st.ModTime().Unix(), 10)
}

func isFile(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.Mode().IsRegular()
}

// reviews lists reports/review-*.md in name order.
func reviews(reports string) []string {
	files, _ := shglob.Glob(reports, "review-*.md")
	var out []string
	for _, f := range files {
		if isFile(f) {
			out = append(out, f)
		}
	}
	return out
}

// posix compiles a pattern with grep -E's leftmost-longest matching.
func posix(re string) *regexp.Regexp { return regexp.MustCompilePOSIX(re) }

// first is the first match of re in text, as `grep -o | head -1`.
func first(re *regexp.Regexp, text string) string {
	for _, l := range strings.Split(text, "\n") {
		if m := re.FindString(l); m != "" {
			return m
		}
	}
	return ""
}

func clock(t time.Time) string { return t.Format("15:04:05") }

// maxDuration caps the watchers' duration settings: the scripts had no
// range, so one day (A25).
const maxDuration = 24 * time.Hour

// readSettings reads a watcher's duration settings strictly (A25): name,
// default. A poll interval under a second would spin (A24), so the names
// in atLeastOne must be at least a second.
func readSettings(env Env, specs []durSpec) ([]time.Duration, error) {
	r := settings.Reader{Getenv: env.get}
	out := make([]time.Duration, len(specs))
	for i, s := range specs {
		out[i] = r.Duration(s.name, s.def, maxDuration)
		if r.Err == nil && s.atLeastOne && out[i] < time.Second {
			r.Err = &settings.Error{Var: s.name, Reason: "must be at least 1 second", Got: env.get(s.name)}
		}
	}
	return out, r.Err
}

type durSpec struct {
	name       string
	def        time.Duration
	atLeastOne bool
}

// count reads a counter the watcher keeps in its state file. The scripts
// read it in $(( )), where 08 or junk ended the whole pass (A26): 08 is
// 8 here, and junk is reported and counted from 0.
func count(st *state, file string, stderr io.Writer, who string) int {
	s := strings.TrimSpace(st.read(file))
	if s == "" {
		return 0
	}
	n, ok := shnum.Test(s)
	if !ok || n < 0 || n > 1<<30 {
		fmt.Fprintf(stderr, "herdsman %s: state file %s is not a number (got %q); counting from 0\n", who, file, s)
		return 0
	}
	return int(n)
}

// agentStatus is Herdr's status of the pane's agent, or the program status
// herdr-core reports for an execution, "" when unknown.
func (d *Deps) agentStatus(ctx context.Context, pane string) herdr.Status {
	if id, ok := strings.CutPrefix(pane, ExecPrefix); ok {
		if d.Agents == nil {
			return ""
		}
		st, _ := d.Agents.Status(ctx, id)
		return st
	}
	c := d.Client
	if c == nil || pane == "" {
		return ""
	}
	a, err := c.AgentGet(ctx, pane)
	if err != nil {
		return ""
	}
	return a.Status
}

// noReason is the reason of a block that only Herdr's status shows.
const noReason = "agent blocked"

// blockReason decides BLOCKED from Herdr's agent status first (A25):
// "blocked" is a block (with the screen's reason when one shows); the
// screen patterns cover what the status cannot carry (a password, a model
// switch, a usage limit), and while Herdr reports "working" a match counts
// only on the screen's last 5 lines, so printed output is no block.
func blockReason(st herdr.Status, text string, re *regexp.Regexp) (string, bool) {
	if st == "blocked" {
		if r := first(re, text); r != "" {
			return r, true
		}
		return noReason, true
	}
	if !re.MatchString(text) {
		return "", false
	}
	if st == "working" {
		lines := strings.Split(text, "\n")
		tail := strings.Join(lines[max(0, len(lines)-5):], "\n")
		if !re.MatchString(tail) {
			return "", false
		}
		return first(re, tail), true
	}
	return first(re, text), true
}

// screenBlock is blockReason for the block patterns, then, where no work
// text shows, the stalled-goal patterns, both through the same status-aware
// filter (review 5, finding 3).
func screenBlock(st herdr.Status, text string, block, work, stalled *regexp.Regexp) (string, bool) {
	if r, ok := blockReason(st, text, block); ok {
		return r, true
	}
	if stalled != nil && !work.MatchString(text) {
		return blockReason(st, text, stalled)
	}
	return "", false
}

// blockedRE is the text of blocked-<name>.
var blockedRE = regexp.MustCompile(`^([0-9]+) ([0-9]+) end$`)

// newBlock records whether name is blocked and says whether to report it:
// on each new blocked state, and again when its screen is not the one that was
// reported, so a working -> blocked change from Herdr is reported even when the
// pane text stays the same (review 5, finding 2). h is the screen, prev the
// last scheduled sample before it, and sample the one that is saved now.
//
// blocked-<name> holds the reported screen, the sample at that time and "end".
// An earlier version leaves it empty or as it was, and reports each blocked
// screen that it samples. So where the file is empty or the sample is another
// one, prev is what was reported. Any other text was cut off or damaged: then
// the screen is reported, maybe again.
func newBlock(st *state, name string, blocked bool, h, prev, sample string) bool {
	file := "blocked-" + name
	was := st.has(file)
	if !blocked {
		if was {
			st.remove(file)
		}
		return false
	}
	saved := st.read(file)
	told := prev
	if saved != "" {
		if m := blockedRE.FindStringSubmatch(saved); m == nil {
			told = ""
		} else if m[2] == prev {
			told = m[1]
		}
	}
	if now := h + " " + sample + " end"; !was || saved != now {
		st.write(file, now)
	}
	return h != told || !was
}

// wakeOn subscribes to Herdr's agent status events for panes (A24.1): an
// event ends the current sleep at once, so a blocked or finished agent is
// seen without waiting out the poll. The poll timer stays for the files,
// the deadline, the health check and the screen-based checks. A dropped
// subscription reconnects after 1s, doubling to a minute; ctx ends it.
func (d *Deps) wakeOn(ctx context.Context, panes []string) {
	if d.Client == nil || d.wake == nil || len(panes) == 0 {
		return
	}
	subs := make([]map[string]any, 0, len(panes))
	for _, p := range panes {
		if p != "" && !strings.HasPrefix(p, ExecPrefix) {
			subs = append(subs, map[string]any{"type": "pane.agent_status_changed", "pane_id": p})
		}
	}
	wake := d.wake
	poke := func() {
		select {
		case wake <- struct{}{}:
		default:
		}
	}
	now := d.Now
	first := d.retry
	if first <= 0 {
		first = time.Second
	}
	go func() {
		backoff := first
		for ctx.Err() == nil {
			start := now()
			// Once the server acknowledges (at start and after every
			// reconnect), a status recheck catches a change made while
			// the subscription was registering (review 6, finding 3).
			_ = d.Client.SubscribeReady(ctx, subs, poke, func(herdr.Event) { poke() })
			if now().Sub(start) > time.Minute {
				backoff = first
			}
			t := time.NewTimer(backoff)
			select {
			case <-ctx.Done():
				t.Stop()
				return
			case <-t.C:
			}
			backoff = min(2*backoff, time.Minute)
		}
	}()
}

// target is one watched agent: its name, its pane and how many of its last
// lines the scheduled read takes.
type target struct {
	name, pane string
	lines      int
}

// The lines that the scheduled read takes of an implementer and of a reviewer,
// and those in which a wake looks for a prompt.
const (
	implLines = 40
	revLines  = 30
	wakeLines = 40
)

// statusRecheck is the event-driven pass (review 6, finding 1): only the
// blocked state of each target, from Herdr's status and the screen's block
// patterns. It never samples the screen for STALL or IDLE and never moves
// the screen hash, so another pane's events cannot age a healthy pane. A
// blocked screen that changes is left to the next scheduled read, so what is
// saved of the screen are only the lines that this read takes.
func statusRecheck(ctx context.Context, d Deps, st *state, targets []target, block, work, stalled *regexp.Regexp) []string {
	var out []string
	for _, t := range targets {
		screen, agent := d.readLines(ctx, t.pane, wakeLines), d.agentStatus(ctx, t.pane)
		if stopped(ctx) {
			break // a screen that was not read is no empty one
		}
		text := lastLines(screen, t.lines)
		reason, blocked := screenBlock(agent, text, block, work, stalled)
		if !blocked || reason == noReason { // the lines above can name one
			reason, blocked = screenBlock(agent, strings.TrimRight(screen, "\n"), block, work, stalled)
		}
		if blocked && st.has("blocked-"+t.name) {
			continue
		}
		sample := st.read("hash-" + t.name)
		if newBlock(st, t.name, blocked, hash(text), sample, sample) {
			out = append(out, "BLOCKED "+t.name+" "+reason)
		}
	}
	return out
}

// sleepUntil sleeps to next, the next scheduled sample. A Herdr event
// wakes it early: recheck runs (the status-only pass) and, when it
// reports nothing, the sleep goes on to the same next. It returns false
// when the sleep was stopped, and the recheck's lines when it found any.
func (d Deps) sleepUntil(next time.Time, recheck func() []string) (bool, []string) {
	for {
		if !d.Sleep(max(next.Sub(d.Now()), 0)) {
			return false, nil
		}
		if d.event == nil || !d.event.Swap(false) || !d.Now().Before(next) {
			return true, nil
		}
		if lines := recheck(); len(lines) > 0 {
			return true, lines
		}
	}
}

// helperLimit is how long one helper run (gh, the status check) may take:
// what is left of the watch's deadline, or one poll when the deadline is
// already due, so DEADLINE=0 still gets its one whole poll.
func helperLimit(left, poll time.Duration) time.Duration {
	if left > 0 {
		return left
	}
	return poll
}

// helperWaitDelay bounds the wait for a stopped helper's output pipes: a
// child it left behind that holds them open does not hold the watcher.
const helperWaitDelay = time.Second
