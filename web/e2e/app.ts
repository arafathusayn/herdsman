// The whole built app in headless Chrome against the mock API: the frame,
// tabs, the sidebar, the session view, the palette, dialogs, pairing and the
// docs page, plus what keyed views must keep across renders (card nodes and
// focus, the activity feed's scroll position).
import type { Browser, Page } from "puppeteer-core";

import { entry, type Mock } from "./mock.ts";

export type Check = (name: string, ok: boolean, detail?: string) => void;

const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms));

/** Records uncaught errors and console errors (a mock 404 is expected and left out). */
function watch(page: Page, errors: string[]): void {
  page.on("pageerror", (e) => errors.push(String(e)));
  page.on("console", (m) => {
    if (m.type() === "error" && !m.text().includes("404")) errors.push(m.text());
  });
}

export async function appChecks(browser: Browser, mock: Mock, check: Check): Promise<void> {
  const errors: string[] = [];
  try {
    await sdkPages(browser, mock, check, errors);
    await frameAndNavigation(browser, mock, check, errors);
    await keptAcrossRenders(browser, mock, check, errors);
    await artifactsReturn(browser, mock, check, errors);
    await matchWindowKeyboard(browser, mock, check, errors);
    await matchWindowRounds(browser, mock, check, errors);
    await matchWindowAsync(browser, mock, check, errors);
    await panelLayout(browser, mock, check, errors);
    await logPlaceAcrossRewrap(browser, mock, check, errors);
    await dialogs(browser, mock, check, errors);
    await pairing(browser, mock, check, errors);
    await linkToNewHost(browser, mock, check, errors);
    await docs(browser, mock, check, errors);
  } catch (e) {
    check("threw", false, e instanceof Error ? (e.stack ?? e.message) : String(e));
  }
  for (const e of errors) check("page error", false, e);
}

const sdkPageChecks: [id: string, text: string][] = [
  ["projects", "alpha"],
  ["tasks", "Write the docs"],
  ["route", "waiting for a pair"],
  ["suggestions", "A very useful linter"],
  ["worktrees", "Teardown, clean, down and undo"],
  ["cost", "herdsman cost"],
  ["traces", "herdsman trace"],
  ["new-route", "Orchestrator launch command"],
];

/** Each page in its own right: read over RPC, usable on a phone, and to the recorded look. */
async function sdkPages(browser: Browser, mock: Mock, check: Check, errors: string[]): Promise<void> {
  const page = await open(browser, mock, errors, "/?page=projects");
  await page.waitForFunction(() => document.querySelector(".page")?.textContent?.includes("alpha"), { timeout: 5000 });
  check("sdk pages: one sidebar entry per page", (await page.$$(".sidebar .nav-page")).length === 7);

  const asked: string[] = [];
  page.on("request", (request) => asked.push(new URL(request.url()).pathname));
  await page.click('.sidebar .nav-page[href="?page=tasks"]');
  await page.waitForFunction(() => document.querySelector(".page")?.textContent?.includes("Write the docs"), {
    timeout: 5000,
  });
  check("sdk pages: tasks are read over RPC", asked.includes("/rpc/herdsman.daemon.v1.TaskService/List"), asked.join());
  const legacy = asked.filter((path) => path.startsWith("/api/") && path !== "/api/activity");
  check("sdk pages: switching page uses no older endpoint", legacy.length === 0, legacy.join());

  check("preferences: the theme switch is in the sidebar", (await page.$(".sidebar .theme-switch")) !== null);
  check("preferences: the logo is in the top bar", (await page.$(".topbar .brand svg")) !== null);
  await page.focus(".page-form select");
  const focus = await page.$eval(".page-form select", (element) => {
    const style = getComputedStyle(element);
    const probe = document.createElement("i");
    probe.style.color = "var(--accent)";
    document.body.append(probe);
    const accent = getComputedStyle(probe).color;
    probe.remove();
    return { outline: style.outlineStyle, shadow: style.boxShadow, border: style.borderTopColor, accent };
  });
  check(
    "preferences: a focused field has no colored outline",
    focus.outline === "none" && focus.shadow === "none" && focus.border !== focus.accent,
    JSON.stringify(focus),
  );
  await page.close();

  const phone = await browser.newPage();
  await phone.setViewport({ width: 375, height: 800 });
  watch(phone, errors);
  for (const [id, text] of sdkPageChecks) {
    await phone.goto(`${mock.base}/?page=${id}`, { waitUntil: "domcontentloaded" });
    await phone.waitForFunction(
      (want) => document.querySelector(".page")?.textContent?.includes(want),
      { timeout: 5000 },
      text,
    );
    const widths = await phone.evaluate(() => ({
      page: document.documentElement.scrollWidth,
      main: document.querySelector(".main")!.scrollWidth,
      view: window.innerWidth,
    }));
    check(
      `sdk pages: ${id} fits 375 px`,
      widths.page <= widths.view && widths.main <= widths.view,
      JSON.stringify(widths),
    );
  }
  await phone.close();
}

/** The guided New route dialog, which the palette opens; the sidebar's button opens the page. */
async function openGuidedNewRoute(page: Page): Promise<void> {
  await page.click(".palette-trigger");
  await page.waitForSelector("dialog.palette[open]", { timeout: 2000 });
  await page.keyboard.type(">Route: New route");
  await page.waitForFunction(
    () => document.querySelector(".palette-row")?.textContent?.startsWith("Route: New route"),
    { timeout: 2000 },
  );
  await page.keyboard.press("Enter");
}

async function open(browser: Browser, mock: Mock, errors: string[], path = "/"): Promise<Page> {
  const page = await browser.newPage();
  await page.setViewport({ width: 1300, height: 800 });
  watch(page, errors);
  await page.goto(mock.base + path, { waitUntil: "domcontentloaded" });
  return page;
}

