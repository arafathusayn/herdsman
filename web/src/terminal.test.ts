import { expect, test } from "bun:test";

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
} from "./terminal.ts";

const key = (k: Partial<KeyLike> & { key: string }): KeyLike => ({
  code: "",
  ctrlKey: false,
  altKey: false,
  shiftKey: false,
  metaKey: false,
  ...k,
});

test("keys map to herdr names, raw bytes, or the browser", () => {
  const cases: [KeyLike, boolean, Input | null][] = [
    [key({ key: "a", code: "KeyA" }), true, null],
    [key({ key: "Enter" }), true, { keys: ["enter"] }],
    [key({ key: "Enter", shiftKey: true }), true, { keys: ["shift+enter"] }],
    [key({ key: "Backspace", altKey: true }), true, { keys: ["alt+backspace"] }],
    [key({ key: "Tab", shiftKey: true }), true, { keys: ["shift+tab"] }],
    [key({ key: "Escape" }), true, { keys: ["esc"] }],
    [key({ key: "ArrowLeft", ctrlKey: true, shiftKey: true }), true, { keys: ["ctrl+shift+left"] }],
    [key({ key: "F5" }), true, { keys: ["f5"] }],
    [key({ key: "PageUp" }), true, { text: "\x1b[5~" }],
    [key({ key: "Delete" }), true, { text: "\x1b[3~" }],
    [key({ key: "c", code: "KeyC", ctrlKey: true }), true, { keys: ["ctrl+c"] }],
    [key({ key: "C", code: "KeyC", ctrlKey: true, shiftKey: true }), true, { keys: ["ctrl+c"] }],
    [key({ key: "]", code: "BracketRight", ctrlKey: true }), true, { keys: ["ctrl+]"] }],
    [key({ key: " ", code: "Space", ctrlKey: true }), true, { keys: ["ctrl+space"] }],
    // Option types characters on a Mac; Alt is a modifier elsewhere.
    [key({ key: "∫", code: "KeyB", altKey: true }), true, null],
    [key({ key: "b", code: "KeyB", altKey: true }), false, { keys: ["alt+b"] }],
    [key({ key: "ArrowLeft", altKey: true }), true, { keys: ["alt+left"] }],
    // ⌘ shortcuts, AltGr characters and IME composition stay with the browser.
    [key({ key: "v", code: "KeyV", metaKey: true }), true, null],
    // ⌘ line editing on a Mac, as Terminal.app sends it.
    [key({ key: "Backspace", metaKey: true }), true, { keys: ["ctrl+u"] }],
    [key({ key: "ArrowLeft", metaKey: true }), true, { keys: ["ctrl+a"] }],
    [key({ key: "ArrowRight", metaKey: true }), true, { keys: ["ctrl+e"] }],
    [key({ key: "Backspace", metaKey: true }), false, null],
    [key({ key: "@", code: "KeyQ", ctrlKey: true, altKey: true, altGraph: true }), false, null],
    [key({ key: "Enter", isComposing: true }), true, null],
    // Off a Mac, Ctrl+Shift+B is the sidebar's; plain Ctrl+B stays the pane's.
    [key({ key: "B", code: "KeyB", ctrlKey: true, shiftKey: true }), false, null],
    [key({ key: "b", code: "KeyB", ctrlKey: true }), false, { keys: ["ctrl+b"] }],
    [key({ key: "B", code: "KeyB", ctrlKey: true, shiftKey: true }), true, { keys: ["ctrl+b"] }],
  ];
  for (const [e, mac, want] of cases) expect([e.key, keyInput(e, mac)]).toEqual([e.key, want]);
});

test("typed text uses line feeds", () => {
  expect(typedText("a\r\nb\rc\nd")).toBe("a\nb\nc\nd");
});

test("wheel deltas add up to whole lines, up is positive", () => {
  const w = new WheelLines();
  expect(w.add(-100, 0, 40)).toBe(3);
  expect(w.add(10, 0, 40)).toBe(0);
  expect(w.add(10, 0, 40)).toBe(0);
  expect(w.add(20, 0, 40)).toBe(-1);
  expect(w.add(2, 1, 40)).toBe(-2);
  // A page up, less the 0.18 line still owed downward.
  expect(w.add(-1, 2, 40)).toBe(39);
});

