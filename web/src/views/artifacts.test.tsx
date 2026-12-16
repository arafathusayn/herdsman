import { afterEach, beforeEach, expect, test } from "bun:test";

import { setClock } from "../clock.ts";
import { Icon } from "../components/icons.tsx";
import { icons } from "../icons.ts";
import { ago } from "../model.ts";
import { FakeElement, type FakeNode, installFakeDocument, ops, resetOps } from "../test-dom-core.ts";
import { disposeMounted, mount } from "../test-mount.ts";
import { dispatch, markup } from "../testdom.ts";
import type { Artifact } from "../types.ts";

afterEach(disposeMounted);

// The store reads the URL and listens for history changes when it loads.
const g = globalThis as unknown as Record<string, unknown>;
g["location"] ??= { search: "", pathname: "/" };
g["window"] ??= { addEventListener: () => {} };
const win = g["window"] as Record<string, unknown>;
const { store } = await import("../store.ts");
const { ArtifactsView, createArtifactsState, artifactPath } = await import("./artifacts.tsx");
const createView = (routeId: string) => {
  const state = createArtifactsState(routeId);
  const el = mount(() => <ArtifactsView state={state} />);
  return { ...state, el };
};

const settle = () => new Promise((r) => setTimeout(r, 0));
const fake = (n: unknown): FakeElement => n as FakeElement;
const proto = FakeElement.prototype as unknown as Record<string, unknown>;
const realFetch = globalThis.fetch;
const realGo = store.go;
let went: unknown[] = [];
let pages: Artifact[] = [];
let listFails = false;
let opened: string[] = [];

beforeEach(() => {
  installFakeDocument();
  // The ages on this page read the shared clock; each test starts it at the system's.
  setClock(Date.now());
  // A browser always has this; the fake DOM does not, and the list reads only on a visible tab.
  (g["document"] as Record<string, unknown>)["visibilityState"] = "visible";
  proto["querySelector"] = () => null;
  win["setTimeout"] = setTimeout;
  went = [];
  opened = [];
  listFails = false;
  store.go = (patch) => void went.push(patch);
  globalThis.fetch = (async (url: string, init?: RequestInit) => {
    if (url.startsWith("/api/artifacts/open")) {
      const { root, path } = JSON.parse(String(init?.body)) as { root: string; path: string };
      opened.push(`${root}/${path}`);
      return Response.json({ url: `/frame/${path}` });
    }
    return listFails ? new Response("", { status: 500 }) : Response.json({ roots: [], artifacts: pages });
  }) as typeof fetch;
});
afterEach(async () => {
  await settle(); // loads still pending render before the fakes go
  delete proto["querySelector"];
  store.go = realGo;
  globalThis.fetch = realFetch;
});

// Elements and text with attributes sorted; a slot's empty anchor text is
// not content.
const dump = (n: FakeNode): string => {
  if (n.nodeType === 3) return n.textContent;
  if (n.nodeType !== 1) return "";
  const e = fake(n);
  const attrs = e.attributes
    .map((a) => `${a.name}="${a.value}"`)
    .sort()
    .join(" ");
  return `<${e.tagName.toLowerCase()} ${attrs}>${e.childNodes.map(dump).join("")}</${e.tagName.toLowerCase()}>`;
};
const elements = (n: FakeNode): FakeElement[] => n.childNodes.filter((c): c is FakeElement => c.nodeType === 1);
const iconMarkup = (paths: readonly string[], label?: string): string => {
  return dump(mount(() => <Icon paths={paths} {...(label ? { label } : {})} />));
};
const child = (n: unknown, ...path: number[]): FakeElement => {
  let e = fake(n);
  for (const i of path) e = elements(e)[i]!;
  return e;
};
const when = "2020-01-01T00:00:00Z";
const page = (root: string, path: string): Artifact => ({ root, path, size: 2048, modified: when });

const a1 = page("/w/one/.lavish", "plan.html");
const a2 = page("/w/one/.lavish", "deep/review.html");
const b1 = page("/w/two/reports", "report.html");

