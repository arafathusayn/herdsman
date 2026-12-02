import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";

// The panel's head: close, the pane's name with its status and agent chips, then
// the tools. Measured in Chrome at a 340px panel: the title box shrank to 73px
// while its chips ran 62px past it, painting over the first tool button (tool
// 1228-1260, chip to 1289) with the name itself collapsed to 0px. The row wraps
// the tools under the name instead; at 640px it measured the same as before.

const css = readFileSync(join(import.meta.dir, "../styles/app.css"), "utf8");
const rule = (selector: string): string => {
  const at = css.indexOf(`\n${selector} {`);
  expect(at).toBeGreaterThan(-1);
  return css.slice(at, css.indexOf("}", at));
};

test("the panel's head wraps instead of painting the tools over the chips", () => {
  expect(rule(".panel-head")).toContain("flex-wrap: wrap");
  // The title asks for a chip's width, so the head wraps at a narrow panel and
  // keeps one row at a wide one; the name gives way first and ellipsizes.
  const title = rule(".panel-title");
  expect(title).toContain("flex: 1 1 140px");
  expect(rule(".panel-title h2")).toContain("text-overflow: ellipsis");
  // Under the name, the tools keep the panel's right edge.
  expect(rule(".panel-tools")).toContain("margin-left: auto");
});
