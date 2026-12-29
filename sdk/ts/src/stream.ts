// An async iterator over herdsman's WebSocket stream, as JSON text frames.

import { HerdsmanError } from "./client";
import { trimSlashes } from "./url";

export const JSON_SUBPROTOCOL = "herdsman.json";
export const SESSION_SUBPROTOCOL_PREFIX = "herdsman.session.";

const STREAM_PATH = "/rpc/herdsman.daemon.v1.EventService/Stream";
const DEFAULT_MAX_QUEUED = 1024;
const DEFAULT_MAX_OUTBOUND = 1024;
const CLOSE_NORMAL = 1000;
const CLOSE_INVALID_DATA = 1007;
const CLOSE_POLICY = 1008;

/** The part of the standard WebSocket this module uses. */
export interface WebSocketLike {
  readonly protocol: string;
  onopen: ((event: never) => void) | null;
  onmessage: ((event: { data: unknown }) => void) | null;
  onerror: ((event: never) => void) | null;
  onclose: ((event: { code: number; reason: string }) => void) | null;
  send(data: string): void;
  close(code?: number): void;
}

export interface StreamOptions {
  /** The server's origin and any path before `/rpc`; http maps to ws. */
  baseUrl: string;
  /** Replaces the global WebSocket. */
  webSocket?: (url: string, protocols: string[]) => WebSocketLike;
  /**
   * A paired browser's device secret. A browser cannot set headers on an
   * upgrade, so the secret travels as an offered subprotocol, which stays out
   * of the URL. The server never selects it.
   */
  session?: string;
  signal?: AbortSignal;
  /** Unread frames to hold before the stream fails; default 1024. Must be non-negative and finite. */
  maxQueued?: number;
  /**
   * Frames sent before the socket opens to hold before the stream fails;
   * default 1024. Bounds startup buffering on its own, so a receive limit of
   * zero still lets the first send through. Must be non-negative and finite.
   */
  maxOutbound?: number;
}

/** One connection: send frames, and `for await` the ones that arrive. */
export interface FrameStream<Out, In> extends AsyncIterableIterator<In> {
  send(frame: Out): void;
  close(): void;
}

type Pending<In> = { resolve: (result: IteratorResult<In>) => void; reject: (error: unknown) => void };

const finished = { done: true, value: undefined } as const;

/** Opens the stream. The first frames may be sent before the socket opens. */
export function openStream<Out, In>(options: StreamOptions): FrameStream<Out, In> {
  const maxQueued = options.maxQueued ?? DEFAULT_MAX_QUEUED;
  if (!Number.isFinite(maxQueued) || maxQueued < 0) {
    throw new HerdsmanError("invalid_argument", `maxQueued must be a non-negative finite number: ${maxQueued}`);
  }
  const maxOutbound = options.maxOutbound ?? DEFAULT_MAX_OUTBOUND;
  if (!Number.isFinite(maxOutbound) || maxOutbound < 0) {
    throw new HerdsmanError("invalid_argument", `maxOutbound must be a non-negative finite number: ${maxOutbound}`);
  }
  const url = trimSlashes(options.baseUrl).replace(/^http/i, "ws") + STREAM_PATH;
  const dial = options.webSocket ?? ((target, protocols) => new WebSocket(target, protocols) as unknown as WebSocketLike);

  const frames: In[] = [];
  // Frames sent before the open, oldest first, bounded by `maxOutbound`: nothing
  // pops this queue before the flush, so its length is all there is to bound.
  const unsent: string[] = [];
  // Reads that came before their frames, oldest first.
  const readers: Pending<In>[] = [];
  let opened = false;
  let ended = false;
  let failure: HerdsmanError | undefined;

  const socket = dial(url, options.session ? [JSON_SUBPROTOCOL, SESSION_SUBPROTOCOL_PREFIX + options.session] : [JSON_SUBPROTOCOL]);

  // After this, no event changes the stream. Queued frames stay readable.
  const finish = (error?: HerdsmanError, closeCode?: number) => {
    if (ended) return;
    ended = true;
    failure = error;
    options.signal?.removeEventListener("abort", onAbort);
    if (closeCode !== undefined) socket.close(closeCode);
    for (const waiting of readers.splice(0)) {
      if (error === undefined) waiting.resolve(finished);
      else waiting.reject(error);
    }
  };

  const onAbort = () => finish(new HerdsmanError("canceled", "the stream was canceled"), CLOSE_NORMAL);

  socket.onopen = () => {
    if (ended) return;
    if (socket.protocol !== JSON_SUBPROTOCOL) {
      finish(new HerdsmanError("unavailable", `the server chose subprotocol "${socket.protocol}"`), CLOSE_POLICY);
      return;
    }
    opened = true;
    for (const data of unsent) socket.send(data);
    unsent.length = 0;
  };

  // The read queue's head index: a pop is O(1), and the array empties once the
  // head passes its middle.
  let head = 0;

  socket.onmessage = ({ data }) => {
    if (ended) return;
    let frame: In;
    try {
      if (typeof data !== "string") throw new TypeError("binary frame");
      frame = JSON.parse(data) as In;
    } catch {
      finish(new HerdsmanError("internal", "the server sent a frame that is not JSON text"), CLOSE_INVALID_DATA);
      return;
    }
    const waiting = readers.shift();
    if (waiting !== undefined) {
      waiting.resolve({ done: false, value: frame });
      return;
    }
    if (frames.length - head >= maxQueued) {
      finish(new HerdsmanError("resource_exhausted", `more than ${maxQueued} frames unread`), CLOSE_POLICY);
      return;
    }
    frames.push(frame);
  };

  socket.onerror = () => finish(new HerdsmanError("unavailable", "the connection failed"));

  socket.onclose = ({ code, reason }) => {
    finish(code === CLOSE_NORMAL ? undefined : new HerdsmanError("unavailable", `the connection closed: ${code} ${reason}`));
  };

  if (options.signal?.aborted) onAbort();
  else options.signal?.addEventListener("abort", onAbort, { once: true });

  const close = () => finish(undefined, CLOSE_NORMAL);

  return {
    send(frame) {
      if (ended) throw failure ?? new HerdsmanError("failed_precondition", "the stream is closed");
      if (!opened && unsent.length >= maxOutbound) {
        throw new HerdsmanError("resource_exhausted", `more than ${maxOutbound} frames unsent before the open`);
      }
      const data = JSON.stringify(frame);
      if (opened) socket.send(data);
      else unsent.push(data);
    },
    close,
    next() {
      const frame = frames[head];
      if (frame !== undefined) {
        head++;
        // Past half the array, compacting keeps the head from running away.
        if (head > 64 && head * 2 > frames.length) {
          frames.splice(0, head);
          head = 0;
        }
        return Promise.resolve({ done: false, value: frame });
      }
      if (ended) return failure === undefined ? Promise.resolve(finished) : Promise.reject(failure);
      return new Promise((resolve, reject) => {
        readers.push({ resolve, reject });
      });
    },
    return() {
      close();
      frames.length = 0;
      head = 0;
      return Promise.resolve(finished);
    },
    [Symbol.asyncIterator]() {
      return this;
    },
  };
}
