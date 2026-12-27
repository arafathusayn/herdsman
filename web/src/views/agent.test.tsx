import { afterEach, beforeEach, expect, test } from "bun:test";

import { signal } from "@reactre/core";
import type { Child } from "@reactre/core/jsx-runtime";

import { Icon } from "../components/icons.tsx";
import { mountRoot } from "../components/mount-root.ts";
import { Pill } from "../components/status.tsx";
import { icons } from "../icons.ts";
import { type Member, roleName } from "../model.ts";
import { navResizer, resetWidths } from "../resize.tsx";
import { FakeElement as BaseElement, type FakeNode, FakeText } from "../test-dom-core.ts";
import { disposeMounted, mount } from "../test-mount.ts";
import { dispatch, FakeElement, FakeEvent, installDom } from "../testdom.ts";

afterEach(disposeMounted);

// What the panel needs beyond the test DOM: the store's URL and frames, the
// window's timers and selection, a resize observer, and fetch (pane reads
// never answer; actions are recorded and succeed).
const g = globalThis as unknown as Record<string, unknown>;
g["location"] ??= { search: "", pathname: "/" };
g["window"] ??= {};
Object.assign(g["window"] as object, {
  addEventListener: () => {},
  setTimeout: (fn: () => void, ms: number) => setTimeout(fn, ms),
  getSelection: () => ({ isCollapsed: true }),
});
g["history"] ??= { pushState: () => {}, replaceState: () => {} };
g["requestAnimationFrame"] ??= () => 0;
// The drag queues one frame; a test runs it when it says so, as a browser would.
const frames: (() => void)[] = [];
g["requestAnimationFrame"] = (fn: () => void) => {
  frames.push(fn);
  return frames.length;
};
g["cancelAnimationFrame"] = () => {
  frames.length = 0;
};
g["ResizeObserver"] ??= class {
  observe(): void {}
  disconnect(): void {}
};
const { AgentPanel } = await import("./agent.tsx");
const { arrowKeys, keySet } = await import("../agent-actions.ts");
const { store } = await import("../store.ts");

// The panel's own elements are clones of its templates: the base fake DOM's
// elements, which keep properties as plain fields.
const proto = BaseElement.prototype as unknown as Record<string, unknown>;
const realFetch = globalThis.fetch;
let actions: unknown[] = [];
let panels: { destroy(): void }[] = [];
let pendingPanes: (() => void)[] = [];
let focused: FakeElement | null = null;
let captured: FakeElement | null = null;
let previousStorage: unknown;
// The root's CSS variables, which the resize handles write, and every node
// taken out of the document (a focused one is blurred, as in a browser).
let vars: Map<string, string>;
let removedNodes: FakeNode[];
const rect = (width: number, right: number) => ({ left: right - width, right, top: 0, bottom: 0, width, height: 0 });
const contains = (root: FakeNode, n: FakeNode | null): boolean => {
  for (let p = n; p; p = p.parentNode) if (p === root) return true;
  return false;
};
beforeEach(() => {
  installDom();
  previousStorage = g["localStorage"];
  const storage = new Map<string, string>();
  g["localStorage"] = {
    getItem: (key: string) => storage.get(key) ?? null,
    setItem: (key: string, value: string) => void storage.set(key, value),
    removeItem: (key: string) => void storage.delete(key),
  };
  actions = [];
  pendingPanes = [];
  focused = null;
  captured = null;
  vars = new Map();
  removedNodes = [];
  const doc = g["document"] as Record<string, unknown>;
  Object.defineProperty(doc, "activeElement", { get: () => focused, configurable: true });
  // What the resize handle reads: the root's variables, the window's width,
  // the sidebar's rect. The test file adds them; the app's test DOM has none.
  doc["documentElement"] = {
    style: {
      setProperty: (k: string, v: string) => void vars.set(k, v),
      getPropertyValue: (k: string) => vars.get(k) ?? "",
      removeProperty: (k: string) => void vars.delete(k),
    },
  };
  // The handle's clamp reads the sidebar's width and the body's collapsed flag.
  const sidebar = fake(document.createElement("aside"));
  sidebar.setAttribute("class", "sidebar");
  const classes = new Set<string>();
  doc["body"] = {
    classList: {
      contains: (c: string) => classes.has(c),
      add: (c: string) => void classes.add(c),
      remove: (c: string) => void classes.delete(c),
    },
  };
  doc["querySelector"] = (sel: string) => (sel === ".sidebar" ? sidebar : null);
  g["window"] = Object.assign(g["window"] as object, { innerWidth: 1440 });
  proto["focus"] = function (this: FakeElement) {
    focused = this;
  };
  proto["blur"] = function (this: FakeElement) {
    if (focused === this) focused = null;
  };
  proto["append"] = function (this: BaseElement, ...ns: FakeNode[]) {
    for (const n of ns) this.appendChild(n);
  };
  // The panel's rect follows --panel-w, as the stylesheet's width does; its
  // right edge stays at 1200 whatever it is dragged to.
  proto["getBoundingClientRect"] = function (this: FakeElement) {
    if (this.className === "sidebar") return rect(260, 0);
    return rect(Number.parseFloat(vars.get("--panel-w") ?? "") || 640, 1200);
  };
  proto["setPointerCapture"] = function (this: FakeElement) {
    captured = this;
  };
  proto["releasePointerCapture"] = function () {
    captured = null;
  };
  // A focused node that leaves the document loses focus, and one holding the
  // pointer capture loses it too, both as in a browser.
  const removeChild = (BaseElement.prototype as unknown as Record<string, unknown>)["removeChild"];
  proto["removeChild"] = function (this: BaseElement, n: FakeNode) {
    const out = (removeChild as (this: BaseElement, n: FakeNode) => FakeNode).call(this, n);
    removedNodes.push(n);
    if (n === focused || contains(n, focused)) focused = null;
    if (n === captured || contains(n, captured)) captured = null;
    return out;
  };
  globalThis.fetch = (async (url: string, init?: RequestInit) => {
    if (!String(url).includes("/api/actions")) return pendingPane();
    actions.push(JSON.parse(String(init?.body)));
    return new Response(JSON.stringify({ ok: true }));
  }) as unknown as typeof fetch;
});
afterEach(() => {
  resetWidths();
  for (const p of panels) p.destroy();
  panels = [];
  for (const settle of pendingPanes) settle();
  pendingPanes = [];
  globalThis.fetch = realFetch;
  g["localStorage"] = previousStorage;
  delete proto["focus"];
  delete proto["blur"];
  delete proto["append"];
  delete proto["getBoundingClientRect"];
  delete proto["setPointerCapture"];
  delete proto["releasePointerCapture"];
  delete proto["removeChild"];
  delete (g["document"] as Record<string, unknown>)["documentElement"];
  frames.length = 0;
});