async function frameAndNavigation(browser: Browser, mock: Mock, check: Check, errors: string[]): Promise<void> {
  const page = await open(browser, mock, errors);
  await page.waitForSelector(".route-shell", { timeout: 5000 });
  const frame = await page.evaluate(() => [...document.getElementById("app")!.children].map((e) => e.className));
  check("frame: topbar and body in #app", JSON.stringify(frame) === '["topbar","body"]', JSON.stringify(frame));
  const body = await page.evaluate(() => [...document.querySelector(".body")!.children].map((e) => e.className));
  check("body: sidebar, handle, scrim, main, panel host", body.length === 5, JSON.stringify(body));
  check("crumb", (await page.$eval(".crumb", (e) => e.textContent)) === "auth");
  const navItems = await page.$$eval(".sidebar .nav-item:not(.nav-page)", (es) => es.map((e) => e.textContent));
  check("sidebar links", navItems.length === 4, JSON.stringify(navItems));
  const tabs = await page.$$eval(".tabs .tab", (es) => es.map((e) => e.textContent));
  check("tabs", tabs.length === 7, JSON.stringify(tabs));

  // Tabs switch the body; the tab row stays the same element.
  const row = await page.$(".tabs");
  const pings = mock.activity;
  await page.click('.tabs .tab[title="The route\'s checklist lines"]');
  await page.waitForSelector(".tab-body ul.checklist", { timeout: 2000 });
  check("checklist tab", (await page.$$eval(".checklist li", (es) => es.length)) === 3);
  check("tab row kept", await page.evaluate((r) => r === document.querySelector(".tabs"), row));
  await page.click('.tabs .tab[title="The orchestrator\'s run log, newest first"]');
  await page.waitForSelector(".tab-body ol.timeline", { timeout: 2000 });
  check("run state tab", true);
  check("url follows tab", page.url().includes("tab=log"), page.url());
  // A33: the user's own clicks say the user is here, at most once in 10 s.
  await sleep(100);
  check(
    "two clicks tell the server once that the user is here",
    mock.activity === pings + 1,
    `${pings} -> ${mock.activity}`,
  );

  // A24: the log shows the newest line and pages older ones in place.
  const lines = () => page.$$eval(".tab-body ol.timeline li p", (es) => es.map((e) => e.textContent));
  check("log: the newest line", JSON.stringify(await lines()) === '["started"]', JSON.stringify(await lines()));
  const more = await page.$(".tab-body button.btn.ghost");
  check(
    "log: a button for the earlier lines",
    (await more?.evaluate((e) => e.textContent?.trim())) === "Show 3 earlier lines",
  );
  const list = await page.$(".tab-body ol.timeline");
  await more?.click();
  await page.waitForFunction(() => document.querySelectorAll(".tab-body ol.timeline li").length === 4, {
    timeout: 2000,
  });
  check(
    "log: the earlier lines follow, newest first",
    JSON.stringify(await lines()) === '["started","older 2","older 1","older 0"]',
    JSON.stringify(await lines()),
  );
  check("log: the button is gone at the start", (await page.$(".tab-body button.btn.ghost")) === null);
  check(
    "log: the list stays the same element",
    await page.evaluate((l) => l === document.querySelector(".tab-body ol.timeline"), list),
  );
  // A state push describes the view again: the loaded lines stay.
  mock.setStatus("p1", "idle");
  await sleep(150);
  check("log: loaded lines stay across an update", (await lines()).length === 4, JSON.stringify(await lines()));
  mock.setStatus("p1", "working");
  await sleep(100);

  // Sidebar toggle.
  await page.click(".nav-toggle");
  await sleep(100);
  check("sidebar collapses", await page.evaluate(() => document.body.classList.contains("nav-collapsed")));
  check("toggle aria-expanded", (await page.$eval(".nav-toggle", (e) => e.getAttribute("aria-expanded"))) === "false");
  await page.click(".nav-toggle");
  await sleep(100);

  // The session view.
  await page.click(".sidebar .nav-item:not(.nav-page)"); // All agents
  await page.waitForSelector(".board .group", { timeout: 2000 });
  check("session cards", (await page.$$eval(".board .cards .card", (es) => es.length)) === 2);
  check("session crumb", (await page.$eval(".crumb", (e) => e.textContent)) === "All agents");
  await page.click(".shells summary");
  await page.click(".workspace-row summary");
  await sleep(50);
  check("idle workspace opens", await page.$eval(".workspace-row", (e) => (e as HTMLDetailsElement).open));
  // A route in the sidebar goes back to the route.
  await page.click('.sidebar a[href="?r=auth"]');
  await page.waitForSelector(".route-shell", { timeout: 2000 });
  check("route link", page.url().includes("r=auth"), page.url());

  // The palette.
  await page.click(".palette-trigger");
  await page.waitForSelector("dialog.palette[open]", { timeout: 2000 });
  const focused = await page.evaluate(() => document.activeElement?.getAttribute("aria-label"));
  check("palette focuses its input", focused === "Command palette", String(focused));
  await page.keyboard.type(">toggle");
  await sleep(50);
  const rows = await page.$$eval(".palette-row", (es) => es.map((e) => e.textContent));
  check("palette filters", rows.length > 0 && rows.every((r) => /togg/i.test(r ?? "")), JSON.stringify(rows));
  check("palette marks", (await page.$$eval(".palette-row mark", (es) => es.length)) > 0);
  await page.keyboard.press("Escape");
  const closed = page.waitForFunction(() => document.querySelector("dialog.palette") === null, { timeout: 2000 });
  check(
    "palette closes",
    await closed.then(
      () => true,
      () => false,
    ),
  );
  // The app's shortcut is ⌘K on a Mac and Ctrl+K elsewhere (CI runs Linux).
  const mod = (await page.evaluate(() => /Mac|iPhone|iPad/.test(navigator.platform || navigator.userAgent)))
    ? "Meta"
    : "Control";
  await page.keyboard.down(mod);
  await page.keyboard.press("k");
  await page.keyboard.up(mod);
  await page.waitForSelector("dialog.palette[open]", { timeout: 2000 });
  await page.keyboard.press("ArrowDown");
  await sleep(30);
  check("arrow moves", (await page.$eval(".palette-row.active", (e) => e.id)) === "pal-1");
  await page.mouse.click(5, 5); // the backdrop
  await sleep(50);
  check("backdrop closes", (await page.$("dialog.palette")) === null);

  // Theme switch in the sidebar foot.
  await page.click(".sidebar .theme-switch button:nth-child(3)");
  await sleep(50);
  check("theme dark", (await page.evaluate(() => document.documentElement.dataset["theme"])) === "dark");
  check(
    "theme button active",
    (await page.$eval('.sidebar .theme-switch button[aria-checked="true"]', (e) => e.className)) === "active",
  );
  await page.close();
}

async function keptAcrossRenders(browser: Browser, mock: Mock, check: Check, errors: string[]): Promise<void> {
  // The Team board: a status change patches the card in place, focus included.
  const page = await open(browser, mock, errors, "/?r=auth");
  const card = '.kanban .card[data-pane="p2"]';
  await page.waitForSelector(card, { timeout: 5000 });
  await page.evaluate((sel) => {
    const el = document.querySelector<HTMLElement>(sel)!;
    (window as unknown as { kept: unknown }).kept = el;
    el.focus();
  }, card);
  mock.setStatus("p2", "idle");
  await page.waitForSelector(`${card}.s-idle`, { timeout: 3000 });
  const after = await page.evaluate((sel) => {
    const el = document.querySelector(sel);
    return { same: el === (window as unknown as { kept: unknown }).kept, focused: document.activeElement === el };
  }, card);
  check("team: a status change keeps the card's node", after.same);
  check("team: a status change keeps the card's focus", after.focused);
  mock.setStatus("p2", "working");

  // j and k move between cards; focus stays on the card through the render the move causes.
  await page.evaluate(() => (document.activeElement as HTMLElement | null)?.blur());
  for (const [key, pane] of [
    ["j", "p1"],
    ["j", "p2"],
    ["k", "p1"],
  ] as const) {
    await page.keyboard.press(key);
    await page.waitForSelector(`.kanban .card.selected[data-pane="${pane}"]`, { timeout: 2000 });
    await sleep(50);
    const at = await page.evaluate(() => {
      const a = document.activeElement as HTMLElement | null;
      return a?.classList.contains("card") ? (a.dataset["pane"] ?? "") : (a?.tagName ?? "none");
    });
    check(`team: ${key} focuses the ${pane} card and keeps it focused`, at === pane, at);
  }
  await page.keyboard.press("Escape"); // closes the panel
  await page.waitForFunction(() => !document.body.classList.contains("has-panel"), { timeout: 2000 });

  // The activity feed: a new event keeps what the reader is looking at in place.
  await page.click('.tabs .tab[title="Agent and web events since this page opened"]');
  await page.waitForSelector(".timeline.activity li", { timeout: 2000 });
  const before = await page.evaluate(() => {
    const list = document.querySelector(".timeline.activity")!;
    let s: HTMLElement | null = list.parentElement;
    while (s && !(s.scrollHeight > s.clientHeight && /auto|scroll/.test(getComputedStyle(s).overflowY)))
      s = s.parentElement;
    if (!s) return null;
    s.scrollTop = 800;
    const top = s.getBoundingClientRect().top;
    const anchor = [...list.children].find((li) => li.getBoundingClientRect().top >= top)!;
    (window as unknown as { anchor: unknown }).anchor = anchor;
    return { y: anchor.getBoundingClientRect().top, n: list.children.length, scrolled: s.scrollTop };
  });
  check("activity: the feed scrolls", before !== null && before.scrolled > 0, JSON.stringify(before));
  if (before) {
    mock.push(entry(500, "a new event"));
    await page.waitForFunction((n) => document.querySelector(".timeline.activity")!.children.length > n, {}, before.n);
    const now = await page.evaluate(() => {
      const anchor = (window as unknown as { anchor: Element }).anchor;
      const first = document.querySelector(".timeline.activity li")!;
      return { y: anchor.getBoundingClientRect().top, connected: anchor.isConnected, first: first.textContent ?? "" };
    });
    check("activity: the new event is first", now.first.includes("a new event"), now.first);
    check("activity: a new event keeps the rows' nodes", now.connected);
    check("activity: a new event keeps the scroll position", Math.abs(now.y - before.y) < 1, `${before.y} -> ${now.y}`);
  }
  await page.close();
}

