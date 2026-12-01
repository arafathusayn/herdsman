import { afterEach, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";

import { clampWidth, fitWidths, loadWidths, navResizer, panelResizer, reapplyWidths, resetWidths } from "./resize.tsx";
import { type FakeElement, installFakeDocument } from "./test-dom-core.ts";

// The columns' real layout is the stylesheet's: these tests need only the
// window's width, the two rects it gives them, and storage. Whatever the test
// replaces goes back afterwards, so the file's other tests see no leftovers.
const g = globalThis as unknown as Record<string, unknown>;
type Listener = () => void;
interface ResizeDom {
  vars: Map<string, string>;
  storage: Map<string, string>;
  listeners: Listener[];
  openPanel(): void;
  setWidth(w: number): void;
  fire(): void;
  classes: Set<string>;
  main(): number;
}
let previous: Record<string, unknown> = {};

function installResizeDom(width: number): ResizeDom {
  const vars = new Map<string, string>();
  const classes = new Set<string>();
  const storage = new Map<string, string>();
  const listeners: Listener[] = [];
  let innerWidth = width;
  let panel = false;
  const num = (v: string | undefined, fallback: number): number => Number.parseFloat(v ?? "") || fallback;
  // What the stylesheet gives each column: the picked width, else the
  // default, under the caps the layout and `.panel`'s max-width apply.
  const navW = (): number => (classes.has("nav-collapsed") ? 0 : num(vars.get("--nav-size"), 248));
  const panelW = (): number => {
    if (!panel) return 0;
    const want = num(vars.get("--panel-w"), Math.min(640, innerWidth * 0.46));
    return Math.min(want, Math.max(340, innerWidth - navW() - 360));
  };
  const rect = (w: number) => ({ width: w, left: 0, right: w, top: 0, bottom: 0, height: 0 });
  const doc: Record<string, unknown> = {
    documentElement: {
      style: {
        setProperty: (k: string, v: string) => void vars.set(k, v),
        getPropertyValue: (k: string) => vars.get(k) ?? "",
        removeProperty: (k: string) => void vars.delete(k),
      },
    },
    body: {
      classList: {
        contains: (c: string) => classes.has(c),
        add: (c: string) => void classes.add(c),
        remove: (c: string) => void classes.delete(c),
      },
    },
    querySelector: (sel: string) =>
      sel === ".sidebar"
        ? { getBoundingClientRect: () => rect(navW()) }
        : panel
          ? { getBoundingClientRect: () => rect(panelW()) }
          : null,
  };
  const win = (g["window"] ??= {}) as Record<string, unknown>;
  previous = { document: g["document"], localStorage: g["localStorage"] };
  g["document"] = doc;
  g["localStorage"] = {
    getItem: (k: string) => storage.get(k) ?? null,
    setItem: (k: string, v: string) => void storage.set(k, v),
    removeItem: (k: string) => void storage.delete(k),
  };
  Object.defineProperty(win, "innerWidth", { get: () => innerWidth, configurable: true });
  win["addEventListener"] = (type: string, fn: Listener) => {
    if (type === "resize" && !listeners.includes(fn)) listeners.push(fn);
  };
  win["removeEventListener"] = (type: string, fn: Listener) => {
    const at = listeners.indexOf(fn);
    if (type === "resize" && at >= 0) listeners.splice(at, 1);
  };
  return {
    vars,
    storage,
    listeners,
    classes,
    openPanel: () => {
      panel = true;
      classes.add("has-panel");
    },
    setWidth: (w: number) => {
      innerWidth = w;
    },
    fire: () => {
      for (const fn of listeners) fn();
    },
    main: () => innerWidth - navW() - panelW() - (panel ? 12 : 0),
  };
}

afterEach(() => {
  // Only what was there goes back: a test file that installed the DOM once
  // in beforeAll keeps it for the files that run after this one.
  for (const key of ["document", "localStorage"]) {
    if (previous[key] !== undefined) g[key] = previous[key];
  }

  previous = {};
  resetWidths();
});

const px = (d: ResizeDom, prop: string): number => Number.parseFloat(d.vars.get(prop) ?? "");

test("the panel width stays between its minimum and the room left", () => {
  expect(clampWidth(200, 900)).toBe(340);
  expect(clampWidth(700, 900)).toBe(700);
  expect(clampWidth(1200, 900)).toBe(900);
  // A window too small for both still leaves the panel its minimum.
  expect(clampWidth(500, 100)).toBe(340);
});

test("two columns fit the window together, whatever each asks for", () => {
  // Neither over its own cap: both keep what they asked for.
  expect(fitWidths(1903, 480, 820, true)).toEqual({ nav: 480, panel: 820 });
  // The panel asks wider than the room beside the sidebar's pick: the panel
  // gives way first, down to its own floor.
  expect(fitWidths(900, 480, 820, true)).toEqual({ nav: 200, panel: 340 });
  // A window too small for the floors still gives each its floor: the main
  // column is what scrolls, not the columns.
  expect(fitWidths(861, 480, 340, true)).toEqual({ nav: 180, panel: 340 });
  // With no panel open the sidebar has only the main column to leave room for.
  expect(fitWidths(900, 480, 0, false)).toEqual({ nav: 480, panel: 0 });
});

test("a stored width below the floor counts as the floor, not as raw pixels", () => {
  // 50 is under the sidebar's 180: the panel fits beside 180, not beside 50.
  expect(fitWidths(900, 50, 820, true)).toEqual({ nav: 180, panel: 360 });
  // A stored width over the cap counts as the cap: 600 is 480 to the panel's fit.
  expect(fitWidths(1903, 600, 820, true)).toEqual({ nav: 480, panel: 820 });
});

test("a resize handle has the markup the h() version had", () => {
  installFakeDocument();
  const col = document.createElement("aside");
  const handle = navResizer(col) as unknown as FakeElement;
  // The h() version set tabIndex as a property, which the browser reflects as tabindex.
  const attrs = handle.attributes.map((a) => `${a.name}=${a.value}`).sort();
  expect(handle.tagName).toBe("DIV");
  expect(attrs).toEqual([
    "aria-label=Resize the sidebar",
    "aria-orientation=vertical",
    "class=col-resize right",
    "role=separator",
    "tabindex=0",
    "title=Drag to resize · double-click for the default width",
  ]);
});

test("a reload never leaves the columns wider than the window", () => {
  const d = installResizeDom(900);
  d.storage.set("herdsman.panel-width", "820");
  d.storage.set("herdsman.nav-width", "480");
  d.openPanel();
  loadWidths();
  // 900 leaves the floors 180 + 340 and the main column's 12px seam: 348.
  expect(px(d, "--panel-w")).toBe(340);
  expect(px(d, "--nav-size")).toBe(200);
  expect(d.main()).toBe(348);
});

test("a wide sidebar gives room back when the panel opens", () => {
  const d = installResizeDom(900);
  d.storage.set("herdsman.nav-width", "480");
  loadWidths();
  expect(px(d, "--nav-size")).toBe(480);
  expect(d.main()).toBe(420);
  // The panel mounts later: its room comes out of the sidebar, not the main column.
  d.openPanel();
  reapplyWidths();
  expect(px(d, "--nav-size")).toBe(200);
  expect(d.main()).toBe(348);
});

test("a narrower window pulls the columns in and keeps the pick", () => {
  const d = installResizeDom(1440);
  d.storage.set("herdsman.panel-width", "820");
  d.openPanel();
  loadWidths();
  expect(px(d, "--panel-w")).toBe(820);
  d.setWidth(1000);
  d.fire();
  expect(px(d, "--panel-w")).toBe(392);
  expect(d.main()).toBe(348);
  // Storage keeps what the user chose; only the applied width narrows.
  expect(d.storage.get("herdsman.panel-width")).toBe("820");
  // The listener is registered once, however often the widths load.
  expect(d.listeners).toHaveLength(1);
  loadWidths();
  expect(d.listeners).toHaveLength(1);
});

test("a mid-drag resize leaves the drag alone", () => {
  const d = installResizeDom(1440);
  d.storage.set("herdsman.nav-width", "480");
  loadWidths();
  expect(px(d, "--nav-size")).toBe(480);
  // Body carries the drag's class while a pointer is down.
  d.classes.add("resizing");
  d.setWidth(900);
  d.fire();
  expect(px(d, "--nav-size")).toBe(480);
});

test("a stored value that is not a width is ignored", () => {
  const d = installResizeDom(1440);
  d.openPanel();
  for (const bad of ["abc", "0", "-40", "Infinity"]) {
    d.storage.set("herdsman.panel-width", bad);
    d.storage.set("herdsman.nav-width", bad);
    loadWidths();
    expect(d.vars.has("--panel-w")).toBe(false);
    // 1440 with the default sidebar and the default panel still fits.
    expect(px(d, "--nav-size")).toBe(248);
  }
});

test("a collapsed sidebar leaves the room to the main column", () => {
  const d = installResizeDom(1440);
  d.storage.set("herdsman.panel-width", "820");
  d.storage.set("herdsman.nav-width", "480");
  d.openPanel();
  d.classes.add("nav-collapsed");
  loadWidths();
  expect(d.vars.has("--nav-size")).toBe(false);
  expect(px(d, "--panel-w")).toBe(820);
  expect(d.main()).toBe(608);
});

test("the overlay layout below 860px is left to the stylesheet", () => {
  const d = installResizeDom(800);
  d.storage.set("herdsman.nav-width", "480");
  d.storage.set("herdsman.panel-width", "820");
  d.openPanel();
  loadWidths();
  expect(d.vars.size).toBe(0);
  // Back above it, the picks apply again, narrowed to the window: the panel
  // gives way to its floor, the sidebar to what is left beside the main column.
  d.setWidth(1000);
  d.fire();
  expect(px(d, "--panel-w")).toBe(340);
  expect(px(d, "--nav-size")).toBe(300);
  expect(d.main()).toBe(348);
});

test("a drag holds the panel's screen instead of re-wrapping it every frame", () => {
  // The log's 400 lines re-wrap on each width change: ~10ms of the 16.7ms
  // frame at a mouse's report rate. Under .resizing the screen waits, and the
  // browser lays it out once when the class goes.
  const css = readFileSync(join(import.meta.dir, "../styles/app.css"), "utf8");
  const at = css.indexOf(".resizing .tail {");
  expect(at).toBeGreaterThan(-1);
  expect(css.slice(at, css.indexOf("}", at))).toContain("content-visibility: hidden");
});
