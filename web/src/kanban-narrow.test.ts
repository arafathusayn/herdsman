import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";

// The kanban's lanes: side by side when their minimum fits, stacked otherwise.
// Measured in Chrome beside an open panel: auto-fit lanes leave no sideways
// scroll and no card clips at these widths. The minimum is 240, not 250: the
// main column's gutter beside the panel takes the 15px scrollbar out of the
// column, and at 1440px wide with the default 640px panel the board has 497px
// — two lanes at 250 need 512 and stacked, two at 242 need 496 and fit on the
// last device pixel, two at 240 leave the row 5px of slack.

const css = readFileSync(join(import.meta.dir, "../styles/app.css"), "utf8");
const rule = (selector: string): string => {
  const at = css.indexOf(`\n${selector} {`);
  expect(at).toBeGreaterThan(-1);
  return css.slice(at, css.indexOf("}", at));
};

test("the kanban's lanes wrap instead of scrolling", () => {
  const kanban = rule(".kanban");
  expect(kanban).toContain("grid-template-columns: repeat(auto-fit, minmax(min(240px, 100%), 1fr))");
  expect(kanban).not.toContain("grid-auto-flow: column");
});
