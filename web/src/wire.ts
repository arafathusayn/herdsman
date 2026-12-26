// Puts back what the server says beside its older words, so that an app of an
// earlier release can read the same answer.
import type { Entry, State } from "./types.ts";

/** An agent that reports an error comes as "unknown", with its pane in a list. */
export function readState(state: State): State {
  const panes = new Set(state.failed_panes);
  const workspaces = new Set(state.failed_workspaces);
  for (const pane of state.snapshot.panes ?? []) if (panes.has(pane.pane_id)) pane.agent_status = "error";
  for (const agent of state.snapshot.agents ?? []) if (panes.has(agent.pane_id)) agent.agent_status = "error";
  for (const space of state.snapshot.workspaces ?? [])
    if (workspaces.has(space.workspace_id)) space.agent_status = "error";
  return state;
}

export function readEntry(entry: Entry): Entry {
  return entry.failed ? { ...entry, status: "error" } : entry;
}
