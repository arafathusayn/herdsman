import { afterEach, beforeEach, expect, test } from "bun:test";

import { clock, resetClock, setClock, useClock } from "./clock.ts";
import { mountRoot } from "./components/mount-root.ts";
import { ago } from "./model.ts";
import { type FakeElement, type FakeNode, installFakeDocument } from "./test-dom-core.ts";
import { dump } from "./testdom.ts";

const g = globalThis as unknown as Record<string, unknown>;

const realNow = Date.now;
const realTimeout = globalThis.setTimeout;
const realClear = globalThis.clearTimeout;
let at = 0;
let timers = new Map<number, () => void>();
let nextId = 1;
let cleared: unknown[] = [];
let visListeners = new Set<() => void>();

beforeEach(() => {
  resetClock();
  installFakeDocument();
  at = Date.parse("2026-12-06T00:00:00Z");
  timers = new Map();
  nextId = 1;
  cleared = [];
  visListeners = new Set();
  // The fake document has no events: keep the visibility listener where the test can fire it.
  const doc = g["document"] as Record<string, unknown>;
  doc["visibilityState"] = "visible";
  doc["addEventListener"] = (type: string, fn: () => void) => {
    if (type === "visibilitychange") visListeners.add(fn);
  };
  doc["removeEventListener"] = (type: string, fn: () => void) => {
    if (type === "visibilitychange") visListeners.delete(fn);
  };
  Date.now = () => at;
  // Each test starts the shared clock at its own time.
  setClock(at);
  // The clock's own timer is the only one these tests make: they fire it by hand.
  globalThis.setTimeout = ((fn: () => void) => {
    const id = nextId++;
    timers.set(id, fn);
    return id as unknown as ReturnType<typeof setTimeout>;
  }) as unknown as typeof setTimeout;
  globalThis.clearTimeout = ((id: unknown) => {
    cleared.push(id);
    timers.delete(id as number);
  }) as unknown as typeof clearTimeout;
});
afterEach(() => {
  resetClock();
  Date.now = realNow;
  globalThis.setTimeout = realTimeout;
  globalThis.clearTimeout = realClear;
  delete (g["document"] as Record<string, unknown>)["visibilityState"];
});

/** A label of the sort the Docs and Artifacts rows show beside a name. */
function Label() {
  useClock();
  return <span>{String(clock())}</span>;
}

const text = (n: FakeNode): string => n.textContent;
const step = async (): Promise<void> => {
  const [id, fire] = [...timers][0] ?? [];
  if (fire === undefined) throw new Error("no clock timer was scheduled");
  timers.delete(id!);
  fire();
  await Promise.resolve();
};

test("two labels share one timer, and its step moves them both", async () => {
  const one = mountRoot("span", () => <Label />);
  const two = mountRoot("span", () => <Label />);
  // The first reader arms the clock, and the second joins it.
  expect(timers.size).toBe(1);
  expect(text(one.el as unknown as FakeNode)).toBe(String(at));
  at += 60_000;
  await step();
  expect(text(one.el as unknown as FakeNode)).toBe(String(at));
  expect(text(two.el as unknown as FakeNode)).toBe(String(at));
  one.dispose();
  two.dispose();
});

test("a hidden tab advances nothing, and a visible one catches up", async () => {
  const view = mountRoot("span", () => <Label />);
  const shown = text(view.el as unknown as FakeNode);
  (g["document"] as Record<string, unknown>)["visibilityState"] = "hidden";
  at += 60_000;
  await step();
  expect(text(view.el as unknown as FakeNode)).toBe(shown);
  (g["document"] as Record<string, unknown>)["visibilityState"] = "visible";
  at += 60_000;
  await step();
  expect(text(view.el as unknown as FakeNode)).toBe(String(at));
  view.dispose();
});

test("disposing the last label stops the timer", () => {
  const view = mountRoot("span", () => <Label />);
  expect(timers.size).toBe(1);
  view.dispose();
  expect(cleared).toEqual([1]);
  expect(timers.size).toBe(0);
  // A second label arms it again, and keeps it until it, too, goes.
  const other = mountRoot("span", () => <Label />);
  expect(timers.size).toBe(1);
  other.dispose();
  expect(cleared.length).toBe(2);
});

test("a label shows the clock's value from its first render", () => {
  const view = mountRoot("span", () => <Label />);
  expect(dump(view.el as unknown as FakeElement)).toBe(`<span>${at}</span>`);
  view.dispose();
});

test("a reader that mounts after the last one left starts the clock fresh", () => {
  const first = mountRoot("span", () => <Label />);
  first.dispose();
  // The page sat elsewhere for ten minutes before a list showed an age again.
  at += 600_000;
  const modified = new Date(at - 60_000).toISOString();
  const again = mountRoot("span", () => <Label />);
  expect(clock()).toBe(at);
  expect(text(again.el as unknown as FakeNode)).toBe(String(at));
  expect(ago(modified, clock())).toBe("1m ago");
  again.dispose();
});

test("a clock set before the first reader keeps its value", () => {
  const pinned = at - 5 * 86_400_000;
  setClock(pinned);
  const view = mountRoot("span", () => <Label />);
  expect(clock()).toBe(pinned);
  expect(text(view.el as unknown as FakeNode)).toBe(String(pinned));
  expect(ago(new Date(pinned - 60_000).toISOString(), clock())).toBe("1m ago");
  view.dispose();
});

test("a hidden tab catches up as soon as it is shown again", async () => {
  const view = mountRoot("span", () => <Label />);
  const shown = text(view.el as unknown as FakeNode);
  expect(visListeners.size).toBe(1);
  (g["document"] as Record<string, unknown>)["visibilityState"] = "hidden";
  at += 600_000;
  await step();
  expect(text(view.el as unknown as FakeNode)).toBe(shown);
  (g["document"] as Record<string, unknown>)["visibilityState"] = "visible";
  for (const fn of visListeners) fn();
  expect(text(view.el as unknown as FakeNode)).toBe(String(at));
  expect(ago(new Date(at - 60_000).toISOString(), clock())).toBe("1m ago");
  view.dispose();
});

test("one visibility listener serves many readers and goes with the last", () => {
  const one = mountRoot("span", () => <Label />);
  const two = mountRoot("span", () => <Label />);
  expect(visListeners.size).toBe(1);
  one.dispose();
  expect(visListeners.size).toBe(1);
  two.dispose();
  expect(visListeners.size).toBe(0);
  expect(timers.size).toBe(0);
});
