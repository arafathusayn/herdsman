import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";

// The Log screen's drag hold, as a rule rather than a behaviour: the JS test
// DOM has no layout, so no unit test can see a blank box. The hold used to
// hide the screen (`content-visibility: hidden`) to stop the 400 lines
// re-wrapping on every width change; that left the reader staring at an empty
// panel box mid-drag. It now freezes the box's size instead of hiding its
// text, so the log stays painted at every width while the panel is dragged.

const css = readFileSync(join(import.meta.dir, "../styles/app.css"), "utf8");
const rule = (selector: string): string => {
  const at = css.indexOf(`\n${selector} {`);
  expect(at).toBeGreaterThan(-1);
  return css.slice(at, css.indexOf("}", at));
};

test("a held log keeps its text painted instead of being hidden", () => {
  const held = rule(".tail-held .tail");
  // Hiding the screen is exactly the defect: the user saw an empty box.
  expect(held).not.toContain("content-visibility: hidden");
  // The size holds, so the drag's re-layouts stop paying for the wrapped text.
  expect(held).toContain("contain: size");
});