async function artifactsReturn(browser: Browser, mock: Mock, check: Check, errors: string[]): Promise<void> {
  const page = await open(browser, mock, errors, "/?r=auth");
  const clickTab = async (label: string): Promise<boolean> =>
    page.evaluate((text) => {
      const tab = [...document.querySelectorAll<HTMLElement>(".tabs .tab")].find(
        (element) => element.textContent?.trim() === text,
      );
      tab?.click();
      return !!tab;
    }, label);
  await page.waitForSelector(".tabs .tab", { timeout: 5000 });
  check("artifacts: the Artifacts tab opens", await clickTab("Artifacts"));
  await page.waitForSelector(".files.artifacts .file-row", { timeout: 5000 });
  await page.$eval(".files.artifacts input[type=search]", (input) => {
    (input as HTMLInputElement).value = "review";
    input.dispatchEvent(new Event("input", { bubbles: true }));
  });
  await page.waitForFunction(() => document.querySelector(".files.artifacts .files-count")?.textContent === "1/2", {
    timeout: 2000,
  });
  check(
    "artifacts: search narrows the loaded list",
    (await page.$$eval(".files.artifacts .file-row", (rows) => rows.length)) === 1,
  );
  check("artifacts: the Team tab opens", await clickTab("Team"));
  await page.waitForSelector(".kanban", { timeout: 2000 });
  check("artifacts: the Artifacts tab reopens", await clickTab("Artifacts"));
  await page.waitForSelector(".files.artifacts .file-row", { timeout: 5000 });
  check(
    "artifacts: returning to the tab keeps the active search count",
    (await page.$eval(".files.artifacts .files-count", (e) => e.textContent)) === "1/2",
  );
  check(
    "artifacts: returning to the tab keeps the filtered list",
    (await page.$$eval(".files.artifacts .file-row", (rows) => rows.map((row) => row.getAttribute("title")))).join() ===
      "/code/proj/.herdsman/auth/deep/review.html",
  );
  await page.close();
}

async function matchWindowKeyboard(browser: Browser, mock: Mock, check: Check, errors: string[]): Promise<void> {
  const page = await open(browser, mock, errors, "/?r=old");
  const clickTab = async (label: string): Promise<boolean> =>
    page.evaluate((text) => {
      const tab = [...document.querySelectorAll<HTMLElement>(".tabs .tab")].find(
        (element) => element.textContent?.trim() === text,
      );
      tab?.click();
      return !!tab;
    }, label);
  const settle = async (): Promise<void> => {
    await page.evaluate(
      () =>
        new Promise<void>((resolve) => {
          requestAnimationFrame(() => requestAnimationFrame(() => resolve()));
        }),
    );
  };
  const listState = (selector: string) =>
    page.evaluate((rootSelector) => {
      const root = document.querySelector(rootSelector);
      const list = root?.querySelector<HTMLElement>(".file-groups");
      const cursor = list?.querySelector<HTMLElement>(".file-row.cursor");
      if (!list || !cursor) {
        return {
          cursor: cursor?.getAttribute("title") ?? "",
          visible: false,
          inView: 0,
          scrollTop: list?.scrollTop ?? 0,
        };
      }
      const box = list.getBoundingClientRect();
      const row = cursor.getBoundingClientRect();
      const visible = row.top >= box.top - 1 && row.bottom <= box.bottom + 1;
      const rows = [...list.querySelectorAll<HTMLElement>(".file-row")];
      const inView = rows.filter((entry) => {
        const rect = entry.getBoundingClientRect();
        return rect.bottom > box.top + 1 && rect.top < box.bottom - 1;
      }).length;
      return { cursor: cursor.getAttribute("title") ?? "", visible, inView, scrollTop: list.scrollTop };
    }, selector);
  const search = async (selector: string, value: string): Promise<void> => {
    await page.$eval(
      selector,
      (input, text) => {
        const field = input as HTMLInputElement;
        field.value = text;
        field.dispatchEvent(new Event("input", { bubbles: true }));
      },
      value,
    );
    await settle();
  };
  const press = async (count: number): Promise<void> => {
    for (let i = 0; i < count; i++) await page.keyboard.press("ArrowDown");
    await settle();
  };
  await page.waitForSelector(".tabs .tab", { timeout: 5000 });
  check("match window: the Docs tab opens", await clickTab("Docs"));
  await page.waitForSelector(".files:not(.artifacts) .file-groups", { timeout: 5000 });
  await search(".files:not(.artifacts) input[type=search]", "report");
  await page.waitForFunction(
    () =>
      document.querySelectorAll(".files:not(.artifacts) .file-row").length === 200 &&
      document.querySelector(".files:not(.artifacts) .files-count")?.textContent === "600/600",
    { timeout: 3000 },
  );
  await page.focus(".files:not(.artifacts) input[type=search]");
  const filesRoot = ".files:not(.artifacts)";
  await press(199);
  let state = await listState(filesRoot);
  check(
    "files window: cursor 199 is visible",
    state.cursor === "reports/f199-report.md" && state.visible,
    JSON.stringify(state),
  );
  await press(1);
  state = await listState(filesRoot);
  check(
    "files window: ArrowDown across 200 keeps the cursor rendered and visible",
    state.cursor === "reports/f200-report.md" && state.visible,
    JSON.stringify(state),
  );
  await press(1);
  state = await listState(filesRoot);
  check(
    "files window: ArrowDown 201 keeps the cursor rendered and visible",
    state.cursor === "reports/f201-report.md" && state.visible,
    JSON.stringify(state),
  );
  await press(49);
  state = await listState(filesRoot);
  check(
    "files window: cursor 250 is visible before remount",
    state.cursor === "reports/f250-report.md" && state.visible,
    JSON.stringify(state),
  );
  check("match window: the Team tab opens", await clickTab("Team"));
  await page.waitForSelector(".team", { timeout: 2000 });
  check("match window: the Docs tab reopens", await clickTab("Docs"));
  await page.waitForSelector(`${filesRoot} .file-row`, { timeout: 5000 });
  await settle();
  state = await listState(filesRoot);
  check(
    "files remount: scroll aligns with the revealed cursor",
    state.scrollTop > 0 && state.cursor === "reports/f250-report.md",
    JSON.stringify(state),
  );
  check("files remount: cursor is visible and rows paint", state.visible && state.inView > 0, JSON.stringify(state));
  await page.focus(`${filesRoot} input[type=search]`);
  await press(1);
  state = await listState(filesRoot);
  check(
    "files remount: ArrowDown past 250 works",
    state.cursor === "reports/f251-report.md" && state.visible,
    JSON.stringify(state),
  );

  check("match window: the Artifacts tab opens", await clickTab("Artifacts"));
  await page.waitForSelector(".files.artifacts .file-groups", { timeout: 5000 });
  await page.waitForFunction(() => document.querySelector(".files.artifacts .files-count")?.textContent === "600", {
    timeout: 5000,
  });
  await search(".files.artifacts input[type=search]", "report");
  await page.waitForFunction(
    () =>
      document.querySelectorAll(".files.artifacts .file-row").length === 200 &&
      document.querySelector(".files.artifacts .files-count")?.textContent === "600/600",
    { timeout: 3000 },
  );
  await page.focus(".files.artifacts input[type=search]");
  const artifactsRoot = ".files.artifacts";
  await press(199);
  state = await listState(artifactsRoot);
  check(
    "artifacts window: cursor 199 is visible",
    state.cursor === "/work/reports/r199-report.html" && state.visible,
    JSON.stringify(state),
  );
  await press(1);
  state = await listState(artifactsRoot);
  check(
    "artifacts window: ArrowDown across 200 keeps the cursor rendered and visible",
    state.cursor === "/work/reports/r200-report.html" && state.visible,
    JSON.stringify(state),
  );
  await press(1);
  state = await listState(artifactsRoot);
  check(
    "artifacts window: ArrowDown 201 keeps the cursor rendered and visible",
    state.cursor === "/work/reports/r201-report.html" && state.visible,
    JSON.stringify(state),
  );
  await press(49);
  state = await listState(artifactsRoot);
  check(
    "artifacts window: cursor 250 is visible before remount",
    state.cursor === "/work/reports/r250-report.html" && state.visible,
    JSON.stringify(state),
  );
  check("match window: the Team tab opens again", await clickTab("Team"));
  await page.waitForSelector(".team", { timeout: 2000 });
  check("match window: the Artifacts tab reopens", await clickTab("Artifacts"));
  await page.waitForSelector(`${artifactsRoot} .file-row`, { timeout: 5000 });
  await settle();
  state = await listState(artifactsRoot);
  check(
    "artifacts remount: scroll aligns with the revealed cursor",
    state.scrollTop > 0 && state.cursor === "/work/reports/r250-report.html",
    JSON.stringify(state),
  );
  check(
    "artifacts remount: cursor is visible and rows paint",
    state.visible && state.inView > 0,
    JSON.stringify(state),
  );
  await page.focus(`${artifactsRoot} input[type=search]`);
  await press(1);
  state = await listState(artifactsRoot);
  check(
    "artifacts remount: ArrowDown past 250 works",
    state.cursor === "/work/reports/r251-report.html" && state.visible,
    JSON.stringify(state),
  );
  await page.close();
}

