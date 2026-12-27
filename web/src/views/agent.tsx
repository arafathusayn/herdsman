import { effect, For, memo, onCleanup, Show, signal, untrack } from "@reactre/core";
import { map } from "@reactre/core/features/lists";

import { run } from "../actions.ts";
import { arrowKeys, keySet, renamePane, sendOtherKeys, startAgent } from "../agent-actions.ts";
import { type Palette, readPalette } from "../ansi.ts";
import { act, AuthError, forgetPane, readPane } from "../api.ts";
import { AnsiText } from "../components/ansi.tsx";
import { Icon } from "../components/icons.tsx";
import { mountRoot } from "../components/mount-root.ts";
import { Pill } from "../components/status.tsx";
import { icons } from "../icons.ts";
import { afterSend, type Member, roleName } from "../model.ts";
import { isMac } from "../palette.tsx";
import { onDragHold, onDragSettled, panelResizer, reapplyWidths } from "../resize.tsx";
import { store } from "../store.ts";
import {
  fitSize,
  type Input,
  InputQueue,
  keyInput,
  type KeyLike,
  loadZoom,
  nextZoom,
  saveZoom,
  typedText,
  WheelLines,
  zoomFont,
  zoomKey,
} from "../terminal.ts";
import type { Action } from "../types.ts";
import { toast } from "../ui.ts";

type PaneView = "log" | "terminal";

const viewKey = "herdsman.pane-view";
const infoKey = "herdsman.pane-info";
/** The tail's font size in px, as in the CSS; the terminal view shrinks it to fit a wide pane, down to minFont. */
const defaultPlaceholder = "Message this agent…  (⌘/Ctrl+Enter to send)";
const baseFont = 12;
const minFont = 8;
/** After input, the pane is read every fastPoll ms for fastFor ms. */
const fastPoll = 50;
const fastFor = 800;

function loadView(): PaneView {
  try {
    return localStorage.getItem(viewKey) === "terminal" ? "terminal" : "log";
  } catch {
    return "log";
  }
}

function loadInfoOpen(): boolean {
  try {
    return localStorage.getItem(infoKey) === "open";
  } catch {
    return false;
  }
}

const probeCells = 20;
const views: readonly { id: PaneView; glyph: readonly string[]; label: string; tip: string }[] = [
  { id: "log", glyph: icons.list, label: "Log", tip: "The pane's recent output, with a box to message the agent" },
  {
    id: "terminal",
    glyph: icons.terminal,
    label: "Terminal",
    tip: "The pane's screen: type straight into it, and the wheel scrolls it",
  },
];

/** A place on the Log screen: a character of its text, and that row's offset from the screen's top. */
interface TailAnchor {
  at: number;
  dy: number;
  /** The screen's text when the anchor was taken: `at` indexes it. */
  text: string;
}

/** A text node of the screen and the character offset where it starts. */
interface TailRun {
  node: Text;
  start: number;
}

/** The characters the screen's runs hold, in the order `tailRuns` numbers them. */
function runText(runs: TailRun[]): string {
  return runs.map((run) => run.node.nodeValue ?? "").join("");
}

/**
 * How many characters the start of the screen's text lost since an anchor was
 * taken, or null when the new text is not the old one's tail. A pane read
 * returns the pane's last 400 lines, so while output streams the window slides
 * and every character offset moves back by the dropped prefix. Null means the
 * pane was rewritten, and the caller falls back to the pixel offset.
 */
function tailShift(before: string, after: string): number | null {
  if (before === after) return 0;
  if (!before.length || !after.length) return null;
  // The longest prefix of `after` that is a suffix of `before` is the kept
  // part; the KMP failure table finds it in one pass.
  const all = `${after}\u0000${before}`;
  const fail = new Uint32Array(all.length);
  for (let i = 1; i < all.length; i++) {
    let k = fail[i - 1]!;
    while (k && all[i] !== all[k]) k = fail[k - 1]!;
    if (all[i] === all[k]) k++;
    fail[i] = k;
  }
  const kept = fail[all.length - 1]!;
  // A short coincidence is a rewrite, not a slid window.
  if (kept < Math.min(64, before.length, after.length)) return null;
  return before.length - kept;
}

interface PanelSnapshot {
  member: Member | null;
  hasAdjutant: boolean;
  infoOpen: boolean;
  note: string;
  view: PaneView;
  zoom: number;
  busy: boolean;
  typing: boolean;
  font: number;
  lineHeight: string;
  screen: { text: string; palette: Palette | null };
}
export interface AgentHandle {
  focusComposer: () => void;
}

