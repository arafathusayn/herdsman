// One coarse clock for the relative ages on the page. A push used to refresh
// "3m ago" by chance, whenever it carried a fresh list; with pushes that write
// nothing, the labels need a clock of their own. It steps every half minute,
// only while the tab is visible, and only while something shows an age.
import { onCleanup, signal } from "@reactre/core";

/** How often the clock steps; a minute's label does not need finer. */
export const clockEvery = 30_000;

// The value stands beside a version signal, so a step that changes nothing
// steps nobody, and every label reads the one subscription. While no reader
// holds it, the value is unset: the first reader of each run starts from the
// system clock, and an explicit setClock before that run is kept. The listener
// catches up the moment a hidden tab is shown again, without waiting a step.
let at = -1;
const [version, bump] = signal(0);
let readers = 0;
let timer: ReturnType<typeof setTimeout> | undefined;
let listening = false;

const arm = (): void => {
  if (timer !== undefined || readers === 0) return;
  timer = setTimeout(step, clockEvery);
};

const visible = (): void => {
  // A hidden tab shows nothing new; a shown one needs the time it spent away at once.
  if (typeof document === "undefined" || document.visibilityState === "hidden") return;
  setClock(Date.now());
};

const listen = (): void => {
  // The fake DOM of the tests has no events: there is nothing to listen to, and the timer still steps.
  if (listening || readers === 0 || typeof document === "undefined" || typeof document.addEventListener !== "function")
    return;
  document.addEventListener("visibilitychange", visible);
  listening = true;
};

const unlisten = (): void => {
  if (!listening) return;
  if (typeof document !== "undefined" && typeof document.removeEventListener === "function")
    document.removeEventListener("visibilitychange", visible);
  listening = false;
};

const stop = (): void => {
  if (readers > 0) return;
  at = -1;
  unlisten();
  if (timer === undefined) return;
  clearTimeout(timer);
  timer = undefined;
};

function step(): void {
  timer = undefined;
  // A hidden tab shows nothing new; the first step after it is seen catches up.
  if (typeof document === "undefined" || document.visibilityState !== "hidden") setClock(Date.now());
  arm();
}

/** The clock's last step, in milliseconds: read it inside the memo that formats an age. */
export function clock(): number {
  version();
  return at < 0 ? Date.now() : at;
}

/** Set the clock; every label reading it steps at once. */
export function setClock(now: number): void {
  if (now === at) return;
  at = now;
  bump((n) => n + 1);
}

/**
 * Read the clock, and keep it stepping while this does. Call it from a
 * component: the step and the visibility listener stop when the last reader
 * goes away, so neither outlives the rows that show an age, and a page with no
 * such rows keeps none.
 */
export function useClock(): void {
  if (at < 0) at = Date.now();
  readers++;
  arm();
  listen();
  onCleanup(() => {
    readers--;
    if (readers === 0) stop();
  });
}

/** For tests: forget the readers, timer and listener a previous file left. */
export function resetClock(): void {
  if (timer !== undefined) clearTimeout(timer);
  timer = undefined;
  unlisten();
  readers = 0;
  at = -1;
}