const panel = (pane = "p7") => {
  const [state, setState] = signal<{ member: Member | null; size: { cols: number } | null; hasAdjutant: boolean }>({
    member: null,
    size: null,
    hasAdjutant: false,
  });
  const view = mountRoot("aside", () => (
    <AgentPanel
      pane={pane}
      kinds={() => ["claude"]}
      member={state().member}
      size={state().size}
      hasAdjutant={state().hasAdjutant}
    />
  ));
  const p = {
    el: view.el,
    destroy: view.dispose,
    update: (member: Member, size: { cols: number } | null, hasAdjutant = false) =>
      setState({ member, size, hasAdjutant }),
  };
  panels.push(p);
  return p;
};
const fake = (n: unknown): FakeElement => n as FakeElement;
const elements = (n: FakeNode): FakeElement[] => n.childNodes.filter((c): c is FakeElement => c.nodeType === 1);
const all = (n: FakeElement): FakeElement[] => [n, ...elements(n).flatMap(all)];
const byClass = (root: unknown, c: string): FakeElement => {
  const found = all(fake(root)).find((e) => e.getAttribute("class") === c);
  if (!found) throw new Error(`no .${c}`);
  return found;
};
// A key press with everything keyLike() reads (code, isComposing,
// getModifierState), which dispatch()'s events do not carry.
const key = (target: BaseElement, k: { key: string; code: string; ctrlKey?: boolean }): FakeEvent => {
  const e = Object.assign(new FakeEvent("keydown"), {
    ctrlKey: false,
    metaKey: false,
    altKey: false,
    shiftKey: false,
    isComposing: false,
    getModifierState: () => false,
    ...k,
  });
  target.dispatchEvent(e);
  return e;
};
const flush = () => new Promise((r) => setTimeout(r, 0));
const pendingPane = (): Promise<Response> =>
  new Promise<Response>((resolve) => {
    pendingPanes.push(() => resolve(new Response(null, { status: 304 })));
  });

// The attributes a browser reflects from the properties the panel assigns,
// which the test DOMs' elements keep as plain fields.
const reflected = (e: BaseElement): { name: string; value: string }[] =>
  e["disabled"] === true && e.getAttribute("disabled") === null ? [{ name: "disabled", value: "" }] : [];
// Elements and text with attributes sorted; empty text (a slot's anchor) is
// not content, and adjacent text joins.
const dump = (n: FakeNode): string => {
  if (n.nodeType === 3) return n.textContent;
  if (n.nodeType !== 1) return "";
  const e = fake(n);
  const attrs = [...e.attributes, ...reflected(e)]
    .map((a) => `${a.name}="${a.value}"`)
    .sort()
    .join(" ");
  return `<${e.tagName.toLowerCase()} ${attrs}>${e.childNodes.map(dump).join("")}</${e.tagName.toLowerCase()}>`;
};

// ---------------------------------------------------------------------------
// The panel as the h() version built it, as the browser shows it: h() set
// tabIndex, rows, spellcheck, type and disabled as properties, which the
// browser reflects as these attributes.
// ---------------------------------------------------------------------------

type Kid = FakeNode | string | null;
const el = (tag: string, attrs: Record<string, string> | null, ...kids: Kid[]): FakeElement => {
  const e = fake(document.createElement(tag));
  for (const [k, v] of Object.entries(attrs ?? {})) e.setAttribute(k, v);
  for (const k of kids) if (k !== null) e.append(k);
  return e;
};
const node = (view: () => Child): FakeNode => {
  const el = mount(view);
  el.parentNode?.removeChild(el);
  return el;
};