/** Owns terminal I/O and measurements; every displayed value lives in the signal snapshot. */
class AgentController implements AgentHandle {
  private readonly data = signal<PanelSnapshot>({
    member: null,
    hasAdjutant: false,
    infoOpen: loadInfoOpen(),
    note: "",
    view: loadView(),
    zoom: loadZoom(),
    busy: false,
    typing: false,
    font: baseFont,
    lineHeight: "",
    screen: { text: "", palette: null },
  });
  readonly state = this.data[0];
  private set(patch: Partial<PanelSnapshot>): void {
    this.data[1]((state) => ({ ...state, ...patch }));
  }
  get member() {
    return this.state().member;
  }
  get view() {
    return this.state().view;
  }
  get note() {
    return this.state().note;
  }
  get zoom() {
    return this.state().zoom;
  }
  get font() {
    return this.state().font;
  }
  get busy() {
    return this.state().busy;
  }
  get text() {
    return this.state().screen.text;
  }

  el!: HTMLElement;
  tail!: HTMLPreElement;
  termInput!: HTMLTextAreaElement;
  input!: HTMLTextAreaElement;
  mode!: HTMLSelectElement;
  want!: HTMLDivElement;
  private readonly wheel = new WheelLines();
  private readonly inputs = new InputQueue((input) => this.sendInput(input));
  private fit: ResizeObserver | undefined;
  private cell = { w: 0, h: 0 };
  private cols = 0;
  private unit = 0;
  private rowFitted = false;
  private timer = 0;
  private stuck = true;
  /** Where the screen was when a drag's hold began, if one did. */
  private tailHeld: { top: number; bottom: boolean; anchor: TailAnchor | null } | null = null;
  private truncated = false;
  private palKey = "";
  private dead = false;
  private reading = false;
  private again = false;
  private fastUntil = 0;
  private generation = 0;

  readonly pane: string;
  readonly kinds: () => string[];
  /** Whether the server only shows this terminal. */
  readonly readOnly: () => boolean;
  constructor(pane: string, kinds: () => string[], readOnly: () => boolean) {
    this.pane = pane;
    this.kinds = kinds;
    this.readOnly = readOnly;
  }

  mount(): void {
    // Placed once, outside the snapshot: a node kept in state is re-inserted on
    // every write, which drops the pointer capture and focus of a drag.
    this.el.append(panelResizer(this.el));
    this.fit = new ResizeObserver(() => this.fitFont());
    this.fit.observe(this.tail);
    this.fit.observe(this.want);
    onDragHold((panel) => showing?.holdTail(panel) ?? false);
    // A drag ends the font's hold and lands the reader's offset, wherever the
    // panel that drag started from is now.
    onDragSettled(() => showing?.settleDrag());
    this.applyView();
    // The panel's own width is what the sidebar's room is measured against,
    // and only now is it in the document.
    reapplyWidths();
    this.start();
  }
  tailScroll(): void {
    this.stuck = this.tail.scrollHeight - this.tail.scrollTop - this.tail.clientHeight < 24;
  }
  tailMouse(): void {
    if (this.view === "terminal" && (window.getSelection()?.isCollapsed ?? true))
      this.termInput.focus({ preventScroll: true });
  }
  tailKey(event: KeyboardEvent): void {
    if (this.zoomFor(event)) return;
    if (this.view === "terminal" && event.key === "Enter") {
      event.preventDefault();
      this.termInput.focus({ preventScroll: true });
    }
  }
  tailWheel(event: WheelEvent): void {
    if (
      this.readOnly() ||
      this.view !== "terminal" ||
      event.shiftKey ||
      Math.abs(event.deltaX) > Math.abs(event.deltaY)
    )
      return;
    event.preventDefault();
    const lines = this.wheel.add(event.deltaY, event.deltaMode, this.text.split("\n").length);
    if (lines) this.inputs.push({ lines, ...this.cellAt(event.clientX, event.clientY) });
  }
  takeText(): void {
    const text = typedText(this.termInput.value);
    this.termInput.value = "";
    if (text && this.view === "terminal") this.inputs.push({ text });
  }
  termKey(event: KeyboardEvent): void {
    if (this.view !== "terminal" || this.zoomFor(event)) return;
    const input = keyInput(keyLike(event), isMac);
    if (!input) return;
    event.preventDefault();
    event.stopPropagation();
    this.inputs.push(input);
  }
  typing(value: boolean): void {
    this.set({ typing: value });
  }

