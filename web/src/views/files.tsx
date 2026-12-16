import { batch, For, memo, onCleanup, Show, signal } from "@reactre/core";
import { map } from "@reactre/core/features/lists";

import { routeFile } from "../api.ts";
import { clock, useClock } from "../clock.ts";
import { Highlight } from "../components/highlight.tsx";
import { Icon } from "../components/icons.tsx";
import { fuzzy } from "../fuzzy.ts";
import { icons } from "../icons.ts";
import { CodeBlock, Markdown } from "../markdown.tsx";
import { ago } from "../model.ts";
import { store } from "../store.ts";
import type { Route, RouteFile } from "../types.ts";
import { toast } from "../ui.ts";
import { useMatchWindow, visibleMatches } from "./match-window.ts";

const folderRank = ["", "reports", "doc", "ref"];
const collapsedByDefault = new Set(["probes"]);
const modes = ["Rendered", "Raw"] as const;
const folderOf = (path: string): string => (path.includes("/") ? path.slice(0, path.indexOf("/")) : "");
// A row in a group holds no search hits; one array, so an unchanged row's highlight memo keeps its value.
const noHits: readonly number[] = [];
function size(value: number): string {
  if (value < 1024) return `${value} B`;
  if (value < 1024 * 1024) return `${(value / 1024).toFixed(1)} KB`;
  return `${(value / 1024 / 1024).toFixed(1)} MB`;
}

interface FilesSnapshot {
  route: Route | null;
  selected: string;
  query: string;
  active: number;
  raw: boolean;
  text: string;
  status: "empty" | "loading" | "loaded" | "error";
  error: string;
  open: Map<string, boolean>;
}
export interface FilesState {
  routeId: string;
  state: () => FilesSnapshot;
  update: (route: Route, selected: string) => void;
  query: (query: string) => void;
  cursor: (index: number) => void;
  raw: (raw: boolean) => void;
  group: (folder: string, open: boolean) => void;
  retry: () => void;
  search: (input: HTMLInputElement | null) => void;
  focusSearch: () => void;
}

/** What the file list depends on: a route whose id, folder, name and files are the same shows the same list. */
function sameFiles(held: Route | null, route: Route): boolean {
  if (held === route) return true;
  if (held === null || held.id !== route.id || held.dir !== route.dir || held.name !== route.name) return false;
  const a = held.files ?? [],
    b = route.files ?? [];
  if (a.length !== b.length) return false;
  for (let i = 0; i < a.length; i++) {
    const x = a[i]!,
      y = b[i]!;
    // An index loop over two lists of the same length: a lookup per file is not needed.
    if (x.path !== y.path || x.size !== y.size || x.modified !== y.modified) return false;
  }
  return true;
}

