import { expect, test } from "bun:test";

import { startChannelPoll } from "./channel-poll.ts";
import type { Channel } from "./types.ts";

const channel = (over: Partial<Channel> = {}): Channel => ({
  configured: true,
  approved: true,
  pending: false,
  peers: [],
  health: [],
  health_after: 90,
  flags: [],
  holds: [],
  boxes: [],
  messages: [],
  alerts: [],
  ...over,
});

const settle = () => new Promise((r) => setTimeout(r, 0));

// A manual clock: the test decides when the next read runs.
function clock() {
  const waits: { run: () => void; ms: number }[] = [];
  return {
    waits,
    schedule: (run: () => void, ms: number) => {
      waits.push({ run, ms });
      return waits.length as unknown as ReturnType<typeof setTimeout>;
    },
    cancel: (handle: ReturnType<typeof setTimeout>) => {
      // The handle is the spot in the wait list; a cancelled wait is dropped.
      const at = Number(handle as unknown as number) - 1;
      if (waits[at]) waits[at] = undefined as unknown as { run: () => void; ms: number };
    },
    next: () => waits.filter(Boolean).at(-1),
  };
}

test("an unchanged channel is not written to the store", async () => {
  let current: Channel | null = channel();
  const written: Channel[] = [];
  const c = clock();
  const poll = startChannelPoll({
    read: async () => JSON.parse(JSON.stringify(channel())) as Channel,
    current: () => current,
    write: (next) => {
      written.push(next);
      current = next;
    },
    every: () => 1000,
    schedule: c.schedule,
    cancel: c.cancel,
    visible: () => true,
  });
  poll.start();
  await settle();
  expect(written).toEqual([]);
  poll.stop();
});

test("a changed payload reaches the store and the next wait follows it", async () => {
  let current: Channel | null = channel();
  const written: Channel[] = [];
  const c = clock();
  const poll = startChannelPoll({
    read: async () => channel({ pending: true }),
    current: () => current,
    write: (next) => {
      written.push(next);
      current = next;
    },
    every: (channel) => (channel?.configured ? 2500 : 30000),
    schedule: c.schedule,
    cancel: c.cancel,
    visible: () => true,
  });
  poll.start();
  await settle();
  expect(written).toHaveLength(1);
  expect(c.next()?.ms).toBe(2500);
  poll.stop();
});

test("a hidden tab reads nothing and still schedules the next look", async () => {
  let hidden = true;
  let reads = 0;
  const c = clock();
  const poll = startChannelPoll({
    read: async () => {
      reads++;
      return channel();
    },
    current: () => null,
    write: () => {},
    every: () => 10000,
    schedule: c.schedule,
    cancel: c.cancel,
    visible: () => !hidden,
  });
  poll.start();
  await settle();
  expect(reads).toBe(0);
  expect(c.next()?.ms).toBe(10000);
  hidden = false;
  c.next()?.run();
  await settle();
  expect(reads).toBe(1);
  poll.stop();
});

test("a failing read changes nothing and keeps polling", async () => {
  let reads = 0;
  const written: Channel[] = [];
  const c = clock();
  const poll = startChannelPoll({
    read: async () => {
      reads++;
      throw new Error("offline");
    },
    current: () => null,
    write: (next) => written.push(next),
    every: () => 30000,
    schedule: c.schedule,
    cancel: c.cancel,
    visible: () => true,
  });
  poll.start();
  await settle();
  expect(reads).toBe(1);
  expect(written).toEqual([]);
  expect(c.next()?.ms).toBe(30000);
  poll.stop();
});

test("a stopped poll schedules nothing more", async () => {
  const c = clock();
  const poll = startChannelPoll({
    read: async () => channel(),
    current: () => null,
    write: () => {},
    every: () => 1000,
    schedule: c.schedule,
    cancel: c.cancel,
    visible: () => true,
  });
  poll.start();
  await settle();
  poll.stop();
  expect(c.next()).toBeUndefined();
});

test("a read still out does not start a second one", async () => {
  let reads = 0;
  let finish: () => void = () => {};
  const c = clock();
  const poll = startChannelPoll({
    read: () => {
      reads++;
      return new Promise<Channel>((resolve) => {
        finish = () => resolve(channel());
      });
    },
    current: () => null,
    write: () => {},
    every: () => 1000,
    schedule: c.schedule,
    cancel: c.cancel,
    visible: () => true,
  });
  poll.start();
  void poll.poll();
  expect(reads).toBe(1);
  finish();
  await settle();
  poll.stop();
});

test("showing the tab again reads at once", async () => {
  let hidden = true;
  let reads = 0;
  let fire: () => void = () => {};
  const poll = startChannelPoll({
    read: async () => {
      reads++;
      return channel();
    },
    current: () => null,
    write: () => {},
    every: () => 30000,
    schedule: () => 0 as unknown as ReturnType<typeof setTimeout>,
    cancel: () => {},
    visible: () => !hidden,
    onVisible: (run) => {
      fire = run;
      return () => {};
    },
  });
  poll.start();
  await settle();
  expect(reads).toBe(0);
  hidden = false;
  fire();
  await settle();
  expect(reads).toBe(1);
  poll.stop();
});