test("before the list loads, then the groups, the head and the frame of the newest page", async () => {
  pages = [a1, a2, b1];
  const v = createView("r1");
  v.update("");
  expect(dump(fake(v.el))).toBe(markup`
    <div class="files artifacts">
      <div class="file-pane">
        <label class="file-search">
          ${iconMarkup(icons.search)}
          <input aria-label="Search artifacts" autocomplete="off" placeholder="Search pages…" spellcheck="false" type="search"></input>
          <span class="files-count"></span>
        </label>
        <div aria-label="Artifacts" class="file-groups" role="listbox">
          <p class="file-empty">Looking for HTML pages…</p>
        </div>
      </div>
      <section aria-live="polite" class="viewer">
        <div class="viewer-head"></div>
        <div class="viewer-body artifact-body">
          <p class="muted artifact-empty">Pick a page to show it.</p>
        </div>
      </section>
    </div>
  `);

  v.start();
  await settle();
  await settle();
  v.stop();
  const cur = artifactPath(a1);
  expect(opened).toEqual([cur]);
  expect(dump(fake(v.el))).toBe(markup`
    <div class="files artifacts">
      <div class="file-pane">
        <label class="file-search">
          ${iconMarkup(icons.search)}
          <input aria-label="Search artifacts" autocomplete="off" placeholder="Search pages…" spellcheck="false" type="search"></input>
          <span class="files-count">3</span>
        </label>
        <div aria-label="Artifacts" class="file-groups" role="listbox">
          <details class="file-group" open="">
            <summary title="/w/one/.lavish">
              ${iconMarkup(icons.folder)}
              <span >one/.lavish</span>
              <span class="count">2</span>
            </summary>
            <button aria-selected="true" class="file-row active" role="option" title="/w/one/.lavish/plan.html">
              ${iconMarkup(icons.artifact)}
              <span class="file-name"><span class="name">plan.html</span></span>
              <small >${ago(when)}</small>
            </button>
            <button aria-selected="false" class="file-row" role="option" title="/w/one/.lavish/deep/review.html">
              ${iconMarkup(icons.artifact)}
              <span class="file-name">
                <span class="name">review.html</span>
                <span class="dir">deep/</span>
              </span>
              <small >${ago(when)}</small>
            </button>
          </details>
          <details class="file-group" open="">
            <summary title="/w/two/reports">
              ${iconMarkup(icons.folder)}
              <span >two/reports</span>
              <span class="count">1</span>
            </summary>
            <button aria-selected="false" class="file-row" role="option" title="/w/two/reports/report.html">
              ${iconMarkup(icons.artifact)}
              <span class="file-name"><span class="name">report.html</span></span>
              <small >${ago(when)}</small>
            </button>
          </details>
        </div>
      </div>
      <section aria-live="polite" class="viewer">
        <div class="viewer-head">
          <div class="viewer-title">
            <h2 title="/w/one/.lavish/plan.html">plan.html</h2>
            <p >one/.lavish · 2.0 KB · ${ago(when)}</p>
          </div>
          <button aria-label="Reload the page" class="icon-btn" data-tip="Reload the page">
            ${iconMarkup(icons.refresh)}
          </button>
          <button aria-label="Open in a new tab" class="icon-btn" data-tip="Open in a new tab">
            ${iconMarkup(icons.external)}
          </button>
          <button aria-label="Copy the file path" class="icon-btn" data-tip="Copy the file path">
            ${iconMarkup(icons.copy)}
          </button>
        </div>
        <div class="viewer-body artifact-body">
          <iframe class="artifact-frame" referrerpolicy="no-referrer" sandbox="allow-scripts allow-forms allow-popups allow-popups-to-escape-sandbox allow-modals allow-downloads" src="/frame/plan.html" title="plan.html"></iframe>
        </div>
      </section>
    </div>
  `);
});

