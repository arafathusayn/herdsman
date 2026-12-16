import { afterAll, afterEach, beforeEach, expect, test } from "bun:test";

import { onCleanup, signal } from "@reactre/core";

import { Icon } from "../components/icons.tsx";
import { icons } from "../icons.ts";
import type { FakeElement, FakeNode } from "../test-dom-core.ts";
import { disposeMounted, mount } from "../test-mount.ts";
import { dispatch, installDom, markup } from "../testdom.ts";
import type { Channel, ChannelMessage } from "../types.ts";

afterEach(disposeMounted);

// The store reads the URL and listens for history changes when it loads,
// writes the URL on go() and batches renders in animation frames.
const g = globalThis as unknown as Record<string, unknown>;
g["location"] ??= { search: "", pathname: "/" };
g["window"] ??= { addEventListener: () => {} };
g["history"] ??= { pushState: () => {}, replaceState: () => {} };
g["requestAnimationFrame"] ??= () => 0;
const { MessagesView, createMessagesState } = await import("./messages.tsx");
const { store } = await import("../store.ts");

const realFetch = globalThis.fetch;
let scrolled: string[] = [];
beforeEach(() => {
  installDom();
  scrolled = [];
  (g["document"] as Record<string, unknown>)["getElementById"] = (id: string) => ({
    scrollIntoView: () => scrolled.push(id),
  });
});
afterEach(() => {
  globalThis.fetch = realFetch;
});

const fake = (n: unknown): FakeElement => n as FakeElement;
const elements = (n: FakeNode): FakeElement[] => n.childNodes.filter((c): c is FakeElement => c.nodeType === 1);
const iconMarkup = (paths: readonly string[], label?: string): string => {
  return dump(mount(() => <Icon paths={paths} {...(label ? { label } : {})} />));
};
const flush = () => new Promise((r) => setTimeout(r, 0));

// Elements and text with attributes sorted; empty text (a slot's anchor) is not content, and adjacent text joins.
const dump = (n: FakeNode): string => {
  if (n.nodeType === 3) return n.textContent;
  if (n.nodeType !== 1) return "";
  const e = fake(n);
  const attrs = e.attributes
    .map((a) => `${a.name}="${a.value}"`)
    .sort()
    .join(" ");
  return `<${e.tagName.toLowerCase()} ${attrs}>${e.childNodes.map(dump).join("")}</${e.tagName.toLowerCase()}>`;
};

const panes = { adjutant: "p1", orchestrator: "" };
const msg = (id: string, over: Partial<ChannelMessage> = {}): ChannelMessage => ({
  id,
  from: "adj",
  to: "orch",
  kind: "brief",
  reply_to: "",
  time: 1700000000,
  state: "ready",
  acknowledged: false,
  ...over,
});
const channel = (messages: ChannelMessage[]): Channel => ({
  configured: true,
  approved: false,
  pending: true,
  peers: [
    { name: "adj", role: "adjutant", pane: "" },
    { name: "orch", role: "orchestrator", pane: "" },
  ],
  health: [
    { name: "courier", age: 12, ok: true },
    { name: "watcher", age: -1, ok: false },
  ],
  health_after: 120,
  flags: ["automation-held", "odd-flag"],
  holds: [
    {
      name: "deploy",
      owners: [
        { by: "ann", reason: "freeze" },
        { by: "bob", reason: "" },
      ],
    },
    { name: "x" },
  ],
  boxes: [
    { name: "orch", orphan: false, counts: { quarantine: 2 }, unacked: 3, claim: "held", suspicious: 0 },
    { name: "adj", orphan: true, counts: {}, unacked: 0, claim: "none", suspicious: 0 },
    { name: "quiet", orphan: false, counts: {}, unacked: 0, claim: "none", suspicious: 0 },
  ],
  messages,
  alerts: [
    { title: "Stuck", body: "The courier <b>stopped</b>" },
    { title: "Late", body: "A reply is overdue" },
  ],
});
const messages = [
  msg("m1"),
  msg("m2", { from: "orch", to: "adj", kind: "result", reply_to: "m1", state: "cur", acknowledged: true }),
  msg("m3", { state: "quarantine", reply_to: "gone" }),
  msg("m4", { state: "new", kind: "question" }),
  msg("m5", { state: "cur" }),
  msg("m6"),
];
// What each open message's body holds: JSON with fields, plain text, an error, still loading.
const bodies: [string, { text?: string; error?: string }][] = [
  ["m1", { text: JSON.stringify({ version: 1, text: "hello <i>", n: 2, why: "because" }) }],
  ["m2", { text: "plain & simple" }],
  ["m5", { error: "cannot read m5 (500)" }],
  ["m6", {}],
];

