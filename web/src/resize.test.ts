import { afterEach, expect, test } from "bun:test";

import {
  clampWidth,
  fitWidths,
  loadWidths,
  navEdge,
  navResizer,
  panelEdge,
  panelResizer,
  reapplyWidths,
  resetWidths,
} from "./resize.tsx";
import { FakeElement, FakeEvent, FakeText, installFakeDocument } from "./test-dom-core.ts";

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
  /** The fake document the handles read, so a handle test can put it back. */
  doc: Record<string, unknown>;
  /** Runs what one frame's requestAnimationFrame callbacks queued, in order. */
  frame(): void;
  /** How many times a CSS property was written on the root. */
  writes(prop: string): number;
  /** How many times the fake document looked the panel up. */
  panelQueries(): number;
  /** How many times the panel's rect was read. */
  panelRects(): number;
}
// What a test here replaced, and what was there before it. Bun runs test
// files concurrently in one process: a global another file re-installed while
// this test ran is no longer this test's to put back.
interface Snap {
  prior: PropertyDescriptor | undefined;
  mine: PropertyDescriptor | undefined;
}
let snaps: Map<string, Snap> = new Map();
let priorWindow: Map<string, Snap> | null = null;
const hook = (obj: Record<string, unknown>, key: string, value: unknown): void => {
  // Global keys belong to snaps; only the window object's keys go under
  // priorWindow, which afterEach restores on the window.
  const at = obj === g ? snaps : (priorWindow ?? snaps);
  at.set(key, { prior: Object.getOwnPropertyDescriptor(obj, key), mine: undefined });
  obj[key] = value;
  at.get(key)!.mine = Object.getOwnPropertyDescriptor(obj, key);
};
const restore = (obj: Record<string, unknown>, at: Map<string, Snap>): void => {
  for (const [key, { prior, mine }] of at) {
    // A key this file added stays: another file's test may be running against
    // the same object now, and a `window` without `addEventListener` is worse
    // than one with a no-op.
    if (!prior) continue;
    const now = Object.getOwnPropertyDescriptor(obj, key);
    if (!now || now.value !== mine?.value || now.get !== mine?.get || now.set !== mine?.set) continue;
    Object.defineProperty(obj, key, prior);
  }
};

function installResizeDom(width: number): ResizeDom {
  const vars = new Map<string, string>();
  const writes = new Map<string, number>();
  const classes = new Set<string>();
  const storage = new Map<string, string>();
  const listeners: Listener[] = [];
  let innerWidth = width;
  let panel = false;
  let panelQueries = 0;
  let panelRects = 0;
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
        setProperty: (k: string, v: string) => {
          vars.set(k, v);
          writes.set(k, (writes.get(k) ?? 0) + 1);
        },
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
    createElement: (tag: string) => new FakeElement(tag.toUpperCase()),
    // Bun runs test files in one process: another file's test may land while
    // this document is installed, and ask it for the nodes the shared fake
    // document makes.
    createTextNode: (data: string) => new FakeText(data),
    createDocumentFragment: () => ({ nodeType: 11 }),
    querySelector: (sel: string) => {
      if (sel === ".sidebar") return { getBoundingClientRect: () => rect(navW()) };
      if (sel !== ".panel") return null;
      panelQueries++;
      if (!panel) return null;
      return {
        getBoundingClientRect: () => {
          panelRects++;
          return rect(panelW());
        },
      };
    },
  };
  const win = (g["window"] ??= {}) as Record<string, unknown>;
  snaps = new Map();
  priorWindow = new Map();
  // The globals the app's tests install once for their file: replaced here,
  // and back after, unless that file has since installed its own again.
  hook(g, "document", doc);
  hook(g, "localStorage", {
    getItem: (k: string) => storage.get(k) ?? null,
    setItem: (k: string, v: string) => void storage.set(k, v),
    removeItem: (k: string) => void storage.delete(k),
  });
  // The width is an accessor here, never a plain field: a file that assigns
  // `window.innerWidth` from its own beforeEach finds the setter and works,
  // while this test's frames read the width it set. One test here writes
  // `innerWidth` too (a resize below the overlay), and that is this file's
  // own state to keep.
  priorWindow.set("innerWidth", { prior: Object.getOwnPropertyDescriptor(win, "innerWidth"), mine: undefined });
  Object.defineProperty(win, "innerWidth", {
    get: () => innerWidth,
    set: (v: number) => {
      innerWidth = v;
    },
    configurable: true,
  });
  priorWindow.get("innerWidth")!.mine = Object.getOwnPropertyDescriptor(win, "innerWidth");
  // A frame in a test is a queue the test flushes: real frames never run here.
  const frames: (() => void)[] = [];
  hook(g, "requestAnimationFrame", (fn: () => void) => {
    frames.push(fn);
    return frames.length;
  });
  hook(g, "cancelAnimationFrame", () => {
    frames.length = 0;
  });
  hook(win, "addEventListener", (type: string, fn: Listener) => {
    if (type === "resize" && !listeners.includes(fn)) listeners.push(fn);
  });
  hook(win, "removeEventListener", (type: string, fn: Listener) => {
    const at = listeners.indexOf(fn);
    if (type === "resize" && at >= 0) listeners.splice(at, 1);
  });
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
    doc,
    main: () => innerWidth - navW() - panelW() - (panel ? 12 : 0),
    frame: () => {
      const queued = frames.splice(0);
      for (const fn of queued) fn();
    },
    writes: (prop: string) => writes.get(prop) ?? 0,
    panelQueries: () => panelQueries,
    panelRects: () => panelRects,
  };
}