test("a poll that finds nothing new writes nothing; a gone page says so", async () => {
  pages = [a1, b1];
  const v = createView("r1");
  v.update(artifactPath(b1));
  v.start();
  await settle();
  await settle();
  v.stop();
  const frameEl = child(v.el, 1, 1, 0);
  resetOps();
  v.update(artifactPath(b1));
  v.start();
  await settle();
  v.stop();
  expect(ops.inserts + ops.removes + ops.moves + ops.clones + ops.classWrites).toBe(0);
  expect(child(v.el, 1, 1, 0)).toBe(frameEl);
  expect(opened).toEqual([artifactPath(b1)]);

  v.update("/w/gone/x.html");
  expect(dump(child(v.el, 1))).toBe(
    markup`
      <section aria-live="polite" class="viewer">
        <div class="viewer-head"></div>
        <div class="viewer-body artifact-body">
          <p class="muted artifact-empty">This page is no longer in the route's workspace folders.</p>
        </div>
      </section>
    `,
  );
});

test("search marks hits with the workspace folder; Enter opens the cursor's page; reload refetches", async () => {
  pages = [a1, a2, b1];
  const v = createView("r1");
  v.update(artifactPath(a1));
  v.start();
  await settle();
  await settle();
  v.stop();
  const search = child(v.el, 0, 0, 1);
  search["value"] = "review";
  dispatch(search, "input");
  const rows = elements(child(v.el, 0, 1));
  expect(child(v.el, 0, 0, 2).textContent).toBe("1/3");
  expect(dump(rows[0]!)).toBe(markup`
    <button aria-selected="false" class="file-row cursor" role="option" title="/w/one/.lavish/deep/review.html">
      ${iconMarkup(icons.artifact)}
      <span class="file-name">
        <span class="name"><mark >review</mark>.html</span>
        <span class="dir">one/.lavish/deep/</span>
      </span>
      <small >${ago(when)}</small>
    </button>
  `);
  dispatch(search, "keydown", { key: "Enter" });
  expect(went).toEqual([{ artifact: artifactPath(a2) }]);
  dispatch(rows[0]!, "click");
  expect(went.length).toBe(2);

  search["value"] = "zzz";
  dispatch(search, "input");
  expect(dump(child(v.el, 0, 1, 0))).toBe('<p class="file-empty">No page matches “zzz”.</p>');

  dispatch(child(v.el, 1, 0, 1), "click"); // Reload
  expect(child(v.el, 1, 1, 0).textContent).toBe("Loading…");
  await settle();
  expect(dump(child(v.el, 1, 1, 0))).toBe(markup`
    <iframe class="artifact-frame" referrerpolicy="no-referrer" sandbox="allow-scripts allow-forms allow-popups allow-popups-to-escape-sandbox allow-modals allow-downloads" src="/frame/plan.html" title="plan.html"></iframe>
  `);
  expect(opened).toEqual([artifactPath(a1), artifactPath(a1)]);
});

test("a closed group stays closed; a failed first load shows the error", async () => {
  pages = [a1, b1];
  const v = createView("r1");
  v.update("");
  v.start();
  await settle();
  await settle();
  v.stop();
  const group = child(v.el, 0, 1, 0);
  group.removeAttribute("open");
  group["open"] = false;
  dispatch(group, "toggle");
  v.update(artifactPath(b1));
  expect(child(v.el, 0, 1, 0)).toBe(group);
  expect(group.hasAttribute("open")).toBe(false);

  listFails = true;
  const w = createView("r2");
  w.start();
  await settle();
  w.stop();
  expect(dump(child(w.el, 0, 1))).toBe(
    markup`
      <div aria-label="Artifacts" class="file-groups" role="listbox">
        <p class="file-empty error">cannot list artifacts (500)</p>
      </div>
    `,
  );
});

test("an older preview response cannot replace the selected page", async () => {
  pages = [a1, b1];
  const finish = new Map<string, (response: Response) => void>();
  globalThis.fetch = (async (url: string, init?: RequestInit) => {
    if (!url.startsWith("/api/artifacts/open")) return Response.json({ artifacts: pages });
    const { path } = JSON.parse(String(init?.body)) as { path: string };
    return new Promise<Response>((resolve) => {
      finish.set(path, resolve);
    });
  }) as typeof fetch;
  const view = createView("r1");
  view.start();
  await settle();
  view.stop();
  view.update(artifactPath(b1));
  finish.get(b1.path)!(Response.json({ url: "/frame/newer" }));
  await settle();
  const frame = child(view.el, 1, 1, 0);
  expect(frame.getAttribute("src")).toBe("/frame/newer");
  finish.get(a1.path)!(Response.json({ url: "/frame/stale" }));
  await settle();
  expect(child(view.el, 1, 1, 0)).toBe(frame);
  expect(frame.getAttribute("src")).toBe("/frame/newer");
});

