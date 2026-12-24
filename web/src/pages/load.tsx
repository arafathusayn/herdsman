// What every page shares: one read of the SDK with its loading and failure
// states, and the notice for an action the daemon has no method for yet.
import { onCleanup, Show, signal } from "@reactre/core";
import type { Child } from "@reactre/core/jsx-runtime";

import { Icon } from "../components/icons.tsx";
import { icons } from "../icons.ts";
import { latest } from "../latest.ts";
import { explain, hostIsOlder, notServed } from "../sdk/index.ts";

export interface Loaded<T> {
  data: () => T | undefined;
  error: () => unknown;
  loading: () => boolean;
  reload: () => Promise<void>;
}

/** Reads now and on each `reload`. Only the newest read may change the page. */
export function load<T>(read: () => Promise<T>): Loaded<T> {
  const [data, setData] = signal<T | undefined>(undefined);
  const [error, setError] = signal<unknown>(undefined);
  const [loading, setLoading] = signal(true);
  const reads = latest();
  onCleanup(() => reads.stop());
  const reload = async () => {
    const mine = reads.begin();
    if (!reads.current(mine)) return;
    setLoading(true);
    try {
      const value = await read();
      if (!reads.current(mine)) return;
      setData(() => value);
      setError(undefined);
    } catch (failure) {
      if (!reads.current(mine)) return;
      setError(() => failure);
    }
    // A read the page no longer wants does not clear its loading state.
    if (reads.current(mine)) setLoading(false);
  };
  void reload();
  return { data, error, loading, reload };
}

/** The text of the field an event was bound on. Not for list rows, whose events are delegated. */
export function fieldValue(event: Event): string {
  return (event.currentTarget as HTMLInputElement).value;
}

/**
 * Repeats `run` until the page goes away. A hidden tab runs nothing, and a read
 * still out holds the next one: a slow daemon cannot pile calls up.
 */
export function every(ms: number, run: () => unknown): void {
  let running = false;
  const timer = setInterval(() => {
    if (running || (typeof document !== "undefined" && document.visibilityState !== "visible")) return;
    running = true;
    Promise.resolve()
      .then(run)
      .catch(() => {})
      .finally(() => {
        running = false;
      });
  }, ms);
  onCleanup(() => clearInterval(timer));
}

export function PageFrame(props: { title: string; lead: string; children: Child }) {
  return (
    <section class="page">
      <header class="page-head">
        <h1>{props.title}</h1>
        <p>{props.lead}</p>
      </header>
      {props.children}
    </section>
  );
}

/** Says plainly that the web app cannot do something, and how to do it from a terminal. */
export function NotServed(props: { what: string; terminal?: string }) {
  return (
    <div class="page-note" role="status">
      <strong>{`${props.what} is not available in the web app yet.`}</strong>
      <Show when={props.terminal}>
        <span>
          {"From a terminal: "}
          <code>{props.terminal}</code>
        </span>
      </Show>
    </div>
  );
}

/** Stands in for data that the host has no method for. */
function Missing(props: { what: string }) {
  return (
    <Show when={hostIsOlder()} fallback={<NotServed what={props.what} />}>
      <div class="page-note" role="status">
        <strong>{`${props.what} needs a newer herdsman on this host.`}</strong>
        <span>Update herdsman there, then start herdsman web again.</span>
      </div>
    </Show>
  );
}

export function Failure(props: { error: unknown; what: string; retry?: () => void }) {
  return (
    <Show when={!notServed(props.error)} fallback={<Missing what={props.what} />}>
      <div class="page-note danger" role="alert">
        <strong>{explain(props.error)}</strong>
        <Show when={props.retry}>
          <button class="btn" type="button" onClick={() => props.retry?.()}>
            <Icon paths={icons.refresh} />
            Try again
          </button>
        </Show>
      </div>
    </Show>
  );
}

/** A page's data, or what stands in for it while there is none. */
export function Async<T>(props: { state: Loaded<T>; what: string; children: (data: T) => Child }) {
  return (
    <Show
      when={props.state.data() !== undefined && props.state.error() === undefined}
      fallback={
        <Show
          when={props.state.error() !== undefined}
          fallback={<div class="spinner" role="status" aria-label="Loading" />}
        >
          <Failure error={props.state.error()} what={props.what} retry={() => void props.state.reload()} />
        </Show>
      }
    >
      {props.children(props.state.data() as T)}
    </Show>
  );
}
