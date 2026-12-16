// A long search list renders one window of rows; the window follows the box's
// scroll position, so every match is reachable by wheel, scrollbar and touch as
// well as by the arrow keys, and the keyboard cursor can slide it too. The
// unrendered rows above and below stand as two spacers, so the scrollbar still
// spans every match while the DOM holds one window.

import { effect, memo, signal } from "@reactre/core";

/** How many search rows render at once; the count label still names every match. */
export const visibleMatches = 200;

/** The height one match row is assumed to take; a row of drift is harmless. */
const rowHeight = 40;

export interface MatchWindow {
  /** The first rendered match. */
  start: () => number;
  /** The height of the space above the rendered rows. */
  top: () => number;
  /** The height of the space below the rendered rows. */
  bottom: () => number;
  /** Follow the scroll position of the list box. */
  follow: (box: HTMLElement) => void;
  /** Slide the window so `index` is rendered (the keyboard cursor calls this). */
  reveal: (index: number) => void;
  /** Start again at the first match, for a new query. */
  reset: () => void;
}

/** The rendered window of a long match list; call it once in the view. */
export function useMatchWindow(count: () => number): MatchWindow {
  const [held, setHeld] = signal(0);
  const last = memo(() => Math.max(0, count() - visibleMatches));
  const start = memo(() => Math.max(0, Math.min(held(), last())));
  effect(() => {
    const limit = last();
    if (held() > limit) setHeld(limit);
  });
  let box: HTMLElement | null = null;
  return {
    start,
    top: () => start() * rowHeight,
    bottom: () => (last() - start()) * rowHeight,
    follow: (element) => {
      box = element;
      const next = Math.max(0, Math.min(Math.floor(element.scrollTop / rowHeight), last()));
      if (next !== held()) setHeld(next);
    },
    reveal: (index) => {
      const shown = start();
      if (index < shown) setHeld(index);
      else if (index >= shown + visibleMatches) setHeld(index - visibleMatches + 1);
    },
    reset: () => {
      setHeld(0);
      if (box) box.scrollTop = 0;
    },
  };
}
