import { expect, test } from "bun:test";

import type { State } from "./types.ts";
import { readEntry, readState } from "./wire.ts";

test("what failed is an error again, and nothing else changes", () => {
  const state = {
    herdr: { version: "1", protocol: 1 },
    routes: null,
    failed_panes: ["t1"],
    failed_workspaces: ["w1"],
    snapshot: {
      workspaces: [
        { workspace_id: "w1", agent_status: "unknown" },
        { workspace_id: "t1", agent_status: "idle" },
      ],
      panes: [
        { pane_id: "t1", agent_status: "unknown" },
        { pane_id: "t2", agent_status: "unknown" },
      ],
      agents: [{ pane_id: "t1", agent_status: "unknown" }],
    },
  } as unknown as State;
  const { snapshot } = readState(state);
  expect(snapshot.panes?.map((p) => p.agent_status)).toEqual(["error", "unknown"]);
  expect(snapshot.agents?.map((a) => a.agent_status)).toEqual(["error"]);
  expect(snapshot.workspaces?.map((w) => w.agent_status)).toEqual(["error", "idle"]);
});

test("a server that lists nothing is read as it is", () => {
  const entry = { at: "", source: "herdr", kind: "x", status: "unknown" } as const;
  expect(readEntry(entry)).toEqual(entry);
  expect(readEntry({ ...entry, failed: true }).status).toBe("error");
});