function oldPanel(m: Member | null, o: { view: "log" | "terminal"; open: boolean; resizer: FakeNode }): FakeElement {
  const term = o.view === "terminal";
  const gone = m?.status === "gone";
  const tool = (glyph: readonly string[], label: string, danger = false) =>
    el(
      "button",
      { class: danger ? "icon-btn danger" : "icon-btn", title: label, "aria-label": label },
      node(() => <Icon paths={glyph} />),
    );
  const head = el(
    "div",
    { class: "panel-head" },
    ...(m === null
      ? []
      : [
          el(
            "button",
            { class: "icon-btn", title: "Close panel", "aria-label": "Close panel" },
            node(() => <Icon paths={icons.close} />),
          ),
          el(
            "div",
            { class: "panel-title" },
            el("h2", { title: m.title }, m.title),
            el(
              "div",
              { class: "sub" },
              node(() => <Pill status={m.status} />),
              m.role === "adjutant" || m.role === "orchestrator"
                ? el("span", { class: `chip role-${m.role}` }, roleName[m.role])
                : null,
              m.agent?.agent
                ? el(
                    "span",
                    { class: "chip", title: m.agent.display_agent ?? m.agent.agent },
                    m.agent.display_agent ?? m.agent.agent,
                  )
                : null,
            ),
          ),
          el(
            "div",
            { class: "panel-tools" },
            tool(icons.focus, "Focus in herdr"),
            tool(icons.play, "Start an agent in this pane"),
            tool(icons.tag, "Rename"),
            tool(icons.split, "Split right"),
            tool(icons.splitDown, "Split down"),
            tool(icons.trash, "Delete pane", true),
          ),
        ]),
  );
  const row = (k: string, v: string) => [el("dt", null, k), el("dd", { title: v }, v)];
  const meta = el(
    "dl",
    { class: "meta", id: `meta-${m?.pane_id ?? "p7"}`, ...(o.open ? {} : { hidden: "" }) },
    ...(m === null
      ? []
      : [
          ...row("Pane", m.pane_id),
          ...(m.tab ? row("Tab", m.tab.label || m.tab.tab_id) : []),
          ...(m.task?.task ? row("Task", m.task.task) : []),
          ...(m.task?.branch ? row("Branch", m.task.branch) : []),
          ...(m.task?.contract ? row("Contract", m.task.contract) : []),
          ...(m.pane?.cwd ? row("Folder", m.pane.cwd) : []),
        ]),
  );
  const viewBtn = (v: "log" | "terminal", glyph: readonly string[], label: string, tip: string) =>
    el(
      "button",
      {
        type: "button",
        title: tip,
        ...(v === o.view ? { class: "active" } : {}),
        "aria-pressed": String(v === o.view),
      },
      node(() => <Icon paths={glyph} />),
      label,
    );
  return el(
    "aside",
    { class: ["panel", term && "terminal-view"].filter(Boolean).join(" "), "aria-label": "Agent" },
    head,
    el(
      "div",
      { class: "pane-bar" },
      el(
        "button",
        {
          type: "button",
          class: "pane-info",
          title: "Show or hide the pane's details",
          "aria-controls": meta.getAttribute("id")!,
          "aria-expanded": String(o.open),
        },
        node(() => <Icon paths={icons.chevronDown} />),
        el("span", { class: "pane-info-label" }, "Details"),
        el(
          "span",
          { class: "pane-info-line" },
          m ? [m.pane_id, m.tab ? m.tab.label || m.tab.tab_id : ""].filter(Boolean).join(" · ") : "",
        ),
      ),
      el("div", { class: "term-hint" }, term ? "Click the screen to type" : ""),
      el(
        "div",
        { class: "view-switch", role: "group", "aria-label": "Pane view" },
        viewBtn("log", icons.list, "Log", "The pane's recent output, with a box to message the agent"),
        viewBtn(
          "terminal",
          icons.terminal,
          "Terminal",
          "The pane's screen: type straight into it, and the wheel scrolls it",
        ),
      ),
    ),
    meta,
    el(
      "div",
      { class: "tail-wrap" },
      el("pre", {
        class: "tail",
        tabindex: "0",
        "aria-label": term ? "Pane screen: press Enter to type into it" : "Pane output",
      }),
      el("div", { class: "tail-note" }),
      el("textarea", {
        class: "term-input",
        rows: "1",
        autocapitalize: "off",
        autocomplete: "off",
        autocorrect: "off",
        "aria-label": "Type into the pane",
        spellcheck: "false",
        ...(!term || gone ? { disabled: "" } : {}),
      }),
    ),
    el(
      "div",
      { class: "keys", role: "group", "aria-label": "Send a key" },
      node(() => <Icon paths={icons.keyboard} />),
      ...keySet.map((k) => el("button", { class: "key", title: k.hint }, k.label)),
      el(
        "span",
        { class: "key-group", role: "group", "aria-label": "Arrow keys" },
        ...arrowKeys.map((k) =>
          el("button", { class: "key arrow", title: `${k.name} arrow`, "aria-label": `${k.name} arrow` }, k.label),
        ),
      ),
      el("button", { class: "key", title: "Send other key names, separated by spaces" }, "Other…"),
    ),
    el(
      "form",
      { class: "composer" },
      el("textarea", {
        rows: "3",
        placeholder: "Message this agent…  (⌘/Ctrl+Enter to send)",
        spellcheck: "true",
        "aria-label": "Message",
        ...(gone ? { disabled: "" } : {}),
      }),
      el(
        "div",
        { class: "composer-bar" },
        el(
          "label",
          { class: "select" },
          el(
            "select",
            { "aria-label": "Send as", title: "Prompt goes through the agent; Type sends raw text into the pane" },
            el("option", { value: "prompt" }, "Prompt"),
            el("option", { value: "text" }, "Type raw"),
          ),
          node(() => <Icon paths={icons.chevronDown} />),
        ),
        el("span", { class: "grow" }),
        el(
          "button",
          { class: "btn primary", type: "submit", ...(gone ? { disabled: "" } : {}) },
          node(() => <Icon paths={icons.send} />),
          "Send",
        ),
      ),
    ),
    el("div", { class: "panel-want", "aria-hidden": "true" }),
    o.resizer,
  );
}