  // The details fold to one line in the bar, so the screen gets the room;
  // they open below the bar, and the choice is kept.
  fold(open: boolean): void {
    this.set({ infoOpen: open });
    try {
      localStorage.setItem(infoKey, open ? "open" : "closed");
    } catch {
      // The choice lasts for this page only.
    }
  }

  setView(v: PaneView): void {
    if (v === this.view) return;
    this.generation++;
    this.set({ view: v, typing: false, screen: { ...this.state().screen, text: "" } });
    try {
      localStorage.setItem(viewKey, v);
    } catch {
      // The choice lasts for this page only.
    }
    // The other view's text is not on screen, so read it whole.
    forgetPane(this.pane);
    this.stuck = true;
    this.applyView();
    this.poke();
    if (v === "terminal") this.termInput.focus({ preventScroll: true });
  }

  /** Whether a column drag is under way: the body carries its class until then. */
  private dragging(): boolean {
    return document.body.classList.contains("resizing");
  }

  /** Whether the screen is scrolled to its bottom: the offsets a restore keeps. */
  private atBottom(): boolean {
    return this.tail.scrollHeight - this.tail.scrollTop - this.tail.clientHeight < 24;
  }

  /**
   * Before a drag's hold freezes the screen's size: remember where it was
   * scrolled, and the first row on screen, so the drag's end can put the
   * reader back even though the log re-wraps at the new width. A screen at its
   * bottom follows the output instead (`stuck` already says so). Only the Log
   * view wraps on every width, and only a panel drag changes its width: the
   * Terminal view is `white-space: pre` and a sidebar drag leaves the panel
   * alone, so neither is held. Returns whether it took the hold, for the
   * body's class.
   */
  holdTail(panel: boolean): boolean {
    if (!this.tail || this.dragging() || !panel || this.view !== "log") return false;
    const bottom = this.atBottom();
    // A log at its bottom follows the output instead, so only a reader above
    // it needs the line they were on kept.
    this.tailHeld = { top: this.tail.scrollTop, bottom, anchor: bottom ? null : this.anchorTail() };
    document.body.classList.add("tail-held");
    return true;
  }

  /** A column drag ended: the fit is exact again, and the reader's offset back. */
  settleDrag(): void {
    this.fitFont();
    this.releaseTail();
  }

  /** After the drag's hold: the reader's offset back, clamped, or the bottom. */
  private releaseTail(): void {
    const held = this.tailHeld;
    this.tailHeld = null;
    if (!held || !this.tail) return;
    if (held.bottom) this.tail.scrollTop = this.tail.scrollHeight;
    else if (!held.anchor || !this.landTail(held.anchor))
      this.tail.scrollTop = Math.min(held.top, Math.max(0, this.tail.scrollHeight - this.tail.clientHeight));
    this.stuck = held.bottom;
  }

  /** The screen's text nodes in document order, with the character offset where each starts. */
  private tailRuns(): TailRun[] {
    const runs: TailRun[] = [];
    let at = 0;
    const walk = (n: Node): void => {
      for (let c = n.firstChild; c; c = c.nextSibling) {
        if (c.nodeType === 3) {
          const node = c as Text;
          runs.push({ node, start: at });
          at += node.nodeValue?.length ?? 0;
        } else {
          walk(c);
        }
      }
    };
    walk(this.tail);
    return runs;
  }

  /** The run holding a character, or the last one for an offset past the text. */
  private runAt(runs: TailRun[], at: number): TailRun | null {
    let found: TailRun | null = null;
    for (const run of runs) {
      if (run.start > at) break;
      found = run;
    }
    return found;
  }

  /** The top of the row holding one character, as the browser laid it out. */
  private rowTop(run: TailRun, at: number): number {
    const text = run.node.nodeValue ?? "";
    const offset = Math.min(Math.max(at - run.start, 0), Math.max(0, text.length - 1));
    const range = document.createRange();
    range.setStart(run.node, offset);
    range.setEnd(run.node, Math.min(offset + 1, text.length));
    return range.getBoundingClientRect().top;
  }