// A tab in the background refreshes nothing.
test("an artifact list read waits while the tab is hidden", async () => {
  const doc = g["document"] as Record<string, unknown>;
  let hidden = true;
  Object.defineProperty(doc, "visibilityState", { configurable: true, get: () => (hidden ? "hidden" : "visible") });
  let reads = 0;
  pages = [a1];
  globalThis.fetch = (async (url: string) => {
    if (url.startsWith("/api/artifacts/open")) return Response.json({ url: "/frame/a.html" });
    reads++;
    return Response.json({ roots: [], artifacts: pages });
  }) as unknown as typeof fetch;
  const state = createArtifactsState("r1");
  state.update("");
  state.start();
  await settle();
  await settle();
  expect(reads).toBe(0);
  hidden = false;
  state.stop();
  state.start();
  await settle();
  await settle();
  state.stop();
  expect(reads).toBeGreaterThan(0);
  delete doc["visibilityState"];
});

// Wave 3.4 on Artifacts: an empty query searches nothing, and a broad one renders
// a window of rows, the same as the Docs tab.
const manyPages = Array.from({ length: 600 }, (_, i) =>
  page("/w/one/reports", `r${String(i).padStart(3, "0")}-report.html`),
);
const typeArtifactSearch = (v: ReturnType<typeof createView>, value: string): void => {
  const search = child(v.el, 0, 0, 1);
  search["value"] = value;
  dispatch(search, "input");
};

test("an empty artifact search runs fuzzy over nothing and the groups show instead", async () => {
  pages = manyPages;
  const v = createView("r1");
  v.update("");
  v.start();
  await settle();
  await settle();
  v.stop();
  // One group of 600, not a 600-row match list.
  expect(elements(child(v.el, 0, 1)).length).toBe(1);
  expect(child(v.el, 0, 0, 2).textContent).toBe("600");
});

/** The rendered match rows; the window's two spacers are not rows. */
const listRows = (n: FakeNode): FakeElement[] =>
  elements(n).filter((element) => element.className.includes("file-row"));

test("a broad artifact search renders at most 200 rows but keeps the full count", async () => {
  pages = manyPages;
  const v = createView("r1");
  v.update("");
  v.start();
  await settle();
  await settle();
  v.stop();
  typeArtifactSearch(v, "report");
  expect(child(v.el, 0, 0, 2).textContent).toBe("600/600");
  expect(listRows(child(v.el, 0, 1)).length).toBe(200);
  expect(dump(child(v.el, 0, 0))).toContain("showing 200 of 600");
});

test("scrolling the artifact match list moves the window so later matches are reachable", async () => {
  pages = manyPages;
  const v = createView("r1");
  v.update("");
  v.start();
  await settle();
  await settle();
  v.stop();
  typeArtifactSearch(v, "report");
  const list = child(v.el, 0, 1);
  const title = (index: number): string => artifactPath(manyPages[index]!);
  // A wheel or a scrollbar drag moves the box; the window follows it. The scroll
  // position is in row heights, the same unit the standing space uses.
  list["scrollTop"] = 40 * 250;
  dispatch(list, "scroll");
  let rows = listRows(list);
  expect(rows.length).toBe(200);
  expect(rows[0]!.getAttribute("title")).toBe(title(250));
  expect(rows.at(-1)!.getAttribute("title")).toBe(title(449));

  // The end of the box shows the last window, not the first one again.
  list["scrollTop"] = 40 * manyPages.length;
  dispatch(list, "scroll");
  rows = listRows(list);
  expect(rows[0]!.getAttribute("title")).toBe(title(manyPages.length - 200));
  expect(rows.at(-1)!.getAttribute("title")).toBe(title(manyPages.length - 1));

  // And back up.
  list["scrollTop"] = 0;
  dispatch(list, "scroll");
  rows = listRows(list);
  expect(rows[0]!.getAttribute("title")).toBe(title(0));
});