async function matchWindowRounds(browser: Browser, mock: Mock, check: Check, errors: string[]): Promise<void> {
  const page = await open(browser, mock, errors, "/?r=old");
  mock.bulk(600);
  const clickTab = async (label: string): Promise<boolean> =>
    page.evaluate((textLabel) => {
      const tab = [...document.querySelectorAll<HTMLElement>(".tabs .tab")].find(
        (element) => element.textContent?.trim() === textLabel,
      );
      tab?.click();
      return !!tab;
    }, label);
  const settle = async (): Promise<void> => {
    await page.evaluate(
      () =>
        new Promise<void>((resolve) => {
          requestAnimationFrame(() => requestAnimationFrame(() => resolve()));
        }),
    );
  };
  const info = (selector: string) =>
    page.evaluate((rootSelector) => {
      const root = document.querySelector(rootSelector);
      const list = root?.querySelector<HTMLElement>(".file-groups");
      const rows = list ? [...list.querySelectorAll<HTMLElement>(".file-row")] : [];
      const spacers = list
        ? ([...list.children].filter((element) => element.getAttribute("aria-hidden") === "true") as HTMLElement[])
        : [];
      const cursor = list?.querySelector<HTMLElement>(".file-row.cursor") ?? null;
      const box = list?.getBoundingClientRect();
      const visible = (row: HTMLElement | null): boolean => {
        if (!row || !box) return false;
        const rect = row.getBoundingClientRect();
        return rect.top >= box.top - 1 && rect.bottom <= box.bottom + 1;
      };
      return {
        rows: rows.length,
        first: rows[0]?.getAttribute("title") ?? "",
        last: rows.at(-1)?.getAttribute("title") ?? "",
        cursor: cursor?.getAttribute("title") ?? "",
        cursorVisible: visible(cursor),
        lastVisible: visible(rows.at(-1) ?? null),
        rowHeight: rows[0]?.getBoundingClientRect().height ?? 0,
        topSpacer: spacers.length ? parseFloat(spacers[0]!.style.height || "0") : 0,
        bottomSpacer: spacers.length > 1 ? parseFloat(spacers.at(-1)!.style.height || "0") : 0,
        scrollTop: list?.scrollTop ?? 0,
        maxScroll: list ? list.scrollHeight - list.clientHeight : 0,
        count: root?.querySelector(".files-count")?.textContent ?? "",
      };
    }, selector);
  const search = async (selector: string, value: string): Promise<void> => {
    await page.$eval(
      selector,
      (input, textValue) => {
        const field = input as HTMLInputElement;
        field.value = textValue;
        field.dispatchEvent(new Event("input", { bubbles: true }));
      },
      value,
    );
    await settle();
  };
  const press = async (count: number): Promise<void> => {
    for (let i = 0; i < count; i++) await page.keyboard.press("ArrowDown");
    await settle();
  };
  const dragBottom = async (selector: string): Promise<void> => {
    await page.evaluate((rootSelector) => {
      const list = document.querySelector(rootSelector)?.querySelector<HTMLElement>(".file-groups");
      if (!list) return;
      list.scrollTop = list.scrollHeight - list.clientHeight;
      list.dispatchEvent(new Event("scroll", { bubbles: true }));
    }, selector);
    await settle();
  };
  const waitCount = async (selector: string, count: number): Promise<void> => {
    await page.waitForFunction(
      (rootSelector, wanted) => {
        const root = document.querySelector(rootSelector);
        const rows = root?.querySelectorAll(".file-row").length ?? 0;
        const label = root?.querySelector(".files-count")?.textContent ?? "";
        return label === `${wanted}/${wanted}` || label === String(wanted) || rows === wanted;
      },
      { timeout: 8000 },
      selector,
      count,
    );
    await settle();
  };

  await page.waitForSelector(".tabs .tab", { timeout: 5000 });
  check("match window R2: Docs tab opens", await clickTab("Docs"));
  const filesRoot = ".files:not(.artifacts)";
  await page.waitForSelector(`${filesRoot} .file-row`, { timeout: 5000 });
  await waitCount(filesRoot, 600);
  await search(`${filesRoot} input[type=search]`, "report");
  await page.waitForFunction(
    () =>
      document.querySelectorAll(".files:not(.artifacts) .file-row").length === 200 &&
      document.querySelector(".files:not(.artifacts) .files-count")?.textContent === "600/600",
    { timeout: 3000 },
  );
  await settle();
  let state = await info(filesRoot);
  check(
    "files R2: first search spacers use the real search row height",
    state.rowHeight > 40 && Math.abs(state.bottomSpacer - 400 * state.rowHeight) < 1,
    JSON.stringify(state),
  );
  await dragBottom(filesRoot);
  state = await info(filesRoot);
  check(
    "files R2: scrollbar drag reaches the last match",
    Math.abs(state.scrollTop - state.maxScroll) < 1 && state.last === "reports/f599-report.md" && state.lastVisible,
    JSON.stringify(state),
  );
  await search(`${filesRoot} input[type=search]`, "report");
  await page.focus(`${filesRoot} input[type=search]`);
  await press(250);
  state = await info(filesRoot);
  check(
    "files R2: cursor 250 before shrink",
    state.cursor === "reports/f250-report.md" && state.cursorVisible,
    JSON.stringify(state),
  );
  mock.bulk(150);
  await waitCount(filesRoot, 150);
  state = await info(filesRoot);
  check(
    "files R2: shrink to 150 keeps active row rendered",
    state.rows === 150 && state.cursor === "reports/f149-report.md",
    JSON.stringify(state),
  );
  mock.bulk(600);
  await waitCount(filesRoot, 600);
  await page.waitForFunction(() => document.querySelectorAll(".files:not(.artifacts) .file-row").length === 200, {
    timeout: 3000,
  });
  await settle();
  state = await info(filesRoot);
  check(
    "files R2: regrow to 600 keeps cursor 250 rendered and visible",
    state.rows === 200 && state.cursor === "reports/f250-report.md" && state.cursorVisible,
    JSON.stringify(state),
  );
  await page.focus(`${filesRoot} input[type=search]`);
  await press(1);
  state = await info(filesRoot);
  check(
    "files R2: ArrowDown after regrow keeps cursor 251 visible",
    state.cursor === "reports/f251-report.md" && state.cursorVisible,
    JSON.stringify(state),
  );

  check("match window R2: Artifacts tab opens", await clickTab("Artifacts"));
  const artifactsRoot = ".files.artifacts";
  await page.waitForSelector(`${artifactsRoot} .file-groups`, { timeout: 5000 });
  await waitCount(artifactsRoot, 600);
  await search(`${artifactsRoot} input[type=search]`, "report");
  await page.waitForFunction(
    () =>
      document.querySelectorAll(".files.artifacts .file-row").length === 200 &&
      document.querySelector(".files.artifacts .files-count")?.textContent === "600/600",
    { timeout: 3000 },
  );
  await settle();
  state = await info(artifactsRoot);
  check(
    "artifacts R2: first search spacers use the real search row height",
    state.rowHeight > 40 && Math.abs(state.bottomSpacer - 400 * state.rowHeight) < 1,
    JSON.stringify(state),
  );
  await dragBottom(artifactsRoot);
  state = await info(artifactsRoot);
  check(
    "artifacts R2: scrollbar drag reaches the last match",
    Math.abs(state.scrollTop - state.maxScroll) < 1 &&
      state.last === "/work/reports/r599-report.html" &&
      state.lastVisible,
    JSON.stringify(state),
  );
  await search(`${artifactsRoot} input[type=search]`, "report");
  await page.focus(`${artifactsRoot} input[type=search]`);
  await press(250);
  state = await info(artifactsRoot);
  check(
    "artifacts R2: cursor 250 before shrink",
    state.cursor === "/work/reports/r250-report.html" && state.cursorVisible,
    JSON.stringify(state),
  );
  mock.bulk(150);
  await waitCount(artifactsRoot, 150);
  state = await info(artifactsRoot);
  check(
    "artifacts R2: shrink to 150 keeps active row rendered",
    state.rows === 150 && state.cursor === "/work/reports/r149-report.html",
    JSON.stringify(state),
  );
  mock.bulk(600);
  await waitCount(artifactsRoot, 600);
  await page.waitForFunction(() => document.querySelectorAll(".files.artifacts .file-row").length === 200, {
    timeout: 3000,
  });
  await settle();
  state = await info(artifactsRoot);
  check(
    "artifacts R2: regrow to 600 keeps cursor 250 rendered and visible",
    state.rows === 200 && state.cursor === "/work/reports/r250-report.html" && state.cursorVisible,
    JSON.stringify(state),
  );
  await page.focus(`${artifactsRoot} input[type=search]`);
  await press(1);
  state = await info(artifactsRoot);
  check(
    "artifacts R2: ArrowDown after regrow keeps cursor 251 visible",
    state.cursor === "/work/reports/r251-report.html" && state.cursorVisible,
    JSON.stringify(state),
  );
  mock.bulk(600);
  await page.close();
}

