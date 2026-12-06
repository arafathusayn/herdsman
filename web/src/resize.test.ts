import { expect, test } from "bun:test";

import { clampWidth, navResizer } from "./resize.tsx";
import { type FakeElement, installFakeDocument } from "./test-dom-core.ts";
import { FakeEvent } from "./testdom.ts";

test("the panel width stays between its minimum and the room left", () => {
  expect(clampWidth(200, 900)).toBe(340);
  expect(clampWidth(700, 900)).toBe(700);
  expect(clampWidth(1200, 900)).toBe(900);
  // A window too small for both still leaves the panel its minimum.
  expect(clampWidth(500, 100)).toBe(340);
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

// A drag reads the room there is once: a synchronous layout per pointermove is
// the one cost a drag cannot afford.
test("a drag asks for the room it may use once, at pointerdown", () => {
  installFakeDocument();
  const dom = globalThis as unknown as { window: Record<string, unknown>; document: Record<string, unknown> };
  dom.window = { innerWidth: 1200, addEventListener: () => {}, removeEventListener: () => {} };
  const doc = dom.document;
  doc["body"] = { classList: { add: () => {}, remove: () => {}, contains: () => false } };
  doc["documentElement"] = { style: { setProperty() {}, removeProperty() {} }, dataset: {} };
  let maxCalls = 0;
  doc["querySelector"] = () => {
    maxCalls++;
    return null;
  };
  const col = document.createElement("aside");
  const handle = navResizer(col) as unknown as FakeElement;
  const rect = () => ({
    width: 300,
    left: 0,
    right: 300,
    top: 0,
    bottom: 0,
    height: 0,
    x: 0,
    y: 0,
  });
  col["getBoundingClientRect"] = rect as unknown as () => DOMRect;
  handle["getBoundingClientRect"] = (() => ({
    width: 300,
    left: 0,
    right: 300,
    top: 0,
    bottom: 0,
    height: 0,
    x: 0,
    y: 0,
  })) as unknown as () => DOMRect;
  const capture = handle as unknown as { setPointerCapture: () => void };
  capture.setPointerCapture = () => {};
  const fire = (type: string, extra: Record<string, unknown>): void => {
    const ev = new FakeEvent(type) as unknown as Record<string, unknown>;
    Object.assign(ev, extra);
    handle.dispatchEvent(ev as unknown as FakeEvent);
  };
  fire("pointerdown", { button: 0, pointerId: 1, clientX: 100 });
  fire("pointermove", { clientX: 140 });
  fire("pointermove", { clientX: 180 });
  // One read for the whole drag, not one per move.
  expect(maxCalls).toBeLessThanOrEqual(1);
  fire("pointerup", {});
});
