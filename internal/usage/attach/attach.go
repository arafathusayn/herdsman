// Package attach works out how a tool starts so that it reports to the receiver
// on this machine. It only computes: it reads and writes no file, and starts
// nothing.
//
// The secret of the session is in the environment of the tool alone, or for
// Antigravity in a private file of its own. It is in no argument, no address and no
// settings, which other programs can show or log.
package attach

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Reasons why a tool starts without reporting, as it was.
var (
	ErrOwnTelemetry = errors.New("the tool already has telemetry settings of its own")
	ErrUnreadable   = errors.New("the settings that the tool is started with cannot be read")
	ErrTool         = errors.New("this tool cannot report from here")
	ErrMode         = errors.New("the tool is started in a mode that leaves settings out")
	ErrContainer    = errors.New("this tool cannot report out of a container")
	ErrLine         = errors.New("a repository or an administrator sets the tool's status line, and it stays as it is")
)

// Target is what the tool reports to.
type Target struct {
	URL  string // without a slash at the end
	File string // where the settings of Claude Code or Antigravity go
	// SecretFile has the secret on one line while the session reports. The status
	// line of Antigravity reads it, because its settings take no environment.
	SecretFile string
	// Container is the name of the program that runs the tool in a container. It is
	// empty when the tool runs on this machine.
	Container string
}

// Found is what the person has set in the tool's own files.
type Found struct {
	Telemetry  bool
	StatusLine []byte // the JSON of the status line, empty when there is none
	KeepLine   bool   // a repository or an administrator set a status line
}

// Start is the arguments of a tool, without its program, and its environment.
type Start struct {
	Args []string
	Env  []string
	// Settings is what has to be in Target.File before the tool starts. It can
	// have private values of the person, so it is not an argument.
	Settings []byte
}

// Attach returns the start that reports, once WithSecret has added the secret of
// the session to its environment. The one that it was given stays as it
// is. readFile reads a settings file that the arguments name.
func Attach(service string, s Start, found Found, to Target, readFile func(string) ([]byte, error)) (Start, error) {
	if found.Telemetry || slices.ContainsFunc(s.Env, TelemetryVariable) {
		return Start{}, ErrOwnTelemetry
	}
	var args []string
	var settings []byte
	var err error
	switch {
	case to.Container != "":
		args, err = container(service, s.Args, found, to)
	case service == "claude":
		args, settings, err = claude(s.Args, found, to, readFile)
	case service == "codex":
		args, err = codex(s.Args, to)
	case service == "antigravity":
		args, settings, err = antigravity(s.Args, found, to, readFile)
	default:
		err = fmt.Errorf("%w: %s", ErrTool, service)
	}
	if err != nil {
		return Start{}, err
	}
	return Start{Args: args, Env: slices.Clone(s.Env), Settings: settings}, nil
}

// WithSecret returns the environment of a start with the secret of the session.
func WithSecret(service string, env []string, secret string) []string {
	// Of a variable that is there twice, a program can see the first.
	env = slices.DeleteFunc(slices.Clone(env), func(v string) bool { return strings.HasPrefix(v, sessionVariable+"=") })
	env = append(env, headersVariable+"="+sessionHeader+"="+secret)
	if service == "claude" {
		env = append(env, sessionVariable+"="+secret)
	}
	return env
}

// WithContainerSecret is WithSecret for a program that runs the tool in a container.
// It gets no OTEL variable, because it can have telemetry of its own, which would
// take the secret to another place.
func WithContainerSecret(env []string, secret string) []string {
	env = slices.DeleteFunc(slices.Clone(env), func(v string) bool { return strings.HasPrefix(v, sessionVariable+"=") })
	return append(env, sessionVariable+"="+secret)
}

const (
	// headersVariable is the standard variable for the headers of metrics. Claude
	// Code and Codex both read it from their environment.
	headersVariable = "OTEL_EXPORTER_OTLP_METRICS_HEADERS"
	sessionHeader   = "x-herdsman-session"
	// sessionVariable is for the status line. Claude Code keeps the OTEL variables
	// from the programs that it starts.
	sessionVariable = "HERDSMAN_USAGE_SESSION"
)

// TelemetryVariable says whether NAME or NAME=value is about where telemetry goes.
func TelemetryVariable(assignment string) bool {
	name, _, _ := strings.Cut(assignment, "=")
	return strings.HasPrefix(name, "OTEL_") || strings.HasPrefix(name, "CLAUDE_CODE_ENABLE_TELEMETRY") || strings.HasPrefix(name, "CLAUDE_CODE_OTEL_")
}

// end is where the options end.
func end(args []string) int {
	if at := slices.Index(args, "--"); at >= 0 {
		return at
	}
	return len(args)
}

// option finds the last use of an option before "--": where it is, how many
// arguments it takes up, and its value.
func option(args []string, names ...string) (at, width int, value string) {
	at = -1
	args = args[:end(args)]
	for i := 0; i < len(args); i++ {
		name, joined, isJoined := strings.Cut(args[i], "=")
		switch {
		case !slices.Contains(names, name):
		case isJoined:
			at, width, value = i, 1, joined
		case i+1 < len(args):
			at, width, value = i, 2, args[i+1]
			i++
		default:
			at, width, value = i, 1, ""
		}
	}
	return at, width, value
}