// What runs after every test here: the module's own state first, while the
// test's document is still installed (a reset ends a drag through
// `.resizing`, which needs a body), then the globals the test replaced.
const cleanupResizeDom = (): void => {
  resetWidths();
  restore(g, snaps);
  if (priorWindow) restore((g["window"] ?? {}) as Record<string, unknown>, priorWindow);
  snaps = new Map();
  priorWindow = null;
};

afterEach(cleanupResizeDom);

const px = (d: ResizeDom, prop: string): number => Number.parseFloat(d.vars.get(prop) ?? "");

// installResizeDom replaces these four globals; a test's afterEach must put
// back the values that were there when it installed them, not leave the last
// test's fakes for the file that runs next.
const harnessGlobals = ["document", "localStorage", "requestAnimationFrame", "cancelAnimationFrame"];
const pristineGlobals = new Map(harnessGlobals.map((k) => [k, Object.getOwnPropertyDescriptor(g, k)]));
const sentinels: Record<string, unknown> = {
  document: {
    createElement: () => new FakeElement("DIV"),
    createTextNode: (data: string) => new FakeText(data),
    createDocumentFragment: () => ({ nodeType: 11 }),
  },
  localStorage: { getItem: () => null, setItem: () => {}, removeItem: () => {} },
  requestAnimationFrame: () => 0,
  cancelAnimationFrame: () => {},
};
const putPristineBack = (): void => {
  for (const k of harnessGlobals) {
    const prior = pristineGlobals.get(k);
    if (prior) Object.defineProperty(g, k, prior);
    else delete g[k];
  }
};

test("installResizeDom's cleanup gives the four globals back", () => {
  try {
    for (const k of harnessGlobals) g[k] = sentinels[k];
    installResizeDom(1200);
    for (const k of harnessGlobals) expect(g[k]).not.toBe(sentinels[k]);
    // Exactly what afterEach runs after every test in this file.
    cleanupResizeDom();
    for (const k of harnessGlobals) expect(g[k]).toBe(sentinels[k]);
  } finally {
    putPristineBack();
  }
});

test("the panel width stays between its minimum and the room left", () => {
  expect(clampWidth(200, 900)).toBe(340);
  expect(clampWidth(700, 900)).toBe(700);
  expect(clampWidth(1200, 900)).toBe(900);
  // A window too small for both still leaves the panel its minimum.
  expect(clampWidth(500, 100)).toBe(340);
});

