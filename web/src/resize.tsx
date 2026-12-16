// Draggable widths: the agent panel at its left edge and the sidebar at its
// right edge, each kept for next time.
import { onCleanup, signal } from "@reactre/core";

/** One resizable column: where its width lives and how far it may go. */
export interface Edge {
  /** The localStorage key of the dragged width. */
  key: string;
  /** The CSS variable on the root that holds it; the stylesheet has the default. */
  prop: string;
  /** Which side of the column the handle sits on. */
  side: "left" | "right";
  min: number;
  max: () => number;
  label: string;
}

/** The main column keeps at least this much room. */
const mainRoom = 360;
const step = 32;
/** The widest the sidebar may be dragged. */
const navMax = 480;
/** The sidebar's width until the user drags it: the stylesheet's fallback. */
const navDefault = 248;
/** Below this the stylesheet lays the sidebar over the page, with no drag. */
const overlay = 860;

export const panelEdge: Edge = {
  key: "herdsman.panel-width",
  prop: "--panel-w",
  side: "left",
  min: 340,
  max: () => room(window.innerWidth, navWanted(), Number.POSITIVE_INFINITY, panelShown()).panel,
  label: "Resize the panel",
};

export const navEdge: Edge = {
  key: "herdsman.nav-width",
  prop: "--nav-size",
  side: "right",
  min: 180,
  // The sidebar's cap, not its current width: the room the panel's floor
  // leaves. The panel's width is no part of the sidebar's room, so it is 0.
  max: () => room(window.innerWidth, Number.POSITIVE_INFINITY, 0, panelShown()).nav,
  label: "Resize the sidebar",
};

/** The widths the user picked, kept for this page; storage holds them across reloads. */
const picks = new Map<Edge, number | null>([
  [panelEdge, null],
  [navEdge, null],
]);

/** The widths and flags a handle's limit reads: the picks, not the pixels they were laid out at. */
const navWanted = (): number => (navShown() ? (picks.get(navEdge) ?? navDefault) : 0);
const navShown = (): boolean => !document.body.classList.contains("nav-collapsed");
const panelShown = (): boolean => document.body.classList.contains("has-panel");

/**
 * A stored or asked-for width between min and the room there is; a window too
 * small for both still leaves min.
 */
export function clampWidth(w: number, max: number, min = panelEdge.min): number {
  return Math.min(Math.max(w, min), Math.max(min, max));
}

/**
 * The widths both columns can have side by side: the sidebar's own width, its
 * floor at least, decides the room the panel has; the panel then decides the
 * room left for the sidebar, down to the panel's floor. One formula serves the
 * handles' limits and the layout, so the two cannot drift.
 */
export function room(w: number, nav: number, panel: number, shown: boolean): { nav: number; panel: number } {
  // A collapsed sidebar is zero on purpose: only a width the user can see is
  // held to the sidebar's floor.
  const navIn = nav > 0 ? clampWidth(nav, navMax, navEdge.min) : 0;
  const panelFit = panel > 0 ? clampWidth(panel, w - navIn - mainRoom, panelEdge.min) : 0;
  // A collapsed sidebar is zero on purpose (navIn above): the helper's next
  // caller must not be handed a floor it cannot see.
  const navFit =
    navIn === 0 ? 0 : clampWidth(navIn, Math.min(navMax, w - (shown ? panelEdge.min : 0) - mainRoom), navEdge.min);
  return { nav: navFit, panel: panelFit };
}

/**
 * The widths both columns can have side by side: the panel takes what it asks
 * for, the sidebar keeps the rest of the room down to its own minimum, and
 * the panel gives back what the narrower sidebar no longer leaves. A window
 * too small for both floors still leaves them, and the main column scrolls.
 */
export function fitWidths(w: number, nav: number, panel: number, shown: boolean): { nav: number; panel: number } {
  return room(w, nav, panel, shown);
}

function setWidth(e: Edge, w: number): void {
  const style = document.documentElement.style;
  const next = `${Math.round(w)}px`;
  // A drag repeats a width it already has most frames: the write would only
  // cost a style pass.
  if (style.getPropertyValue(e.prop) === next) return;
  style.setProperty(e.prop, next);
}

function saveWidth(e: Edge, w: number | null): void {
  try {
    if (w === null) localStorage.removeItem(e.key);
    else localStorage.setItem(e.key, String(Math.round(w)));
  } catch {
    // The width lasts for this page only.
  }
}

