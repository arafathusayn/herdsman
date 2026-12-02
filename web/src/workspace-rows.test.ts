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

test("the narrow-window rule stays for the overlay layout", () => {
  // Below 860px the sidebar lies over the page, so the main column is the
  // window and the window's own rule still owns that case. Both hide the same
  // cell, so a column that is both narrow and short is laid out once.
  const at = css.indexOf("@media (max-width: 860px)");
  expect(at).toBeGreaterThan(-1);
  expect(css.slice(at, css.indexOf("\n}", css.indexOf(".shell-row", at)))).toContain(
    "grid-template-columns: 80px minmax(0, 1fr)",
  );
});
