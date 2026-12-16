import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";

// The main column's right gutter beside the agent panel. The window's own
// scrollbar sits inside it, and the classic (Linux/Windows) bar takes room
// out of the column: measured in Chrome with the route's Team board open, the
// board's right edge stood 12px from the panel's border while the page fit,
// 27px once the page scrolled, so the board jumped and read as detached from
// the panel. Reserving the bar's room keeps it one width: the 15px bar plus
// the 12px margin, a 27px seam that answers the 28px the left gutter (the
// column's own padding) takes.

const css = readFileSync(join(import.meta.dir, "../styles/app.css"), "utf8");
const rule = (selector: string): string => {
  const at = css.indexOf(`\n${selector} {`);
  expect(at).toBeGreaterThan(-1);
  return css.slice(at, css.indexOf("}", at));
};

test("the main column's right gutter is the same with and without a scrollbar", () => {
  const main = rule(".has-panel .main");
  // The panel's border ends the column, so the right padding would only show
  // as dead space beside the board.
  expect(main).toContain("padding-right: 0");
  // The bar's own room is reserved, so its appearance never widens the gutter.
  expect(main).toContain("scrollbar-gutter: stable");
  // The 12px the user asked for between the scrolling column and the panel.
  expect(main).toContain("margin-right: 12px");
});
