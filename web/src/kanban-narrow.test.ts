import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";

// The kanban's lanes: side by side when their 250px minimum fits, stacked
// otherwise. Measured in Chrome beside an open panel: auto-fit lanes leave no
// sideways scroll at 233-540px of main column and no card clips; the old
// single row scrolled 152-279px at those widths and the bar sat cut off.

const css = readFileSync(join(import.meta.dir, "../styles/app.css"), "utf8");
const rule = (selector: string): string => {
  const at = css.indexOf(`\n${selector} {`);
  expect(at).toBeGreaterThan(-1);
  return css.slice(at, css.indexOf("}", at));
};

test("the kanban's lanes wrap instead of scrolling", () => {
  const kanban = rule(".kanban");
  expect(kanban).toContain("grid-template-columns: repeat(auto-fit, minmax(min(250px, 100%), 1fr))");
  expect(kanban).not.toContain("grid-auto-flow: column");
});
