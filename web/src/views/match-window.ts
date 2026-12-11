// A long search list renders one window of rows; the window follows the box's
// scroll position, so every match is reachable by wheel, scrollbar and touch as
// well as by the arrow keys, and the keyboard cursor can slide it too. The
// unrendered rows above and below stand as the box's own padding, so the
// scrollbar still spans every match while the DOM holds one window.

import { memo, signal } from "@reactre/core";

/** How many search rows render at once; the count label still names every match. */
export const visibleMatches = 200;

/** The height one match row is assumed to take; a row of drift is harmless. */
const rowHeight = 40;

/** The box's own top and bottom padding (`.file-groups` in app.css). */
const listPadding = 6;

export interface MatchWindow {
  /** The first rendered match. */
  start: () => number;
  /** The list box's style: its padding stands in for the matches not rendered. */
  padding: () => { paddingTop: string; paddingBottom: string };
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
  let box: HTMLElement | null = null;
  return {
    start,
    padding: () => ({
      paddingTop: `${start() * rowHeight + listPadding}px`,
      paddingBottom: `${(last() - start()) * rowHeight + listPadding}px`,
    }),
    follow: (element) => {
      box = element;
      const next = Math.max(0, Math.min(Math.floor(element.scrollTop / rowHeight), last()));
      if (next !== start()) setHeld(next);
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