function createView(read?: Parameters<typeof createMessagesState>[0]) {
  const state = createMessagesState(read);
  const [current, setCurrent] = signal<{ channel: Channel | null; panes: typeof panes }>({ channel: null, panes });
  const el = mount(() => <MessagesView channel={current().channel} panes={current().panes} state={state} />);
  return { el, state, render: (channel: Channel | null, peers: typeof panes) => setCurrent({ channel, panes: peers }) };
}

// Exercise the public expansion and body-read API, including a request still in flight.
const fixtureReader = (_to: string, id: string): Promise<string> => {
  const body = new Map(bodies).get(id);
  if (body?.error) return Promise.reject(new Error(body.error));
  if (body?.text !== undefined) return Promise.resolve(body.text);
  return new Promise(() => {});
};
const open = async (view: ReturnType<typeof createView>, ids: string[]): Promise<void> => {
  for (const id of ids) view.state.toggle(messages.find((message) => message.id === id)!);
  await flush();
};

// The markup of each state. A message's time shows month, day and time
// (1700000000 is not today); both it and its title follow the time zone.
const sent = new Date(1700000000 * 1000);
const stamp = sent.toLocaleString();
const shown = sent.toLocaleString([], { month: "short", day: "numeric", hour: "2-digit", minute: "2-digit" });

const loading = '<div class="messages"><p class="muted">Reading the message channel…</p></div>';
const unconfigured = (): string => markup`
  <div class="messages">
    <div class="empty">
      ${iconMarkup(icons.message)}
      <h2 >No message channel</h2>
      <p >With an adjutant, the user talks to it and it relays to the orchestrator through herdsman messages. Start <code >herdsman web --inbox <private inbox folder></code> (or set <code >HERDSMAN_INBOX</code>) to show them here.</p>
    </div>
  </div>
`;
const failed = markup`
  <div class="messages">
    <div class="empty"><h2 >Cannot read the message channel</h2><p >no inbox <here></p></div>
  </div>
`;
// Fixture text the app itself renders (heartbeat ages), not a style value.
const heartbeatChips =
  '<span class="chip ok" data-tip="Heartbeat 12s ago; down after 120s">Courier up</span>' + // ds-allow-hardcode
  '<span class="chip bad" data-tip="Heartbeat no heartbeat; down after 120s">Watcher down</span>'; // ds-allow-hardcode
