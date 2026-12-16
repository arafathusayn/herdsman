import { afterEach, beforeEach, expect, test } from "bun:test";

import { applyCodeTheme } from "../appearance.ts";
import { setClock } from "../clock.ts";
import { Icon } from "../components/icons.tsx";
import { icons } from "../icons.ts";
import { ago } from "../model.ts";
import { FakeElement, type FakeNode, installFakeDocument, ops, resetOps } from "../test-dom-core.ts";
import { disposeMounted, mount } from "../test-mount.ts";
import { dispatch, markup } from "../testdom.ts";
import type { Route, RouteFile } from "../types.ts";

afterEach(disposeMounted);

// The store reads the URL and listens for history changes when it loads.
const g = globalThis as unknown as Record<string, unknown>;
g["location"] ??= { search: "", pathname: "/" };
g["window"] ??= { addEventListener: () => {} };
const { store } = await import("../store.ts");
const { FilesView, createFilesState } = await import("./files.tsx");
const createView = (routeId: string) => {
  const state = createFilesState(routeId);
  const el = mount(() => <FilesView state={state} />);
  return { ...state, el };
};

const settle = () => new Promise((r) => setTimeout(r, 0));
const fake = (n: unknown): FakeElement => n as FakeElement;
const proto = FakeElement.prototype as unknown as Record<string, unknown>;
const realFetch = globalThis.fetch;
const realGo = store.go;
let went: unknown[] = [];
let served: Record<string, string | null> = {};
let fetched: string[] = [];