const member: Member = {
  pane_id: "p7",
  role: "orchestrator",
  title: "Lead",
  status: "working",
  task: { task: "Ship it", branch: "main", worktree: "", agent: "", pane: "p7", contract: "c.md" },
  agent: {
    pane_id: "p7",
    tab_id: "t1",
    workspace_id: "w1",
    name: null,
    agent: "codex",
    display_agent: null,
    agent_status: "working",
    focused: false,
    cwd: null,
    terminal_title_stripped: null,
    interactive_ready: true,
    launch_pending: false,
    state_change_seq: 1,
  },
  pane: null,
  tab: { tab_id: "t1", workspace_id: "w1", number: 1, label: "", focused: false, pane_count: 1, agent_status: "idle" },
};
const plain: Member = { ...member, role: "implementer", agent: null, task: null, tab: null, status: "gone" };

// A copy of the panel's resize handle (resize.ts makes it), for the reference.
const resizerOf = (p: { el: HTMLElement }) => elements(fake(p.el)).at(-1)!.cloneNode(true);
// The live handle, and a pointer event on it: the panel is 640 wide with its
// right edge at 1200, so a pointer at x is a width of 1200 - x.
const handleOf = (p: { el: HTMLElement }) => elements(fake(p.el)).at(-1)!;
const pointer = (handle: FakeElement, type: string, x: number): FakeEvent => {
  const ev = new FakeEvent(type);
  Object.assign(ev, { button: 0, pointerId: 1, clientX: x, clientY: 0 });
  handle.dispatchEvent(ev);
  if (type === "pointermove") frame();
  // The browser releases the capture on the pointer's last event, not the app.
  if (type === "pointerup" || type === "pointercancel") captured = null;
  return ev;
};
const cssWidth = (): number => Number.parseFloat(vars.get("--panel-w") ?? "0");
/** Runs what the drag queued for the next frame. */
const frame = (): void => {
  const queued = frames.splice(0);
  for (const fn of queued) fn();
};

test("the resize handle survives an update and keeps its focus and pointer capture", () => {
  const p = panel();
  p.update(member, null);
  const handle = handleOf(p);
  handle.focus();
  pointer(handle, "pointerdown", 560);
  expect(focused).toBe(handle);
  expect(captured).toBe(handle);
  // The next snapshot write (a poll, a read, a key) must leave the handle in place.
  p.update({ ...member, status: "idle" }, null);
  expect(removedNodes.includes(handle)).toBe(false);
  expect(handleOf(p)).toBe(handle);
  expect(handle.parentNode).toBe(fake(p.el));
  expect(focused).toBe(handle);
  expect(captured).toBe(handle);
});

test("dragging the handle resizes the panel across live updates", () => {
  const p = panel();
  p.update(member, null);
  const handle = handleOf(p);
  pointer(handle, "pointerdown", 560);
  pointer(handle, "pointermove", 500);
  expect(cssWidth()).toBe(700);
  // A poll lands mid-drag: the handle keeps its capture and the drag goes on.
  p.update({ ...member, title: "Lead two" }, null);
  expect(removedNodes.includes(handle)).toBe(false);
  expect(captured).toBe(handle);
  pointer(handle, "pointermove", 400);
  expect(cssWidth()).toBe(800);
  pointer(handle, "pointerup", 400);
  expect(localStorage.getItem("herdsman.panel-width")).toBe("800");
  expect(captured).toBe(null);
});

test("the drag is clamped to the panel's minimum and the room left", () => {
  const p = panel();
  p.update(member, null);
  const handle = handleOf(p);
  // The window is 1440 wide and the sidebar has its default 248, so 832 is
  // the most there is: the limit comes from the picks, not the drawn pixels.
  pointer(handle, "pointerdown", 560);
  pointer(handle, "pointermove", 1150);
  expect(cssWidth()).toBe(340);
  pointer(handle, "pointermove", 0);
  expect(cssWidth()).toBe(832);
  pointer(handle, "pointerup", 0);
  expect(localStorage.getItem("herdsman.panel-width")).toBe("832");
});