const head = (approved: boolean): string => markup`
  <div class="msg-head">
    <div class="msg-pair">
      <button class="msg-peer adjutant" title="Open adjutant pane p1" type="button">
        <span class="msg-role">Adjutant</span>
        <span class="msg-name">adj</span>
      </button>
      ${iconMarkup(icons.arrow)}
      <button class="msg-peer orchestrator" disabled="" title="No orchestrator enrolled" type="button">
        <span class="msg-role">Orchestrator</span>
        <span class="msg-name">orch</span>
      </button>
    </div>
    <div class="msg-chips">
      ${
        approved
          ? '<span class="chip ok" data-tip="The human approved this pair; delivery runs">Pair approved</span>'
          : `<span class="chip warn" data-tip="A registry change waits for the human's approval; delivery is held">Approval pending</span>`
      }
      ${heartbeatChips}
      <span class="chip bad" data-tip="Automation is held until the human releases it">Automation held</span>
      <span class="chip bad" data-tip="Reported by the message channel">odd-flag</span>
      <span class="chip warn" data-tip="Held by ann: freeze; bob">deploy</span>
      <span class="chip warn" data-tip="A hold or resume intent in the channel's state folder">x</span>
      <span class="chip warn">orch: 3 unread · claim held · 2 quarantined</span>
      <span class="chip warn">adj: 0 unread · not enrolled</span>
    </div>
  </div>
`;
const alerts = markup`
  <div class="msg-alerts" role="alert">
    <div class="msg-alert"><strong >Stuck</strong><span >The courier <b>stopped</b></span></div>
    <div class="msg-alert"><strong >Late</strong><span >A reply is overdue</span></div>
  </div>
`;
// A readable message's toggle, and its body when open.
const toggle = (open: boolean): string => markup`
  <button aria-expanded="${String(open)}" class="btn ghost msg-toggle" type="button">
    ${iconMarkup(icons.chevronDown)}${open ? "Hide" : "Show message"}
  </button>
`;
// Each message, newest first, with what follows its meta lines: a toggle and
// body, or a note.
const thread: Record<string, (rest: string) => string> = {
  m6: (rest) => markup`
    <li class="msg left k-brief" id="msg-m6">
      <div class="msg-meta">
        <span class="msg-kind k-brief">Brief</span>
        <span class="msg-route">adj → orch</span>
        <span class="msg-state s-delivered" data-tip="Verified, not yet read">Delivered</span>
        <time title="${stamp}">${shown}</time>
      </div>
      <div class="msg-sub"><code >m6</code></div>
      ${rest}
    </li>
  `,
  m5: (rest) => markup`
    <li class="msg left k-brief" id="msg-m5">
      <div class="msg-meta">
        <span class="msg-kind k-brief">Brief</span>
        <span class="msg-route">adj → orch</span>
        <span class="msg-state s-read" data-tip="Claimed by its reader; intake not recorded yet">Read</span>
        <time title="${stamp}">${shown}</time>
      </div>
      <div class="msg-sub"><code >m5</code></div>
      ${rest}
    </li>
  `,
  m4: (rest) => markup`
    <li class="msg left k-question" id="msg-m4">
      <div class="msg-meta">
        <span class="msg-kind k-question">Question</span>
        <span class="msg-route">adj → orch</span>
        <span class="msg-state s-queued" data-tip="Waiting for the courier to verify it">Queued</span>
        <time title="${stamp}">${shown}</time>
      </div>
      <div class="msg-sub"><code >m4</code></div>
      ${rest}
    </li>
  `,
  m3: (rest) => markup`
    <li class="msg left k-brief quarantined" id="msg-m3">
      <div class="msg-meta">
        <span class="msg-kind k-brief">Brief</span>
        <span class="msg-route">adj → orch</span>
        <span class="msg-state s-quarantined" data-tip="Failed the courier's checks; never trusted">Quarantined</span>
        <time title="${stamp}">${shown}</time>
      </div>
      <div class="msg-sub"><code >m3</code><a class="msg-reply" href="#msg-gone">↩ gone</a></div>
      ${rest}
    </li>
  `,
  m2: (rest) => markup`
    <li class="msg right k-result" id="msg-m2">
      <div class="msg-meta">
        <span class="msg-kind k-result">Result</span>
        <span class="msg-route">orch → adj</span>
        <span class="msg-state s-taken-in" data-tip="The reader recorded it in the route">Taken in</span>
        <time title="${stamp}">${shown}</time>
      </div>
      <div class="msg-sub"><code >m2</code><a class="msg-reply" href="#msg-m1">↩ m1</a></div>
      ${rest}
    </li>
  `,
  m1: (rest) => markup`
    <li class="msg left k-brief" id="msg-m1">
      <div class="msg-meta">
        <span class="msg-kind k-brief">Brief</span>
        <span class="msg-route">adj → orch</span>
        <span class="msg-state s-delivered" data-tip="Verified, not yet read">Delivered</span>
        <time title="${stamp}">${shown}</time>
      </div>
      <div class="msg-sub"><code >m1</code></div>
      ${rest}
    </li>
  `,
};
const queued = '<p class="msg-note">Waiting for the courier to verify it.</p>';
const quarantined =
  '<p class="msg-note">Failed the courier\'s checks. The body is not shown; the sender must send a fresh message.</p>';