/** Data and local preferences persist for this route; components own its DOM. */
export function createFilesState(routeId: string): FilesState {
  const [state, setState] = signal<FilesSnapshot>({
    route: null,
    selected: "",
    query: "",
    active: 0,
    raw: false,
    text: "",
    status: "empty",
    error: "",
    open: new Map(),
  });
  const set = (patch: Partial<FilesSnapshot>): void => setState((current) => ({ ...current, ...patch }));
  let search: HTMLInputElement | null = null;
  let requested = "",
    request = 0;
  // The last few documents, newest first: A -> B -> A shows A again without a read.
  const cache = new Map<string, string>();
  const docCacheSize = 8;
  const remember = (key: string, text: string): void => {
    cache.delete(key);
    cache.set(key, text);
    while (cache.size > docCacheSize) cache.delete(cache.keys().next().value!);
  };
  const load = (): void => {
    const current = state();
    const route = current.route;
    if (!route) return;
    const file = route.files?.find((file) => file.path === current.selected);
    const key = JSON.stringify([route.id, current.selected, file?.modified ?? ""]);
    if (requested === key) return;
    requested = key;
    const id = ++request;
    const held = cache.get(key);
    if (held !== undefined) {
      // Reading it again makes it the newest in the cache.
      remember(key, held);
      set({ text: held, status: "loaded", error: "" });
      return;
    }
    set({ status: "loading", error: "" });
    void routeFile(route.id, current.selected)
      .then((text) => {
        if (id !== request) return;
        remember(key, text);
        set({ text, status: "loaded" });
      })
      .catch((error: unknown) => {
        if (id !== request) return;
        requested = "";
        set({ status: "error", error: error instanceof Error ? error.message : String(error) });
      });
  };
  return {
    routeId,
    state,
    update: (route, selected) =>
      batch(() => {
        selected ||= "00-route.md";
        // A push rebuilds the route object, files and all. When the list it carries
        // says what the last did, the held route stays: the groups and their rows
        // read the same objects, so neither is walked again.
        const held = state().route;
        const next = sameFiles(held, route) ? held! : route;
        if (next !== held || state().selected !== selected) set({ route: next, selected });
        load();
      }),
    query: (query) => set({ query, active: 0 }),
    cursor: (active) => set({ active }),
    raw: (raw) => set({ raw }),
    group: (folder, open) => {
      if (state().open.get(folder) !== open) set({ open: new Map([...state().open, [folder, open]]) });
    },
    retry: () => {
      requested = "";
      load();
    },
    search: (input) => {
      search = input;
    },
    focusSearch: () => {
      search?.focus();
      search?.select();
    },
  };
}

function FileRow(props: {
  file: RouteFile;
  hits: readonly number[];
  cursor: boolean;
  showFolder: boolean;
  selected: string;
}) {
  // A push carries new file objects: each part is its own memo, so an unchanged
  // row leaves its text and highlights alone, as the status pill does.
  const age = memo(() => ago(props.file.modified, clock()));
  const slash = memo(() => props.file.path.lastIndexOf("/"));
  const name = memo(() => props.file.path.slice(slash() + 1));
  const dir = memo(() => (slash() < 0 ? "" : props.file.path.slice(0, slash() + 1)));
  // An empty hit list keeps one array, so an unsearched row's highlight memo holds its value.
  const nameHits = memo(() =>
    props.hits.length ? props.hits.filter((hit) => hit > slash()).map((hit) => hit - slash() - 1) : noHits,
  );
  const dirHits = memo(() => (props.hits.length ? props.hits.filter((hit) => hit <= slash()) : noHits));
  return (
    <button
      class={["file-row", props.selected === props.file.path ? "active" : "", props.cursor ? "cursor" : ""]
        .filter(Boolean)
        .join(" ")}
      role="option"
      aria-selected={props.selected === props.file.path ? "true" : "false"}
      title={props.file.path}
      onClick={() => store.go({ file: props.file.path }, false)}
    >
      <Icon paths={icons.file} />
      <span class="file-name">
        <span class="name">
          <Highlight value={name()} hits={nameHits()} />
        </span>
        <Show when={props.showFolder && !!dir()}>
          <span class="dir">
            <Highlight value={dir()} hits={dirHits()} />
          </span>
        </Show>
      </span>
      <small>{age()}</small>
    </button>
  );
}

interface FileGroup {
  folder: string;
  items: RouteFile[];
}
function FileGroupView(props: { group: FileGroup; state: FilesState }) {
  const snapshot = props.state.state;
  const items = map(
    () => props.group.items,
    (item) => item,
    { keyed: (item) => item.path },
  );
  return (
    <details
      class="file-group"
      open={
        snapshot().open.get(props.group.folder) ??
        (props.group.items.some((file) => file.path === snapshot().selected) ||
          !collapsedByDefault.has(props.group.folder))
      }
      onToggle={(event) => props.state.group(props.group.folder, (event.currentTarget as HTMLDetailsElement).open)}
    >
      <summary>
        <Icon paths={icons.folder} />
        <span>{props.group.folder ? `${props.group.folder}/` : "Route files"}</span>
        <span class="count">{String(props.group.items.length)}</span>
      </summary>
      <For each={items()} key={(file) => file().path}>
        {(file) => (
          <FileRow file={file()} hits={noHits} cursor={false} showFolder={false} selected={snapshot().selected} />
        )}
      </For>
    </details>
  );
}