  /**
   * The first row on screen, as the character it starts with and that row's
   * offset from the screen's top. The log re-wraps at every width, so a pixel
   * offset alone lands on another line after the drag; the character is the
   * part of the text that stays put.
   */
  private anchorTail(): TailAnchor | null {
    if (!this.tail || typeof document.createRange !== "function") return null;
    const runs = this.tailRuns();
    const text = runText(runs);
    if (!text.length) return null;
    const total = text.length;
    const box = this.tail.getBoundingClientRect();
    const topAt = (at: number): number => {
      const run = this.runAt(runs, at);
      return run ? this.rowTop(run, at) : box.top;
    };
    // The last character whose row starts at or above the screen's top edge is
    // on the first visible row; walk back to that row's first character, so
    // the anchor is the row the reader sees, not wherever the search landed.
    let lo = 0;
    let hi = total - 1;
    let hit = -1;
    while (lo <= hi) {
      const mid = (lo + hi) >> 1;
      if (topAt(mid) <= box.top + 0.5) {
        hit = mid;
        lo = mid + 1;
      } else {
        hi = mid - 1;
      }
    }
    let at = 0;
    if (hit >= 0) {
      const row = topAt(hit);
      let first = 0;
      let from = 0;
      let to = hit;
      while (from <= to) {
        const mid = (from + to) >> 1;
        if (Math.abs(topAt(mid) - row) < 0.5) {
          first = mid;
          to = mid - 1;
        } else {
          from = mid + 1;
        }
      }
      at = first;
    }
    return { at, dy: topAt(at) - box.top, text };
  }

  /** Puts the anchored row back at its offset at the width the drag settled on. */
  private landTail(anchor: TailAnchor): boolean {
    if (!this.tail || typeof document.createRange !== "function") return false;
    const runs = this.tailRuns();
    const text = runText(runs);
    const total = text.length;
    if (!total) return false;
    // The pane poll can replace the screen's text mid-drag; the anchor is a
    // character of the text it was taken from, so map it to the same character
    // in the new window before measuring. A rewritten screen falls back to the
    // pixel offset.
    const shift = tailShift(anchor.text, text);
    if (shift === null || anchor.at < shift) return false;
    const at = Math.min(anchor.at - shift, total - 1);
    const run = this.runAt(runs, at);
    if (!run) return false;
    const top = this.rowTop(run, at);
    const box = this.tail.getBoundingClientRect();
    const max = Math.max(0, this.tail.scrollHeight - this.tail.clientHeight);
    this.tail.scrollTop = Math.min(Math.max(0, this.tail.scrollTop + top - (box.top + anchor.dy)), max);
    return true;
  }

  private applyView(): void {
    const term = this.view === "terminal";
    // The typing field exists only for the terminal view: off it, nothing
    // can focus it, tab to it or type into the pane through it.
    if (!term) this.termInput.blur();
    this.fitFont();
  }

  /**
   * ⌘ + / − / 0 (Ctrl elsewhere) while the terminal view has focus zoom its
   * text, not the page; the browser's own zoom is kept from acting. Returns
   * whether the key was a zoom key, so the caller sends nothing to the pane.
   */
  zoomFor(e: KeyboardEvent): boolean {
    if (this.view !== "terminal") return false;
    const how = zoomKey(keyLike(e), isMac);
    if (!how) return false;
    e.preventDefault();
    e.stopPropagation();
    const z = nextZoom(this.zoom, how);
    if (z !== this.zoom) {
      this.set({ zoom: z });
      saveZoom(z);
      this.fitFont();
    }
    return true;
  }

  /** The 1-based terminal cell under a point of the screen. */
  private cellAt(x: number, y: number): { col: number; row: number } {
    const r = this.tail.getBoundingClientRect();
    const cs = getComputedStyle(this.tail);
    const left = x - r.left - Number.parseFloat(cs.paddingLeft) + this.tail.scrollLeft;
    const top = y - r.top - Number.parseFloat(cs.paddingTop) + this.tail.scrollTop;
    const col = this.cell.w ? Math.floor(left / this.cell.w) + 1 : 1;
    const row = this.cell.h ? Math.floor(top / this.cell.h) + 1 : 1;
    return { col: Math.max(1, col), row: Math.max(1, row) };
  }

  /**
   * Sends quick keys. In the terminal view they join the typing queue, so a
   * tapped Enter lands after the text typed before it, not ahead of it.
   */
  sendKeys(keys: string[]): void {
    if (this.readOnly()) return;
    if (this.view === "terminal") this.inputs.push({ keys });
    else void run({ type: "keys", pane: this.pane, keys });
  }