// The channel with every message closed, its oldest skip messages left out.
const closed = (skip: number): string => markup`
  <div class="messages">
    ${head(false)}
    ${alerts}
    <ol class="msg-thread">
      ${[
        thread["m6"]!(toggle(false)),
        thread["m5"]!(toggle(false)),
        thread["m4"]!(queued),
        thread["m3"]!(quarantined),
        thread["m2"]!(toggle(false)),
        thread["m1"]!(toggle(false)),
      ]
        .slice(0, 6 - skip)
        .join("")}
    </ol>
  </div>
`;
// The channel with m1, m2, m3, m5 and m6 open: a body each, as loaded (m3 is
// quarantined and stays shut).
const opened = (): string => markup`
  <div class="messages">
    ${head(false)}
    ${alerts}
    <ol class="msg-thread">
      ${thread["m6"]!(toggle(true) + '<div class="msg-body"><p class="muted">Loading…</p></div>')}
      ${thread["m5"]!(toggle(true) + '<div class="msg-body"><p class="error">cannot read m5 (500)</p></div>')}
      ${thread["m4"]!(queued)}
      ${thread["m3"]!(quarantined)}
      ${thread["m2"]!(toggle(true) + '<div class="msg-body"><pre class="msg-text">plain & simple</pre></div>')}
      ${thread["m1"]!(
        toggle(true) +
          markup`
            <div class="msg-body">
              <div >
                <pre class="msg-text">hello <i></pre>
                <dl class="msg-fields"><dt >n</dt><dd >2</dd><dt >why</dt><dd >because</dd></dl>
              </div>
            </div>
          `,
      )}
    </ol>
  </div>
`;

test("every state renders what the h() version did", async () => {
  const cases: [Channel | null, string[], () => string][] = [
    [null, [], () => loading],
    [{ ...channel([]), configured: false }, [], unconfigured],
    [{ ...channel([]), error: "no inbox <here>" }, [], () => failed],
    [
      { ...channel([]), alerts: [], approved: true },
      [],
      () => markup`
        <div class="messages">
          ${head(true)}
          <p class="muted msg-none">No messages yet. The pair's first message is the handshake.</p>
        </div>
      `,
    ],
    [channel(messages), [], () => closed(0)],
    [channel(messages), ["m1", "m2", "m3", "m5", "m6"], opened],
  ];
  for (const [ch, ids, want] of cases) {
    const now = createView(fixtureReader);
    await open(now, ids);
    now.render(ch, panes);
    expect(dump(fake(now.el))).toBe(want());
  }
});

test("one view moves between states and still renders what the h() version did", () => {
  const now = createView();
  const el = now.el;
  const states: [Channel | null, () => string][] = [
    [null, () => loading],
    [channel(messages), () => closed(0)],
    [{ ...channel([]), configured: false }, unconfigured],
    [channel(messages.slice(2)), () => closed(2)],
    [null, () => loading],
  ];
  for (const [ch, want] of states) {
    now.render(ch, panes);
    expect(now.el).toBe(el);
    expect(dump(fake(now.el))).toBe(want());
  }
});

test("the view keeps its messages' nodes across renders", () => {
  const v = createView();
  v.render(channel(messages.slice(0, 2)), panes);
  const thread = elements(fake(v.el)).find((e) => e.className === "msg-thread")!;
  const [m2, m1] = elements(thread);
  v.render(channel(messages.slice(0, 3)), panes);
  const after = elements(thread);
  expect(after.map((e) => e.getAttribute("id"))).toEqual(["msg-m3", "msg-m2", "msg-m1"]);
  expect(after[1]).toBe(m2!);
  expect(after[2]).toBe(m1!);
});