test("the queue sends in order, one at a time, merging what waits", async () => {
  const sent: Input[] = [];
  let release: (ok: boolean) => void = () => {};
  const q = new InputQueue(
    (i) =>
      new Promise((resolve) => {
        sent.push(structuredClone(i));
        release = resolve;
      }),
  );
  q.push({ text: "a" }); // goes at once
  q.push({ text: "b" });
  q.push({ text: "c" });
  q.push({ keys: ["enter"] });
  q.push({ keys: ["up"] });
  q.push({ lines: 3, col: 1, row: 1 });
  q.push({ lines: -1, col: 5, row: 6 });
  expect(sent).toEqual([{ text: "a" }]);
  for (let n = 1; n < 4; n++) {
    release(true);
    await Bun.sleep(0);
  }
  expect(sent).toEqual([{ text: "a" }, { text: "bc" }, { keys: ["enter", "up"] }, { lines: 2, col: 5, row: 6 }]);
  release(true);
  await Bun.sleep(0);
});

test("a failed send drops what queued behind it", async () => {
  const sent: Input[] = [];
  let release: (ok: boolean) => void = () => {};
  const q = new InputQueue(
    (i) =>
      new Promise((resolve) => {
        sent.push(structuredClone(i));
        release = resolve;
      }),
  );
  q.push({ text: "a" });
  q.push({ keys: ["enter"] });
  release(false);
  await Bun.sleep(0);
  q.push({ text: "b" });
  release(true);
  await Bun.sleep(0);
  expect(sent).toEqual([{ text: "a" }, { text: "b" }]);
});

test("⌘ + / − / 0 (Ctrl elsewhere) zoom the terminal view", () => {
  const cases: [KeyLike, boolean, string | null][] = [
    [key({ key: "=", code: "Equal", metaKey: true }), true, "in"],
    [key({ key: "+", code: "Equal", metaKey: true, shiftKey: true }), true, "in"],
    [key({ key: "-", code: "Minus", metaKey: true }), true, "out"],
    [key({ key: "0", code: "Digit0", metaKey: true }), true, "reset"],
    [key({ key: "=", code: "Equal", ctrlKey: true }), false, "in"],
    [key({ key: "-", code: "Minus", ctrlKey: true }), false, "out"],
    // Ctrl on a Mac and ⌘ elsewhere stay the pane's; so does readline's Ctrl+_.
    [key({ key: "-", code: "Minus", ctrlKey: true }), true, null],
    [key({ key: "_", code: "Minus", ctrlKey: true, shiftKey: true }), false, null],
    [key({ key: "=", code: "Equal" }), true, null],
  ];
  for (const [e, mac, want] of cases) expect([e.code, zoomKey(e, mac)]).toEqual([e.code, want]);
  expect([
    nextZoom(1, "in"),
    nextZoom(1, "out"),
    nextZoom(1.25, "reset"),
    nextZoom(3, "in"),
    nextZoom(0.5, "out"),
  ]).toEqual([1.1, 0.9, 1, 3, 0.5]);
});

test("zoom keys follow the typed character on other layouts", () => {
  const cases: [KeyLike, boolean, string | null][] = [
    // German: + is its own key, - sits where / is on US, = is Shift+0.
    [key({ key: "+", code: "BracketRight", metaKey: true }), true, "in"],
    [key({ key: "-", code: "Slash", ctrlKey: true }), false, "out"],
    [key({ key: "=", code: "Digit0", ctrlKey: true, shiftKey: true }), false, "in"],
    // Numpad, and IME composition left alone.
    [key({ key: "+", code: "NumpadAdd", ctrlKey: true }), false, "in"],
    [key({ key: "-", code: "NumpadSubtract", metaKey: true }), true, "out"],
    [key({ key: "0", code: "Numpad0", metaKey: true }), true, "reset"],
    [key({ key: "=", code: "Equal", metaKey: true, isComposing: true }), true, null],
    [key({ key: "=", code: "Equal", metaKey: true, altKey: true }), true, null],
  ];
  for (const [e, mac, want] of cases) expect([e.code, zoomKey(e, mac)]).toEqual([e.code, want]);
});