export function FilesView(props: { state: FilesState }) {
  onCleanup(() => props.state.search(null));
  // The rows and the viewer name an age; the shared clock steps them while the tab is open.
  useClock();
  const snapshot = props.state.state;
  const files = memo(() => snapshot().route?.files ?? []);
  const query = memo(() => snapshot().query.trim());
  const text = memo(() => snapshot().text);
  const lines = memo(() => text().split("\n"));
  // An empty query matches nothing: the groups show instead, and 600 files stay unsearched.
  const matches = memo(() => {
    const q = query();
    if (!q) return [];
    return files()
      .map((file) => ({ file, match: fuzzy(q, file.path) }))
      .filter((entry): entry is { file: RouteFile; match: NonNullable<ReturnType<typeof fuzzy>> } => !!entry.match)
      .sort((left, right) => right.match.score - left.match.score);
  });
  const active = memo(() => Math.min(snapshot().active, Math.max(0, matches().length - 1)));
  // One window of a large match set renders; it follows the box's scroll position,
  // and a keyboard walk slides it instead of pointing at a row that is not there.
  const matchWindow = useMatchWindow(() => matches().length);
  if (active() > 0) matchWindow.reveal(active());
  const shown = memo(() => {
    const first = matchWindow.start();
    return matches().slice(first, first + visibleMatches);
  });
  const rows = map(shown, (entry) => entry, { keyed: (entry) => entry.file.path });
  const groups = map(
    () => {
      // Built with push; the map is local, so no copy is shared and one walk groups the files.
      const byFolder = new Map<string, RouteFile[]>();
      for (const file of files()) {
        const folder = folderOf(file.path);
        const list = byFolder.get(folder);
        if (list) list.push(file);
        else byFolder.set(folder, [file]);
      }
      const rank = (folder: string): number => {
        const index = folderRank.indexOf(folder);
        return index >= 0 ? index : collapsedByDefault.has(folder) ? 99 : 50;
      };
      return [...byFolder]
        .sort(([left], [right]) => rank(left) - rank(right) || left.localeCompare(right))
        .map(([folder, items]) => ({
          folder,
          items: items.sort((left, right) => left.path.localeCompare(right.path)),
        }));
    },
    (group) => group,
    { keyed: (group) => group.folder },
  );
  const selectedFile = memo(() => files().find((file) => file.path === snapshot().selected));
  // A push carries a new file list: the count is a memo, so an unchanged count writes no text.
  const count = memo(() =>
    !snapshot().route ? "" : query() ? `${matches().length}/${files().length}` : String(files().length),
  );
  // A push carries new file objects: the size and age line is a memo, so it is rewritten only when it changes.
  const fileMeta = memo(() => {
    const file = selectedFile();
    return file ? `${size(file.size)} · ${ago(file.modified, clock())}` : "";
  });
  let root!: HTMLDivElement, search!: HTMLInputElement;
  const key = (event: KeyboardEvent): void => {
    if (event.key === "Escape") {
      if (search.value) {
        event.preventDefault();
        props.state.query("");
        matchWindow.reset();
      } else search.blur();
      return;
    }
    if (!query() || !matches().length) return;
    if (event.key === "ArrowDown" || event.key === "ArrowUp") {
      event.preventDefault();
      const count = matches().length;
      const next = (active() + (event.key === "ArrowDown" ? 1 : count - 1)) % count;
      props.state.cursor(next);
      matchWindow.reveal(next);
      root.querySelector(".file-groups .file-row.cursor")?.scrollIntoView({ block: "nearest" });
    } else if (event.key === "Enter") {
      event.preventDefault();
      const file = matches()[active()]?.file;
      if (file) store.go({ file: file.path }, false);
    }
  };
  return (
    <div
      class="files"
      ref={(element) => {
        root = element;
      }}
    >
      <div class="file-pane">
        <label class="file-search">
          <Icon paths={icons.search} />
          <input
            type="search"
            placeholder="Search files…"
            aria-label="Search files"
            autocomplete="off"
            spellcheck="false"
            value={snapshot().query}
            ref={(element) => {
              search = element;
              props.state.search(element);
            }}
            onInput={() => {
              props.state.query(search.value);
              matchWindow.reset();
            }}
            onKeyDown={key}
          />
          <span class="files-count">{count()}</span>
          <Show when={query() && matches().length > visibleMatches}>
            <span class="files-shown">{`showing ${Math.min(visibleMatches, matches().length)} of ${matches().length}`}</span>
          </Show>
        </label>
        <div
          class="file-groups"
          role="listbox"
          aria-label="Files"
          onScroll={(event) => matchWindow.follow(event.currentTarget as HTMLElement)}
        >
          <Show when={snapshot().route}>
            <Show
              when={query()}
              fallback={
                <For each={groups()} key={(group) => group().folder}>
                  {(group) => <FileGroupView group={group()} state={props.state} />}
                </For>
              }
            >
              <Show when={matches().length > visibleMatches}>
                <div aria-hidden="true" style={{ height: `${matchWindow.top()}px` }} />
              </Show>
              <For
                each={rows()}
                key={(entry) => entry().file.path}
                fallback={<p class="file-empty">{`No file matches “${query()}”.`}</p>}
              >
                {(entry) => (
                  <FileRow
                    file={entry().file}
                    hits={entry().match.hits}
                    cursor={matches()[active()]?.file.path === entry().file.path}
                    showFolder={true}
                    selected={snapshot().selected}
                  />
                )}
              </For>
              <Show when={matches().length > visibleMatches}>
                <div aria-hidden="true" style={{ height: `${matchWindow.bottom()}px` }} />
              </Show>
            </Show>
          </Show>
        </div>
      </div>
      <section class="viewer" aria-live="polite">
        <div class="viewer-head">
          <Show when={snapshot().route}>
            <div class="viewer-title">
              <h2 title={snapshot().selected}>
                <Show when={snapshot().selected.includes("/")}>
                  <span class="dir">{snapshot().selected.slice(0, snapshot().selected.lastIndexOf("/") + 1)}</span>
                </Show>
                {snapshot().selected.slice(snapshot().selected.lastIndexOf("/") + 1)}
              </h2>
              <Show when={selectedFile()}>
                <p>{fileMeta()}</p>
              </Show>
            </div>
            <div class="seg" role="radiogroup" aria-label="View">
              <For each={modes} key={(mode) => mode}>
                {(mode) => (
                  <button
                    role="radio"
                    title={mode === "Raw" ? "Show the Markdown source" : "Show the file formatted"}
                    aria-checked={snapshot().raw === (mode === "Raw") ? "true" : "false"}
                    class={snapshot().raw === (mode === "Raw") ? "active" : ""}
                    onClick={() => props.state.raw(mode === "Raw")}
                  >
                    {mode}
                  </button>
                )}
              </For>
            </div>
            <button
              class="icon-btn"
              title="Copy the file path"
              aria-label="Copy the file path"
              onClick={async () => {
                try {
                  await navigator.clipboard.writeText(`${snapshot().route?.dir}/${snapshot().selected}`);
                  toast("Copied the file path.");
                } catch {
                  toast("The browser blocked the clipboard.", "error");
                }
              }}
            >
              <Icon paths={icons.copy} />
            </button>
          </Show>
        </div>
        <div class="viewer-body">
          <Show when={snapshot().status === "loaded"}>
            <Show when={snapshot().raw} fallback={<Markdown source={text()} />}>
              <pre class="raw">
                <CodeBlock lines={lines()} lang="md" />
              </pre>
            </Show>
          </Show>
          <Show when={snapshot().status === "loading"}>
            <p class="muted">Loading…</p>
          </Show>
          <Show when={snapshot().status === "error"}>
            <p class="error">{snapshot().error}</p>
            <button type="button" class="btn" onClick={() => props.state.retry()}>
              Try again
            </button>
          </Show>
        </div>
      </section>
    </div>
  );
}