test("a panel drag on the log holds the screen, and the reader comes back to it", () => {
  const p = panel();
  p.update(member, null);
  const tail = byClass(p.el, "tail") as unknown as Record<string, number>;
  // A screen scrolled to the middle of a long log: 900px down of the 2900.
  Object.assign(tail, { scrollTop: 900, scrollHeight: 2900, clientHeight: 400 });
  const handle = handleOf(p);
  pointer(handle, "pointerdown", 560);
  // The hold keeps the Log screen's size; its class is on the body, not every drag.
  expect(document.body.classList.contains("tail-held")).toBe(true);
  // The held box stops following its content, so its offset can move; the
  // restore puts it back.
  tail["scrollTop"] = 0;
  pointer(handle, "pointermove", 520);
  pointer(handle, "pointerup", 520);
  expect(tail["scrollTop"]).toBe(900);
  expect(document.body.classList.contains("tail-held")).toBe(false);
});

/**
 * The fake DOM has no layout: this model wraps the screen's text at the
 * panel's width, 7px a character and 16px a row, with 12px of padding, and the
 * Range it installs reports a character's row from that model, as a browser's
 * Range does. `setLines` swaps the screen's text as a pane read would.
 */
function logModel(p: { el: HTMLElement }, lines: string[], scrollTop = 900, clientHeight = 400) {
  const tail = byClass(p.el, "tail") as unknown as FakeElement & {
    scrollTop: number;
    clientHeight: number;
    scrollHeight: number;
  };
  const text = new FakeText(lines.join("\n"));
  tail.append(text);
  const pad = 12;
  const rowHeight = 16;
  const chars = (): number =>
    Math.max(1, Math.floor(((Number.parseFloat(vars.get("--panel-w") ?? "") || 640) - 32) / 7));
  const rows = (): { start: number; top: number }[] => {
    const out: { start: number; top: number }[] = [];
    let at = 0;
    let top = pad;
    for (const line of lines) {
      const count = Math.max(1, Math.ceil(line.length / chars()));
      for (let r = 0; r < count; r++) {
        out.push({ start: at + r * chars(), top });
        top += rowHeight;
      }
      at += line.length + 1;
    }
    return out;
  };
  const indexIn = (node: FakeNode, offset: number): number => {
    let at = 0;
    let hit = -1;
    const walk = (n: FakeNode): boolean => {
      for (let c = n.firstChild; c; c = c.nextSibling) {
        if (c === node) {
          hit = at + offset;
          return true;
        }
        if (c.nodeType === 3) at += (c as FakeText).data.length;
        else if (walk(c)) return true;
      }
      return false;
    };
    walk(tail);
    return hit;
  };
  const rowOf = (at: number): { start: number; top: number } => {
    let found = rows()[0]!;
    for (const row of rows()) if (row.start <= at) found = row;
    return found;
  };
  // The first row on screen and its offset: a row's text at the top edge is
  // what the reader sees first.
  const first = (): { at: number; dy: number } => {
    const row = rows().find((r) => r.top - tail.scrollTop + rowHeight > 0)!;
    return { at: row.start, dy: row.top - tail.scrollTop };
  };
  // The log line a character belongs to, not the wrapped row.
  const lineAt = (at: number): number => {
    let found = 0;
    let start = 0;
    for (let i = 0; i < lines.length && start <= at; i++) {
      found = i;
      start += lines[i]!.length + 1;
    }
    return found;
  };
  tail.scrollTop = scrollTop;
  tail.clientHeight = clientHeight;
  Object.defineProperty(tail, "scrollHeight", {
    configurable: true,
    get: () => pad * 2 + rows().length * rowHeight,
  });
  (g["document"] as Record<string, unknown>)["createRange"] = () => {
    let start: { node: FakeNode; offset: number } | null = null;
    return {
      setStart: (node: FakeNode, offset: number) => {
        start = { node, offset };
      },
      setEnd: () => {},
      getBoundingClientRect: () => {
        const top = rowOf(indexIn(start!.node, start!.offset)).top - tail.scrollTop;
        return { top, bottom: top + rowHeight, height: rowHeight, left: 0, right: 0, width: 0 };
      },
    };
  };
  return {
    tail,
    first,
    rowOf,
    lineAt,
    setLines: (next: string[]): void => {
      lines.splice(0, lines.length, ...next);
      text.data = lines.join("\n");
    },
  };
}

test("a drag that rewraps the log keeps the first visible line at its offset", () => {
  const p = panel();
  p.update(member, null);
  const lines = Array.from({ length: 400 }, (_, i) => `line ${i} ${"x".repeat(72)}`.slice(0, 80));
  const m = logModel(p, lines);

  const before = m.first();
  const handle = handleOf(p);
  pointer(handle, "pointerdown", 560);
  // The reader's place before the drag: one row into the log, 8px above the
  // screen's top edge at 640px wide.
  expect(before.at).toBeGreaterThan(0);
  // Narrowing the panel to 340px rewraps every 80-character line into two rows.
  pointer(handle, "pointermove", 860);
  pointer(handle, "pointerup", 860);
  expect(m.first().at).toBe(before.at);
  expect(m.rowOf(before.at).top - m.tail.scrollTop).toBe(before.dy);
});

