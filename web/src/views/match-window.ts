// A long search list renders one window of rows; the window follows the box's
// scroll position, so every match is reachable by wheel, scrollbar and touch as
// well as by the arrow keys, and the keyboard cursor can slide it too. The
// unrendered rows above and below stand as two spacers, so the scrollbar still
// spans every match while the DOM holds one window.

import { effect, memo, onCleanup, signal } from "@reactre/core";

/** How many search rows render at once; the count label still names every match. */
export const visibleMatches = 200;

/** The height one match row takes when no layout exists to measure. */
const fallbackRowHeight = 40;

export interface MatchWindow {
  /** The first rendered match. */
  start: () => number;
  /** The height of the space above the rendered rows. */
  top: () => number;
  /** The height of the space below the rendered rows. */
  bottom: () => number;
  /** Follow the scroll position of the list box. */
  follow: (box: HTMLElement) => void;
  /** Attach the list box, measure its rows and align its scroll to the window. */
  attach: (box: HTMLElement) => void;
  /** Slide the window so `index` is rendered (the keyboard cursor calls this). */
  reveal: (index: number) => void;
  /** Start again at the first match, for a new query. */
  reset: () => void;
}

/** The rendered window of a long match list; call it once in the view. */
export function useMatchWindow(count: () => number, cursor?: () => number): MatchWindow {
  const [held, setHeld] = signal(0);
  const [rowHeight, setRowHeight] = signal(fallbackRowHeight);
  const last = memo(() => Math.max(0, count() - visibleMatches));
  const start = memo(() => Math.max(0, Math.min(held(), last())));
  let box: HTMLElement | null = null;
  onCleanup(() => {
    box = null;
  });
  const measure = (element: HTMLElement): number => {
    if (typeof element.querySelector !== "function") return rowHeight();
    const row = element.querySelector<HTMLElement>(".file-row");
    const rect = row?.getBoundingClientRect?.();
    const measured = rect && rect.height > 0 ? rect.height : (row?.offsetHeight ?? 0);
    if (measured > 0 && Math.abs(measured - rowHeight()) > 0.01) setRowHeight(measured);
    return measured > 0 ? measured : rowHeight();
  };
  const raf = (globalThis as unknown as { requestAnimationFrame?: (callback: () => void) => void })
    .requestAnimationFrame;
  const scheduleMeasure = (element: HTMLElement): void => {
    measure(element);
    queueMicrotask(() => {
      if (box === element) measure(element);
    });
    if (raf) {
      raf(() => {
        if (box === element) measure(element);
      });
    }
  };
  const scrollCursor = (element: HTMLElement): void => {
    if (typeof element.querySelector !== "function") return;
    const cursorRow = element.querySelector<HTMLElement>(".file-row.cursor");
    if (!cursorRow || typeof cursorRow.getBoundingClientRect !== "function") return;
    if (typeof element.getBoundingClientRect !== "function") return;
    const boxRect = element.getBoundingClientRect();
    const rowRect = cursorRow.getBoundingClientRect();
    if (boxRect.height <= 0) return;
    if (rowRect.bottom > boxRect.bottom) element.scrollTop += rowRect.bottom - boxRect.bottom;
    else if (rowRect.top < boxRect.top) element.scrollTop -= boxRect.top - rowRect.top;
  };
  const scheduleScrollCursor = (element: HTMLElement): void => {
    queueMicrotask(() => {
      if (box === element) scrollCursor(element);
    });
    if (raf) {
      raf(() => {
        if (box === element) scrollCursor(element);
      });
    }
  };
  const align = (element: HTMLElement): void => {
    const height = measure(element);
    const first = start();
    if (first > 0) element.scrollTop = first * height;
    scrollCursor(element);
  };
  const revealIndex = (index: number): void => {
    const height = box ? measure(box) : rowHeight();
    const shown = start();
    if (index < shown) setHeld(index);
    else if (index >= shown + visibleMatches) setHeld(index - visibleMatches + 1);
    if (box && typeof box.clientHeight === "number" && box.clientHeight > 0) {
      const top = index * height;
      const bottom = top + height;
      if (bottom > box.scrollTop + box.clientHeight) box.scrollTop = bottom - box.clientHeight;
      else if (top < box.scrollTop) box.scrollTop = top;
      scrollCursor(box);
      scheduleScrollCursor(box);
    }
  };
  let previousTotal = count();
  effect(() => {
    const total = count();
    const limit = Math.max(0, total - visibleMatches);
    if (held() > limit) setHeld(limit);
    const index = cursor?.();
    if (total > previousTotal) {
      if (box) scheduleMeasure(box);
      if (index !== undefined && index < total) {
        const windowStart = Math.min(held(), limit);
        if (index < windowStart || index >= windowStart + visibleMatches) revealIndex(index);
      }
    }
    previousTotal = total;
  });
  return {
    start,
    top: () => start() * rowHeight(),
    bottom: () => (last() - start()) * rowHeight(),
    follow: (element) => {
      box = element;
      const height = measure(element);
      const next = Math.max(0, Math.min(Math.floor(element.scrollTop / height), last()));
      if (next !== held()) setHeld(next);
    },
    attach: (element) => {
      box = element;
      align(element);
      queueMicrotask(() => {
        if (box === element) align(element);
      });
      if (raf) {
        raf(() => {
          if (box === element) align(element);
        });
      }
    },
    reveal: revealIndex,
    reset: () => {
      setHeld(0);
      if (box) {
        box.scrollTop = 0;
        scheduleMeasure(box);
      }
    },
  };
}