  private async sendInput(i: Input): Promise<boolean> {
    if (this.dead || this.readOnly()) return false;
    const a: Action =
      "lines" in i ? { type: "scroll", pane: this.pane, ...i } : { type: "input", pane: this.pane, ...i };
    try {
      const res = await act(a);
      if (this.dead) return false;
      if (!res.ok) {
        toast(res.error ?? "The pane did not take the input.", "error");
        return false;
      }
      this.poke();
      return true;
    } catch (e) {
      if (this.dead) return false;
      if (e instanceof AuthError) store.set({ fatal: e.message });
      else toast(e instanceof Error ? e.message : String(e), "error");
      return false;
    }
  }

  update(member: Member | null, size: { cols: number } | null, hasAdjutant = false): void {
    this.set({ member, hasAdjutant });
    const cols = size?.cols ?? 0;
    if (cols !== this.cols) {
      this.cols = cols;
      if (this.tail) this.fitFont();
    }
  }

  destroy(): void {
    this.dead = true;
    this.fit?.disconnect();
    clearTimeout(this.timer);
    forgetPane(this.pane);
  }

  focusComposer(): void {
    if (!this.dead && !this.readOnly()) this.input.focus();
  }

  /**
   * Makes each row exactly as tall as the font's glyph box, the way a
   * terminal sizes its cells, so background colors and box-drawing lines of
   * neighboring rows touch instead of leaving a gap of leading between them.
   */
  private fitRows(): void {
    if (this.rowFitted || !this.tail.isConnected) return;
    const probe = mountRoot("span", () => <span>Ag│█</span>);
    const wide = mountRoot("span", () => <span>MMMMMMMMMMMMMMMMMMMM</span>);
    this.tail.append(probe.el, wide.el);
    const height = probe.el.getBoundingClientRect().height;
    const width = wide.el.getBoundingClientRect().width / probeCells;
    probe.dispose();
    wide.dispose();
    if (height > 0) {
      this.set({ lineHeight: `${height}px` });
      this.cell = { w: width, h: height };
      this.unit = width / this.font;
      this.rowFitted = true;
    }
  }

  /**
   * Sizes the terminal view's font so the pane's whole width fits the panel,
   * the way herdr shows it, and again whenever the panel is resized. It fits
   * the width the panel asks for: when the window gives it less (page zoom,
   * a narrow window), the text keeps its size and the screen scrolls
   * sideways. The user's zoom then scales the fitted size; zoomed past the
   * fit, the screen scrolls sideways too. The log view keeps the normal size
   * and wraps instead.
   */
  private fitFont(): void {
    let font = baseFont;
    if (this.view === "terminal") {
      if (this.cols && this.unit) {
        const cs = getComputedStyle(this.tail);
        const cut = Math.max(0, this.want.offsetWidth - this.el.offsetWidth);
        const room =
          this.tail.clientWidth + cut - Number.parseFloat(cs.paddingLeft) - Number.parseFloat(cs.paddingRight) - 1;
        // While the panel is dragged, a size that grows is held until it gains
        // half a pixel: each change re-renders the screen, and the text would
        // pump otherwise. A shrink is always taken, and the end of the drag
        // lands the exact fit. `current` is the unzoomed fit, as `this.font`
        // carries the user's zoom.
        font = fitSize(this.font / this.zoom, room / (this.cols * this.unit), baseFont, minFont, this.dragging());
      }
      font = zoomFont(font, this.zoom);
    }
    if (font === this.font) return;
    this.set({ font });
    this.rowFitted = false;
    this.fitRows();
    if (this.stuck) this.tail.scrollTop = this.tail.scrollHeight;
  }

  /**
   * Reads the pane again soon, then keeps reading fast for a moment: the
   * agent redraws a little after it gets the keys or the wheel, and each
   * frame should show as it lands, not a whole poll later.
   */
  private poke(): void {
    this.fastUntil = performance.now() + fastFor;
    if (this.reading) {
      this.again = true;
      return;
    }
    clearTimeout(this.timer);
    this.timer = window.setTimeout(() => void this.tick(), 30);
  }

  private start(): void {
    void this.tick();
  }

  /** Reads and draws the pane; one read at a time, so frames never land out of order. */
  private async tick(): Promise<void> {
    if (this.dead || this.reading) return;
    this.reading = true;
    this.again = false;
    try {
      await this.read();
    } finally {
      this.reading = false;
    }
    if (this.dead) return;
    const term = this.view === "terminal";
    const delay = this.again ? 0 : performance.now() < this.fastUntil ? fastPoll : term ? 250 : 1000;
    clearTimeout(this.timer);
    this.timer = window.setTimeout(() => void this.tick(), delay);
  }