test("the artifact cursor walks past the rendered window and Enter opens its page", async () => {
  pages = manyPages;
  const v = createView("r1");
  v.update("");
  v.start();
  await settle();
  await settle();
  v.stop();
  typeArtifactSearch(v, "report");
  const search = child(v.el, 0, 0, 1);
  for (let i = 0; i < 250; i++) dispatch(search, "keydown", { key: "ArrowDown" });
  const rows = elements(child(v.el, 0, 1));
  const cursor = rows.find((row) => row.className.includes("cursor"));
  expect(cursor).toBeDefined();
  dispatch(search, "keydown", { key: "Enter" });
  expect(went).toEqual([{ artifact: cursor!.getAttribute("title") }]);
});

// The same clock, on the page's own age line: the artifact list polls, but an
// unchanged list writes nothing, so the age needs the clock to step.
test("an artifact's age steps with the shared clock, with no push", async () => {
  const now = Date.parse("2026-12-06T12:00:00Z");
  setClock(now);
  pages = [{ root: "/w/one", path: "plan.html", size: 10, modified: new Date(now - 10 * 60_000).toISOString() }];
  const v = createView("r1");
  v.update("");
  v.start();
  await settle();
  await settle();
  v.stop();
  const meta = (): string => child(v.el, 1, 0, 0, 1).textContent;
  expect(meta()).toBe("w/one · 10 B · 10m ago");
  setClock(now + 60_000);
  expect(meta()).toBe("w/one · 10 B · 11m ago");
  expect(child(v.el, 0, 1, 0, 1, 2).textContent).toBe("11m ago");
});

test("returning to a loaded artifact list with an active search renders the filtered rows and count", async () => {
  pages = [a1, a2, b1];
  const state = createArtifactsState("r1");
  const first = mount(() => <ArtifactsView state={state} />);
  state.update("");
  state.start();
  await settle();
  await settle();
  state.stop();
  const search = child(first, 0, 0, 1);
  search["value"] = "review";
  dispatch(search, "input");
  expect(child(first, 0, 0, 2).textContent).toBe("1/3");

  disposeMounted();
  const second = mount(() => <ArtifactsView state={state} />);
  expect(child(second, 0, 0, 2).textContent).toBe("1/3");
  const rows = listRows(child(second, 0, 1));
  expect(rows.length).toBe(1);
  expect(rows[0]!.getAttribute("title")).toBe(artifactPath(a2));
});

test("remounting a loaded artifact search with an active cursor past the window keeps the cursor visible", async () => {
  pages = manyPages;
  const state = createArtifactsState("r1");
  const first = mount(() => <ArtifactsView state={state} />);
  state.update("");
  state.start();
  await settle();
  await settle();
  state.stop();
  const search = child(first, 0, 0, 1);
  search["value"] = "report";
  dispatch(search, "input");
  for (let i = 0; i < 250; i++) dispatch(search, "keydown", { key: "ArrowDown" });
  disposeMounted();

  const second = mount(() => <ArtifactsView state={state} />);
  const rows = listRows(child(second, 0, 1));
  expect(rows.find((row) => row.className.includes("cursor"))).toBeDefined();
  expect(rows[0]!.getAttribute("title")).toBe(artifactPath(manyPages[51]!));
  dispatch(child(second, 0, 0, 1), "keydown", { key: "Enter" });
  expect(went).toEqual([{ artifact: artifactPath(manyPages[250]!) }]);
});

