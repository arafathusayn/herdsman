import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";

// The route tab row beside an open panel: eight tabs with labels need about
// 677px of main column, which an open panel leaves far less room for. The row
// answers the main column's own width, not the window's.

const css = readFileSync(join(import.meta.dir, "../styles/app.css"), "utf8");
const rule = (selector: string): string => {
  const at = css.indexOf(`\n${selector} {`);
  expect(at).toBeGreaterThan(-1);
  return css.slice(at, css.indexOf("}", at));
};

test("the tab row answers the main column's width", () => {
  expect(rule(".main")).toContain("container-type: inline-size");
  // The labels go before the row has to scroll: an icon-only row needs ~250px.
  const at = css.indexOf("@container (max-width: 620px)");
  expect(at).toBeGreaterThan(-1);
  expect(css.slice(at, css.indexOf("}", css.indexOf(".tab-label", at)))).toContain("display: none");
  // Tighter padding so a labelled row fits where it used to overflow.
  expect(rule(".tab")).toContain("padding: 9px 8px");
});

test("the tab row keeps its height when its labels go", () => {
  // 39.5px with labels, 36px icon-only: a min-height holds both at 40, so the
  // 620px flip moves nothing below the row.
  expect(rule(".tabs")).toContain("min-height: 40px");
});