  private async read(): Promise<void> {
    const term = this.view === "terminal";
    const generation = this.generation;
    if (!document.hidden && this.member?.status !== "gone") {
      try {
        const r = await readPane(this.pane, term);
        if (this.dead) return;
        // The view can change while the read is out; its answer is for the other one.
        if (generation !== this.generation) {
          this.again = true;
          return;
        }
        // Colors are fixed when drawn, so a new theme or scheme redraws the same text.
        const pal = readPalette(this.tail);
        const palKey = JSON.stringify(pal);
        if (r) this.truncated = !!r.truncated;
        // Any answer, a 304 too, means the pane reads again, so an old error note goes.
        this.setNote(this.truncated && !term ? "Showing the last 400 lines." : "");
        if (r || palKey !== this.palKey) {
          const palette = palKey === this.palKey ? (this.state().screen.palette ?? pal) : pal;
          this.palKey = palKey;
          this.fitRows();
          this.fitFont();
          this.set({ screen: { text: r?.text ?? this.text, palette } });
          if (this.stuck) this.tail.scrollTop = this.tail.scrollHeight;
        }
      } catch (e) {
        if (this.dead) return;
        if (e instanceof AuthError) store.set({ fatal: e.message });
        else this.setNote(e instanceof Error ? e.message : String(e));
      }
    }
  }

  private setNote(note: string): void {
    if (note === this.note) return;
    this.set({ note });
  }

  async send(): Promise<void> {
    const text = this.input.value;
    if (!text.trim() || this.busy) return;
    this.set({ busy: true });
    const type = this.mode.value === "text" ? "text" : "prompt";
    const ok = await run({ type, pane: this.pane, text });
    if (this.dead) return;
    this.set({ busy: false });
    if (ok) {
      // The box stays editable while the send is out; keep what was typed meanwhile.
      this.input.value = afterSend(text, this.input.value);
      this.stuck = true;
    }
    this.input.focus();
  }
}

function keyLike(e: KeyboardEvent): KeyLike {
  return {
    key: e.key,
    code: e.code,
    ctrlKey: e.ctrlKey,
    altKey: e.altKey,
    shiftKey: e.shiftKey,
    metaKey: e.metaKey,
    isComposing: e.isComposing,
    altGraph: e.getModifierState("AltGraph"),
  };
}

interface Detail {
  key: string;
  term: string;
  value: string;
}
function details(member: Member | null): Detail[] {
  if (!member) return [];
  const rows: [string, string][] = [["Pane", member.pane_id]];
  if (member.tab) rows.push(["Tab", member.tab.label || member.tab.tab_id]);
  if (member.task?.task) rows.push(["Task", member.task.task]);
  if (member.task?.branch) rows.push(["Branch", member.task.branch]);
  if (member.task?.contract) rows.push(["Contract", member.task.contract]);
  if (member.pane?.cwd) rows.push(["Folder", member.pane.cwd]);
  return rows.map(([term, value]) => ({ key: term, term, value }));
}

function PanelHead(props: { member: Member; controller: AgentController }) {
  const controller = props.controller;
  const tools = [
    {
      glyph: icons.focus,
      label: "Focus in herdr",
      run: () => run({ type: "focus", pane: controller.pane }),
      danger: false,
    },
    {
      glyph: icons.play,
      label: "Start an agent in this pane",
      run: () => startAgent(controller.pane, controller.kinds()),
      danger: false,
    },
    { glyph: icons.tag, label: "Rename", run: () => controller.member && renamePane(controller.member), danger: false },
    {
      glyph: icons.split,
      label: "Split right",
      run: () => run({ type: "split", pane: controller.pane, direction: "right" }),
      danger: false,
    },
    {
      glyph: icons.splitDown,
      label: "Split down",
      run: () => run({ type: "split", pane: controller.pane, direction: "down" }),
      danger: false,
    },
    {
      glyph: icons.trash,
      label: "Delete pane",
      run: () => run({ type: "close", pane: controller.pane }),
      danger: true,
    },
  ];
  return (
    <>
      <button class="icon-btn" title="Close panel" aria-label="Close panel" onClick={() => store.go({ pane: "" })}>
        <Icon paths={icons.close} />
      </button>
      <div class="panel-title">
        <h2 title={props.member.title}>{props.member.title}</h2>
        <div class="sub">
          <Pill status={props.member.status} />
          <Show when={props.member.role === "adjutant" || props.member.role === "orchestrator"}>
            <span class={`chip role-${props.member.role}`}>{roleName[props.member.role]}</span>
          </Show>
          <Show when={props.member.agent?.agent}>
            <span class="chip" title={props.member.agent?.display_agent ?? props.member.agent?.agent}>
              {props.member.agent?.display_agent ?? props.member.agent?.agent}
            </span>
          </Show>
        </div>
      </div>
      <div class="panel-tools">
        <For each={controller.readOnly() ? [] : tools} key={(tool) => tool.label}>
          {(tool) => (
            <button
              class={tool.danger ? "icon-btn danger" : "icon-btn"}
              title={tool.label}
              aria-label={tool.label}
              onClick={() => void tool.run()}
            >
              <Icon paths={tool.glyph} />
            </button>
          )}
        </For>
      </div>
    </>
  );
}

