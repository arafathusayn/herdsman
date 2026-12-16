import { memo } from "@reactre/core";

import { type Member, statusLabel } from "../model.ts";

export function Pill(props: { status: Member["status"] }) {
  // A push carries new member objects: the label is a memo so an unchanged
  // status writes nothing, and a changed one writes its text (as ansi.tsx does).
  const label = memo(() => statusLabel[props.status]);
  return (
    <span class={`pill s-${props.status}`}>
      <span class="dot" aria-hidden="true" />
      {label()}
    </span>
  );
}
