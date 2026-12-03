import { beforeEach, expect, setSystemTime, test } from "bun:test";

import { signal } from "@reactre/core";

import { mountRoot } from "../components/mount-root.ts";
import type { App } from "../store.ts";
import { type FakeElement, type FakeNode, installFakeDocument, ops, resetOps } from "../test-dom-core.ts";
import { dump } from "../testdom.ts";
import type { Route, State } from "../types.ts";
import { Sidebar } from "./shell.tsx";

// The store reads the URL and listens for history changes when it loads.
const g = globalThis as unknown as Record<string, unknown>;
g["location"] ??= { search: "", pathname: "/" };
g["window"] ??= { addEventListener: () => {} };

const { RouteShell } = await import("./route.tsx");

beforeEach(installFakeDocument);

const fake = (n: unknown): FakeElement => n as FakeElement;

const route = (id: string, extra: Partial<Route> = {}): Route => ({
  id,
  dir: `/code/proj/.herdsman/${id}`,
  name: id,
  title: "",
  orchestrator_pane: "",
  tasks: null,
  checklist: null,
  run_state: null,
  files: null,
  modified: "2026-10-27T00:00:00Z",
  live: false,
  ...extra,
});

// New objects on every push, as a streamed snapshot brings.
const routes = (): Route[] => [route("a"), route("b")];

const state = (all: Route[]): State => ({
  herdr: { version: "0.9", protocol: 1 },
  snapshot: {
    version: "0.9",
    protocol: 1,
    focused_workspace_id: null,
    focused_tab_id: null,
    focused_pane_id: null,
    workspaces: [
      { workspace_id: "w1", number: 1, label: "main", focused: false, active_tab_id: "", agent_status: "working" },
    ],
    tabs: [
      {
        tab_id: "t1",
        workspace_id: "w1",
        number: 1,
        label: "work",
        focused: false,
        pane_count: 1,
        agent_status: "working",
      },
    ],
    panes: [],
    layouts: null,
    agents: [],
  },
  routes: all,
});

const app = (all: Route[]): App => ({
  server: state(all),
  entries: [],
  connected: true,
  view: { page: "", route: "a", tab: "team", file: "", source: "", diffFile: "", artifact: "", pane: "", ws: "" },
  theme: "system",
  fatal: "",
  channel: null,
});

const actions = { go: () => {}, newRoute: () => {}, page: () => {}, theme: () => {}, appearance: () => {} };
const writes = (): number => Object.values(ops).reduce((x, y) => x + y, 0);

test("a push with the same routes writes no sidebar text", () => {
  const [current, push] = signal(app(routes()));
  const nav = fake(mountRoot("nav", () => <Sidebar app={current()} actions={actions} />).el);
  const before = dump(nav);
  resetOps();
  push(app(routes()));
  expect(writes()).toBe(0);
  expect(dump(nav)).toBe(before);
});

test("a route whose checklist changed writes its own sidebar text", () => {
  const [current, push] = signal(app(routes()));
  const nav = fake(mountRoot("nav", () => <Sidebar app={current()} actions={actions} />).el);
  push(app([route("a"), route("b", { checklist: [{ done: true, id: "A1", text: "one" }] })]));
  expect(dump(nav)).toContain('<span class="nav-meta">1/1</span>');
  resetOps();
  push(
    app([
      route("a"),
      route("b", {
        checklist: [
          { done: true, id: "A1", text: "one" },
          { done: false, id: "A2", text: "two" },
        ],
      }),
    ]),
  );
  expect(dump(nav)).toContain('<span class="nav-meta">1/2</span>');
  expect(writes()).toBeGreaterThan(0);
});

test("a route's renamed label, and its title in the link's tip, still follow a push", () => {
  // `.nav-text` is routeLabel: the route's name (and its project on a clash).
  // The title feeds the link's tip, not the text, so both are asserted.
  const [current, push] = signal(app(routes()));
  const nav = fake(mountRoot("nav", () => <Sidebar app={current()} actions={actions} />).el);
  const all = (n: FakeNode): FakeElement[] =>
    n.nodeType === 1 ? [n as FakeElement, ...n.childNodes.flatMap(all)] : n.childNodes.flatMap(all);
  const link = (): FakeElement => all(nav).find((e) => e.getAttribute("href") === "?r=a")!;
  const text = (): string =>
    link().childNodes.find((c) => c.nodeType === 1 && (c as FakeElement).className === "nav-text")!.textContent;
  expect(text()).toBe("a");
  expect(link().getAttribute("title")).toBe("a · not running");

  resetOps();
  push(app([route("a", { name: "renamed", title: "Auth work" }), route("b")]));
  expect(text()).toBe("renamed");
  expect(link().getAttribute("title")).toBe("Auth work · not running");
  expect(writes()).toBeGreaterThan(0);
});

test("a push with the same route writes no age text; the age still advances with the clock", () => {
  // The head is mounted straight from route.tsx here, so the test's compiler
  // facts differ from the app build and some of its other holes become slots;
  // this asserts the age's own text, which the change is about.
  const now = Date.parse("2026-12-01T00:00:00Z");
  setSystemTime(new Date(now));
  try {
    const tabs = document.createElement("div");
    const modified = "2026-11-30T23:59:00Z";
    const [current, push] = signal(route("a", { modified }));
    const shell = fake(mountRoot("div", () => <RouteShell route={current()} tabs={tabs} />).el);
    const find = (n: FakeNode, cls: string): FakeElement | undefined =>
      n.nodeType === 1 && (n as FakeElement).className === cls
        ? (n as FakeElement)
        : n.childNodes.reduce<FakeElement | undefined>((hit, c) => hit ?? find(c, cls), undefined);
    const age = (): FakeNode | undefined =>
      find(shell, "meta-item")!.childNodes.find((c) => c.nodeType === 3 && c.textContent !== "");
    expect(age()!.textContent).toBe("1m ago");

    const text = age();
    resetOps();
    push(route("a", { modified }));
    expect(ops.textWrites).toBe(0);
    expect(age()).toBe(text);

    setSystemTime(new Date(now + 5 * 60 * 1000));
    push(route("a", { modified }));
    expect(age()!.textContent).toBe("6m ago");
  } finally {
    setSystemTime();
  }
});