test("the panel's handle limit is the room beside the sidebar, panel open or not", () => {
  const d = installResizeDom(1440);
  // The default sidebar leaves the panel 1440 - 248 - 360; the panel's own
  // shown flag is not part of that limit.
  expect(panelEdge.max()).toBe(832);
  d.openPanel();
  expect(panelEdge.max()).toBe(832);
  // A wide sidebar at 1000 leaves 160, so the panel's floor is the limit.
  d.storage.set("herdsman.nav-width", "480");
  d.setWidth(1000);
  loadWidths();
  expect(panelEdge.max()).toBe(340);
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

test("a collapsed sidebar has no width at all, not its floor", () => {
  // The helper returns zero for a sidebar that is not shown; a floor here
  // would hand the next caller a sidebar it cannot see.
  expect(fitWidths(900, 0, 820, true)).toEqual({ nav: 0, panel: 540 });
  expect(fitWidths(900, 0, 340, true)).toEqual({ nav: 0, panel: 340 });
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

/** A handle on a column whose width is the panel's variable, with pointer events. */
function installHandle(
  d: ResizeDom,
  which: "panel" | "nav" = "panel",
): { handle: FakeElement; move(x: number): void; up(x: number): void; down(x: number): void } {
  // Another test file may have left its own document behind: the handle
  // reads the one this test built.
  g["document"] = d.doc;
  const col = new FakeElement("ASIDE");
  // The panel's right edge sits at the window's and the sidebar's at its own
  // width, as in the app: each drag measures the pointer against its column.
  col["getBoundingClientRect"] = () => {
    const w = which === "panel" ? px(d, "--panel-w") || 640 : px(d, "--nav-size") || 248;
    return which === "panel"
      ? { width: w, left: 1200 - w, right: 1200, top: 0, bottom: 0, height: 0 }
      : { width: w, left: 0, right: w, top: 0, bottom: 0, height: 0 };
  };
  col["setPointerCapture"] = () => {};
  const built =
    which === "panel" ? panelResizer(col as unknown as HTMLElement) : navResizer(col as unknown as HTMLElement);
  const handle = built as unknown as FakeElement;
  (handle as unknown as Record<string, unknown>)["setPointerCapture"] = () => {};
  const send = (type: string, x: number): void => {
    const ev = new FakeEvent(type);
    Object.assign(ev, { button: 0, pointerId: 1, clientX: x, preventDefault: () => {} });
    handle.dispatchEvent(ev);
  };
  return {
    handle,
    move: (x) => send("pointermove", x),
    up: (x) => send("pointerup", x),
    down: (x) => send("pointerdown", x),
  };
}

test("a drag lays the columns out once a frame, at the last pointer position", () => {
  const d = installResizeDom(1440);
  d.openPanel();
  loadWidths();
  const h = installHandle(d);
  h.down(560);
  expect(d.classes.has("resizing")).toBe(true);
  const before = d.writes("--panel-w");
  // Three moves in one frame: the first and second only record where the
  // pointer is; the frame lays out at the third.
  h.move(520);
  h.move(480);
  h.move(440);
  expect(d.writes("--panel-w")).toBe(before);
  d.frame();
  expect(px(d, "--panel-w")).toBe(760);
  expect(d.writes("--panel-w")).toBe(before + 1);
  h.up(440);
  expect(d.classes.has("resizing")).toBe(false);
  expect(d.storage.get("herdsman.panel-width")).toBe("760");
});

test("the pointerup lands the last move even before the frame runs", () => {
  const d = installResizeDom(1440);
  d.openPanel();
  loadWidths();
  const h = installHandle(d);
  h.down(560);
  h.move(420);
  h.up(420);
  expect(px(d, "--panel-w")).toBe(780);
  expect(d.storage.get("herdsman.panel-width")).toBe("780");
  // Nothing is left queued: a later frame must not lay the old width out again.
  d.frame();
  expect(px(d, "--panel-w")).toBe(780);
});

test("a lost capture ends the drag and lands the width, without the class stuck", () => {
  const d = installResizeDom(1440);
  d.openPanel();
  loadWidths();
  const h = installHandle(d);
  h.down(560);
  h.move(480);
  h.handle.fire("lostpointercapture");
  expect(d.classes.has("resizing")).toBe(false);
  expect(px(d, "--panel-w")).toBe(720);
  expect(d.storage.get("herdsman.panel-width")).toBe("720");
});

test("a double click takes back the frame the drag queued", () => {
  const d = installResizeDom(1440);
  d.openPanel();
  loadWidths();
  const h = installHandle(d);
  h.down(560);
  h.move(440);
  h.handle.fire("dblclick");
  d.frame();
  // The reset stands: the queued move never laid its width out.
  expect(d.vars.get("--panel-w")).toBeUndefined();
  expect(d.storage.has("herdsman.panel-width")).toBe(false);
});

test("a double click takes the queued frame back without laying it out first", () => {
  const d = installResizeDom(1440);
  d.openPanel();
  loadWidths();
  const h = installHandle(d);
  h.down(560);
  h.move(440);
  const before = d.writes("--panel-w");
  h.handle.fire("dblclick");
  // The drag's width was never written: the queued frame only cancels.
  expect(d.writes("--panel-w")).toBe(before);
  expect(d.vars.get("--panel-w")).toBeUndefined();
});

test("a reset ends the drag and takes its frame back before forgetting the picks", () => {
  const d = installResizeDom(1440);
  d.openPanel();
  loadWidths();
  const h = installHandle(d);
  h.down(560);
  h.move(440);
  d.frame();
  h.move(400);
  const before = d.writes("--panel-w");
  resetWidths();
  d.frame();
  // Nothing the drag queued lands after the reset: no width, no pick.
  expect(d.writes("--panel-w")).toBe(before);
  expect(d.classes.has("resizing")).toBe(false);
  expect(d.storage.has("herdsman.panel-width")).toBe(false);
});

test("a pointer event after a reset writes nothing: the drag let its handle go", () => {
  const d = installResizeDom(1440);
  d.openPanel();
  loadWidths();
  const h = installHandle(d);
  h.down(560);
  h.move(440);
  resetWidths();
  const before = d.writes("--panel-w");
  // The drag's listeners are off its handle: a late move queues no frame,
  // and a late up writes no width and saves no pick.
  h.move(300);
  d.frame();
  h.up(300);
  expect(d.writes("--panel-w")).toBe(before);
  expect(d.vars.get("--panel-w")).toBeUndefined();
  expect(d.storage.has("herdsman.panel-width")).toBe(false);
  expect(d.classes.has("resizing")).toBe(false);
});

test("the arrow keys step at once, with no frame in between", () => {
  const d = installResizeDom(1440);
  d.openPanel();
  loadWidths();
  const h = installHandle(d);
  const ev = new FakeEvent("keydown");
  Object.assign(ev, { key: "ArrowLeft", preventDefault: () => {} });
  h.handle.dispatchEvent(ev);
  expect(px(d, "--panel-w")).toBe(672);
});

test("the sidebar's handle may reach the room the panel's floor leaves", () => {
  // At 1000 with the panel at its CSS cap (392), the panel's floor still
  // leaves the sidebar 300: its limit is the cap, not its current width.
  const d = installResizeDom(1000);
  d.storage.set("herdsman.panel-width", "820");
  d.openPanel();
  loadWidths();
  expect(px(d, "--panel-w")).toBe(392);
  expect(navEdge.max()).toBe(300);
  // Dragging the sidebar out takes the room from the panel, down to 340.
  d.classes.add("resizing");
  const h = installHandle(d, "nav");
  h.down(248);
  h.move(300);
  d.frame();
  expect(px(d, "--nav-size")).toBe(300);
  // The panel gives way to its floor: 1000 - 300 - 360.
  expect(px(d, "--panel-w")).toBe(340);
  h.up(300);
});

test("a sidebar drag with no panel pick reads no panel layout", () => {
  const d = installResizeDom(1440);
  d.openPanel();
  loadWidths();
  const h = installHandle(d, "nav");
  h.down(248);
  const queries = d.panelQueries();
  const rects = d.panelRects();
  // Five settles: each writes --nav-size and fits both columns. With no panel
  // pick the fitted panel width is discarded, so no frame may read .panel.
  for (let i = 0; i < 5; i++) {
    h.move(260 + i * 10);
    d.frame();
  }
  expect(d.panelQueries()).toBe(queries);
  expect(d.panelRects()).toBe(rects);
  // The sidebar's room never uses the panel's width either.
  navEdge.max();
  expect(d.panelQueries()).toBe(queries);
  expect(d.panelRects()).toBe(rects);
  h.up(300);
});

// A drag reads the room there is once: a synchronous layout per pointermove is
// the one cost a drag cannot afford.
test("a drag asks for the room it may use once, at pointerdown", () => {
  const d = installResizeDom(1200);
  loadWidths();
  let maxCalls = 0;
  const original = d.doc["querySelector"] as (sel: string) => unknown;
  d.doc["querySelector"] = (sel: string) => {
    maxCalls++;
    return original(sel);
  };
  const h = installHandle(d, "nav");
  h.down(100);
  h.move(140);
  d.frame();
  h.move(180);
  d.frame();
  // One read for the whole drag, not one per move.
  expect(maxCalls).toBeLessThanOrEqual(1);
  h.up(180);
});
