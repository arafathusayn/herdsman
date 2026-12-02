import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";

// The workspace page's rows: a workspace with no agent ("Workspaces without an
// agent"), and the panes inside it. Each row is three cells — the id, the label,
// the panes-or-tabs count — in a fixed 90px + 200px + rest grid. The window
// rule that drops the third cell cannot see what narrows this column, which is
// the agents panel and not the window: at a 1440px window with the panel open at
// 820px the column is 360px, the third cell falls to 0px, the workspace row
// grows from 35.5px to 113.5px, and its text paints across the next column.
// Measured in Chrome in 2px steps the count stops paying at a ~120px cell: the
// column is 503px when the third cell is 120px, so the rows answer the main
// column's own width and drop the count at 460px, beside the tab row's 620 and
// the Files pane's 720.

const css = readFileSync(join(import.meta.dir, "../styles/app.css"), "utf8");
const rule = (selector: string): string => {
  const at = css.indexOf(`\n${selector} {`);
  expect(at).toBeGreaterThan(-1);
  return css.slice(at, css.indexOf("}", at));
};
const container = (max: number): string => {
  const at = css.indexOf(`@container (max-width: ${max}px)`);
  expect(at).toBeGreaterThan(-1);
  return css.slice(at, css.indexOf("\n}", at));
};

test("the workspace rows answer the main column's width", () => {
  // The main column is already the container the tab row reads; the rows join
  // it rather than adding a second one.
  expect(rule(".main")).toContain("container-type: inline-size");
  const block = container(460);
  expect(block).toContain(".workspace-row > summary");
  expect(block).toContain(".shell-row");
  expect(block).toContain("grid-template-columns: 80px minmax(0, 1fr)");
  // The count leaves with the column's width, as it does on a narrow window.
  expect(block).toContain(".workspace-row > summary > :last-child");
  expect(block).toContain(".shell-row > :last-child");
  expect(block).toContain("display: none");
});

test("a workspace row's count ellipsizes instead of painting over the next cell", () => {
  // The shell row's count already carried .clip; the workspace row's did not, so
  // at a narrow column it wrapped the row from 35.5px to 113.5px and painted out
  // of a 0px cell. The class, not a new rule, is what both rows now share.
  const clip = rule(".clip");
  expect(clip).toContain("overflow: hidden");
  expect(clip).toContain("text-overflow: ellipsis");
  expect(clip).toContain("white-space: nowrap");
  expect(clip).toContain("min-width: 0");
});

test("a workspace row's label ellipsizes on one line too", () => {
  // Column 2 is the workspace's label (or a pane's). It had no .clip either, so
  // a long multi-word label wrapped the row from 35.5px to 55px at every column
  // it was given, whichever width the count's cell was at. The class is the
  // same one the count and the shell row's path carry.
  const clip = rule(".clip");
  expect(clip).toContain("white-space: nowrap");
  // The label is column 2 of both rows in the view; see the shell.test.tsx case.
});

test("the narrow-window rule owns only the shell row, and the comment says so", () => {
  // Below 860px the sidebar lies over the page, so the main column is the
  // window. The window rule names .shell-row only; on a workspace row it has
  // never fired, and this change does not widen it. So from a 493px to an 860px
  // column with no panel, the workspace row keeps three cells while the shell
  // row drops to two, and the comment has to say that rather than "both hide
  // the same cell".
  const at = css.indexOf("@media (max-width: 860px)");
  expect(at).toBeGreaterThan(-1);
  const block = css.slice(at, css.indexOf("\n}\n", css.indexOf(".shell-row", at)));
  expect(block).toContain(".shell-row {");
  expect(block).toContain("grid-template-columns: 80px minmax(0, 1fr)");
  // The workspace row is not in it: that is the fact the old comment got wrong.
  expect(block).not.toContain(".workspace-row");

  const comment = css.slice(
    css.indexOf("/* The workspace page's rows"),
    css.indexOf("\n}\n", css.indexOf(".workspace-row > summary > :last-child") + 40),
  );
  // Each number names its own box, because the query measures neither the
  // border box nor clientWidth: the split's bounds are the 493px and 860px
  // column, and the count's 121px cell sits on a 504px one.
  expect(comment).toContain("493");
  expect(comment).toContain("860");
  expect(comment).toContain("460px query box");
  expect(comment).not.toContain("both hide the same cell");
  // The content-box pair the last round used as a bare column width is gone.
  expect(comment).not.toContain("462px");
  expect(comment).not.toContain("828px");
});