test("a message opens, loads its body once, and its reply link scrolls to the message it answers", async () => {
  let fetched = 0;
  globalThis.fetch = (async () => {
    fetched++;
    return new Response(JSON.stringify({ body: JSON.stringify({ text: "hi", k: "v" }) }));
  }) as unknown as typeof fetch;
  const v = createView();
  const ch = channel(messages.slice(0, 2));
  v.render(ch, panes);
  const thread = elements(fake(v.el)).find((e) => e.className === "msg-thread")!;
  const m1 = elements(thread)[1]!;
  const toggle = elements(m1).find((e) => e.className === "btn ghost msg-toggle")!;
  dispatch(toggle, "click");
  v.render(ch, panes);
  expect(toggle.getAttribute("aria-expanded")).toBe("true");
  expect(dump(elements(m1).at(-1)!)).toBe('<div class="msg-body"><p class="muted">Loading…</p></div>');
  await flush();
  v.render(ch, panes);
  expect(fetched).toBe(1);
  const body = elements(m1).at(-1)!;
  expect(dump(body)).toBe(
    '<div class="msg-body"><div ><pre class="msg-text">hi</pre><dl class="msg-fields"><dt >k</dt><dd >v</dd></dl></div></div>',
  );
  // A render that changes nothing keeps the fields' nodes.
  const dl = elements(elements(body)[0]!)[1]!;
  v.render({ ...ch }, panes);
  expect(elements(elements(elements(m1).at(-1)!)[0]!)[1]).toBe(dl);

  const m2 = elements(thread)[0]!;
  const reply = elements(elements(m2)[1]!)[1]!;
  const e = dispatch(reply, "click");
  expect(e.defaultPrevented).toBe(true);
  expect(scrolled).toEqual(["msg-m1"]);

  dispatch(toggle, "click");
  v.render(ch, panes);
  expect(toggle.getAttribute("aria-expanded")).toBe("false");
  expect(elements(m1).at(-1)).toBe(toggle);
});

test("a peer opens its pane", () => {
  const v = createView();
  v.render(channel([]), panes);
  const pair = elements(elements(fake(v.el))[0]!)[0]!;
  const [adj, orch] = elements(pair).filter((e) => e.tagName === "BUTTON");
  expect(orch!.getAttribute("disabled")).toBe("");
  dispatch(adj!, "click");
  expect(store.app.view.pane).toBe("p1");
});

test("a daemon-owned channel shows the daemon's liveness and its service locks", () => {
  const v = createView();
  v.render(
    {
      ...channel([]),
      health: [{ name: "daemon", age: 3, ok: true }],
      flags: ["courier-lock-stale", "watch-lock-stale"],
      holds: [],
    },
    panes,
  );
  const chips = dump(elements(elements(fake(v.el))[0]!)[1]!);
  // ds-allow-hardcode: fixture text the app itself renders, not a style value
  expect(chips).toContain(
    '<span class="chip ok" data-tip="Heartbeat 3s ago; down after 120s">Daemon up</span>', // ds-allow-hardcode
  );
  expect(chips).not.toContain("Watcher");
  expect(chips).toContain(">Courier lock stale</span>");
  expect(chips).toContain(">Watch lock stale</span>");
});

test("quarantine hides an already cached body and refuses another read", async () => {
  const read: string[] = [];
  const view = createView(async (_to, id) => {
    read.push(id);
    return "verified body";
  });
  const ready = msg("guarded");
  view.render(channel([ready]), panes);
  view.state.toggle(ready);
  await flush();
  expect(view.el.textContent).toContain("verified body");
  const quarantined = { ...ready, state: "quarantine" as const };
  view.render(channel([quarantined]), panes);
  view.state.toggle(quarantined);
  expect(view.el.textContent).not.toContain("verified body");
  expect(read).toEqual(["guarded"]);
});

