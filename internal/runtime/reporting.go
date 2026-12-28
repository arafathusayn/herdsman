package runtime

import "context"

// AgentStart is one start of an agent that a backend is about to ask for.
type AgentStart struct {
	Endpoint, Pane string // where the agent starts
	Name, Kind     string
	Cwd            string
	Args           []string
}

// StartReporter prepares a start so that the agent reports its usage. A backend that
// cannot give a secret to the agent alone uses it. It never fails a start: when the
// agent does not report, the arguments are the ones of before.
type StartReporter interface {
	// Prepare returns the arguments to start with. started has to be called once
	// with the backend's answer, before anything is sent to the agent.
	Prepare(ctx context.Context, s AgentStart) (args []string, started func(ctx context.Context, err error))
	// Stopped says that a pane was closed.
	Stopped(endpoint, pane string)
}
