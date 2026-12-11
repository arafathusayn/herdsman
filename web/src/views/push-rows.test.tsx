import { beforeEach, expect, test } from "bun:test";

import { setClock } from "../clock.ts";
import { mountRoot } from "../components/mount-root.ts";
import { type FakeElement, type FakeNode, installFakeDocument, ops, resetOps } from "../test-dom-core.ts";
import { dump } from "../testdom.ts";
import type { Route, RouteFile } from "../types.ts";

// The store reads the URL and listens for history changes when it loads.
const g = globalThis as unknown as Record<string, unknown>;
g["location"] ??= { search: "", pathname: "/" };
g["window"] ??= { addEventListener: () => {} };

const { FilesView, createFilesState } = await import("./files.tsx");
const { ArtifactsView, createArtifactsState } = await import("./artifacts.tsx");

beforeEach(installFakeDocument);

const fake = (n: unknown): FakeElement => n as FakeElement;
const elements = (n: FakeNode): FakeElement[] => n.childNodes.filter((c): c is FakeElement => c.nodeType === 1);
const writes = (): number => Object.values(ops).reduce((x, y) => x + y, 0);
const settle = () => new Promise((r) => setTimeout(r, 0));

const when = "2020-01-01T00:00:00Z";
const file = (path: string, modified = when): RouteFile => ({ path, size: 10, modified });
const routeOf = (files: RouteFile[]): Route => ({
  id: "r1",
  dir: "/work/r1",
  name: "r1",
  title: "R1",
  orchestrator_pane: "p0",
  tasks: null,
  checklist: null,
  run_state: null,
  files,
  modified: when,
  live: true,
});

const serveText = (): void => {
  globalThis.fetch = (async () => new Response("# Title")) as unknown as typeof fetch;
};

// A push carries fresh objects for an unchanged file list; nothing visible changed.
test("a Docs push with the same files rewrites no row text", async () => {
  serveText();
  const state = createFilesState("r1");
  const root = mountRoot("div", () => <FilesView state={state} />);
  const view = fake(root.el);
  state.update(routeOf([file("00-route.md"), file("reports/a.md")]), "");
  await settle();
  const before = dump(view as FakeNode);
  resetOps();
  state.update(routeOf([file("00-route.md"), file("reports/a.md")]), "");
  expect(writes()).toBe(0);
  expect(dump(view as FakeNode)).toBe(before);
  root.dispose();
});

test("a Docs push whose file age changed rewrites the row's time", async () => {
  serveText();
  const state = createFilesState("r1");
  const root = mountRoot("div", () => <FilesView state={state} />);
  const view = fake(root.el);
  state.update(routeOf([file("00-route.md")]), "");
  await settle();
  const row = (): FakeElement => {
    const pane = elements(view as FakeNode)[0]!;
    const list = elements(pane)[1]!;
    const details = elements(list)[0]!;
    return elements(details)[1]!;
  };
  const small = elements(row()).at(-1)!;
  resetOps();
  state.update(routeOf([file("00-route.md", "2019-01-01T00:00:00Z")]), "");
  expect(writes()).toBeGreaterThan(0);
  expect(small.textContent).toContain("d ago");
  expect(small.textContent).not.toBe("2532d ago");
  root.dispose();
});

test("a Docs push with the same pages rewrites no artifact row text", async () => {
  globalThis.fetch = (async () =>
    Response.json({ artifacts: [{ root: "/w", path: "a.html", size: 1, modified: when }] })) as unknown as typeof fetch;
  const state = createArtifactsState("r1");
  const root = mountRoot("div", () => <ArtifactsView state={state} />);
  const view = fake(root.el);
  state.update("");
  state.start();
  await settle();
  await settle();
  state.stop();
  const before = dump(view as FakeNode);
  resetOps();
  state.update("");
  expect(writes()).toBe(0);
  expect(dump(view as FakeNode)).toBe(before);
  root.dispose();
});

// The clock's step rewrites an age label and nothing else: no row is made again.
test("a clock step writes only the age labels, and no row is rebuilt", async () => {
  serveText();
  const now = Date.parse("2026-12-06T12:00:00Z");
  setClock(now);
  const state = createFilesState("r1");
  const root = mountRoot("div", () => <FilesView state={state} />);
  const view = fake(root.el);
  const ten = new Date(now - 10 * 60_000).toISOString();
  state.update(routeOf([{ path: "00-route.md", size: 10, modified: ten }]), "");
  await settle();
  const row = (): FakeElement => {
    const pane = elements(view as FakeNode)[0]!;
    const details = elements(elements(pane)[1]!)[0]!;
    return elements(details)[1]!;
  };
  const held = row();
  const before = dump(view as FakeNode);
  resetOps();
  setClock(now + 60_000);
  // The two age labels change; the rows themselves are the same nodes.
  expect(row()).toBe(held);
  expect(ops.moves + ops.clones).toBe(0);
  expect(dump(view as FakeNode)).toBe(before.replaceAll("10m ago", "11m ago"));
  expect(dump(view as FakeNode)).toContain("11m ago");
  root.dispose();
});