async function matchWindowAsync(browser: Browser, mock: Mock, check: Check, errors: string[]): Promise<void> {
  const settle = async (page: Page): Promise<void> => {
    await page.evaluate(
      () =>
        new Promise<void>((resolve) => {
          requestAnimationFrame(() => requestAnimationFrame(() => resolve()));
        }),
    );
  };
  const clickTab = async (page: Page, label: string): Promise<void> => {
    await page.waitForSelector(".tabs .tab", { timeout: 5000 });
    await page.evaluate((textLabel) => {
      const tab = [...document.querySelectorAll<HTMLElement>(".tabs .tab")].find(
        (element) => element.textContent?.trim() === textLabel,
      );
      tab?.click();
    }, label);
  };
  const info = (page: Page, selector: string) =>
    page.evaluate((rootSelector) => {
      const root = document.querySelector(rootSelector);
      const list = root?.querySelector<HTMLElement>(".file-groups");
      const rows = list ? [...list.querySelectorAll<HTMLElement>(".file-row")] : [];
      const spacers = list
        ? ([...list.children].filter((element) => element.getAttribute("aria-hidden") === "true") as HTMLElement[])
        : [];
      const box = list?.getBoundingClientRect();
      const last = rows.at(-1) ?? null;
      let lastVisible = false;
      if (box && last) {
        const rect = last.getBoundingClientRect();
        lastVisible = rect.top >= box.top - 1 && rect.bottom <= box.bottom + 1;
      }
      return {
        rows: rows.length,
        rowHeight: rows[0]?.getBoundingClientRect().height ?? 0,
        bottomSpacer: spacers.length > 1 ? parseFloat(spacers.at(-1)!.style.height || "0") : 0,
        last: last?.getAttribute("title") ?? "",
        lastVisible,
        scrollTop: list?.scrollTop ?? 0,
        maxScroll: list ? list.scrollHeight - list.clientHeight : 0,
        count: root?.querySelector(".files-count")?.textContent ?? "",
      };
    }, selector);
  const typeQuery = async (page: Page, selector: string): Promise<void> => {
    await page.$eval(selector, (input) => {
      const field = input as HTMLInputElement;
      field.value = "report";
      field.dispatchEvent(new Event("input", { bubbles: true }));
    });
  };
  const dragBottom = async (page: Page, selector: string): Promise<void> => {
    await page.evaluate((rootSelector) => {
      const list = document.querySelector(rootSelector)?.querySelector<HTMLElement>(".file-groups");
      if (!list) return;
      list.scrollTop = list.scrollHeight - list.clientHeight;
      list.dispatchEvent(new Event("scroll", { bubbles: true }));
    }, selector);
    await settle(page);
  };

  mock.bulk(0);
  const filesPage = await open(browser, mock, errors, "/?r=old");
  await clickTab(filesPage, "Docs");
  const filesRoot = ".files:not(.artifacts)";
  await filesPage.waitForSelector(`${filesRoot} input[type=search]`, { timeout: 5000 });
  await typeQuery(filesPage, `${filesRoot} input[type=search]`);
  await settle(filesPage);
  mock.bulk(600);
  await filesPage.waitForFunction(
    () =>
      document.querySelectorAll(".files:not(.artifacts) .file-row").length === 200 &&
      document.querySelector(".files:not(.artifacts) .files-count")?.textContent === "600/600",
    { timeout: 3000 },
  );
  await settle(filesPage);
  let state = await info(filesPage, filesRoot);
  check(
    "files async R3: first search spacers match real row height",
    state.rowHeight > 40 && state.rows === 200 && Math.abs(state.bottomSpacer - 400 * state.rowHeight) < 1,
    JSON.stringify(state),
  );
  await dragBottom(filesPage, filesRoot);
  state = await info(filesPage, filesRoot);
  check(
    "files async R3: scrollbar drag reaches the last match",
    Math.abs(state.scrollTop - state.maxScroll) < 1 && state.last === "reports/f599-report.md" && state.lastVisible,
    JSON.stringify(state),
  );
  await filesPage.close();

  mock.bulk(600);
  mock.holdArtifacts(true);
  const artifactsPage = await open(browser, mock, errors, "/?r=old");
  await clickTab(artifactsPage, "Artifacts");
  const artifactsRoot = ".files.artifacts";
  await artifactsPage.waitForSelector(`${artifactsRoot} input[type=search]`, { timeout: 5000 });
  await typeQuery(artifactsPage, `${artifactsRoot} input[type=search]`);
  await settle(artifactsPage);
  await sleep(100);
  mock.holdArtifacts(false);
  mock.releaseArtifacts();
  await artifactsPage.waitForFunction(
    () =>
      document.querySelectorAll(".files.artifacts .file-row").length === 200 &&
      document.querySelector(".files.artifacts .files-count")?.textContent === "600/600",
    { timeout: 5000 },
  );
  await settle(artifactsPage);
  state = await info(artifactsPage, artifactsRoot);
  check(
    "artifacts async R3: first search spacers match real row height",
    state.rowHeight > 40 && state.rows === 200 && Math.abs(state.bottomSpacer - 400 * state.rowHeight) < 1,
    JSON.stringify(state),
  );
  await dragBottom(artifactsPage, artifactsRoot);
  state = await info(artifactsPage, artifactsRoot);
  check(
    "artifacts async R3: scrollbar drag reaches the last match",
    Math.abs(state.scrollTop - state.maxScroll) < 1 &&
      state.last === "/work/reports/r599-report.html" &&
      state.lastVisible,
    JSON.stringify(state),
  );
  mock.holdArtifacts(false);
  mock.bulk(600);
  await artifactsPage.close();
}

