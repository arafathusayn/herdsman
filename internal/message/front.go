package message

import (
	"cmp"
	"fmt"
	"strings"

	"github.com/arafathusayn/herdsman/internal/settings"
	"github.com/arafathusayn/herdsman/internal/watchdog/setting"
)

// Usage is the grammar line of herdsman message.
const Usage = "message: status|wait|read [claim]|release <claim>|ack <claim> <id> <record>|send <to> <file> <kind> [reply]|hold <name> <reason>|unhold <name>"

const messageWatchdogHelp = setting.HelpText

// Help is `herdsman message --help`: the grammar and each command's exit codes.
const Help = `usage: herdsman message [--json] <action> [args]   (HERDSMAN_NAME: your enrolled name)
       herdsman message [--json] --route <route> <action> [args]   (a route that the daemon owns; HERDSMAN_ROUTE names it too)
  status                         channel metadata, read-only (--json: one object)
  wait                           wait for a message or a health change (--json: one event object)
  read [claim]                   claim ready messages; print manifests, never bodies
  release <claim>                release a fully acknowledged claim
  ack <claim> <id> <record>      acknowledge a claimed message after durable intake
  send <to> <file> <kind> [reply]
  hold <name> <reason> | unhold <name>
  register propose <name> adjutant|orchestrator | approve <checksum> | retire <name> <checksum>
  enroll <name> adjutant|orchestrator   enroll this pane on a route that the daemon owns
  courier                        SWEEP=60 ALERT_AFTER=600 RUN_FOR=0
  card-watch [--json]            INTERVAL=5 RUN_FOR=0 (it prints no event lines; alerts go to herdr)
  resume-goal <name>             RESUME_TARGET_SUM (--json: {"type":"resume","status":"held|noop|sent","text"})
  authority                      RELAY or HUMAN (--json: {"type":"authority","status":"relay|human","text"})
  leak-gate <file> [heading...]  LEAK_ALLOW_FILE LEAK_PATTERN
settings: SWEEP, ALERT_AFTER, RUN_FOR, INTERVAL, RECHECK, DEADLINE, HEALTH_AFTER and EVENT_READ_MAX are
durations (seconds, or with an s, m, h or d suffix; blanks around it allowed; clamped to each
command's range); LOCK_WAIT is a whole number from 1 to 60. HERDSMAN_NAME and HERDSMAN_INBOX are
required. A bad or missing value is one line naming it, exit 2, before anything runs.
wait, courier and card-watch run the watchdog (see their --help).

` + messageWatchdogHelp + `exit codes:
  0  done (wait: a message or TICK; resume-goal: NOOP or SENT; authority: RELAY; leak-gate: clean)
  1  wait: HEALTH; leak-gate: a leak or a missing section; status: the daemon is down;
     otherwise a write that failed, or an internal error
  2  usage, an invalid or missing setting (HERDSMAN_NAME, HERDSMAN_INBOX), or a refusal (the reason on stderr)
  3  authority: HUMAN; resume-goal: HELD; a human boundary
  75 a route the daemon owns: try again (busy, or the daemon or herdr does not answer)
  76 wait, courier, card-watch: HERDSMAN_WATCHDOG=exit: a sustained watchdog breach
` + signalCodes

// signalCodes are the rows of an action that a signal ended.
const signalCodes = `  129 ended by SIGHUP
  130 ended by SIGINT
  143 ended by SIGTERM
`

// The settings lines of an action's help: what every channel action
// needs, what an inbox command needs, and the shared value rules.
const (
	needBoth  = "HERDSMAN_NAME and HERDSMAN_INBOX are required."
	needInbox = "HERDSMAN_INBOX is required."
	values    = `SWEEP, ALERT_AFTER, RUN_FOR, INTERVAL, RECHECK, DEADLINE, HEALTH_AFTER and EVENT_READ_MAX are
durations (seconds, or with an s, m, h or d suffix; blanks around it allowed; clamped to each
command's range); LOCK_WAIT is a whole number from 1 to 60. A bad or missing value is one line
naming it, exit 2, before anything runs.`
)

