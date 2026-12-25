// A mock herdsman API that serves the built app: two workspaces, two agents,
// a live route with a checklist, a run log and two task panes, and a stream
// the checks can push state changes and activity events into.
import { join } from "node:path";

// What the daemon's RPC services answer, by service and method.
const rpcReplies: Record<string, unknown> = {
  "herdsman.daemon.v1.ProjectService/List": {
    projects: [
      { id: { value: "p1" }, name: "alpha", description: "The first", openTasks: 2, repos: [{ name: "api" }] },
    ],
  },
  "herdsman.daemon.v1.TaskService/List": {
    tasks: [
      { id: { value: "t1" }, project: { value: "alpha" }, slug: "one", title: "Write the docs", status: "doing" },
    ],
  },
  "herdsman.daemon.v1.RouteService/List": {
    starts: [
      {
        operation: "o1",
        route: { value: "auth" },
        state: "halted",
        reason: "waiting for a pair",
        steps: [{ ordinal: 1, name: "doctor", state: "done" }],
      },
    ],
  },
  "herdsman.daemon.v1.RuntimeService/ListExecutions": { executions: [] },
  "herdsman.suggest.v1.SuggestService/Search": {
    items: [{ entry: { id: "s1", title: "A very useful linter", kind: "tool" }, reasons: [{ code: "ecosystem" }] }],
  },
};

type Status = "idle" | "working" | "blocked" | "done" | "unknown";

const ws = (workspace_id: string, number: number, label: string) => ({
  workspace_id,
  number,
  label,
  focused: false,
  active_tab_id: "",
  agent_status: "working",
});
const pane = (pane_id: string, workspace_id: string, tab_id: string, cwd: string | null) => ({
  pane_id,
  workspace_id,
  tab_id,
  focused: false,
  label: null,
  cwd,
  foreground_cwd: null,
  terminal_title_stripped: null,
  agent: null,
  agent_status: "idle",
  revision: 0,
});
const agent = (pane_id: string, name: string, agent_status: Status) => ({
  pane_id,
  tab_id: "t1",
  workspace_id: "w1",
  name,
  agent: "claude",
  display_agent: "Claude",
  agent_status,
  focused: false,
  cwd: null,
  terminal_title_stripped: null,
  interactive_ready: true,
  launch_pending: false,
  state_change_seq: 0,
});
const task = (pane: string, name: string) => ({
  task: `${name}'s task`,
  branch: `b-${name}`,
  worktree: "",
  agent: name,
  pane,
  contract: "",
});
const route = (id: string, live: boolean, extra: Record<string, unknown> = {}) => ({
  id,
  dir: `/code/proj/.herdsman/${id}`,
  name: id,
  title: "",
  orchestrator_pane: live ? "p1" : "",
  tasks: null,
  checklist: null,
  run_state: null,
  files: null,
  modified: "2026-10-27T00:00:00Z",
  live,
  ...extra,
});
const bulkFiles = Array.from({ length: 600 }, (_, i) => ({
  path: `reports/f${String(i).padStart(3, "0")}-report.md`,
  size: 1000 + i,
  modified: "2026-10-27T00:00:00Z",
}));
const bulkArtifacts = Array.from({ length: 600 }, (_, i) => ({
  root: "/work/reports",
  path: `r${String(i).padStart(3, "0")}-report.html`,
  size: 1000 + i,
  modified: "2026-10-27T00:00:00Z",
}));

/** One activity event, `n` minutes after 09:00 on 2026-10-27. */
export function entry(n: number, text = `note ${n}`) {
  const at = new Date(Date.UTC(2026, 9, 27, 9, n)).toISOString();
  return { at, source: "web" as const, kind: "web.note", text };
}

const catalog = {
  today: "2026-10-27",
  home: "/Users/me",
  checkpointer_ok: true,
  kinds: [
    {
      kind: "claude",
      label: "Claude",
      models: [{ id: "fable", label: "fable", efforts: ["low", "medium", "high"], default_effort: "medium" }],
      default_model: "fable",
      other_model: true,
      free_model: false,
      checkpointer: true,
      skill_prefix: "/",
      skill_installed: true,
      offline: false,
    },
  ],
};