async function panelLayout(browser: Browser, mock: Mock, check: Check, errors: string[]): Promise<void> {
  // Opening a panel measures it through document.querySelector(".panel") inside
  // reapplyWidths. Count those reads across a state write that keeps the pane.
  const page = await open(browser, mock, errors, "/?r=auth");
  await page.setViewport({ width: 900, height: 800 });
  await page.waitForSelector('.kanban .card[data-pane="p2"]', { timeout: 5000 });
  await page.click('.kanban .card[data-pane="p2"]');
  await page.waitForFunction(() => document.body.classList.contains("has-panel"), { timeout: 2000 });
  await page.waitForSelector(".panel .col-resize.left", { timeout: 2000 });
  const navWidth = (): Promise<string> =>
    page.evaluate(() => getComputedStyle(document.documentElement).getPropertyValue("--nav-size").trim());
  await page.waitForFunction(
    () => getComputedStyle(document.documentElement).getPropertyValue("--nav-size").trim() === "200px",
    { timeout: 2000 },
  );
  const openWidth = await navWidth();
  await sleep(100);
  await page.evaluate(() => {
    const original = document.querySelector.bind(document);
    let reads = 0;
    (document as unknown as { querySelector: (selector: string) => Element | null }).querySelector = (selector) => {
      if (selector === ".panel") reads++;
      return original(selector);
    };
    (window as unknown as { panelReads: () => number }).panelReads = () => reads;
  });
  mock.setStatus("p2", "idle");
  await page.waitForSelector('.kanban .card[data-pane="p2"].s-idle', { timeout: 3000 });
  await sleep(100);
  const reads = await page.evaluate(() => (window as unknown as { panelReads: () => number }).panelReads());
  check("panel layout: an unrelated state write does not re-lay out the columns", reads === 0, String(reads));
  await page.keyboard.press("Escape");
  await page.waitForFunction(() => !document.body.classList.contains("has-panel"), { timeout: 2000 });
  await page.waitForFunction(
    () => getComputedStyle(document.documentElement).getPropertyValue("--nav-size").trim() === "248px",
    { timeout: 2000 },
  );
  const closedWidth = await navWidth();
  check(
    "panel layout: opening and closing still re-lay out the columns",
    openWidth === "200px" && closedWidth === "248px",
    `${openWidth} -> ${closedWidth}`,
  );
  await page.close();
}

/**
 * A panel drag narrows the Log screen and re-wraps its text. The reader's
 * place is a character of the log and its offset from the screen's top edge:
 * after the drag that character must still sit at that offset, and the log
 * must have stayed painted while the pointer moved. A log at its bottom stays
 * at its bottom.
 */
