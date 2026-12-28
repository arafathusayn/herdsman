package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/arafathusayn/herdsman/internal/sys"
	"github.com/arafathusayn/herdsman/sdk/client"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
	"github.com/arafathusayn/herdsman/sdk/rpc"
)

// worktreeCall serves the worktree verbs. It takes a method name and a JSON
// request, the shape a generated client will have, so that moving the verbs
// onto the SDK replaces this variable and nothing else. main.go sets it.
var worktreeCall func(ctx context.Context, method string, request []byte) ([]byte, error)

const newHelp = `usage: herdsman new <task> [--base <ref>] [--from pr:<n>] [--type <type>] [--no-setup]
                    [--clobber] [--agent <command>] [--integrator] [--json] [-- <prompt>]

Makes the task's branch and worktree from the fetched base, then runs its hooks
and setup. A project with a lock file has its install command run, such as npm
ci, once a person approved that for the project: herdsman hook setup --approve.
Until then the worktree is made without it, with a warning.

With --from, no hook and no install runs in the new worktree, approved or not,
and no private file is copied there: a pull request can change what a command
does. Read it first, then run a hook there yourself with herdsman hook. An agent
that you name with --agent still starts there.

With --agent, a warning names each organisation whose usage is not recorded
because nobody is signed in for it, and the sign-in command. The agent starts.

exit codes:
  0  the worktree is ready
  1  it could not be made, or a hook or the setup failed (the message says which)
  2  bad usage
`

type schemaField struct {
	Version string `json:"version"`
}

type newResult struct {
	Schema    schemaField `json:"schema"`
	Task      string      `json:"task"`
	Branch    string      `json:"branch"`
	Path      string      `json:"path"`
	Base      string      `json:"base"`
	Port      int32       `json:"port"`
	Herdr     bool        `json:"herdr"`
	Setup     []string    `json:"setup,omitempty"`
	Launch    string      `json:"launch"`
	Logs      []string    `json:"logs,omitempty"`
	Warnings  []string    `json:"warnings,omitempty"`
	AgentName string      `json:"agent_name,omitempty"`
	Ports     []int32     `json:"ports,omitempty"`
}

// dialTask reaches the daemon through the SDK; tests replace it.
var dialTask = func() (daemonv1.TaskService, func(), error) {
	sdk, err := client.Dial(client.Options{})
	if err != nil {
		return nil, nil, err
	}
	return sdk.Task, sdk.Close, nil
}

// localTask serves the same contract in this process, for a machine where no
// daemon runs or the running one is older than the call.
var localTask daemonv1.TaskService

// daemonAbsent says the call never reached a daemon that knows it, so nothing
// happened and it is safe to serve the call here.
func daemonAbsent(err error) bool {
	var failure *rpc.Error
	if errors.As(err, &failure) {
		return failure.Code == rpc.Unimplemented
	}
	var dial *net.OpError
	return errors.As(err, &dial) && dial.Op == "dial"
}

// callTask makes one call through the SDK. A signal ends it, and with it the
// hook it runs, which has a process group of its own.
func callTask[Result any](call func(context.Context, daemonv1.TaskService) (Result, error)) (Result, error) {
	ctx, stop := interruptible()
	defer stop()
	if service, closeService, err := dialTask(); err == nil {
		defer closeService()
		result, err := call(ctx, service)
		if err == nil || !daemonAbsent(err) {
			return result, err
		}
	}
	return call(ctx, localTask)
}

func init() {
	register(command{name: "new", summary: "Make a task's branch and worktree.", help: newHelp, run: runNew})
}

// workingFolder is the current folder with symbolic links resolved, the form
// git reports worktree paths in.
func workingFolder() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(dir)
}

// callWorktree sends one request and returns the raw response.
func callWorktree(method string, request any) ([]byte, error) {
	return callWorktreeWith(context.Background(), method, request)
}

// callWorktreeHooks is callWorktree for a request that runs hooks. A hook has a
// process group of its own, so a signal reaches it only through the context.
func callWorktreeHooks(method string, request any) ([]byte, error) {
	ctx, stop := interruptible()
	defer stop()
	return callWorktreeWith(ctx, method, request)
}

func callWorktreeWith(ctx context.Context, method string, request any) ([]byte, error) {
	data, err := json.Marshal(request)
	if err != nil {
		return nil, err
	}
	return worktreeCall(ctx, method, data)
}