export interface Mock {
  base: string;
  /** The same server under another origin (127.0.0.1), as a second host a pairing link can name. */
  other: string;
  /** What GET /api/pair answers. */
  mode: "paired" | "pairing";
  /** Whether GET /api/catalog answers (else 404, and the New route dialog shows its failure). */
  catalog: boolean;
  /** The saved picks GET /api/choices answers (A30), and the catalog carries as its previous choice. */
  picks: { role: string; runner: string; harness: string; model: string; effort: string; route: string; at: string }[];
  /** How many times the app said the user is here (POST /api/activity, A33). */
  activity: number;
  /** Changes the old route's bulk list and pushes the new state. */
  bulk(count: number): void;
  /** Holds artifacts list replies until released. */
  holdArtifacts(hold: boolean): void;
  /** Releases held artifacts list replies. */
  releaseArtifacts(): void;
  /** The text GET /api/pane/<id> answers, when set: a long Log screen to scroll. */
  paneText: string | null;
  /** Changes an agent's status and pushes the new state to every open stream. */
  setStatus(pane: string, status: Status): void;
  /** Pushes one activity event to every open stream. */
  push(e: ReturnType<typeof entry>): void;
  stop(): void;
}

export function startMock(dist: string): Mock {
  const statuses: Record<string, Status> = { p1: "working", p2: "working" };
  let bulkCount = 600;
  let holdArtifactList = false;
  const artifactWaiters: (() => void)[] = [];
  const state = () => ({
    herdr: { version: "0.9", protocol: 1 },
    snapshot: {
      version: "0.9",
      protocol: 1,
      focused_workspace_id: null,
      focused_tab_id: null,
      focused_pane_id: null,
      workspaces: [ws("w1", 1, "main"), ws("w2", 2, "")],
      tabs: [
        {
          tab_id: "t1",
          workspace_id: "w1",
          number: 1,
          label: "work",
          focused: false,
          pane_count: 3,
          agent_status: "working",
        },
        {
          tab_id: "t2",
          workspace_id: "w2",
          number: 1,
          label: "shell",
          focused: false,
          pane_count: 1,
          agent_status: "idle",
        },
      ],
      panes: [pane("p1", "w1", "t1", null), pane("p2", "w1", "t1", null), pane("p3", "w2", "t2", "/tmp")],
      layouts: null,
      agents: [agent("p1", "orch", statuses["p1"]!), agent("p2", "im-1", statuses["p2"]!)],
    },
    routes: [
      route("auth", true, {
        title: "Auth work",
        tasks: [task("p2", "im-1")],
        checklist: [
          { done: true, id: "A1", text: "login" },
          { done: false, skipped: true, id: "", text: "sso" },
          { done: false, id: "A3", text: "logout" },
        ],
        run_state: [{ time: "10:00", text: "started" }],
        // The route view holds the newest line; three older ones are paged (A24).
        older_run_state: 3,
      }),
      route("old", false, { files: bulkFiles.slice(0, bulkCount) }),
    ],
  });
  // Enough activity to scroll the Activity tab.
  const entries = Array.from({ length: 120 }, (_, i) => entry(i));
  const streams = new Set<ReadableStreamDefaultController<Uint8Array>>();
  const enc = new TextEncoder();
  const send = (event: string, data: unknown) => {
    const chunk = enc.encode(`event: ${event}\ndata: ${JSON.stringify(data)}\n\n`);
    for (const c of streams) {
      try {
        c.enqueue(chunk);
      } catch {
        streams.delete(c);
      }
    }
  };

  const mock: Mock = {
    base: "",
    other: "",
    mode: "paired",
    catalog: false,
    picks: [],
    activity: 0,
    bulk(count) {
      bulkCount = count;
      send("state", state());
    },
    holdArtifacts(hold) {
      holdArtifactList = hold;
      if (!hold) {
        for (const resolve of artifactWaiters.splice(0)) resolve();
      }
    },
    releaseArtifacts() {
      for (const resolve of artifactWaiters.splice(0)) resolve();
    },
    paneText: null,
    setStatus(p, status) {
      statuses[p] = status;
      send("state", state());
    },
    push(e) {
      entries.push(e);
      send("entry", e);
    },
    stop: () => server.stop(true),
  };

  const server = Bun.serve({
    port: 0,
    idleTimeout: 0,
    async fetch(req) {
      // The app on one origin talks to a host on another, as a hosted app does.
      if (req.method === "OPTIONS")
        return new Response(null, {
          status: 204,
          headers: {
            "Access-Control-Allow-Origin": "*",
            "Access-Control-Allow-Headers": "*",
            "Access-Control-Allow-Methods": "*",
          },
        });
      const res = await answer(req);
      res.headers.set("Access-Control-Allow-Origin", "*");
      return res;
    },
  });
  async function answer(req: Request): Promise<Response> {
    const url = new URL(req.url);
    const p = url.pathname;
    if (p.startsWith("/rpc/")) {
      const reply = rpcReplies[p.slice("/rpc/".length)];
      return reply
        ? Response.json(reply)
        : Response.json({ code: "unimplemented", message: "not served" }, { status: 501 });
    }
    if (p === "/api/pair" && req.method === "POST")
      return Response.json({ status: "pairing", error: "That code is wrong.", left: 2 });
    if (p === "/api/pair") return Response.json({ status: mock.mode, revision: 1 });
    if (p === "/api/session" && req.method === "POST") return Response.json({ status: "paired" });
    if (p === "/api/messages") return Response.json({ configured: false, messages: [] });
    if (p === "/api/catalog") {
      if (!mock.catalog) return new Response("{}", { status: 404 });
      // ?probe=0: the saved picks alone, no harness list read.
      if (url.searchParams.get("probe") === "0")
        return Response.json({ ...catalog, kinds: [], from_picks: true, previous: mock.picks });
      return Response.json({ ...catalog, previous: mock.picks });
    }
    if (p === "/api/choices") return Response.json({ picks: mock.picks });
    if (p === "/api/artifacts/open" && req.method === "POST")
      return Response.json({ url: "data:text/html,%3Cp%3Ex%3C/p%3E" });
    if (p === "/api/artifacts") {
      if (holdArtifactList) {
        await new Promise<void>((resolve) => artifactWaiters.push(resolve));
      }
      const artifacts =
        url.searchParams.get("route") === "old"
          ? bulkArtifacts.slice(0, bulkCount)
          : [
              { root: "/code/proj/.herdsman/auth", path: "plan.html", size: 200, modified: "2026-10-27T00:00:00Z" },
              {
                root: "/code/proj/.herdsman/auth",
                path: "deep/review.html",
                size: 300,
                modified: "2026-10-27T00:00:00Z",
              },
            ];
      return Response.json({ roots: [], artifacts });
    }
    if (p === "/api/routes/github")
      return Response.json({
        repo: "o/r",
        accounts: [
          { name: "user-a", active: true, can_read: true },
          { name: "user-b", active: false, can_read: true },
        ],
        suggested: "user-a",
      });
    if (p === "/api/activity" && req.method === "POST") {
      mock.activity++;
      return new Response(null, { status: 204 });
    }
    // The run-state lines before `before`: "older 0" to "older 2".
    if (p === "/api/route/runstate") {
      const before = Number(url.searchParams.get("before") ?? 0);
      return Response.json({
        lines: Array.from({ length: before }, (_, i) => ({ time: `09:0${i}`, text: `older ${i}` })),
        older: 0,
      });
    }
    // The Log screen's text; the app keeps it while its ETag is unchanged.
    if (p.startsWith("/api/pane/") && mock.paneText !== null) {
      const tag = `"pane-${mock.paneText.length}"`;
      if (req.headers.get("if-none-match") === tag) return new Response(null, { status: 304 });
      return Response.json(
        { pane_id: p.slice("/api/pane/".length), text: mock.paneText, revision: 1, truncated: false },
        { headers: { ETag: tag } },
      );
    }
    if (p === "/api/routes/inbox")
      return Response.json({
        path: url.searchParams.get("path") ?? "",
        exists: false,
        private: true,
        setup: false,
        proposed: [],
        approved: [],
        pair_proposed: false,
        pair_approved: false,
      });
    if (p === "/api/stream") {
      let self: ReadableStreamDefaultController<Uint8Array>;
      const body = new ReadableStream<Uint8Array>({
        start(c) {
          self = c;
          streams.add(c);
          c.enqueue(
            enc.encode(
              `event: state\ndata: ${JSON.stringify(state())}\n\nevent: entries\ndata: ${JSON.stringify(entries)}\n\n`,
            ),
          );
        },
        cancel() {
          streams.delete(self);
        },
      });
      return new Response(body, { headers: { "Content-Type": "text/event-stream" } });
    }
    if (p.startsWith("/api/")) return new Response("{}", { status: 404 });
    const file = Bun.file(join(dist, p.endsWith("/") ? p + "index.html" : p));
    return (await file.exists()) ? new Response(file) : new Response("no", { status: 404 });
  }
  mock.base = `http://localhost:${server.port}`;
  mock.other = `http://127.0.0.1:${server.port}`;
  return mock;
}