test("a failed body read retries on reopening and survives a component remount", async () => {
  let calls = 0;
  const state = createMessagesState(async () => {
    if (++calls === 1) throw new Error("offline");
    return "retried body";
  });
  const message = msg("retry");
  const el = mount(() => <MessagesView channel={channel([message])} panes={panes} state={state} />);
  state.toggle(message);
  await flush();
  expect(el.textContent).toContain("offline");
  state.toggle(message);
  state.toggle(message);
  await flush();
  expect(el.textContent).toContain("retried body");
  const remounted = mount(() => <MessagesView channel={channel([message])} panes={panes} state={state} />);
  expect(remounted.textContent).toContain("retried body");
  expect(calls).toBe(2);
});

// A reopened body comes from the cache, so collapsing and showing a message
// again costs no read; only a failed body reads again.
test("reopening a cached body does not read it again, and a failed body still retries", async () => {
  const read: string[] = [];
  const state = createMessagesState(async (_to, id) => {
    read.push(id);
    return `body ${id}`;
  });
  const ready = (id: string): ChannelMessage => msg(id, { state: "ready" });
  state.toggle(ready("cached"));
  await flush();
  state.toggle(ready("cached"));
  state.toggle(ready("cached"));
  await flush();
  expect(read).toEqual(["cached"]);
  expect(state.bodies().get("cached")?.text).toBe("body cached");

  let attempts = 0;
  const retrying = createMessagesState(async (_to, id) => {
    if (++attempts === 1) throw new Error("offline");
    return `body ${id}`;
  });
  retrying.toggle(ready("flaky"));
  await flush();
  expect(retrying.bodies().get("flaky")?.error).toBe("offline");
  retrying.toggle(ready("flaky"));
  retrying.toggle(ready("flaky"));
  await flush();
  expect(retrying.bodies().get("flaky")?.text).toBe("body flaky");
  expect(attempts).toBe(2);
});

// The cache keeps the fifty newest collapsed bodies; opening more than fifty at
// once keeps every one shown, and closing trims back down to fifty.
test("the body cache holds fifty collapsed bodies, evicting the oldest", async () => {
  const state = createMessagesState(async (_to, id) => `body ${id}`);
  const ready = (id: string): ChannelMessage => msg(id, { state: "ready" });
  for (let i = 0; i < 60; i++) {
    state.toggle(ready(`m${i}`));
    await flush();
    state.toggle(ready(`m${i}`));
  }
  expect(state.bodies().size).toBe(50);
  expect(state.bodies().has("m0")).toBe(false);
  expect(state.bodies().has("m10")).toBe(true);
  expect(state.bodies().has("m59")).toBe(true);

  // Reopening a cached body refreshes its turn, so the next write past the cap
  // evicts the body after it, not it.
  state.toggle(ready("m10"));
  state.toggle(ready("m10"));
  state.toggle(ready("m60"));
  await flush();
  state.toggle(ready("m60"));
  expect(state.bodies().has("m10")).toBe(true);
  expect(state.bodies().has("m11")).toBe(false);

  const many = createMessagesState(async (_to, id) => `body ${id}`);
  for (let i = 0; i < 60; i++) many.toggle(ready(`n${i}`));
  await flush();
  expect(many.bodies().size).toBe(60); // every one is open, so every one is shown
  for (let i = 0; i < 60; i++) many.toggle(ready(`n${i}`));
  expect(many.bodies().size).toBe(50);
  expect(many.bodies().has("n0")).toBe(false);
  expect(many.bodies().has("n10")).toBe(true);
  expect(many.bodies().has("n59")).toBe(true);
});

let disposals = 0;
let mountedCleanup = false;

test("a mounted root cleans up when the test finishes", () => {
  mountedCleanup = true;
  mount(() => {
    onCleanup(() => disposals++);
    return <span />;
  });
});

afterAll(() => {
  if (mountedCleanup) expect(disposals).toBe(1);
});