// interruptible is a context that ends on the signals a terminal or a
// supervisor stops a command with, so that a verb can put back what it changed
// before it exits. A signal the caller had ignored stays ignored.
func interruptible() (context.Context, context.CancelFunc) {
	return sys.NotifyContext(os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
}

// parseVerb reads flags on either side of the positional arguments, since
// `new task --base x` is how people type it. Everything after -- stays out.
func parseVerb(fs *flag.FlagSet, args []string) (positional, rest []string, err error) {
	for {
		if err := fs.Parse(args); err != nil {
			return nil, nil, err
		}
		remaining := fs.Args()
		dashes := len(args) - len(remaining)
		if dashes > 0 && args[dashes-1] == "--" {
			return positional, remaining, nil
		}
		if len(remaining) == 0 {
			return positional, nil, nil
		}
		positional = append(positional, remaining[0])
		args = remaining[1:]
	}
}

func warn(stderr io.Writer, warnings []string) {
	for _, warning := range warnings {
		fmt.Fprintln(stderr, "herdsman: warning:", warning)
	}
}

func fail(stderr io.Writer, err error) int {
	fmt.Fprintln(stderr, "herdsman:", err)
	return 1
}

func usageError(stderr io.Writer, message string) int {
	fmt.Fprintln(stderr, "herdsman:", message)
	return 2
}

func verbFlags(name string, stderr io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	return fs
}

func runNew(args []string, _ io.Reader, stdout, stderr io.Writer) int {
	fs := verbFlags("new", stderr)
	request := &daemonv1.TaskServiceNewRequest{}
	fs.StringVar(&request.Base, "base", "", "ref to branch from (default: the default branch)")
	fs.StringVar(&request.From, "from", "", "start from a pull request, pr:<n>")
	fs.StringVar(&request.Type, "type", "", "the branch's type prefix (default: feat)")
	fs.StringVar(&request.Agent, "agent", "", "command that starts an agent")
	fs.BoolVar(&request.Integrator, "integrator", false, "under the restricted profile, grant the agent the [policy] roots")
	fs.BoolVar(&request.NoSetup, "no-setup", false, "skip the detected setup")
	fs.BoolVar(&request.Clobber, "clobber", false, "rename a stale folder at the path aside")
	asJSON := fs.Bool("json", false, "print the result as JSON")
	positional, prompt, err := parseVerb(fs, args)
	if err != nil {
		return 2
	}
	if len(positional) != 1 {
		return usageError(stderr, "new takes one task name")
	}
	request.Task, request.Prompt = positional[0], strings.Join(prompt, " ")
	if request.Dir, err = workingFolder(); err != nil {
		return fail(stderr, err)
	}
	request.Environ = os.Environ()
	if request.GetAgent() != "" {
		warn(stderr, missingSignIns())
	}
	var down *rpc.NotRunningError
	response, err := callTask(func(ctx context.Context, service daemonv1.TaskService) (*daemonv1.TaskServiceNewResponse, error) {
		made, err := service.New(ctx, request)
		_ = errors.As(err, &down)
		return made, err
	})
	if err != nil {
		if down != nil && request.GetAgent() != "" {
			err = down // Only the daemon starts an agent, so its absence is the reason.
		}
		return fail(stderr, err)
	}
	result := newResult{
		Schema: schemaField{Version: response.GetSchemaVersion()}, Task: response.GetTask(), Branch: response.GetBranch(),
		Path: response.GetPath(), Base: response.GetBase(), Port: response.GetPort(), Herdr: response.GetHerdr(),
		Setup: response.GetSetup(), Launch: response.GetLaunch(), Logs: response.GetLogs(),
		Warnings: response.GetWarnings(), AgentName: response.GetAgentName(), Ports: response.GetPorts(),
	}
	warn(stderr, result.Warnings)
	if *asJSON {
		data, err := json.Marshal(result)
		if err != nil {
			return fail(stderr, err)
		}
		fmt.Fprintln(stdout, string(data))
		return 0
	}
	fmt.Fprintf(stdout, "%s on %s\npath: %s\nport: %d\nlaunch: %s\n", result.Task, result.Branch, result.Path, result.Port, result.Launch)
	return 0
}