// actionHelp is each action's settings and the meaning of exit 1 where it is
// more than a write that failed.
var actionHelp = map[string]struct{ settings, one string }{
	"status":      {needBoth, "the daemon is down, or an internal error"},
	"wait":        {needBoth, "HEALTH, a write that failed, or an internal error"},
	"read":        {needBoth, ""},
	"release":     {needBoth, ""},
	"ack":         {needBoth, ""},
	"send":        {needBoth, ""},
	"hold":        {needBoth, ""},
	"unhold":      {needBoth, ""},
	"register":    {needInbox, ""},
	"courier":     {needInbox, ""},
	"card-watch":  {needInbox, ""},
	"resume-goal": {needInbox, ""},
	"authority":   {needInbox, ""},
	"leak-gate": {"LEAK_PATTERN (an added pattern) and LEAK_ALLOW_FILE (exact lines allowed) are optional; no inbox is needed.",
		"a leak or a missing section"},
}

// daemonActions are the actions that the daemon serves on a route it owns.
var daemonActions = map[string]bool{"status": true, "wait": true, "read": true, "release": true, "ack": true,
	"send": true, "hold": true, "unhold": true, "resume-goal": true, "authority": true}

// daemonGrammar is what the daemon's form of an action takes, where it is more.
var daemonGrammar = map[string]string{"wait": "wait [--after <cursor>] [--types <list>] [--deadline <duration>]"}

// actionHeld is the exit 3 line of the two actions that have one.
var actionHeld = map[string]string{
	"resume-goal": "  3  HELD\n",
	"authority":   "  3  HUMAN\n",
}

// actionDone is the meaning of exit 0 where it is more than "done".
var actionDone = map[string]string{
	"wait":        "a message or TICK",
	"resume-goal": "NOOP or SENT",
	"authority":   "RELAY",
	"leak-gate":   "clean",
}

// SubHelp is `herdsman message <action> --help`: the action's line of
// Help, then its own settings and exit codes; "" for an unknown action.
func SubHelp(action string) string {
	_, rest, _ := strings.Cut(Help, "\n")
	actions, _, _ := strings.Cut(rest, "settings:")
	spec, ok := actionHelp[action]
	if !ok {
		return ""
	}
	tail := "settings: " + spec.settings + "\n"
	if action != "leak-gate" {
		tail += values + "\n"
	}
	monitored := action == "wait" || action == "courier" || action == "card-watch"
	if monitored {
		tail += "\n" + messageWatchdogHelp
	}
	done := "done"
	if d, ok := actionDone[action]; ok {
		done += " (" + d + ")"
	}
	one, again := "a write that failed, or an internal error", ""
	if spec.one != "" {
		one = spec.one
	}
	if daemonActions[action] {
		again = "  75 a route the daemon owns: try again (busy, or the daemon or herdr does not answer)\n"
	}
	wdExit := ""
	if monitored {
		wdExit = "  76 HERDSMAN_WATCHDOG=exit: a sustained watchdog breach\n"
	}
	tail += "\nexit codes:\n  0  " + done + "\n  1  " + one +
		"\n  2  usage, an invalid or missing setting, or a refusal (the reason on stderr)\n" + actionHeld[action] + again + wdExit + signalCodes
	for _, line := range strings.Split(actions, "\n") {
		line = strings.TrimSpace(line)
		for _, part := range strings.Split(line, " | ") {
			if w, _, _ := strings.Cut(part, " "); w != action {
				continue
			}
			text := "usage: herdsman message [--json] "
			grammar, what, ok := strings.Cut(line, "  ")
			if ok {
				text += grammar + "\n  " + strings.TrimSpace(what) + "\n"
			} else {
				grammar = line
				text += line + "\n"
			}
			if daemonActions[action] {
				usage, about, _ := strings.Cut(text, "\n")
				text = usage + "\n       herdsman message [--json] --route <route> " + cmp.Or(daemonGrammar[action], strings.TrimSpace(grammar)) + "\n" + about +
					"\nThe second form is for a route that the daemon owns; HERDSMAN_ROUTE names it too.\nIt needs no HERDSMAN_INBOX.\n"
			}
			return text + "\n" + tail
		}
	}
	return ""
}