function PanelView(props: { controller: AgentController }) {
  const controller = props.controller;
  const state = controller.state;
  const term = memo(() => state().view === "terminal");
  const gone = memo(() => state().member?.status === "gone");
  const zoom = memo(() => (state().zoom === 1 ? "" : ` · ${Math.round(state().zoom * 100)}%`));
  const hint = memo(() =>
    !term() || controller.readOnly()
      ? ""
      : state().typing
        ? `Typing into the pane${zoom()} · click outside to stop`
        : `Click the screen to type${zoom()}`,
  );
  const rows = map(
    () => details(state().member),
    (row) => row,
    { keyed: (row) => row.key },
  );
  const placeholder = memo(() =>
    state().member?.role === "adjutant"
      ? "Talk to the adjutant: it relays to the orchestrator…  (⌘/Ctrl+Enter to send)"
      : state().member?.role === "orchestrator" && state().hasAdjutant
        ? "This route has an adjutant: talk through it. Text here bypasses the message channel."
        : defaultPlaceholder,
  );
  return (
    <aside
      class={["panel", term() && "terminal-view", term() && state().typing && "typing"].filter(Boolean).join(" ")}
      aria-label="Agent"
      ref={(element) => {
        controller.el = element;
      }}
    >
      <div class="panel-head">
        <Show when={state().member}>{(member) => <PanelHead member={member()} controller={controller} />}</Show>
      </div>
      <div class="pane-bar">
        <button
          type="button"
          class="pane-info"
          title="Show or hide the pane's details"
          aria-controls={`meta-${controller.pane}`}
          aria-expanded={state().infoOpen ? "true" : "false"}
          onClick={() => controller.fold(!state().infoOpen)}
        >
          <Icon paths={icons.chevronDown} />
          <span class="pane-info-label">Details</span>
          <span class="pane-info-line">
            {[state().member?.pane_id, state().member?.tab?.label || state().member?.tab?.tab_id]
              .filter(Boolean)
              .join(" · ")}
          </span>
        </button>
        <div class="term-hint">{hint()}</div>
        <div class="view-switch" role="group" aria-label="Pane view">
          <For each={views} key={(view) => view.id}>
            {(view) => (
              <button
                type="button"
                title={view.tip}
                class={view.id === state().view ? "active" : ""}
                aria-pressed={view.id === state().view ? "true" : "false"}
                onClick={() => controller.setView(view.id)}
              >
                <Icon paths={view.glyph} />
                {view.label}
              </button>
            )}
          </For>
        </div>
      </div>
      <dl class="meta" id={`meta-${controller.pane}`} hidden={!state().infoOpen}>
        <For each={rows()} key={(row) => row().key}>
          {(row) => (
            <>
              <dt>{row().term}</dt>
              <dd title={row().value}>{row().value}</dd>
            </>
          )}
        </For>
      </dl>
      <div class="tail-wrap">
        <pre
          class="tail"
          tabindex="0"
          aria-label={term() && !controller.readOnly() ? "Pane screen: press Enter to type into it" : "Pane output"}
          style={{ fontSize: state().font === baseFont ? "" : `${state().font}px`, lineHeight: state().lineHeight }}
          ref={(element) => {
            controller.tail = element;
          }}
          onScroll={() => controller.tailScroll()}
          onMouseUp={() => controller.tailMouse()}
          onKeyDown={(event) => controller.tailKey(event)}
          onWheel={(event) => controller.tailWheel(event)}
        >
          <Show when={state().screen.palette}>
            {(palette) => <AnsiText text={state().screen.text} palette={palette()} />}
          </Show>
        </pre>
        <div class="tail-note">{state().note}</div>
        <textarea
          class="term-input"
          rows="1"
          autocapitalize="off"
          autocomplete="off"
          autocorrect="off"
          aria-label="Type into the pane"
          spellcheck="false"
          disabled={!term() || gone() || controller.readOnly()}
          ref={(element) => {
            controller.termInput = element;
          }}
          onKeyDown={(event) => controller.termKey(event)}
          onInput={(event) => {
            if (!("isComposing" in event && event.isComposing === true)) controller.takeText();
          }}
          onFocus={() => controller.typing(true)}
          onBlur={() => controller.typing(false)}
          onCompositionEnd={() => controller.takeText()}
        />
      </div>
      <Show
        when={!controller.readOnly()}
        fallback={
          <p class="page-note">
            This terminal is read-only here. To send a line to an agent that herdsman started, open its route.
          </p>
        }
      >
        <>
          <div class="keys" role="group" aria-label="Send a key">
            <Icon paths={icons.keyboard} />
            <For each={keySet} key={(key) => key.label}>
              {(key) => (
                <button class="key" title={key.hint} onClick={() => controller.sendKeys(key.keys)}>
                  {key.label}
                </button>
              )}
            </For>
            <span class="key-group" role="group" aria-label="Arrow keys">
              <For each={arrowKeys} key={(key) => key.name}>
                {(key) => (
                  <button
                    class="key arrow"
                    title={`${key.name} arrow`}
                    aria-label={`${key.name} arrow`}
                    onClick={() => controller.sendKeys(key.keys)}
                  >
                    {key.label}
                  </button>
                )}
              </For>
            </span>
            <button
              class="key"
              title="Send other key names, separated by spaces"
              onClick={() => void sendOtherKeys((keys) => controller.sendKeys(keys))}
            >
              Other…
            </button>
          </div>
          <form
            class="composer"
            onSubmit={(event) => {
              event.preventDefault();
              void controller.send();
            }}
          >
            <textarea
              rows="3"
              placeholder={placeholder()}
              spellcheck="true"
              aria-label="Message"
              disabled={gone()}
              ref={(element) => {
                controller.input = element;
              }}
              onKeyDown={(event) => {
                if (event.key === "Enter" && (event.metaKey || event.ctrlKey)) {
                  event.preventDefault();
                  void controller.send();
                }
              }}
            />
            <div class="composer-bar">
              <label class="select">
                <select
                  aria-label="Send as"
                  title="Prompt goes through the agent; Type sends raw text into the pane"
                  ref={(element) => {
                    controller.mode = element;
                  }}
                >
                  <option value="prompt">Prompt</option>
                  <option value="text">Type raw</option>
                </select>
                <Icon paths={icons.chevronDown} />
              </label>
              <span class="grow" />
              <button class="btn primary" type="submit" disabled={state().busy || gone()}>
                <Icon paths={icons.send} />
                Send
              </button>
            </div>
          </form>
        </>
      </Show>
      <div
        class="panel-want"
        aria-hidden="true"
        ref={(element) => {
          controller.want = element;
        }}
      />
    </aside>
  );
}

/**
 * The panel showing, if any: a drag on either column ends its hold and lands
 * its exact fit, and every panel while one loads can end the last page's drag.
 */
let showing: AgentController | null = null;

export function AgentPanel(props: {
  pane: string;
  kinds: () => string[];
  member: Member | null;
  size: { cols: number } | null;
  hasAdjutant?: boolean;
  readOnly?: boolean;
  handle?: (handle: AgentHandle | null) => void;
}) {
  const controller = new AgentController(props.pane, props.kinds, () => props.readOnly ?? false);
  showing = controller;
  effect(() => {
    const member = props.member,
      size = props.size,
      hasAdjutant = props.hasAdjutant ?? false;
    untrack(() => controller.update(member, size, hasAdjutant));
  });
  onCleanup(() => {
    controller.destroy();
    props.handle?.(null);
  });
  const view = <PanelView controller={controller} />;
  controller.mount();
  props.handle?.(controller);
  onCleanup(() => {
    if (showing === controller) showing = null;
  });
  return view;
}