/** A stored width, or null for none and for anything that is not a width. */
function storedPick(e: Edge): number | null {
  try {
    const w = Number(localStorage.getItem(e.key));
    return Number.isFinite(w) && w > 0 ? w : null;
  } catch {
    return null;
  }
}

/**
 * Lays both columns out for the window's width: the picked widths, narrowed
 * until they fit beside the main column. Every path that changes one of them
 * (load, a window resize, either drag, the panel opening or closing, the
 * sidebar collapsing) runs this, so the order they happen in cannot matter.
 * The picks stay as the user set them; only the applied widths shrink.
 */
export function reapplyWidths(): void {
  const w = window.innerWidth;
  // The overlay layout owns the width below this, and a stored pick applies
  // again once the window is wide enough for the columns.
  if (!Number.isFinite(w) || w <= overlay) return;
  const collapsed = document.body.classList.contains("nav-collapsed");
  const shown = document.body.classList.contains("has-panel");
  const panelPick = picks.get(panelEdge) ?? null;
  const navPick = picks.get(navEdge) ?? null;
  // Without a pick the panel keeps the stylesheet's default, which follows the
  // window by itself; pinning it here would freeze the default at this width.
  // Its fitted width is then unused, so pass 0 and never read its layout.
  const fit = fitWidths(w, collapsed ? 0 : (navPick ?? navDefault), panelPick ?? 0, shown);
  if (panelPick !== null) setWidth(panelEdge, fit.panel);
  if (!collapsed) setWidth(navEdge, fit.nav);
}

/** A window resize re-lays the columns out; one listener serves every load. */
const onResize = (): void => {
  // A drag under the pointer owns both widths until it ends.
  if (document.body.classList.contains("resizing")) return;
  reapplyWidths();
};
let watching = false;

/**
 * What a drag tells whoever holds state fitted to a column's width (the
 * terminal view's font and screen): `onDragHold` before `.resizing` is added
 * (the callee reads that class to tell a drag from a plain resize), asked
 * whether it took the Log screen's hold (the callee puts `tail-held` on the
 * body itself, which freezes the screen's size), so the state it saves is the
 * one the reader had; `onDragSettled` once the widths are final and both classes
 * are gone, so a fit taken during the drag (held, or measured against a width
 * that has since moved) is redone against the width the drag settled on. The
 * last listener registered is the one the drag reaches; one panel shows at a
 * time.
 */
let dragHold = (_panel: boolean): boolean => false;
let dragSettled = (): void => {};
export function onDragHold(fn: (panel: boolean) => boolean): () => void {
  dragHold = fn;
  return () => {
    if (dragHold === fn) dragHold = (_panel: boolean): boolean => false;
  };
}
export function onDragSettled(fn: () => void): () => void {
  dragSettled = fn;
  return () => {
    if (dragSettled === fn) dragSettled = () => {};
  };
}

/**
 * A drag is under way in this page, and how to end it without writing any
 * width it queued: a reset forgets every width, so a drag still holding one
 * must not lay it out or pick it after the reset ran.
 */
let dragging = (): void => {};

/** Forgets the listeners, the active drag and the picks: the next page hands out fresh ones. */
export function resetWidths(): void {
  if (watching) {
    window.removeEventListener?.("resize", onResize);
    watching = false;
  }
  dragging();
  // A page without a document (a test of the pure arithmetic) holds no drag.
  (document as Document | undefined)?.body?.classList?.remove("resizing");
  picks.set(panelEdge, null);
  picks.set(navEdge, null);
}

/** Puts back the widths the user last dragged the panel and the sidebar to. */
export function loadWidths(): void {
  picks.set(panelEdge, storedPick(panelEdge));
  picks.set(navEdge, storedPick(navEdge));
  reapplyWidths();
  // A reload in the same page and a test call both leave exactly one.
  if (!watching) {
    watching = true;
    window.addEventListener("resize", onResize);
  }
}

/** A width a handle was dragged or stepped to: kept for this page and laid out with the other column. */
export function dragWidth(e: Edge, w: number, max = e.max()): number {
  const c = clampWidth(w, max, e.min);
  picks.set(e, c);
  reapplyWidths();
  return c;
}

export function panelResizer(panel: HTMLElement): HTMLElement {
  return resizer(panel, panelEdge);
}

export function navResizer(nav: HTMLElement): HTMLElement {
  return resizer(nav, navEdge);
}

/**
 * A handle on a column's edge: drag it, or focus it and use the arrow keys;
 * a double click goes back to the default width.
 */