test("a drag that ends while new lines stream in keeps the reader's line", () => {
  const p = panel();
  p.update(member, null);
  const lines = Array.from({ length: 400 }, (_, i) => `line ${i} ${"x".repeat(72)}`.slice(0, 80));
  const m = logModel(p, lines);

  const before = m.first();
  const beforeLine = m.lineAt(before.at);
  const line = lines[beforeLine]!;
  // The pane read returns the last 400 lines: one new line drops the first
  // from the window, so every character offset moves.
  const dropped = lines[0]!.length + 1;
  const handle = handleOf(p);
  pointer(handle, "pointerdown", 560);
  m.setLines(lines.slice(1).concat(`line 400 ${"x".repeat(72)}`.slice(0, 80)));
  // Narrowing the panel to 340px rewraps every 80-character line into two rows.
  pointer(handle, "pointermove", 860);
  pointer(handle, "pointerup", 860);
  // The anchored character is the first on screen again, at its old offset:
  // the character that moved in the window is not the one to restore.
  expect(m.first().at).toBe(before.at - dropped);
  expect(lines[m.lineAt(m.first().at)]).toBe(line);
  expect(m.first().dy).toBe(before.dy);
});

test("an empty log clamps the pixel offset, and a short log stays at its bottom", () => {
  // Empty text has no character to anchor: a drag restores the pixel offset.
  const p = panel();
  p.update(member, null);
  const tail = byClass(p.el, "tail") as unknown as Record<string, number>;
  Object.assign(tail, { scrollTop: 200, scrollHeight: 900, clientHeight: 400 });
  let ranges = 0;
  (g["document"] as Record<string, unknown>)["createRange"] = () => {
    ranges++;
    return { setStart: () => {}, setEnd: () => {}, getBoundingClientRect: () => ({ top: 0 }) };
  };
  const handle = handleOf(p);
  pointer(handle, "pointerdown", 560);
  expect(document.body.classList.contains("tail-held")).toBe(true);
  tail["scrollTop"] = 0;
  pointer(handle, "pointermove", 860);
  pointer(handle, "pointerup", 860);
  expect(ranges).toBe(0);
  expect(tail["scrollTop"]).toBe(200);
  p.destroy();

  // A one-line and a shorter-than-the-screen log fit the screen: a drag
  // leaves them at their bottom, and takes no anchor.
  for (const lines of [["only one line"], ["one", "two", "three"]]) {
    const q = panel();
    q.update(member, null);
    const m = logModel(q, lines, 0, 400);
    const h = handleOf(q);
    pointer(h, "pointerdown", 560);
    pointer(h, "pointermove", 860);
    pointer(h, "pointerup", 860);
    expect(document.body.classList.contains("tail-held")).toBe(false);
    expect(m.tail.scrollTop).toBe(m.tail.scrollHeight);
    q.destroy();
  }
});

test("a drag on a screen at its bottom follows the output there", () => {
  const p = panel();
  p.update(member, null);
  const tail = byClass(p.el, "tail") as unknown as Record<string, number>;
  Object.assign(tail, { scrollTop: 800, scrollHeight: 1000, clientHeight: 200 });
  const handle = handleOf(p);
  pointer(handle, "pointerdown", 560);
  tail["scrollTop"] = 0;
  tail["scrollHeight"] = 1200;
  pointer(handle, "pointermove", 520);
  pointer(handle, "pointerup", 520);
  expect(tail["scrollTop"]).toBe(1200);
});

test("a cancel or a lost capture ends the hold and puts the reader back", () => {
  for (const end of ["pointercancel", "lostpointercapture"]) {
    const p = panel();
    p.update(member, null);
    const tail = byClass(p.el, "tail") as unknown as Record<string, number>;
    Object.assign(tail, { scrollTop: 900, scrollHeight: 2900, clientHeight: 400 });
    const handle = handleOf(p);
    pointer(handle, "pointerdown", 560);
    expect(document.body.classList.contains("tail-held")).toBe(true);
    tail["scrollTop"] = 0;
    pointer(handle, "pointermove", 520);
    pointer(handle, end, 520);
    expect(tail["scrollTop"]).toBe(900);
    expect(document.body.classList.contains("tail-held")).toBe(false);
    p.destroy();
  }
});

test("a reset mid-drag still puts the reader back where the screen was", () => {
  const p = panel();
  p.update(member, null);
  const tail = byClass(p.el, "tail") as unknown as Record<string, number>;
  Object.assign(tail, { scrollTop: 900, scrollHeight: 2900, clientHeight: 400 });
  const handle = handleOf(p);
  pointer(handle, "pointerdown", 560);
  tail["scrollTop"] = 0;
  resetWidths();
  expect(tail["scrollTop"]).toBe(900);
  expect(document.body.classList.contains("tail-held")).toBe(false);
});

test("a sidebar drag holds nothing: the panel's width is not changing", () => {
  const p = panel();
  p.update(member, null);
  const tail = byClass(p.el, "tail") as unknown as Record<string, number>;
  Object.assign(tail, { scrollTop: 900, scrollHeight: 2900, clientHeight: 400 });
  // The sidebar's handle is the one main.tsx puts beside it, not the panel's.
  const handle = navResizer(new BaseElement("NAV") as unknown as HTMLElement) as unknown as FakeElement;
  const ev = new FakeEvent("pointerdown");
  Object.assign(ev, { button: 0, pointerId: 1, clientX: 248 });
  handle.dispatchEvent(ev);
  expect(document.body.classList.contains("tail-held")).toBe(false);
});

