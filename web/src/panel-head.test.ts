import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";

// The panel's head: close, the pane's name with its status and role and agent
// chips, then the tools. Measured in Chrome across every panel width from 340 to
// 800 in 20px steps, for one, two and three chips and short and long names: the
// head wraps its tools under the name below a 412px panel, and inside the title
// the chips wrap onto a second line rather than shrink or paint over anything.
// The figure those rules replaced (a 140px title basis, a greedy name) left 44
// overlaps, 14 chips outside the panel and 70 cases with no name at all.

const css = readFileSync(join(import.meta.dir, "../styles/app.css"), "utf8");
const rule = (selector: string): string => {
  const at = css.indexOf(`\n${selector} {`);
  expect(at).toBeGreaterThan(-1);
  return css.slice(at, css.indexOf("}", at));
};

test("the panel's head wraps instead of painting the tools over the chips", () => {
  expect(rule(".panel-head")).toContain("flex-wrap: wrap");
  // The title asks for a chip's width, so the head wraps at a narrow panel and
  // keeps one row at a wide one; the head takes an extra row only for the tools.
  expect(rule(".panel-title")).toContain("flex: 1 1 160px");
  expect(rule(".panel-tools")).toContain("margin-left: auto");
});

test("the title wraps its chips and keeps a stub for the name", () => {
  // The title is a wrapping row too: chips take a second line inside it rather
  // than run past the title box over the tools.
  const title = rule(".panel-title");
  expect(title).toContain("flex-wrap: wrap");
  // The name never collapses to nothing and never stretches a short name out:
  // it keeps a 40px stub and stops growing at its own text width.
  const h2 = rule(".panel-title h2");
  expect(h2).toContain("min-width: 40px");
  expect(h2).toContain("max-width: max-content");
  expect(h2).toContain("text-overflow: ellipsis");
  // A chip keeps its own width; the sub gives way instead.
  const sub = rule(".panel-title .sub");
  expect(sub).toContain("flex: 0 1 auto");
  expect(sub).toContain("flex-wrap: wrap");
  expect(rule(".panel-title .sub > *")).toContain("flex: none");
});
