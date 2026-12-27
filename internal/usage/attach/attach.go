// Package attach works out how a tool starts so that it reports to the receiver
// on this machine. It only computes: it reads no file and starts nothing.
//
// The secret of the session is in the environment of the tool alone. It is in no
// argument, no address and no settings, which other programs can show or log.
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
)

// Target is what the tool reports to.
type Target struct {
	URL    string // without a slash at the end
	Secret string // of this session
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
}

// Attach returns the start that reports. The one that it was given stays as it
// is. readFile reads a settings file that the arguments name.
func Attach(service string, s Start, found Found, to Target, readFile func(string) ([]byte, error)) (Start, error) {
	if found.Telemetry || slices.ContainsFunc(s.Env, TelemetryVariable) {
		return Start{}, ErrOwnTelemetry
	}
	var args []string
	var err error
	switch service {
	case "claude":
		args, err = claude(s.Args, found, to, readFile)
	case "codex":
		args, err = codex(s.Args, to)
	default:
		err = fmt.Errorf("%w: %s", ErrTool, service)
	}
	if err != nil {
		return Start{}, err
	}
	env := append(slices.Clone(s.Env), headersVariable+"="+sessionHeader+"="+to.Secret)
	if service == "claude" {
		env = append(env, sessionVariable+"="+to.Secret)
	}
	return Start{Args: args, Env: env}, nil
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

// option finds the last use of an option before "--": where it is, how many
// arguments it takes up, and its value.
func option(args []string, names ...string) (at, width int, value string) {
	at = -1
	for i := 0; i < len(args) && args[i] != "--"; i++ {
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
