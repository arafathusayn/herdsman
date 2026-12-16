import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";

// What the browser cannot show here: the stylesheet's own rules for the pane's
// screen and the row that switches it. The built app is the browser's proof;
// these keep the rules from drifting back.

const css = readFileSync(join(import.meta.dir, "../styles/app.css"), "utf8");
const rule = (selector: string): string => {
  const at = css.indexOf(`\n${selector} {`);
  expect(at).toBeGreaterThan(-1);
  return css.slice(at, css.indexOf("}", at));
};

test("the terminal view's screen keeps its bars out of the layout", () => {
  const tail = rule(".terminal-view .tail");
  // The pane's own screen scrolls sideways and down; a bar there eats the
  // text's columns and shows at every width the pane is wide. The wheel, the
  // keys and a selection drag still reach the hidden part.
  expect(tail).toContain("scrollbar-width: none");
  // The log view keeps its vertical bar: its text wraps, so a bar costs nothing.
  expect(rule(".tail")).not.toContain("scrollbar-width");
});
