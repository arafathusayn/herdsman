import { expect, test } from "bun:test";

import {
  forgetPane,
  listArtifacts,
  openArtifact,
  pair,
  pairStatus,
  paneGenerationsSize,
  readPane,
  routeDiff,
  sseParser,
  startSession,
} from "./api.ts";
import { hostIsOlder, noteHostRevision } from "./sdk/index.ts";

test.each([
  ["startSession", () => startSession("t")],
  ["pairStatus", () => pairStatus()],
  ["pair", () => pair("123456")],
])("%s keeps the host's revision", async (_, ask) => {
  const real = globalThis.fetch;
  let answer: object = { status: "none" };
  globalThis.fetch = (() => Promise.resolve(Response.json(answer))) as unknown as typeof fetch;
  try {
    await ask();
    expect(hostIsOlder()).toBe(true);
    answer = { status: "none", revision: 1 };
    await ask();
    expect(hostIsOlder()).toBe(false);
  } finally {
    globalThis.fetch = real;
    noteHostRevision(1);
  }
});

// A read still in flight when its panel closes must not bring back the ETag
// the close dropped: the reopened panel would get a 304 with nothing to show.
test("a late pane read does not undo forgetPane", async () => {
  const sent: (string | null)[] = [];
  let answer: (r: Response) => void = () => {};
  const real = globalThis.fetch;
  globalThis.fetch = ((_: string, init?: RequestInit) => {
    sent.push(new Headers(init?.headers).get("If-None-Match"));
    return new Promise<Response>((resolve) => {
      answer = resolve;
    });
  }) as typeof fetch;
  try {
    const first = readPane("w1:p9");
    forgetPane("w1:p9");
    answer(Response.json({ text: "old", revision: 1 }, { headers: { ETag: '"r1"' } }));
    await first;
    const second = readPane("w1:p9");
    answer(Response.json({ text: "new", revision: 2 }, { headers: { ETag: '"r2"' } }));
    await second;
    expect(sent).toEqual([null, null]);
  } finally {
    globalThis.fetch = real;
  }
});

// forgetPane bumps the generation only to protect reads still out. With none
// out, a kept generation would be a cache entry nothing ever reads or drops.
test("a pane dropped with no read out keeps no generation", () => {
  forgetPane("w1:p8");
  expect(paneGenerationsSize()).toBe(0);
});

test("the event stream parser splits events across chunks and skips pings", () => {
  const got: [string, string][] = [];
  const feed = sseParser((e, d) => got.push([e, d]));
  feed('event: state\ndata: {"a"');
  feed(":1}\n\n: ping\n\n");
  feed("event: entry\r\ndata: one\r\ndata: two\r\n\r\ndata: plain\n\n");
  expect(got).toEqual([
    ["state", '{"a":1}'],
    ["entry", "one\ntwo"],
    ["message", "plain"],
  ]);
});

// The Artifacts tab is a route's: the list and the open both name the route,
// so the server scopes them to that route's workspace folders.
test("artifact requests name the route", async () => {
  const sent: { url: string; body: unknown }[] = [];
  const real = globalThis.fetch;
  globalThis.fetch = ((url: string, init?: RequestInit) => {
    sent.push({ url, body: init?.body ? JSON.parse(String(init.body)) : null });
    return Promise.resolve(
      String(url).includes("/open")
        ? Response.json({ url: "/artifact/c/a.html" })
        : Response.json({ roots: [], artifacts: [] }),
    );
  }) as typeof fetch;
  try {
    await listArtifacts("ra~abc&x");
    await openArtifact("ra~abc&x", "/p", "reports/a.html");
    expect(sent[0]?.url).toEndWith("/api/artifacts?route=ra%7Eabc%26x");
    expect(sent[1]?.body).toEqual({ route: "ra~abc&x", root: "/p", path: "reports/a.html" });
  } finally {
    globalThis.fetch = real;
  }
});

// Alternating window sizes are different reads: a 304 for one window must not
// stand in for the other, which would blank the panel.
test("a pane read's ETag belongs to its line count", async () => {
  const sent: (string | null)[] = [];
  let answer: (r: Response) => void = () => {};
  const real = globalThis.fetch;
  globalThis.fetch = ((_: string, init?: RequestInit) => {
    sent.push(new Headers(init?.headers).get("If-None-Match"));
    return new Promise<Response>((resolve) => {
      answer = resolve;
    });
  }) as typeof fetch;
  try {
    const tall = readPane("w1:p1", false, 400);
    answer(Response.json({ text: "tall", revision: 1 }, { headers: { ETag: '"tall"' } }));
    await tall;
    const short = readPane("w1:p1", false, 300);
    answer(Response.json({ text: "short", revision: 1 }, { headers: { ETag: '"short"' } }));
    await short;
    const tallAgain = readPane("w1:p1", false, 400);
    answer(Response.json({ text: "tall" }, { status: 304 }));
    expect(await tallAgain).toBeNull();
    expect(sent).toEqual([null, null, '"tall"']);
  } finally {
    globalThis.fetch = real;
  }
});

test("forgetPane drops every window size's ETag", async () => {
  const sent: (string | null)[] = [];
  const real = globalThis.fetch;
  globalThis.fetch = ((_: string, init?: RequestInit) => {
    sent.push(new Headers(init?.headers).get("If-None-Match"));
    return Promise.resolve(Response.json({ text: "x", revision: 1 }, { headers: { ETag: '"e"' } }));
  }) as typeof fetch;
  try {
    await readPane("w1:p2", false, 400);
    await readPane("w1:p2", false, 300);
    await readPane("w1:p2", true, 200);
    forgetPane("w1:p2");
    await readPane("w1:p2", false, 400);
    await readPane("w1:p2", false, 300);
    await readPane("w1:p2", true, 200);
    expect(sent).toEqual([null, null, null, null, null, null]);
  } finally {
    globalThis.fetch = real;
  }
});

// A long session visits many routes; the diff cache holds the last few only.
test("the diff cache keeps the last eight routes", async () => {
  const sent: (string | null)[] = [];
  const real = globalThis.fetch;
  globalThis.fetch = (async (url: string, init?: RequestInit) => {
    sent.push(new Headers(init?.headers).get("If-None-Match"));
    const route = new URL(url, "http://x").searchParams.get("route") ?? "";
    return Response.json(
      { sources: [{ id: route, diff: { files: [], patch: "", truncated: false } }] },
      {
        headers: { ETag: `"${route}"` },
      },
    );
  }) as unknown as typeof fetch;
  try {
    for (let i = 0; i < 10; i++) await routeDiff(`r${i}`);
    sent.length = 0;
    // Still cached: the newest eight.
    await routeDiff("r9");
    await routeDiff("r2");
    // Evicted: the two oldest.
    await routeDiff("r0");
    await routeDiff("r1");
    expect(sent).toEqual(['"r9"', '"r2"', null, null]);
  } finally {
    globalThis.fetch = real;
  }
});
