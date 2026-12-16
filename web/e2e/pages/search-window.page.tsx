// The Docs and Artifacts match lists: a long search renders one window and
// scrolling moves it, so every match is reachable with a wheel, a scrollbar or
// touch in a real layout, not only with the arrow keys.
import { attach } from "@reactre/core";

import { applyCodeTheme } from "../../src/appearance.ts";
import type { Artifact, Route, RouteFile } from "../../src/types.ts";
import { artifactPath, ArtifactsView, createArtifactsState } from "../../src/views/artifacts.tsx";
import { createFilesState, FilesView } from "../../src/views/files.tsx";
import { check, equal, flush, q, run, typeIn } from "./lib.ts";

const when = "2026-11-03T10:00:00Z";
const many = 600;

/** The box scrolls as the panel's own CSS makes it; the fixture has no stylesheet. */
function scrollBox(list: HTMLElement): void {
  // `.file-pane` gives the list a grid track of its own, so its padding is
  // inside a fixed height rather than part of a content-sized box.
  const frame = document.createElement("div");
  frame.style.display = "grid";
  frame.style.gridTemplateRows = "minmax(0, 1fr)";
  frame.style.height = "400px";
  list.parentNode!.insertBefore(frame, list);
  frame.appendChild(list);
  list.style.minHeight = "0";
  list.style.overflowY = "auto";
}

/** Scroll to a row height and report it as a wheel or a scrollbar drag does. */
function scrollTo(list: HTMLElement, top: number): void {
  list.scrollTop = top;
  list.dispatchEvent(new Event("scroll"));
}

const rows = (list: HTMLElement): string[] =>
  [...list.querySelectorAll(".file-row")].map((row) => row.getAttribute("title") ?? "");

await run(async () => {
  const files: RouteFile[] = Array.from({ length: many }, (_, i) => ({
    path: `reports/f${String(i).padStart(3, "0")}-report.md`,
    size: 1000 + i,
    modified: when,
  }));
  const route: Route = {
    id: "docs",
    name: "docs",
    dir: "/work/docs",
    title: "Docs",
    live: true,
    orchestrator_pane: "p1",
    tasks: null,
    checklist: null,
    run_state: null,
    files,
    modified: when,
  };
  const artifacts: Artifact[] = Array.from({ length: many }, (_, i) => ({
    root: "/work/reports",
    path: `r${String(i).padStart(3, "0")}-report.html`,
    size: 1000 + i,
    modified: when,
  }));
  const original = window.fetch;
  window.fetch = (async (input: RequestInfo | URL) => {
    const url = String(input);
    if (url.includes("/api/artifacts/open")) return Response.json({ url: "data:text/html,%3Cp%3Ex%3C/p%3E" });
    if (url.includes("/api/artifacts?")) return Response.json({ artifacts });
    return new Response("# x");
  }) as typeof fetch;
  applyCodeTheme("off", false);
  const root = q(document, "#app");
  const fixtureStyle = document.createElement("style");
  fixtureStyle.textContent = ".file-row { box-sizing: border-box; height: 40px; }";
  document.head.appendChild(fixtureStyle);
  try {
    const filesState = createFilesState(route.id);
    const filesDispose = attach(() => <FilesView state={filesState} />, root);
    try {
      filesState.update(route, "");
      await flush();
      const input = q<HTMLInputElement>(root, ".file-pane input[type=search]");
      typeIn(input, "report");
      await flush();
      const list = q(root, ".file-pane .file-groups");
      scrollBox(list);
      await flush();
      equal("files: one window renders", list.querySelectorAll(".file-row").length, 200);
      equal("files: the window starts at the first match", rows(list)[0], files[0]!.path);
      check(
        "files: the box scrolls past the rendered window",
        list.scrollHeight > list.clientHeight * 2,
        `${list.scrollHeight}/${list.clientHeight}`,
      );
      scrollTo(list, 40 * 250);
      await flush();
      equal("files: a wheel or scrollbar position slides the window", rows(list)[0], files[250]!.path);
      scrollTo(list, 40 * many);
      await flush();
      equal("files: the last match is reachable by scrolling", rows(list).at(-1), files.at(-1)!.path);
      equal("files: the window stays bounded at the end", rows(list).length, 200);
      scrollTo(list, 0);
      await flush();
      equal("files: scrolling back reaches the first match again", rows(list)[0], files[0]!.path);
    } finally {
      filesDispose();
    }

    const artifactsState = createArtifactsState(route.id);
    const artifactsDispose = attach(() => <ArtifactsView state={artifactsState} />, root);
    try {
      artifactsState.update("");
      artifactsState.start();
      await flush();
      await flush();
      artifactsState.stop();
      const input = q<HTMLInputElement>(root, ".file-pane input[type=search]");
      typeIn(input, "report");
      await flush();
      const list = q(root, ".file-pane .file-groups");
      scrollBox(list);
      await flush();
      equal("artifacts: one window renders", list.querySelectorAll(".file-row").length, 200);
      equal("artifacts: the window starts at the first match", rows(list)[0], artifactPath(artifacts[0]!));
      scrollTo(list, 40 * 250);
      await flush();
      equal("artifacts: a wheel or scrollbar position slides the window", rows(list)[0], artifactPath(artifacts[250]!));
      scrollTo(list, 40 * many);
      await flush();
      equal("artifacts: the last match is reachable by scrolling", rows(list).at(-1), artifactPath(artifacts.at(-1)!));
      equal("artifacts: the window stays bounded at the end", rows(list).length, 200);
    } finally {
      artifactsState.stop();
      artifactsDispose();
    }
  } finally {
    fixtureStyle.remove();
    window.fetch = original;
    applyCodeTheme("match", false);
  }
});
