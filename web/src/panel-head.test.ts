import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";

// The panel's head: close, the pane's name with its status and role and agent
// chips, then the tools. Measured in Chrome across every panel width from 340 to
// 800 in 2px steps, for one, two and three chips and short and long names, with
// the app's own single-label pills: the tools sit on the title's line from 528px
// for every chip set (the title's 260px basis decides that), the chips wrap among
// themselves under the name instead of shrinking or painting over anything, and
// the head is one row only where that line also holds the name, every chip and
// the tool row (528px with one or two chips, 688-716px with three). It is never
// taller than three rows (100px at the 340px floor), and the name's line is
// centred on the close's, so a one-row head matches the old layout's vertical
// position. The rules these replaced (a wrapping title with a 140px basis, a
// greedy name) left 44 four-row cases and 46 with the close centred against a
// 131px title.

const css = readFileSync(join(import.meta.dir, "../styles/app.css"), "utf8");
const rule = (selector: string): string => {
  const at = css.indexOf(`\n${selector} {`);
  expect(at).toBeGreaterThan(-1);
  return css.slice(at, css.indexOf("}", at));
};

test("the panel's head wraps instead of painting the tools over the chips", () => {
  // The head centres its parts, so a one-row head puts the name's line on the
  // 32px close's centre; the close then pins itself to the first line and the
  // tool row hangs off the last, so a tall title keeps the close beside the name
  // and the icons in the head's bottom corner.
  const head = rule(".panel-head");
  expect(head).toContain("flex-wrap: wrap");
  expect(head).toContain("align-items: center");
  expect(rule(".panel-head > .icon-btn")).toContain("align-self: flex-start");
  // The title asks for more than one chip's width, so the head gives the tools a
  // row of their own as soon as a name stub and the chips would not fit beside.
  expect(rule(".panel-title")).toContain("flex: 1 1 260px");
  const tools = rule(".panel-tools");
  expect(tools).toContain("margin-left: auto");
  expect(tools).toContain("align-self: flex-end");
});

test("the title keeps one line and wraps its chips inside it", () => {
  // The title is a single line: the name, then a row of chips that wraps within
  // itself, so the head never stacks the name and the chips as separate rows.
  const title = rule(".panel-title");
  expect(title).toContain("flex-wrap: nowrap");
  expect(title).toContain("align-items: flex-start");
  // The name has a minimum 40px flex basis and never shrinks under it: a short
  // name renders at its own text width (the chips 8px after it), a long one
  // ellipsizes at the space left, and the name is never 0.
  const h2 = rule(".panel-title h2");
  expect(h2).toContain("flex: 1 0 40px");
  expect(h2).toContain("max-width: max-content");
  expect(h2).toContain("text-overflow: ellipsis");
  // A chip keeps its own width; the sub row wraps instead.
  const sub = rule(".panel-title .sub");
  expect(sub).toContain("flex: 0 1 auto");
  expect(sub).toContain("flex-wrap: wrap");
  expect(rule(".panel-title .sub > *")).toContain("flex: none");
});
