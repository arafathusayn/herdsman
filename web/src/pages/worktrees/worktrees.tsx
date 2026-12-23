import type { ResourcesResponse } from "@herdsman/sdk/herdsman/daemon/v1/ledger";
import { For, onCleanup, Show, signal } from "@reactre/core";

import { latest } from "../../latest.ts";
import { services } from "../../sdk/index.ts";
import { Failure, fieldValue, NotServed, PageFrame } from "../load.tsx";

export function WorktreesPage() {
  const [commonDir, setCommonDir] = signal("");
  const [task, setTask] = signal("");
  const [reply, setReply] = signal<ResourcesResponse | null>(null);
  const [error, setError] = signal<unknown>(undefined);

  // Two lookups can be out at once: only the one made last may change the page,
  // and a page that went takes none of them.
  const reads = latest();
  onCleanup(() => reads.stop());
  const look = async (event: Event) => {
    event.preventDefault();
    const mine = reads.begin();
    setError(undefined);
    setReply(null);
    try {
      const found = await services().ledger.resources({ commonDir: commonDir().trim(), task: task().trim() });
      if (reads.current(mine)) setReply(() => found);
    } catch (failure) {
      if (reads.current(mine)) setError(() => failure);
    }
  };

  return (
    <PageFrame title="Worktrees" lead="What each task holds, and what taking it down would do.">
      <form class="page-form" onSubmit={look}>
        <label class="field">
          Repository git folder
          <input
            required
            placeholder="/path/to/repo/.git"
            value={commonDir()}
            onInput={(event) => setCommonDir(fieldValue(event))}
          />
        </label>
        <label class="field">
          Task
          <input required value={task()} onInput={(event) => setTask(fieldValue(event))} />
        </label>
        <button class="btn primary" type="submit" disabled={!commonDir().trim() || !task().trim()}>
          Show resources
        </button>
      </form>
      <Show when={error() !== undefined}>
        <Failure error={error()} what="The resource ledger" />
      </Show>
      <Show when={reply()}>
        {(found) => (
          <>
            <h2 class="page-h2">Resources</h2>
            <Show when={(found().records ?? []).length > 0} fallback={<p class="page-empty">Nothing recorded.</p>}>
              <ul class="page-list">
                <For each={found().records ?? []} key={(record) => `${record.kind}:${record.id}`}>
                  {(record) => (
                    <li class="page-row">
                      <div class="page-row-main">
                        <strong>{`${record.kind ?? ""} ${record.id ?? ""}`}</strong>
                        <span class="page-sub">{record.command}</span>
                      </div>
                      <Show when={record.adopted}>
                        <span class="badge">adopted</span>
                      </Show>
                    </li>
                  )}
                </For>
              </ul>
            </Show>
            <h2 class="page-h2">Teardown plan</h2>
            <Show when={(found().plan?.lines ?? []).length > 0} fallback={<p class="page-empty">Nothing to do.</p>}>
              <ul class="page-list">
                <For each={found().plan?.lines ?? []} key={(line) => `${line.kind}:${line.id}`}>
                  {(line) => (
                    <li class="page-row">
                      <div class="page-row-main">
                        <strong>{`${line.kind ?? ""} ${line.id ?? ""}`}</strong>
                        <span class="page-sub">{line.class}</span>
                      </div>
                      <span class="badge">{line.action}</span>
                    </li>
                  )}
                </For>
              </ul>
            </Show>
          </>
        )}
      </Show>
      <NotServed
        what="Teardown, clean, down and undo"
        terminal="herdsman teardown | clean | down <task>, herdsman undo"
      />
    </PageFrame>
  );
}