// Main is `herdsman message <action> ...`: the channel actions with
// HERDSMAN_NAME as the caller's enrolled name, and the commands that need
// no name (register, courier, card-watch, resume-goal, authority,
// leak-gate), which take their own arguments.
func (e *Env) Main(args []string) int {
	var rest []string
	for _, a := range args {
		switch a {
		case "--json":
			e.JSON = true
		case "-h", "--help":
			fmt.Fprint(e.Stdout, Help)
			return 0
		default:
			rest = append(rest, a)
		}
	}
	args = rest
	if len(args) > 0 && args[0] == "help" {
		fmt.Fprint(e.Stdout, Help)
		return 0
	}
	if len(args) > 0 {
		switch args[0] {
		case "register":
			return e.Register(args[1:])
		case "courier":
			return e.Courier(args[1:])
		case "card-watch":
			return e.CardWatch(args[1:])
		case "resume-goal":
			return e.Resume(args[1:])
		case "authority":
			return e.Authority(args[1:])
		case "leak-gate":
			return LeakGate(args[1:], e.env, e.Stdout, e.Stderr)
		}
	}
	me := e.env("HERDSMAN_NAME")
	if me == "" {
		fmt.Fprintf(e.Stderr, "herdsman message: %v\n", settings.Missing("HERDSMAN_NAME"))
		return settings.ExitInvalid
	}
	action := "status"
	if len(args) > 0 {
		action, args = args[0], args[1:]
	}
	usage := func() int {
		fmt.Fprintln(e.Stderr, Usage)
		return 2
	}
	n := len(args)
	switch action {
	case "status":
		if n != 0 {
			return usage()
		}
		return e.Status([]string{me})
	case "wait":
		if n != 0 {
			return usage()
		}
		return e.Wait([]string{me})
	case "read":
		if n > 1 {
			return usage()
		}
		return e.Read(append([]string{me}, args...))
	case "release":
		if n != 1 {
			return usage()
		}
		return e.Read([]string{me, args[0], "--release"})
	case "ack":
		if n != 3 {
			return usage()
		}
		return e.Ack(append([]string{me}, args...))
	case "send":
		if n != 3 && n != 4 {
			return usage()
		}
		return e.Send(append([]string{me}, args...))
	case "hold":
		if n != 2 {
			return usage()
		}
		return e.Hold(append([]string{me, "hold"}, args...))
	case "unhold":
		if n != 1 {
			return usage()
		}
		return e.Hold(append([]string{me, "unhold"}, args...))
	}
	return usage()
}

// Authority is herdsman message authority: RELAY and exit 0 under the protected
// setup, HUMAN and exit 3 otherwise.
func (e *Env) Authority(args []string) int {
	if len(args) != 0 {
		return e.finish(die("herdsman message authority takes no arguments"))
	}
	if err := e.open(true); err != nil {
		return e.finish(err)
	}
	l, code := e.ch.Authority(e.ctx(), e.Client)
	status := "relay"
	if code != 0 {
		status = "human"
	}
	e.statusLine("authority", status, l)
	return e.finish(exitCode(code))
}

func exitCode(code int) error {
	if code == 0 {
		return nil
	}
	return exitWith(code)
}

// StatusLine is one --json line of authority or resume-goal: type
// (authority or resume), status (relay or human; held, noop or sent) and
// the text line the command prints without --json.
type StatusLine struct {
	Type   string `json:"type"`
	Status string `json:"status"`
	Text   string `json:"text"`
}

func (e *Env) statusLine(kind, status, text string) {
	e.event(StatusLine{Type: kind, Status: status, Text: text}, text)
}
