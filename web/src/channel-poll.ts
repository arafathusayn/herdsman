// Reads the message channel in the background: unchanged payloads never reach
// the store, and a hidden tab does no reads at all.
import type { Channel } from "./types.ts";

export interface ChannelPollOptions {
  /** One read of /api/messages. */
  read: () => Promise<Channel>;
  /** The channel the app holds now, for the equality guard. */
  current: () => Channel | null;
  /** Hand a changed channel to the store. */
  write: (channel: Channel) => void;
  /** The wait before the next read; a configured channel polls more often. */
  every: (channel: Channel | null) => number;
  /** Whether the page may read now; a hidden tab waits. */
  visible?: () => boolean;
  schedule?: (run: () => void, ms: number) => ReturnType<typeof setTimeout>;
  cancel?: (handle: ReturnType<typeof setTimeout>) => void;
  /** Subscribes to visibility changes, so a tab showing again reads at once. */
  onVisible?: (run: () => void) => () => void;
}

export interface ChannelPoll {
  /** Reads now (unless hidden or a read is out), then schedules the next read. */
  poll: () => Promise<void>;
  /** Starts the first read and the loop. */
  start: () => void;
  /** Stops scheduling further reads. */
  stop: () => void;
}

/** Starts polling; the first read runs when `start` is called. */
export function startChannelPoll(options: ChannelPollOptions): ChannelPoll {
  const visible = options.visible ?? (() => true);
  const schedule = options.schedule ?? ((run, ms) => setTimeout(run, ms));
  const cancel = options.cancel ?? ((handle) => clearTimeout(handle));
  let stopped = false;
  let running = false;
  let timer: ReturnType<typeof setTimeout> | undefined;

  const clear = (): void => {
    if (timer !== undefined) cancel(timer);
    timer = undefined;
  };
  const poll = async (): Promise<void> => {
    if (stopped || running) return;
    clear();
    // A hidden tab reads nothing, and pays nothing: the next tick tries again.
    if (!visible()) {
      timer = schedule(() => void poll(), options.every(options.current()));
      return;
    }
    running = true;
    let channel = options.current();
    try {
      const next = await options.read();
      if (stopped) return;
      // A push of the same channel would fire every view's signal readers for
      // nothing, so only a real change reaches the store.
      if (JSON.stringify(next) !== JSON.stringify(options.current())) options.write(next);
      channel = next;
    } catch {
      // Kept as it was; the next read tries again.
    } finally {
      running = false;
    }
    if (stopped) return;
    clear();
    timer = schedule(() => void poll(), options.every(channel));
  };
  let unsubscribe: (() => void) | undefined;
  return {
    start: () => {
      unsubscribe ??= options.onVisible?.(() => void poll());
      void poll();
    },
    poll,
    stop: () => {
      stopped = true;
      clear();
      unsubscribe?.();
    },
  };
}