test("a stopped artifact read cannot overwrite the newer list from after remount", async () => {
  const pending: ((response: Response) => void)[] = [];
  globalThis.fetch = ((url: string) => {
    if (url.startsWith("/api/artifacts/open")) return Promise.resolve(Response.json({ url: "/frame/x" }));
    return new Promise<Response>((resolve) => pending.push(resolve));
  }) as unknown as typeof fetch;
  const state = createArtifactsState("r1");
  try {
    state.update("");
    state.start();
    await settle();
    expect(pending.length).toBe(1);
    state.stop();
    state.start();
    await settle();
    expect(pending.length).toBe(2);
    pending[1]!(Response.json({ artifacts: [page("/w", "new.html")] }));
    await settle();
    expect(state.state().items.map((item) => item.path)).toEqual(["new.html"]);
    pending[0]!(Response.json({ artifacts: [page("/w", "old.html")] }));
    await settle();
    expect(state.state().items.map((item) => item.path)).toEqual(["new.html"]);
  } finally {
    state.stop();
  }
});

test("a stopped artifact read error cannot replace a newer list or set the error", async () => {
  const pending: ((response: Response) => void)[] = [];
  globalThis.fetch = ((url: string) => {
    if (url.startsWith("/api/artifacts/open")) return Promise.resolve(Response.json({ url: "/frame/x" }));
    return new Promise<Response>((resolve) => pending.push(resolve));
  }) as unknown as typeof fetch;
  const state = createArtifactsState("r1");
  try {
    state.update("");
    state.start();
    await settle();
    state.stop();
    state.start();
    await settle();
    expect(pending.length).toBe(2);
    pending[1]!(Response.json({ artifacts: [page("/w", "new.html")] }));
    await settle();
    pending[0]!(new Response("", { status: 500 }));
    await settle();
    expect(state.state().error).toBe("");
    expect(state.state().items.map((item) => item.path)).toEqual(["new.html"]);
  } finally {
    state.stop();
  }
});

const realRowHeightQuery = (height: number): void => {
  proto["querySelector"] = (selector: string) =>
    selector === ".file-row"
      ? { getBoundingClientRect: () => ({ height }), offsetHeight: height }
      : selector.includes(".file-row.cursor")
        ? { scrollIntoView: () => {} }
        : null;
};

test("ArrowDown past the 200-row window keeps the cursor rendered at the real row height", async () => {
  const rowHeight = 48;
  realRowHeightQuery(rowHeight);
  pages = manyPages;
  const state = createArtifactsState("r1");
  const view = mount(() => <ArtifactsView state={state} />);
  state.update("");
  state.start();
  await settle();
  await settle();
  state.stop();
  const list = child(view, 0, 1);
  const search = child(view, 0, 0, 1);
  const cursor = (): string | undefined =>
    listRows(list)
      .find((row) => row.className.includes("cursor"))
      ?.getAttribute("title") ?? undefined;

  search["value"] = "report";
  dispatch(search, "input");
  for (let i = 0; i < 199; i++) dispatch(search, "keydown", { key: "ArrowDown" });
  expect(cursor()).toBe(artifactPath(manyPages[199]!));
  list["scrollTop"] = rowHeight * 190;
  dispatch(list, "scroll");
  expect(cursor()).toBe(artifactPath(manyPages[199]!));

  dispatch(search, "keydown", { key: "ArrowDown" });
  expect(cursor()).toBe(artifactPath(manyPages[200]!));
  list["scrollTop"] = rowHeight * 191;
  dispatch(list, "scroll");
  expect(cursor()).toBe(artifactPath(manyPages[200]!));

  dispatch(search, "keydown", { key: "ArrowDown" });
  expect(cursor()).toBe(artifactPath(manyPages[201]!));
});

test("remounting with a deep cursor aligns the list scroll with the real row height", async () => {
  const rowHeight = 48;
  realRowHeightQuery(rowHeight);
  pages = manyPages;
  const state = createArtifactsState("r1");
  state.update("");
  state.start();
  await settle();
  await settle();
  state.stop();
  const first = mount(() => <ArtifactsView state={state} />);
  const search = child(first, 0, 0, 1);
  search["value"] = "report";
  dispatch(search, "input");
  for (let i = 0; i < 250; i++) dispatch(search, "keydown", { key: "ArrowDown" });
  disposeMounted();

  const second = mount(() => <ArtifactsView state={state} />);
  const list = child(second, 0, 1);
  const cursorTitle = (): string | undefined =>
    listRows(list)
      .find((row) => row.className.includes("cursor"))
      ?.getAttribute("title") ?? undefined;
  expect(Number(list["scrollTop"] ?? 0)).toBe(51 * rowHeight);
  expect(listRows(list)[0]!.getAttribute("title")).toBe(artifactPath(manyPages[51]!));
  expect(cursorTitle()).toBe(artifactPath(manyPages[250]!));

  dispatch(child(second, 0, 0, 1), "keydown", { key: "ArrowDown" });
  expect(cursorTitle()).toBe(artifactPath(manyPages[251]!));
});