test("the terminal view's screen is never held: it does not re-wrap", () => {
  const p = panel();
  p.update(member, null);
  dispatch(elements(byClass(p.el, "view-switch"))[1]!, "click");
  const tail = byClass(p.el, "tail") as unknown as Record<string, number>;
  Object.assign(tail, { offsetWidth: 612 });
  const handle = handleOf(p);
  pointer(handle, "pointerdown", 560);
  expect(document.body.classList.contains("tail-held")).toBe(false);
  pointer(handle, "pointerup", 560);
});

test("the arrow keys step the panel width by 32 px and keep focus", () => {
  const p = panel();
  p.update(member, null);
  const handle = handleOf(p);
  handle.focus();
  expect(focused).toBe(handle);
  // A key goes to whatever holds focus, not to a node the test remembers.
  const press = (k: string) => dispatch(focused as unknown as BaseElement, "keydown", { key: k });
  press("ArrowLeft");
  expect(cssWidth()).toBe(672);
  expect(localStorage.getItem("herdsman.panel-width")).toBe("672");
  // The next poll's write leaves the handle focused, so the next key reaches it.
  p.update(member, null);
  expect(focused).toBe(handle);
  press("ArrowRight");
  expect(cssWidth()).toBe(640);
  expect(localStorage.getItem("herdsman.panel-width")).toBe("640");
  press("ArrowRight");
  expect(cssWidth()).toBe(608);
});

// The six async tests below await reads or sends while they share the file's
// recorded actions list and the fake document, window, localStorage and fetch
// installed on globalThis: other tests' hooks reset that state and the browser
// globals cannot be split between concurrent tests in one process, so these
// tests run serially.
test.serial("a reload puts back the panel width it was dragged to", async () => {
  localStorage.setItem("herdsman.panel-width", "820");
  const { loadWidths } = await import("../resize.tsx");
  loadWidths();
  expect(cssWidth()).toBe(820);
});

test("the panel renders what the h() version did, before and after update", () => {
  const p = panel();
  expect(dump(fake(p.el))).toBe(dump(oldPanel(null, { view: "log", open: false, resizer: resizerOf(p) })));
  p.update(member, null);
  expect(dump(fake(p.el))).toBe(dump(oldPanel(member, { view: "log", open: false, resizer: resizerOf(p) })));
  p.update(plain, null);
  expect(dump(fake(p.el))).toBe(dump(oldPanel(plain, { view: "log", open: false, resizer: resizerOf(p) })));
});

test("an update patches the panel in place and keeps the owned elements", () => {
  const p = panel();
  const el = p.el;
  p.update(member, null);
  const title = byClass(el, "panel-title");
  const tail = byClass(el, "tail");
  const input = byClass(el, "term-input");
  p.update({ ...member, title: "Lead two", status: "idle" }, null);
  expect(p.el).toBe(el);
  expect(byClass(el, "panel-title")).toBe(title);
  expect(elements(title)[0]!.textContent).toBe("Lead two");
  expect(byClass(el, "tail")).toBe(tail);
  expect(byClass(el, "term-input")).toBe(input);
});

test("the details fold open and closed", () => {
  const p = panel();
  p.update(member, null);
  const info = byClass(p.el, "pane-info");
  dispatch(info, "click");
  expect(info.getAttribute("aria-expanded")).toBe("true");
  expect(byClass(p.el, "meta").getAttribute("hidden")).toBe(null);
  expect(dump(fake(p.el))).toBe(dump(oldPanel(member, { view: "log", open: true, resizer: resizerOf(p) })));
  dispatch(info, "click");
  expect(info.getAttribute("aria-expanded")).toBe("false");
  expect(byClass(p.el, "meta").getAttribute("hidden")).toBe("");
});

test.serial("the terminal view takes typing and keeps keys from the page", async () => {
  const p = panel();
  p.update(member, null);
  const [, termBtn] = elements(byClass(p.el, "view-switch"));
  dispatch(termBtn!, "click");
  const input = byClass(p.el, "term-input");
  expect(focused === input).toBe(true);
  dispatch(input, "focus"); // what the browser fires on focus()
  expect(input.disabled).toBe(false);
  expect(fake(p.el).getAttribute("class")).toBe("panel terminal-view typing");
  expect(byClass(p.el, "term-hint").textContent).toBe("Typing into the pane · click outside to stop");
  focused = null;
  dispatch(input, "blur");
  expect(dump(fake(p.el))).toBe(dump(oldPanel(member, { view: "terminal", open: false, resizer: resizerOf(p) })));

  // A key the pane takes does not reach the page's shortcuts above the panel.
  const page = new BaseElement("BODY");
  page.appendChild(fake(p.el));
  const seen: string[] = [];
  page.addEventListener("keydown", (ev) => seen.push(ev.type));
  const e = key(input, { key: "Escape", code: "Escape" });
  expect(e.defaultPrevented).toBe(true);
  expect(e.cancelBubble).toBe(true);
  expect(seen).toEqual([]);
  // In the log view the typing field lets keys through.
  key(byClass(p.el, "tail"), { key: "a", code: "KeyA" });
  expect(seen).toEqual(["keydown"]);
  input.value = "ls";
  dispatch(input, "input");
  expect(input.value).toBe("");
  // Composed text (IME, dictation) waits for the composition to end.
  input.value = "日本";
  dispatch(input, "input", { isComposing: true });
  expect(input.value).toBe("日本");
  dispatch(input, "compositionend");
  expect(input.value).toBe("");
  await flush();
  expect(actions).toEqual([
    { type: "input", pane: "p7", keys: ["esc"] },
    { type: "input", pane: "p7", text: "ls日本" }, // queued text goes out together
  ]);

  // Back to the log view: the typing field is off and keys go to the pane as actions.
  dispatch(elements(byClass(p.el, "view-switch"))[0]!, "click");
  expect(input.disabled).toBe(true);
  const keys = elements(byClass(p.el, "keys"));
  dispatch(
    keys.find((k) => k.textContent === "Esc")!,
    "click",
  );
  await flush();
  expect(actions.at(-1)).toEqual({ type: "keys", pane: "p7", keys: ["esc"] });
});