test("the saved zoom must be a zoom level", () => {
  const store = new Map<string, string>();
  globalThis.localStorage = {
    getItem: (k: string) => store.get(k) ?? null,
    setItem: (k: string, v: string) => void store.set(k, v),
    removeItem: (k: string) => void store.delete(k),
  } as Storage;
  localStorage.setItem("herdsman.term-zoom", "1.25");
  expect(loadZoom()).toBe(1.25);
  localStorage.setItem("herdsman.term-zoom", "7");
  expect(loadZoom()).toBe(1);
  saveZoom(1);
  expect(localStorage.getItem("herdsman.term-zoom")).toBeNull();
});

test("the terminal font shrinks at once and grows only when a half pixel fits", () => {
  // A settled call lands the exact fit, above or below the size it came from.
  expect(fitSize(12, 10.4, 12, 8)).toBeCloseTo(10.4, 6);
  expect(fitSize(8, 10.6, 12, 8)).toBeCloseTo(10.6, 6);
  // The fit is floored to a tenth, never rounded: a size rounded up would
  // overflow the room by its last fraction of a pixel, and the terminal
  // view's scrollbars are hidden.
  expect(fitSize(12, 10.44, 12, 8)).toBeCloseTo(10.4, 6);
  expect(fitSize(12, 10.49, 12, 8)).toBeCloseTo(10.4, 6);
  expect(fitSize(12, 10.399, 12, 8)).toBeCloseTo(10.3, 6);
  // During a drag a size may never sit above the fit: a shrink is taken at
  // once, to the fit itself.
  expect(fitSize(12, 10.4, 12, 8, true)).toBeCloseTo(10.4, 6);
  expect(fitSize(11, 10.2, 12, 8, true)).toBeCloseTo(10.2, 6);
  // A gain under half a pixel holds the size; a bigger one is taken.
  expect(fitSize(10, 10.4, 12, 8, true)).toBe(10);
  expect(fitSize(10, 10.6, 12, 8, true)).toBeCloseTo(10.6, 6);
  // No held or stepped size ever sits above what the pane has room for, and
  // every size it lands is a whole tenth of a pixel.
  for (const ideal of [8.01, 9.49, 9.5, 10.44, 11.99, 12.4]) {
    const size = fitSize(12, ideal, 12, 8, true);
    expect(size).toBeLessThanOrEqual(ideal);
    expect(Math.round(size * 10)).toBeCloseTo(size * 10, 6);
  }
  // The ceiling and floor are the view's own: the log view stays at the base
  // size, a very narrow pane stops at the smallest readable one.
  expect(fitSize(12, 40, 12, 8)).toBe(12);
  expect(fitSize(12, 2, 12, 8)).toBe(8);
});

test("the zoom scales a fit and never rounds it past the room", () => {
  // The fit is what the room allows; the zoom scales it, and the scaled size
  // is floored to a tenth like the fit itself.
  expect(zoomFont(10.4, 1)).toBeCloseTo(10.4, 6);
  expect(zoomFont(10.4, 1.25)).toBeCloseTo(13, 6);
  expect(zoomFont(9.7, 1.5)).toBeCloseTo(14.5, 6);
  expect(zoomFont(10.44, 1)).toBeCloseTo(10.4, 6);
  // Zoomed far in, the room would overflow on purpose (the screen scrolls
  // sideways); zoomed far out, the reader's floor holds.
  expect(zoomFont(12, 3)).toBe(36);
  expect(zoomFont(8, 0.5)).toBe(6);
});

test("no settled panel width leaves a column past its room", () => {
  // A pane whose cells are a little over half its font, so the fit stays above
  // the smallest readable size across 440..640: the fit at width w is w /
  // (cols x unit). The newest fit used to overflow here: rounding up instead
  // of flooring left cols x cell a fraction past the room at many widths.
  const cols = 80;
  const unit = 0.6;
  const room = (w: number) => w - 28; // 12px margins, 16px padding each side in the CSS
  for (let w = 440; w <= 640; w += 4) {
    const fit = fitSize(12, room(w) / (cols * unit), 12, 8);
    expect(cols * unit * fit).toBeLessThanOrEqual(room(w));
    // A zoom out makes the text smaller and still fits.
    expect(cols * unit * zoomFont(fit, 0.9)).toBeLessThanOrEqual(room(w));
  }
});
