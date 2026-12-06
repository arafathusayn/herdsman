// A page may have several reads out at once, and a page may go while one is
// still out: only the newest read may write the page, and a page that went
// takes none of them. The load.tsx pattern, where it can be tested on its own.
export interface Latest {
  /** Start a read, taking the ticket its answer is checked with. */
  begin: () => number;
  /** Whether the read with this ticket may write: it is the newest, and the page is still there. */
  current: (ticket: number) => boolean;
  /** The page went: every read out, and every read after, is refused. */
  stop: () => void;
}

export function latest(): Latest {
  let issued = 0;
  let live = true;
  return {
    begin: () => ++issued,
    current: (ticket) => live && ticket === issued,
    stop: () => {
      live = false;
    },
  };
}