test.serial("the composer sends with Ctrl+Enter and submit, and the close button closes the panel", async () => {
  const p = panel();
  p.update(member, null, true);
  const box = elements(byClass(p.el, "composer"))[0]!;
  expect(box["placeholder"]).toBe(
    "This route has an adjutant: talk through it. Text here bypasses the message channel.",
  );
  box.value = "hello";
  dispatch(box, "keydown", { key: "Enter", ctrlKey: true });
  const send = all(byClass(p.el, "composer-bar")).find((e) => e.tagName === "BUTTON")!;
  expect(send.getAttribute("disabled")).toBe("");
  await flush();
  await flush();
  expect(actions).toEqual([{ type: "prompt", pane: "p7", text: "hello" }]);
  expect(send.getAttribute("disabled")).toBe(null);
  expect(focused).toBe(box);

  box.value = "again";
  dispatch(byClass(p.el, "composer"), "submit");
  await flush();
  await flush();
  expect(actions.at(-1)).toEqual({ type: "prompt", pane: "p7", text: "again" });

  store.app.view.pane = "p7";
  dispatch(
    all(byClass(p.el, "panel-head")).find((e) => e.getAttribute("title") === "Close panel")!,
    "click",
  );
  expect(store.app.view.pane).toBe("");
});

test.serial("a disposed panel ignores a late unauthorized pane response", async () => {
  let finish!: (response: Response) => void;
  globalThis.fetch = (async () =>
    new Promise<Response>((resolve) => {
      finish = resolve;
    })) as unknown as typeof fetch;
  const p = panel("late-read");
  p.update(member, null);
  const fatal = store.app.fatal;
  p.destroy();
  finish(new Response("", { status: 401 }));
  await flush();
  expect(store.app.fatal).toBe(fatal);
});

test.serial("disposing a panel drops terminal input queued behind an in-flight send", async () => {
  let finish!: (response: Response) => void;
  const sent: unknown[] = [];
  globalThis.fetch = (async (url: string, init?: RequestInit) => {
    if (!url.includes("/api/actions")) return pendingPane();
    sent.push(JSON.parse(String(init?.body)));
    return new Promise<Response>((resolve) => {
      finish = resolve;
    });
  }) as typeof fetch;
  const p = panel();
  p.update(member, null);
  dispatch(elements(byClass(p.el, "view-switch"))[1]!, "click");
  const input = byClass(p.el, "term-input");
  input.value = "first";
  dispatch(input, "input");
  input.value = "queued";
  dispatch(input, "input");
  p.destroy();
  finish(Response.json({ ok: true }));
  await flush();
  expect(sent).toEqual([{ type: "input", pane: "p7", text: "first" }]);
});

test.serial("the composer retains edits made while its previous message is sending", async () => {
  let finish!: (response: Response) => void;
  globalThis.fetch = (async (url: string) => {
    if (!url.includes("/api/actions")) return pendingPane();
    return new Promise<Response>((resolve) => {
      finish = resolve;
    });
  }) as typeof fetch;
  const p = panel();
  p.update(member, null);
  const form = byClass(p.el, "composer");
  const box = elements(form)[0]!;
  box.value = "first draft";
  dispatch(form, "submit");
  box.value = "edited while sending";
  finish(Response.json({ ok: true }));
  await flush();
  expect(elements(form)[0]).toBe(box);
  expect(box.value).toBe("edited while sending");
});

test("a read-only server's panel offers nothing that changes the terminal", () => {
  const view = mountRoot("aside", () => (
    <AgentPanel pane="t81" kinds={() => []} member={null} size={null} readOnly={true} />
  ));
  const parts = all(fake(view.el));
  expect(parts.filter((e) => ["keys", "composer"].includes(e.getAttribute("class") ?? ""))).toEqual([]);
  expect(view.el.textContent).toContain("read-only");
  const typing = parts.find((e) => e.getAttribute("class") === "term-input");
  expect(typing?.["disabled"] === true || typing?.getAttribute("disabled") === "").toBe(true);
  view.dispose();
});
