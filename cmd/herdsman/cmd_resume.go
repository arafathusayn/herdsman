package main

import (
	"context"
	"flag"
	"io"

	"github.com/arafathusayn/herdsman/sdk/client"
	corev1 "github.com/arafathusayn/herdsman/sdk/core/v1"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
)

func init() {
	register(command{name: "resume", summary: "Continue a paused route, or restart a stopped one from its record.", help: resumeHelp, run: func(args []string, _ io.Reader, stdout, stderr io.Writer) int {
		return runControl(resumeVerb, args, stdout, stderr)
	}})
}

const resumeUsage = "usage: herdsman resume <route> [-p <text>] [-y] [--dry-run]\n"

const resumeHelp = resumeUsage + `
On a paused route, lifts the channel hold, starts the checkpointer again and
tells each agent to continue. On a stopped route, also starts the agents and
service panes again with the commands recorded by up; the launch prelude does
not run again, and the pair is attested and approved again. In Herdr a stop can
end the route's workspace, and the resume makes it again. When the route folder,
the inbox or a folder that an agent opens in is not at its place, or an agent still
runs in another workspace, the resume refuses and says what to do.
-p adds a note to every continue prompt.
When usage is reported and nobody is signed in for an organisation, a warning
names it and the sign-in command. The resume goes on.

exit codes:
  0  the route is running or was already, or --dry-run printed the plan
  1  no such route, no confirmation, the daemon refused or is not running, or
     the resume did not finish, such as when the pair was not confirmed
  2  bad usage
`

var resumeVerb = controlVerb{name: "resume", usage: resumeUsage,
	flags: func(fs *flag.FlagSet, f *controlFlags) {
		fs.StringVar(&f.note, "p", "", "a note for every continue prompt")
	},
	call: func(ctx context.Context, sdk *client.Client, id *corev1.RouteId, repo string, dry bool, f controlFlags) (*daemonv1.RouteControl, error) {
		if err := admitStated(ctx, sdk, repo, ""); err != nil {
			return nil, err
		}
		caller := upCaller()
		caller.ConfirmedChecksum = f.confirmed
		res, err := sdk.Route.Resume(ctx, &daemonv1.RouteServiceResumeRequest{Route: id, Repo: repo, DryRun: dry, Note: f.note, Caller: caller})
		return res.GetResult(), err
	}}
