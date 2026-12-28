package attach

import (
	"encoding/json"
	"slices"
	"strings"
)

// SandboxProgram is Docker's own program for sandboxes. How it takes the options of
// a tool and the names of variables is known. Any other program has to pass its
// arguments to the tool and ContainerVariable into the container.
const SandboxProgram = "sbx"

// ContainerVariable has the secret of a session whose tool runs in a container.
const ContainerVariable = sessionVariable

// headersHelper prints the headers of Claude Code's metrics in the container.
var headersHelper = json.RawMessage(`"printf '{\"X-Herdsman-Session\":\"%s\"}' \"$` + sessionVariable + `\""`)

// container changes what a program is started with that runs the tool in a container.
// The settings go into an argument, because a file of this machine is not in there.
// The secret is not in them.
func container(service string, args []string, found Found, to Target) ([]string, error) {
	if service != "claude" {
		// Codex takes the secret only from a variable that the program itself could
		// use for telemetry of its own.
		return nil, ErrContainer
	}
	// A file that the person names can have private values, and it can be one of the
	// container.
	noFile := func(string) ([]byte, error) { return nil, ErrUnreadable }
	if to.Container != SandboxProgram {
		if slices.Contains(args, "--") {
			return nil, ErrMode // Nobody can tell which options are the tool's.
		}
		changed, _, err := claude(args, found, to, noFile)
		return changed, err
	}
	if len(args) == 0 || args[0] != "run" {
		return nil, ErrMode
	}
	own, tools := args[1:], []string(nil)
	if at := slices.Index(own, "--"); at >= 0 {
		own, tools = own[:at], own[at+1:]
	}
	if slices.ContainsFunc(own, elsewhere) {
		return nil, ErrMode
	}
	tools, _, err := claude(tools, found, to, noFile)
	if err != nil {
		return nil, err
	}
	// Only the name of the variable: its value comes from the environment.
	return slices.Concat([]string{"run", "--env", sessionVariable}, own, []string{"--"}, tools), nil
}

// elsewhere finds the option for a sandbox that is not on this machine.
func elsewhere(arg string) bool { return arg == "--cloud" || strings.HasPrefix(arg, "--cloud=") }