beforeEach(() => {
  installFakeDocument();
  // The ages on this page read the shared clock; each test starts it at the system's.
  setClock(Date.now());
  const doc = g["document"] as Record<string, unknown>;
  doc["documentElement"] = { dataset: {}, style: { setProperty() {}, removeProperty() {} } };
  applyCodeTheme("match", false);
  // The view scrolls the cursor row into view.
  proto["querySelector"] = () => null;
  went = [];
  fetched = [];
  served = {};
  store.go = (patch) => void went.push(patch);
  globalThis.fetch = (async (url: string) => {
    const path = new URL(url, "http://x").searchParams.get("path") ?? "";
    fetched.push(path);
    const body = served[path];
    return body == null ? new Response("no", { status: 404 }) : new Response(body);
  }) as typeof fetch;
});
afterEach(async () => {
  // A test that moved the shared clock puts it back on the system's.
  setClock(Date.now());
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
const file = (path: string, size = 10): RouteFile => ({ path, size, modified: when });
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

const files = [file("00-route.md"), file("reports/b.md"), file("reports/a.md"), file("probes/p.md"), file("doc/x.md")];

test("before the first update it is an empty shell", () => {
  const v = createView("r1");
  expect(dump(fake(v.el))).toBe(markup`
    <div class="files">
      <div class="file-pane">
        <label class="file-search">
          ${iconMarkup(icons.search)}
          <input aria-label="Search files" autocomplete="off" placeholder="Search files…" spellcheck="false" type="search"></input>
          <span class="files-count"></span>
        </label>
        <div aria-label="Files" class="file-groups" role="listbox"></div>
      </div>
      <section aria-live="polite" class="viewer">
        <div class="viewer-head"></div>
        <div class="viewer-body"></div>
      </section>
    </div>
  `);
});

test("groups, the viewer and the loaded markdown render what the h() version did", async () => {
  served["00-route.md"] = "# Route\n\nSome *text*.";
  const v = createView("r1");
  v.update(routeOf(files), "");
  // The groups (probes closed), the head of 00-route.md, and a body.
  const shell = (body: string): string => markup`
    <div class="files">
      <div class="file-pane">
        <label class="file-search">
          ${iconMarkup(icons.search)}
          <input aria-label="Search files" autocomplete="off" placeholder="Search files…" spellcheck="false" type="search"></input>
          <span class="files-count">5</span>
        </label>
        <div aria-label="Files" class="file-groups" role="listbox">
          <details class="file-group" open="">
            <summary >
              ${iconMarkup(icons.folder)}
              <span >Route files</span>
              <span class="count">1</span>
            </summary>
            <button aria-selected="true" class="file-row active" role="option" title="00-route.md">
              ${iconMarkup(icons.file)}
              <span class="file-name"><span class="name">00-route.md</span></span>
              <small >${ago(when)}</small>
            </button>
          </details>
          <details class="file-group" open="">
            <summary >
              ${iconMarkup(icons.folder)}
              <span >reports/</span>
              <span class="count">2</span>
            </summary>
            <button aria-selected="false" class="file-row" role="option" title="reports/a.md">
              ${iconMarkup(icons.file)}
              <span class="file-name"><span class="name">a.md</span></span>
              <small >${ago(when)}</small>
            </button>
            <button aria-selected="false" class="file-row" role="option" title="reports/b.md">
              ${iconMarkup(icons.file)}
              <span class="file-name"><span class="name">b.md</span></span>
              <small >${ago(when)}</small>
            </button>
          </details>
          <details class="file-group" open="">
            <summary >
              ${iconMarkup(icons.folder)}
              <span >doc/</span>
              <span class="count">1</span>
            </summary>
            <button aria-selected="false" class="file-row" role="option" title="doc/x.md">
              ${iconMarkup(icons.file)}
              <span class="file-name"><span class="name">x.md</span></span>
              <small >${ago(when)}</small>
            </button>
          </details>
          <details class="file-group">
            <summary >
              ${iconMarkup(icons.folder)}
              <span >probes/</span>
              <span class="count">1</span>
            </summary>
            <button aria-selected="false" class="file-row" role="option" title="probes/p.md">
              ${iconMarkup(icons.file)}
              <span class="file-name"><span class="name">p.md</span></span>
              <small >${ago(when)}</small>
            </button>
          </details>
        </div>
      </div>
      <section aria-live="polite" class="viewer">
        <div class="viewer-head">
          <div class="viewer-title">
            <h2 title="00-route.md">00-route.md</h2>
            <p >10 B · ${ago(when)}</p>
          </div>
          <div aria-label="View" class="seg" role="radiogroup">
            <button aria-checked="true" class="active" role="radio" title="Show the file formatted">Rendered</button>
            <button aria-checked="false" role="radio" title="Show the Markdown source">Raw</button>
          </div>
          <button aria-label="Copy the file path" class="icon-btn" title="Copy the file path">
            ${iconMarkup(icons.copy)}
          </button>
        </div>
        <div class="viewer-body">${body}</div>
      </section>
    </div>
  `;
  expect(dump(fake(v.el))).toBe(shell('<p class="muted">Loading…</p>'));
  await settle();
  expect(fetched).toEqual(["00-route.md"]);
  expect(dump(fake(v.el))).toBe(shell('<div class="md"><h2 >Route</h2><p >Some *text*.</p></div>'));
});

test("an unchanged update writes nothing and keeps every node", async () => {
  served["00-route.md"] = "hello";
  const v = createView("r1");
  const route = routeOf(files);
  v.update(route, "");
  await settle();
  const rows = elements(child(v.el, 0, 1));
  resetOps();
  v.update(route, "");
  expect(ops.inserts + ops.removes + ops.moves + ops.clones + ops.classWrites).toBe(0);
  expect(elements(child(v.el, 0, 1))).toEqual(rows);
  expect(fetched).toEqual(["00-route.md"]);
});

test("search: marked matches, a cursor, Enter opens the cursor's file and Escape clears", () => {
  const v = createView("r1");
  v.update(routeOf(files), "doc/x.md");
  const search = child(v.el, 0, 0, 1);
  search["value"] = "reports";
  dispatch(search, "input");
  const list = child(v.el, 0, 1);
  const rows = elements(list);
  expect(rows.length).toBe(2);
  expect(child(v.el, 0, 0, 2).textContent).toBe("2/5");
  // Equal scores keep the route's order.
  expect(dump(rows[0]!)).toBe(markup`
    <button aria-selected="false" class="file-row cursor" role="option" title="reports/b.md">
      ${iconMarkup(icons.file)}
      <span class="file-name">
        <span class="name">b.md</span>
        <span class="dir"><mark >reports</mark>/</span>
      </span>
      <small >${ago(when)}</small>
    </button>
  `);
  expect(dump(rows[1]!)).toBe(markup`
    <button aria-selected="false" class="file-row" role="option" title="reports/a.md">
      ${iconMarkup(icons.file)}
      <span class="file-name">
        <span class="name">a.md</span>
        <span class="dir"><mark >reports</mark>/</span>
      </span>
      <small >${ago(when)}</small>
    </button>
  `);

  dispatch(search, "keydown", { key: "ArrowDown" });
  expect(elements(list)).toEqual(rows); // the cursor moved; the rows stayed
  expect(rows[1]!.className).toBe("file-row cursor");
  expect(rows[0]!.className).toBe("file-row");
  dispatch(search, "keydown", { key: "Enter" });
  expect(went).toEqual([{ file: "reports/a.md" }]);

  search["value"] = "zzz";
  dispatch(search, "input");
  expect(dump(child(v.el, 0, 1))).toBe(
    markup`
      <div aria-label="Files" class="file-groups" role="listbox">
        <p class="file-empty">No file matches “zzz”.</p>
      </div>
    `,
  );
  dispatch(search, "keydown", { key: "Escape" });
  expect(search["value"]).toBe("");
  expect(elements(child(v.el, 0, 1)).length).toBe(4); // the groups again
});

test("a row click opens its file; a closed group stays closed across updates", () => {
  const v = createView("r1");
  const route = routeOf(files);
  v.update(route, "");
  const reports = child(v.el, 0, 1, 1);
  dispatch(child(reports, 2), "click");
  expect(went).toEqual([{ file: "reports/b.md" }]);
  expect(reports.hasAttribute("open")).toBe(true);
  reports.removeAttribute("open"); // the user closes it
  reports["open"] = false;
  dispatch(reports, "toggle");
  v.update(route, "reports/a.md");
  expect(child(v.el, 0, 1, 1)).toBe(reports);
  expect(reports.hasAttribute("open")).toBe(false);
  // probes opens when it holds the open file, as before
  v.update(route, "probes/p.md");
  expect(child(v.el, 0, 1, 3).hasAttribute("open")).toBe(true);
});

test("Raw shows the source; a failed load offers Try again", async () => {
  applyCodeTheme("off", false);
  served["00-route.md"] = "# Title";
  const v = createView("r1");
  v.update(routeOf(files), "");
  await settle();
  dispatch(child(v.el, 1, 0, 1, 1), "click"); // Raw
  const body = child(v.el, 1, 1);
  expect(dump(body)).toBe('<div class="viewer-body"><pre class="raw"># Title</pre></div>');
  expect(child(v.el, 1, 0, 1, 1).getAttribute("aria-checked")).toBe("true");
  expect(fetched).toEqual(["00-route.md"]); // the switch reuses the text

  v.update(routeOf(files), "doc/x.md");
  await settle();
  expect(dump(body)).toBe(
    markup`
      <div class="viewer-body">
        <p class="error">cannot read doc/x.md (404)</p>
        <button class="btn" type="button">Try again</button>
      </div>
    `,
  );
  served["doc/x.md"] = "x";
  dispatch(child(body, 1), "click");
  await settle();
  expect(dump(body)).toBe('<div class="viewer-body"><pre class="raw">x</pre></div>');
});

test("highlighting changes update the open code without fetching the file again", async () => {
  served["00-route.md"] = "```ts\nconst answer = 42;\n```";
  const view = createView("r1");
  view.update(routeOf(files), "");
  await settle();
  const pre = child(view.el, 1, 1, 0, 0);
  expect(dump(pre)).toContain("hl-");
  applyCodeTheme("off", false);
  expect(child(view.el, 1, 1, 0, 0)).toBe(pre);
  expect(dump(pre)).not.toContain("hl-");
  expect(pre.textContent).toBe("const answer = 42;");
  expect(fetched).toEqual(["00-route.md"]);
});

test("a file response arriving after a new selection is ignored", async () => {
  const finish = new Map<string, (response: Response) => void>();
  globalThis.fetch = (async (url: string) =>
    new Promise<Response>((resolve) => {
      finish.set(new URL(url, "http://x").searchParams.get("path")!, resolve);
    })) as typeof fetch;
  const view = createView("r1");
  view.update(routeOf(files), "");
  view.update(routeOf(files), "doc/x.md");
  finish.get("doc/x.md")!(new Response("new selection"));
  await settle();
  finish.get("00-route.md")!(new Response("stale response"));
  await settle();
  expect(view.el.textContent).toContain("new selection");
  expect(view.el.textContent).not.toContain("stale response");
});

test("an empty search matches nothing without running fuzzy over every file", () => {
  // The groups show when the query is empty; the match list is only for a query.
  const v = createView("r1");
  v.update(routeOf(files), "");
  expect(elements(child(v.el, 0, 1)).length).toBe(4);
  expect(child(v.el, 0, 0, 2).textContent).toBe("5");
});

const many = 600;
const manyFiles = Array.from({ length: many }, (_, i) => file(`reports/f${String(i).padStart(3, "0")}-report.md`));
const typeSearch = (v: ReturnType<typeof createView>, value: string): void => {
  const search = child(v.el, 0, 0, 1);
  search["value"] = value;
  dispatch(search, "input");
};

/** The rendered match rows; the window's two spacers are not rows. */
const listRows = (n: FakeNode): FakeElement[] =>
  elements(n).filter((element) => element.className.includes("file-row"));

test("a broad search renders at most 200 rows but keeps the full count", () => {
  const v = createView("r1");
  v.update(routeOf(manyFiles), "");
  typeSearch(v, "report");
  expect(child(v.el, 0, 0, 2).textContent).toBe(`${many}/${many}`);
  expect(listRows(child(v.el, 0, 1)).length).toBe(200);
  expect(dump(child(v.el, 0, 0))).toContain("showing 200 of 600");
});

test("scrolling the match list moves the window so later matches are reachable", () => {
  const v = createView("r1");
  v.update(routeOf(manyFiles), "");
  typeSearch(v, "report");
  const list = child(v.el, 0, 1);
  // A wheel or a scrollbar drag moves the box; the window follows it. The scroll
  // position is in row heights, the same unit the standing space uses.
  list["scrollTop"] = 40 * 250;
  dispatch(list, "scroll");
  let rows = listRows(list);
  expect(rows.length).toBe(200);
  expect(rows[0]!.getAttribute("title")).toBe(manyFiles[250]!.path);
  expect(rows.at(-1)!.getAttribute("title")).toBe(manyFiles[449]!.path);

  // The end of the box shows the last window, not the first one again.
  list["scrollTop"] = 40 * many;
  dispatch(list, "scroll");
  rows = listRows(list);
  expect(rows[0]!.getAttribute("title")).toBe(manyFiles[many - 200]!.path);
  expect(rows.at(-1)!.getAttribute("title")).toBe(manyFiles.at(-1)!.path);

  // And back up.
  list["scrollTop"] = 0;
  dispatch(list, "scroll");
  rows = listRows(list);
  expect(rows[0]!.getAttribute("title")).toBe(manyFiles[0]!.path);
});

test("the cursor walks past the rendered window and Enter opens the cursor's file", () => {
  const v = createView("r1");
  v.update(routeOf(manyFiles), "");
  typeSearch(v, "report");
  const search = child(v.el, 0, 0, 1);
  // Down 199 times reaches the last rendered row; one more leaves the first window.
  for (let i = 0; i < 200; i++) dispatch(search, "keydown", { key: "ArrowDown" });
  const rows = elements(child(v.el, 0, 1));
  const cursorRow = rows.find((row) => row.className.includes("cursor"))!;
  expect(cursorRow).toBeTruthy();
  dispatch(search, "keydown", { key: "Enter" });
  expect(went).toEqual([{ file: cursorRow.getAttribute("title") }]);
});

test("ArrowUp from the first row wraps to the last match, which slides into view", () => {
  const v = createView("r1");
  v.update(routeOf(manyFiles), "");
  typeSearch(v, "report");
  const search = child(v.el, 0, 0, 1);
  dispatch(search, "keydown", { key: "ArrowUp" });
  const rows = elements(child(v.el, 0, 1));
  const cursorRow = rows.find((row) => row.className.includes("cursor"))!;
  expect(cursorRow.getAttribute("title")).toBe(manyFiles.at(-1)!.path);
});

test("switching back to a document shows it without reading it again", async () => {
  served["00-route.md"] = "# A";
  served["doc/x.md"] = "# B";
  served["reports/a.md"] = "# C";
  const v = createView("r1");
  const route = routeOf(files);
  v.update(route, "");
  await settle();
  v.update(route, "doc/x.md");
  await settle();
  v.update(route, "reports/a.md");
  await settle();
  fetched.length = 0;
  v.update(route, "");
  expect(fetched).toEqual([]);
  expect(child(v.el, 1, 1).textContent).toContain("A");
  await settle();
  v.update(route, "doc/x.md");
  expect(fetched).toEqual([]);
  await settle();
  expect(child(v.el, 1, 1).textContent).toContain("B");
});

test("only the last eight documents are held", async () => {
  const paths = Array.from({ length: 10 }, (_, i) => `reports/d${i}.md`);
  for (const path of paths) served[path] = `# ${path}`;
  const v = createView("r1");
  const route = routeOf(paths.map((path) => file(path)));
  for (const path of paths) {
    v.update(route, path);
    await settle();
  }
  fetched.length = 0;
  // The two oldest were dropped; the newest eight stay.
  v.update(route, paths[0]!);
  await settle();
  expect(fetched).toEqual([paths[0]!]);
  v.update(route, paths[9]!);
  await settle();
  expect(fetched).toEqual([paths[0]!]);
});

// The channel poll no longer writes an unchanged list, so "3m ago" needs a clock
// of its own: the shared one, which no push drives.
test("an age steps with the shared clock, with no push at all", async () => {
  const now = Date.parse("2026-12-06T12:00:00Z");
  setClock(now);
  const v = createView("r1");
  const ten = new Date(now - 10 * 60_000).toISOString();
  v.update(routeOf([{ path: "a.md", size: 10, modified: ten }]), "");
  await settle();
  const row = child(v.el, 0, 1, 0, 1);
  const small = elements(row).at(-1)!;
  expect(small.textContent).toBe("10m ago");
  setClock(now + 60_000);
  expect(small.textContent).toBe("11m ago");
  // The clock wrote a label, not a read: the file list is untouched.
  expect(fetched).toEqual(["00-route.md"]);
});

// An SSE push rebuilds the route object, files and all. When the files say the
// same thing the list must keep the object it has, so the groups and their rows
// are not walked again for nothing.
test("a push with an unchanged file signature keeps the route object it shows", async () => {
  const v = createView("r1");
  v.update(routeOf(files), "");
  await settle();
  const held = v.state().route;
  expect(held).not.toBeNull();
  v.update(routeOf(files.map((file) => ({ ...file }))), "");
  expect(v.state().route).toBe(held!);
  // A size alone is part of the signature: it changes what the viewer's line says.
  const resized = files.map((file, i) => (i === 0 ? { ...file, size: 11 } : { ...file }));
  v.update(routeOf(resized), "");
  expect(v.state().route).not.toBe(held!);
  expect(v.state().route?.files?.[0]?.size).toBe(11);
});

test("a push that drops or adds a file is a new list", () => {
  const v = createView("r1");
  v.update(routeOf(files), "");
  const held = v.state().route;
  v.update(routeOf(files.slice(0, 3)), "");
  expect(v.state().route).not.toBe(held!);
  expect(v.state().route?.files?.length).toBe(3);
  v.update(routeOf([...files, file("doc/y.md")]), "");
  expect(v.state().route?.files?.length).toBe(6);
});

test("a route with a different name, folder on disk or id is a new route, not the same files", () => {
  const v = createView("r1");
  v.update(routeOf(files), "");
  const held = v.state().route;
  // The copy button names the folder it is in, so a moved route is a new one.
  v.update({ ...routeOf(files), dir: "/work/moved" }, "");
  expect(v.state().route).not.toBe(held!);
  v.update(routeOf(files), "");
  expect(v.state().route).not.toBe(held!);
  v.update({ ...routeOf(files), name: "renamed" }, "");
  expect(v.state().route?.name).toBe("renamed");
});

test("a deeply scrolled match window forgets its offset after a shrink and regrow", () => {
  const v = createView("r1");
  v.update(routeOf(manyFiles), "");
  typeSearch(v, "report");
  const list = child(v.el, 0, 1);
  list["scrollTop"] = 40 * 250;
  dispatch(list, "scroll");
  expect(listRows(list)[0]!.getAttribute("title")).toBe(manyFiles[250]!.path);

  v.update(routeOf(manyFiles.slice(0, 100)), "");
  expect(listRows(list).length).toBe(100);
  list["scrollTop"] = 0;
  dispatch(list, "scroll");

  v.update(routeOf(manyFiles), "");
  expect(listRows(list)[0]!.getAttribute("title")).toBe(manyFiles[0]!.path);
});

test("remounting a loaded search with an active cursor past the window keeps the cursor visible", () => {
  const state = createFilesState("r1");
  const first = mount(() => <FilesView state={state} />);
  state.update(routeOf(manyFiles), "");
  const search = child(first, 0, 0, 1);
  search["value"] = "report";
  dispatch(search, "input");
  for (let i = 0; i < 250; i++) dispatch(search, "keydown", { key: "ArrowDown" });
  disposeMounted();

  const second = mount(() => <FilesView state={state} />);
  const rows = listRows(child(second, 0, 1));
  expect(rows.find((row) => row.className.includes("cursor"))).toBeDefined();
  expect(rows[0]!.getAttribute("title")).toBe(manyFiles[51]!.path);
  dispatch(child(second, 0, 0, 1), "keydown", { key: "Enter" });
  expect(went).toEqual([{ file: manyFiles[250]!.path }]);
});

const realRowHeightQuery = (height: number): void => {
  proto["querySelector"] = (selector: string) =>
    selector === ".file-row"
      ? { getBoundingClientRect: () => ({ height }), offsetHeight: height }
      : selector.includes(".file-row.cursor")
        ? { scrollIntoView: () => {} }
        : null;
};

test("ArrowDown past the 200-row window keeps the cursor rendered at the real row height", () => {
  const rowHeight = 48;
  realRowHeightQuery(rowHeight);
  const v = createView("r1");
  v.update(routeOf(manyFiles), "");
  typeSearch(v, "report");
  const list = child(v.el, 0, 1);
  const search = child(v.el, 0, 0, 1);
  const cursor = (): string | undefined =>
    listRows(list)
      .find((row) => row.className.includes("cursor"))
      ?.getAttribute("title") ?? undefined;

  for (let i = 0; i < 199; i++) dispatch(search, "keydown", { key: "ArrowDown" });
  expect(cursor()).toBe(manyFiles[199]!.path);
  list["scrollTop"] = rowHeight * 190;
  dispatch(list, "scroll");
  expect(cursor()).toBe(manyFiles[199]!.path);

  dispatch(search, "keydown", { key: "ArrowDown" });
  expect(cursor()).toBe(manyFiles[200]!.path);
  list["scrollTop"] = rowHeight * 191;
  dispatch(list, "scroll");
  expect(cursor()).toBe(manyFiles[200]!.path);

  dispatch(search, "keydown", { key: "ArrowDown" });
  expect(cursor()).toBe(manyFiles[201]!.path);
});

test("remounting with a deep cursor aligns the list scroll with the real row height", () => {
  const rowHeight = 48;
  realRowHeightQuery(rowHeight);
  const state = createFilesState("r1");
  const first = mount(() => <FilesView state={state} />);
  state.update(routeOf(manyFiles), "");
  const search = child(first, 0, 0, 1);
  search["value"] = "report";
  dispatch(search, "input");
  for (let i = 0; i < 250; i++) dispatch(search, "keydown", { key: "ArrowDown" });
  disposeMounted();

  const second = mount(() => <FilesView state={state} />);
  const list = child(second, 0, 1);
  const cursor = (): string | undefined =>
    listRows(list)
      .find((row) => row.className.includes("cursor"))
      ?.getAttribute("title") ?? undefined;
  expect(Number(list["scrollTop"] ?? 0)).toBe(51 * rowHeight);
  expect(listRows(list)[0]!.getAttribute("title")).toBe(manyFiles[51]!.path);
  expect(cursor()).toBe(manyFiles[250]!.path);

  dispatch(child(second, 0, 0, 1), "keydown", { key: "ArrowDown" });
  expect(cursor()).toBe(manyFiles[251]!.path);
});

test("a grouped row height does not poison the first search spacers", async () => {
  let height = 31;
  proto["querySelector"] = (selector: string) =>
    selector === ".file-row"
      ? { getBoundingClientRect: () => ({ height }), offsetHeight: height }
      : selector.includes(".file-row.cursor")
        ? { scrollIntoView: () => {} }
        : null;
  const v = createView("r1");
  v.update(routeOf(manyFiles), "");
  await settle();
  const list = child(v.el, 0, 1);
  height = 48;
  typeSearch(v, "report");
  await settle();
  const spacers = elements(list).filter((element) => element.getAttribute("aria-hidden") === "true");
  expect(spacers.length).toBe(2);
  expect(spacers[1]!.getAttribute("style") ?? "").toContain("19200");
});

test("regrowing matches keeps a saved active cursor rendered", () => {
  realRowHeightQuery(48);
  const v = createView("r1");
  v.update(routeOf(manyFiles), "");
  typeSearch(v, "report");
  const list = child(v.el, 0, 1);
  const search = child(v.el, 0, 0, 1);
  for (let i = 0; i < 250; i++) dispatch(search, "keydown", { key: "ArrowDown" });
  v.update(routeOf(manyFiles.slice(0, 150)), "");
  expect(listRows(list).length).toBe(150);
  list["clientHeight"] = 300;
  v.update(routeOf(manyFiles), "");
  const rows = listRows(list);
  expect(rows.length).toBe(200);
  expect(rows.find((row) => row.className.includes("cursor"))?.getAttribute("title")).toBe(manyFiles[250]!.path);
  expect(rows[0]!.getAttribute("title")).toBe(manyFiles[51]!.path);
  expect(Number(list["scrollTop"] ?? 0)).toBeGreaterThan(0);
});

test("async matching files measure search row height on arrival", async () => {
  let rowsPresent = false;
  const height = 48;
  proto["querySelector"] = (selector: string) =>
    rowsPresent && selector === ".file-row"
      ? { getBoundingClientRect: () => ({ height }), offsetHeight: height }
      : null;
  const v = createView("r1");
  v.update(routeOf([]), "");
  const search = child(v.el, 0, 0, 1);
  search["value"] = "report";
  dispatch(search, "input");
  await settle();
  rowsPresent = true;
  v.update(routeOf(manyFiles), "");
  await settle();
  const list = child(v.el, 0, 1);
  const spacers = elements(list).filter((element) => element.getAttribute("aria-hidden") === "true");
  expect(spacers.length).toBe(2);
  expect(spacers[1]!.getAttribute("style") ?? "").toContain("19200");
});