async function logPlaceAcrossRewrap(browser: Browser, mock: Mock, check: Check, errors: string[]): Promise<void> {
  mock.paneText = Array.from(
    { length: 400 },
    (_, i) => `line ${String(i).padStart(3, "0")} ${"the agent writes a long line of output here ".repeat(3)}`,
  ).join("\n");
  const page = await open(browser, mock, errors, "/?r=auth");
  try {
    await page.setViewport({ width: 1300, height: 800 });
    await page.waitForSelector('.kanban .card[data-pane="p2"]', { timeout: 5000 });
    await page.click('.kanban .card[data-pane="p2"]');
    await page.waitForFunction(() => document.body.classList.contains("has-panel"), { timeout: 2000 });
    await page.waitForFunction(() => document.querySelector(".tail")?.textContent?.includes("line 399"), {
      timeout: 5000,
    });

    // The first character on screen and its row's offset from the screen's
    // top (no argument), or where a given character sits now (its offset and
    // whether its row is the first on screen). Which characters a browser puts
    // on which row is layout; a Range over one character reports it.
    const place = (
      wanted: number | null = null,
    ): Promise<{ at: number; dy: number; first: boolean; top: number; room: number }> =>
      page.evaluate((at) => {
        const tail = document.querySelector<HTMLElement>(".panel .tail")!;
        const box = tail.getBoundingClientRect();
        const nodes: Text[] = [];
        const walker = document.createTreeWalker(tail, NodeFilter.SHOW_TEXT);
        for (let n = walker.nextNode(); n; n = walker.nextNode()) nodes.push(n as Text);
        const starts: number[] = [];
        let total = 0;
        for (const node of nodes) {
          starts.push(total);
          total += node.data.length;
        }
        const rectAt = (index: number): DOMRect => {
          let i = 0;
          for (let k = 0; k < nodes.length && starts[k]! <= index; k++) i = k;
          const node = nodes[i]!;
          const offset = Math.min(index - starts[i]!, Math.max(0, node.data.length - 1));
          const r = document.createRange();
          r.setStart(node, offset);
          r.setEnd(node, Math.min(offset + 1, node.data.length));
          return r.getBoundingClientRect();
        };
        const topAt = (index: number): number => rectAt(index).top;
        const out = {
          at: at ?? 0,
          dy: 0,
          first: false,
          top: Math.round(tail.scrollTop),
          room: Math.round(tail.scrollHeight - tail.clientHeight),
        };
        if (at !== null) {
          // The row starts at or above the screen's top and still reaches
          // into it: the first visible row, even when its top is clipped.
          const rect = rectAt(at);
          out.dy = rect.top - box.top;
          out.first = out.dy <= 0.5 && rect.bottom > box.top + 0.5;
          return out;
        }
        // The first row on screen is the last character whose row starts at
        // or above the screen's top edge, walked back to the row's start.
        let lo = 0;
        let hi = total - 1;
        let hit = -1;
        while (lo <= hi) {
          const mid = (lo + hi) >> 1;
          if (topAt(mid) <= box.top + 0.5) {
            hit = mid;
            lo = mid + 1;
          } else {
            hi = mid - 1;
          }
        }
        if (hit >= 0) {
          const row = topAt(hit);
          let from = 0;
          let to = hit;
          while (from <= to) {
            const mid = (from + to) >> 1;
            if (Math.abs(topAt(mid) - row) < 0.5) {
              out.at = mid;
              to = mid - 1;
            } else {
              from = mid + 1;
            }
          }
        }
        out.dy = topAt(out.at) - box.top;
        out.first = true;
        return out;
      }, wanted);

    const drag = async (dx: number): Promise<void> => {
      const handle = await page.$(".panel .col-resize.left");
      const box = await handle?.boundingBox();
      if (!box) throw new Error("the panel's resize handle has no box");
      const x = box.x + box.width / 2;
      const y = box.y + box.height / 2;
      await page.mouse.move(x, y);
      await page.mouse.down();
      for (let i = 1; i <= 8; i++) await page.mouse.move(x + (dx * i) / 8, y);
      await page.mouse.up();
      await sleep(100);
    };

    await page.evaluate(() => {
      const tail = document.querySelector<HTMLElement>(".panel .tail")!;
      tail.scrollTop = 900;
    });
    // A mouse down on the handle takes the hold before any move.
    const handle = await page.$(".panel .col-resize.left");
    const box = await handle!.boundingBox();
    await page.mouse.move(box!.x + box!.width / 2, box!.y + box!.height / 2);
    await page.mouse.down();
    const held = await page.evaluate(() => {
      const tail = document.querySelector<HTMLElement>(".panel .tail")!;
      const style = getComputedStyle(tail);
      return {
        held: document.body.classList.contains("tail-held"),
        contain: style.contain,
        visibility: style.contentVisibility,
        text: (tail.textContent ?? "").length,
      };
    });
    await page.mouse.up();
    await sleep(100);
    check(
      "log place: the drag holds the screen painted",
      held.held && held.contain.includes("size"),
      JSON.stringify(held),
    );
    check("log place: the log's text is on screen during the hold", held.text > 10000, String(held.text));

    const before = await place();
    check("log place: the log is scrolled to its middle", before.top > 0, JSON.stringify(before));
    await drag(240);
    // The anchored character's row is the first on screen at the same offset
    // after the rewrap; the pixel offset alone would have moved it.
    const after = await place(before.at);
    check(
      "log place: a re-wrapping drag keeps the same line at the same offset",
      after.first && Math.abs(after.dy - before.dy) <= 1.5,
      `${JSON.stringify(before)} -> ${JSON.stringify(after)}`,
    );

    // The bottom-follow case: a screen at its bottom stays there.
    await page.evaluate(() => {
      const tail = document.querySelector<HTMLElement>(".panel .tail")!;
      tail.scrollTop = tail.scrollHeight;
    });
    await sleep(100);
    await drag(-120);
    const bottom = await place();
    check(
      "log place: a log at its bottom follows it across a drag",
      bottom !== null && bottom.room - bottom.top <= 2,
      JSON.stringify(bottom),
    );
  } finally {
    mock.paneText = null;
    await page.close();
  }
}