test("a grouped row height does not poison the first search spacers", async () => {
  let height = 31;
  proto["querySelector"] = (selector: string) =>
    selector === ".file-row"
      ? { getBoundingClientRect: () => ({ height }), offsetHeight: height }
      : selector.includes(".file-row.cursor")
        ? { scrollIntoView: () => {} }
        : null;
  pages = manyPages;
  const state = createArtifactsState("r1");
  const view = mount(() => <ArtifactsView state={state} />);
  state.update("");
  state.start();
  await settle();
  await settle();
  state.stop();
  const list = child(view, 0, 1);
  height = 48;
  const search = child(view, 0, 0, 1);
  search["value"] = "report";
  dispatch(search, "input");
  await settle();
  const spacers = elements(list).filter((element) => element.getAttribute("aria-hidden") === "true");
  expect(spacers.length).toBe(2);
  expect(spacers[1]!.getAttribute("style") ?? "").toContain("19200");
});

test("regrowing matches keeps a saved active cursor rendered", async () => {
  realRowHeightQuery(48);
  pages = manyPages;
  const state = createArtifactsState("r1");
  const view = mount(() => <ArtifactsView state={state} />);
  state.update("");
  state.start();
  await settle();
  await settle();
  state.stop();
  const list = child(view, 0, 1);
  const search = child(view, 0, 0, 1);
  search["value"] = "report";
  dispatch(search, "input");
  for (let i = 0; i < 250; i++) dispatch(search, "keydown", { key: "ArrowDown" });
  pages = manyPages.slice(0, 150);
  state.start();
  await settle();
  await settle();
  state.stop();
  expect(listRows(list).length).toBe(150);
  list["clientHeight"] = 300;
  pages = manyPages;
  state.start();
  await settle();
  await settle();
  state.stop();
  const rows = listRows(list);
  expect(rows.length).toBe(200);
  expect(rows.find((row) => row.className.includes("cursor"))?.getAttribute("title")).toBe(
    artifactPath(manyPages[250]!),
  );
  expect(rows[0]!.getAttribute("title")).toBe(artifactPath(manyPages[51]!));
  expect(Number(list["scrollTop"] ?? 0)).toBeGreaterThan(0);
});

test("async artifact list arrival measures search row height for an active query", async () => {
  const pending: ((response: Response) => void)[] = [];
  globalThis.fetch = ((url: string) => {
    if (url.startsWith("/api/artifacts/open")) return Promise.resolve(Response.json({ url: "/frame/x" }));
    return new Promise<Response>((resolve) => pending.push(resolve));
  }) as unknown as typeof fetch;
  let rowsPresent = false;
  const height = 48;
  proto["querySelector"] = (selector: string) =>
    rowsPresent && selector === ".file-row"
      ? { getBoundingClientRect: () => ({ height }), offsetHeight: height }
      : null;
  const state = createArtifactsState("r1");
  const view = mount(() => <ArtifactsView state={state} />);
  state.update("");
  state.start();
  await settle();
  const search = child(view, 0, 0, 1);
  search["value"] = "report";
  dispatch(search, "input");
  await settle();
  rowsPresent = true;
  pending[0]!(Response.json({ artifacts: manyPages }));
  await settle();
  await settle();
  state.stop();
  const list = child(view, 0, 1);
  const spacers = elements(list).filter((element) => element.getAttribute("aria-hidden") === "true");
  expect(spacers.length).toBe(2);
  expect(spacers[1]!.getAttribute("style") ?? "").toContain("19200");
});
