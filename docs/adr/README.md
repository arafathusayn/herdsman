# Architecture decision records

One record per decision. `TestEveryDecisionRecordIsIndexed` keeps the set complete. A record states a decision, not that it has landed.

| Record | Decision |
| --- | --- |
| [0001](0001-only-unix-like-desktops-are-supported.md) | Only Unix-like desktops are supported |
| [0002](0002-order-of-delivery-toward-1-0.md) | Order of delivery toward 1.0 |
| [0003](0003-public-interfaces-only-ever-grow.md) | Public interfaces only ever grow |
| [0004](0004-when-the-compatibility-promise-takes-effect.md) | When the compatibility promise takes effect |
| [0005](0005-third-party-code-lives-in-this-repository.md) | Third-party code lives in this repository |
| [0006](0006-designed-to-be-maintained-for-decades.md) | Designed to be maintained for decades |
| [0007](0007-limits-and-recovery-for-unattended-agents.md) | Limits and recovery for unattended agents |
| [0008](0008-a-single-executable-holds-the-worktree-commands.md) | A single executable holds the worktree commands |
| [0009](0009-how-commands-name-a-task.md) | How commands name a task |
| [0010](0010-configuration-defined-by-one-schema.md) | Configuration defined by one schema |
| [0011](0011-layout-and-versioning-of-config-files.md) | Layout and versioning of config files |
| [0012](0012-where-per-repository-state-lives.md) | Where per-repository state lives |
| [0013](0013-default-location-of-worktrees.md) | Default location of worktrees |
| [0014](0014-bundled-clients-have-no-private-access.md) | Bundled clients have no private access |
| [0015](0015-preparing-a-new-worktree.md) | Preparing a new worktree |
| [0016](0016-stopping-only-what-a-task-owns.md) | Stopping only what a task owns |
| [0017](0017-reclaiming-a-finished-task-s-disk.md) | Reclaiming a finished task's disk |
| [0018](0018-stop-and-reclaim-in-one-step.md) | Stop and reclaim in one step |
| [0019](0019-asking-before-destroying.md) | Asking before destroying |
| [0020](0020-landing-requires-the-reviewed-head.md) | Landing requires the reviewed head |
| [0021](0021-generated-commit-messages.md) | Generated commit messages |
| [0022](0022-naming-branches-by-kind-of-change.md) | Naming branches by kind of change |
| [0023](0023-project-commands-around-the-lifecycle.md) | Project commands around the lifecycle |
| [0024](0024-launching-a-route-with-one-command.md) | Launching a route with one command |
| [0025](0025-the-launcher-vouches-for-the-agent-pair.md) | The launcher vouches for the agent pair |
| [0026](0026-a-terminal-form-for-launching.md) | A terminal form for launching |
| [0027](0027-pausing-stopping-and-removing-a-route.md) | Pausing, stopping and removing a route |
| [0028](0028-tasks-stay-inside-their-project.md) | Tasks stay inside their project |
| [0029](0029-a-repository-for-project-knowledge.md) | A repository for project knowledge |
| [0030](0030-recommending-tools-for-a-setup.md) | Recommending tools for a setup |
| [0031](0031-proving-the-speed-claim.md) | Proving the speed claim |
| [0032](0032-herdr-core-runs-the-agents-of-new-installations.md) | Herdr-core runs the agents of new installations |
| [0033](0033-instructions-reach-agents-as-notices.md) | Instructions reach agents as notices |
| [0034](0034-a-worker-socket-for-notice-calls.md) | A worker socket for notice calls |
| [0035](0035-optional-core-views-in-the-tui.md) | Optional core views in the Herdr TUI |
| [0036](0036-what-a-repository-s-own-file-may-choose.md) | What a repository's own file may choose |
| [0037](0037-the-web-app-s-http-api-is-internal.md) | The web app's HTTP API is internal |
| [0038](0038-usage-reports-go-only-where-the-owner-says.md) | Usage reports go only where the owner says |
| [0039](0039-the-web-app-shows-one-chosen-server.md) | The web app shows one chosen server |
| [0040](0040-the-daemon-owns-the-sign-in.md) | The daemon owns the sign-in |
| [0041](0041-usage-is-reported-to-each-organisation-by-itself.md) | Usage is reported to each organisation by itself |
| [0042](0042-how-usage-reports-are-sent.md) | How usage reports are sent |
| [0043](0043-what-a-browser-can-ask-of-the-daemon.md) | What a browser can ask of the daemon |
| [0044](0044-the-checks-run-before-a-push.md) | The checks run before a push |
| [0046](0046-the-cloud-s-rights-are-one-table.md) | The Cloud's rights are one table |
| [0047](0047-what-is-a-plugin-in-the-cloud.md) | What is a plugin in the Cloud |
| [0048](0048-how-the-cloud-keeps-its-data.md) | How the Cloud keeps its data |
| [0049](0049-how-people-sign-in-to-the-cloud.md) | How people sign in to the Cloud |
| [0050](0050-what-counts-as-usage-in-the-cloud.md) | What counts as usage in the Cloud |
| [0051](0051-the-contract-of-the-cloud.md) | The contract of the Cloud |
| [0052](0052-where-the-keys-of-the-cloud-are.md) | Where the keys of the Cloud are |
| [0053](0053-how-a-server-of-the-cloud-starts.md) | How a server of the Cloud starts, and who gets through |
| [0054](0054-how-a-call-to-the-cloud-gets-its-answer.md) | How a call to the Cloud gets its answer |
| [0055](0055-the-daemon-keeps-the-sign-in-at-a-cloud.md) | The daemon keeps the sign-in at a Cloud |
| [0057](0057-calls-to-a-cloud-go-through-the-daemon.md) | Calls to a Cloud go through the daemon in the Cloud's own contract |
| [0061](0061-how-a-browser-signs-in-to-the-cloud.md) | How a browser signs in to the Cloud |
| [0063](0063-an-ai-tool-has-a-sign-in-of-its-own.md) | An AI tool has a sign-in of its own |
| [0064](0064-how-a-cloud-is-backed-up.md) | How a Cloud is backed up and comes back |
| [0065](0065-an-admin-registers-the-ai-tools.md) | An admin registers the AI tools |
| [0066](0066-how-a-person-lets-an-ai-tool-in.md) | How a person lets an AI tool in |
| [0067](0067-what-an-ai-tool-can-ask.md) | What an AI tool can ask, and how |
| [0068](0068-the-cloud-can-give-the-secret-of-its-desktop-client.md) | The Cloud can give the secret of its Desktop client |
| [0069](0069-usage-sessions-go-on-after-a-clean-stop.md) | Usage sessions go on after a clean stop |