async function dialogs(browser: Browser, mock: Mock, check: Check, errors: string[]): Promise<void> {
  const page = await open(browser, mock, errors, "/?r=auth");
  await page.waitForSelector(".route-shell", { timeout: 5000 });

  // New route: "Use the recommended setup?" comes first, with the setup
  // in one summary (A32).
  mock.catalog = false;
  await openGuidedNewRoute(page);
  await page.waitForSelector("dialog.new-route[open] [name=use-recommended]", { timeout: 2000 });
  const first = await page.$eval("dialog.new-route form", (f) => ({
    question: f.querySelector("p.muted")?.textContent,
    summary: f.querySelectorAll(".nr-summary dt").length,
    answers: [...f.querySelectorAll(".dialog-actions button")].map((b) => b.getAttribute("name")),
  }));
  check(
    "new route: the recommended setup is asked first",
    first.question === "Use the recommended setup?" &&
      first.summary > 0 &&
      JSON.stringify(first.answers) === '["custom-setup","use-recommended"]',
    JSON.stringify(first),
  );
  // Without a catalog the dialog says so and closes.
  await page.click("dialog.new-route [name=use-recommended]");
  await page.waitForSelector("dialog.new-route[open] .error", { timeout: 2000 });
  check("new route failure", true);
  await page.click("dialog.new-route .btn.ghost");
  await page.waitForFunction(() => document.querySelector("dialog.new-route") === null, { timeout: 2000 });
  check("new route closes", (await page.$("dialog.new-route")) === null);

  // With one, the form opens with focus on its first empty field.
  mock.catalog = true;
  await openGuidedNewRoute(page);
  await page.waitForSelector("dialog.new-route[open] [name=use-recommended]", { timeout: 2000 });
  await page.click("dialog.new-route [name=use-recommended]");
  await page.waitForSelector("dialog.new-route[open] [name=start]", { timeout: 2000 });
  await sleep(50);
  const focus = await page.evaluate(() => {
    const dlg = document.querySelector("dialog.new-route")!;
    const fields = [...dlg.querySelectorAll<HTMLInputElement | HTMLTextAreaElement>("input[name], textarea")].filter(
      (f) => f.type !== "radio" && f.type !== "checkbox" && f.type !== "hidden",
    );
    const first = fields.find((f) => !f.value);
    const a = document.activeElement as HTMLInputElement | null;
    return { first: first?.name ?? "", active: a?.name ?? a?.tagName ?? "none", inside: dlg.contains(a) };
  });
  check(
    "new route: focus lands on the first empty field",
    focus.inside && focus.first !== "" && focus.active === focus.first,
    JSON.stringify(focus),
  );
  check(
    "new route: the recommended summary shows in the form",
    await page.$eval("dialog.new-route [data-field=recommended-summary]", (e) => e.checkVisibility()),
  );
  // A32: a folder is probed for the GitHub account, and Start waits for the pick.
  await page.$eval("dialog.new-route [name=folder]", (e) => {
    const input = e as HTMLInputElement;
    input.value = "/r/repo";
    input.dispatchEvent(new Event("input", { bubbles: true }));
  });
  await page.waitForSelector("dialog.new-route select[name=ghAccount]", { timeout: 2000 });
  const waiting = await page.$eval("dialog.new-route [name=start]", (b) => [
    (b as HTMLButtonElement).disabled,
    b.getAttribute("title"),
  ]);
  check(
    "new route: Start waits for the GitHub account",
    JSON.stringify(waiting) === '[true,"Confirm the GitHub account."]',
    JSON.stringify(waiting),
  );
  await page.select("dialog.new-route select[name=ghAccount]", "user-b");
  check(
    "new route: a picked account opens Start",
    await page.$eval("dialog.new-route [name=start]", (b) => !(b as HTMLButtonElement).disabled),
  );
  await page.keyboard.press("Escape");
  await page.waitForFunction(() => !document.querySelector("dialog.new-route"), { timeout: 2000 });
  check("new route: Escape closes the form", true);

  // A30: with saved picks, "Use your previous choice?" follows, and Yes
  // opens the form from them.
  mock.picks = [
    { role: "orchestrator", runner: "herdr", harness: "claude", model: "fable", effort: "high", route: "", at: "" },
    { role: "adjutant", runner: "herdr", harness: "claude", model: "fable", effort: "low", route: "", at: "" },
  ];
  await openGuidedNewRoute(page);
  await page.waitForSelector("dialog.new-route[open] [name=use-recommended]", { timeout: 2000 });
  await page.click("dialog.new-route [name=use-recommended]");
  await page.waitForSelector("dialog.new-route[open] [name=use-previous]", { timeout: 2000 });
  const picks = await page.$$eval("dialog.new-route .nr-previous-list li", (es) => es.map((e) => e.textContent));
  check(
    "new route: the previous choice is offered",
    JSON.stringify(picks) ===
      '["orchestrator (herdr): claude fable, effort high","adjutant (herdr): claude fable, effort low"]',
    JSON.stringify(picks),
  );
  await page.click("dialog.new-route [name=use-previous]");
  await page.waitForSelector("dialog.new-route[open] [name=start]", { timeout: 2000 });
  const efforts = await page.$$eval("dialog.new-route select[name$=-effort]", (es) =>
    es.map((e) => (e as HTMLSelectElement).value),
  );
  check(
    "new route: the form has each role's pick",
    JSON.stringify(efforts) === '["low","high"]',
    JSON.stringify(efforts),
  );
  check(
    "new route: the form offers the previous choice",
    ((await page.$eval("dialog.new-route .nr-previous", (e) => e.textContent)) ?? "").includes("Previous choice"),
  );
  await page.keyboard.press("Escape");
  await page.waitForFunction(() => !document.querySelector("dialog.new-route"), { timeout: 2000 });
  mock.picks = [];
  mock.catalog = false;

  // Appearance: the theme switch inside the dialog picks a theme and leaves it open.
  await page.click('.sidebar button[aria-label="Appearance"]');
  await page.waitForSelector("dialog.appearance[open]", { timeout: 2000 });
  await page.click("dialog.appearance .theme-switch button:nth-child(2)");
  await sleep(100);
  const app = await page.evaluate(() => ({
    open: document.querySelector<HTMLDialogElement>("dialog.appearance")?.open ?? false,
    theme: document.documentElement.dataset["theme"] ?? "",
    checked:
      document.querySelector("dialog.appearance .theme-switch button:nth-child(2)")?.getAttribute("aria-checked") ?? "",
  }));
  check("appearance: the theme switch keeps the dialog open", app.open, JSON.stringify(app));
  check(
    "appearance: the theme switch picks the theme",
    app.theme === "light" && app.checked === "true",
    JSON.stringify(app),
  );
  await page.click("dialog.appearance .dialog-actions .btn");
  // Waits for removal, not for hidden: a closed dialog is hidden before its
  // close event removes it.
  await page
    .waitForFunction(() => document.querySelector("dialog.appearance") === null, { timeout: 5000 })
    .catch(() => {});
  check("appearance: Done closes the dialog", (await page.$("dialog.appearance")) === null);
  await page.close();
}

async function pairing(browser: Browser, mock: Mock, check: Check, errors: string[]): Promise<void> {
  mock.mode = "pairing";
  const page = await open(browser, mock, errors);
  await page.waitForSelector("main.pair .pair-code", { timeout: 5000 });
  check("pair focuses code", (await page.evaluate(() => document.activeElement?.className)) === "pair-code");
  await page.keyboard.type("12a3");
  check("pair formats", (await page.$eval(".pair-code", (e) => (e as HTMLInputElement).value)) === "123");
  check("pair submit disabled", await page.$eval(".pair-submit", (e) => (e as HTMLButtonElement).disabled));
  await page.keyboard.type("456");
  await page
    .waitForFunction(() => document.querySelector("p[role=status]")?.textContent?.includes("tries left"), {
      timeout: 3000,
    })
    .catch(() => {});
  check("pair wrong code", (await page.$eval("p[role=status]", (e) => e.className)) === "pair-message error");
  check("pair cleared", (await page.$eval(".pair-code", (e) => (e as HTMLInputElement).value)) === "");
  mock.mode = "paired";
  await page.close();
}

// A link that names a host this browser does not know asks first. Once
// added, a host that already knows the browser answers "paired", and the
// app shows its frame again in place of the question.
async function linkToNewHost(browser: Browser, mock: Mock, check: Check, errors: string[]): Promise<void> {
  const context = await browser.createBrowserContext(); // a fresh host list
  const page = await context.newPage();
  await page.setViewport({ width: 1300, height: 800 });
  watch(page, errors);
  const token = "0123456789abcdef0123456789abcdef";
  await page.goto(`${mock.base}/#host=${encodeURIComponent(mock.other)}&t=${token}`, {
    waitUntil: "domcontentloaded",
  });
  await page.waitForSelector(".connect-card .host-url", { timeout: 5000 });
  check(
    "link asks before adding a host",
    (await page.$eval(".host-url", (e) => e.textContent ?? "")).startsWith(mock.other),
  );
  await page.click(".connect-card .btn.primary");
  const shown = await page
    .waitForSelector(".route-shell", { timeout: 5000 })
    .then(() => true)
    .catch(() => false);
  const frame = await page.evaluate(() => [...document.getElementById("app")!.children].map((e) => e.className));
  check("added host shows the frame", shown && JSON.stringify(frame) === '["topbar","body"]', JSON.stringify(frame));
  await context.close();
}

async function docs(browser: Browser, mock: Mock, check: Check, errors: string[]): Promise<void> {
  const page = await browser.newPage();
  watch(page, errors);
  await page.goto(mock.base + "/docs/", { waitUntil: "load" });
  const copies = await page.$$("button.copy");
  check("docs copy buttons", copies.length > 0, String(copies.length));
  if (copies[0]) {
    await copies[0].click();
    await sleep(100);
    const label = await page.evaluate((b) => b.textContent, copies[0]);
    check("docs copy label changes", label === "Copied" || label === "Press ⌘C", String(label));
  }
  check("docs theme switch", (await page.$$(".theme-switch button")).length === 3);
  await page.close();
}