function resizer(col: HTMLElement, e: Edge): HTMLElement {
  const [width, setWidthValue] = signal<number | null>(null);
  let handle!: HTMLDivElement;
  let stopDrag = (): void => {};
  // A frame a drag has queued, so anything that ends the drag early (a reset,
  // a double click, a lost capture) can take it back.
  let dropFrame = (): void => {};
  onCleanup(() => stopDrag());
  // A drag reads the room once, at pointerdown: a layout per pointermove would
  // stall it. The keyboard and double click read it each time.
  const apply = (w: number, max = e.max()): number => {
    const c = dragWidth(e, w, max);
    setWidthValue(Math.round(c));
    return c;
  };
  // The arrow toward the column's free side widens it.
  const grow = e.side === "left" ? "ArrowLeft" : "ArrowRight";
  const shrink = e.side === "left" ? "ArrowRight" : "ArrowLeft";
  return (
    <div
      class={`col-resize ${e.side}`}
      role="separator"
      tabindex="0"
      aria-orientation="vertical"
      aria-label={e.label}
      title="Drag to resize · double-click for the default width"
      aria-valuenow={width()}
      ref={(element) => {
        handle = element;
      }}
      onPointerDown={(ev) => {
        if (ev.button !== 0) return;
        ev.preventDefault();
        stopDrag();
        handle.setPointerCapture(ev.pointerId);
        const pointer = ev.pointerId;
        const r = col.getBoundingClientRect();
        const max = e.max();
        let w = r.width;
        // Where the pointer is now, and the frame that will lay the columns
        // out at it: a mouse can report many moves in one frame, and each
        // would cost a layout of its own.
        let at = ev.clientX;
        let frame = 0;
        let moved = false;
        const settle = (): void => {
          frame = 0;
          if (!moved) return;
          moved = false;
          w = apply(e.side === "left" ? r.right - at : at - r.left, max);
        };
        const flush = (): void => {
          cancelFrame();
          settle();
        };
        // A double click takes back the queued move without laying it out: the
        // reset it starts is the width the user asked for, not the drag's.
        const cancelFrame = (): void => {
          if (frame) {
            cancelAnimationFrame(frame);
            frame = 0;
          }
        };
        const detach = (): void => {
          handle.removeEventListener("pointermove", move);
          handle.removeEventListener("pointerup", up);
          handle.removeEventListener("pointercancel", up);
          handle.removeEventListener("lostpointercapture", up);
        };
        // A drag's end, shared by the pointer's last event and a reset: the
        // listeners come off (a late move lays nothing out, a late up saves
        // nothing), the class goes, and the handle is nobody's drag again.
        const end = (): void => {
          detach();
          try {
            handle.releasePointerCapture?.(pointer);
          } catch {
            // No capture to release.
          }
          document.body.classList.remove("resizing");
          // The body's hold is the panel's to take; the drag ends it here so
          // a reset, a cancel and an up all leave the screen unheld.
          document.body.classList.remove("tail-held");
          stopDrag = () => {};
          dragging = () => {};
          dropFrame = () => {};
        };
        const cancel = (): void => {
          cancelFrame();
          moved = false;
          end();
          // No fit is owed: resetWidths, which called this, nulls the picks next.
          // A reset still ends the drag: the hold the pointerdown took (the
          // reader's place on the Log screen) is put back, as on an up.
          dragSettled();
        };
        dragHold(e === panelEdge);
        document.body.classList.add("resizing");
        const move = (m: PointerEvent): void => {
          at = m.clientX;
          moved = true;
          if (!frame) frame = requestAnimationFrame(settle);
        };
        const up = (): void => {
          flush();
          saveWidth(e, w);
          end();
          // The drag's last width is final now: anything fitted to a column's
          // width during it (the terminal's font) fits again.
          dragSettled();
        };
        stopDrag = up;
        dragging = cancel;
        dropFrame = cancelFrame;
        handle.addEventListener("pointermove", move);
        handle.addEventListener("pointerup", up);
        handle.addEventListener("pointercancel", up);
        handle.addEventListener("lostpointercapture", up);
      }}
      onKeyDown={(k) => {
        const d = k.key === grow ? step : k.key === shrink ? -step : 0;
        if (!d) return;
        k.preventDefault();
        saveWidth(e, apply(col.getBoundingClientRect().width + d));
      }}
      onDblClick={() => {
        dropFrame();
        document.documentElement.style.removeProperty(e.prop);
        picks.set(e, null);
        setWidthValue(null);
        saveWidth(e, null);
        reapplyWidths();
      }}
    />
  ) as HTMLDivElement;
}
