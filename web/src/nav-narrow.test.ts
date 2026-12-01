import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";

// The narrow sidebar's rules: the sidebar is a container, so its own width
// (180px to 480px by drag) decides when its labels give way, not the window.
// The overflow itself is the browser's to show; these keep the rules from
// drifting back to window-width media queries.

const css = readFileSync(join(import.meta.dir, "../styles/app.css"), "utf8");
const rule = (selector: string): string => {
  const at = css.indexOf(`\n${selector} {`);
  expect(at).toBeGreaterThan(-1);
  return css.slice(at, css.indexOf("}", at));
};

test("the sidebar's rows answer its own width", () => {
  expect(rule(".sidebar")).toContain("container-type: inline-size");
  // The foot's real floor is 245px, measured at the 180px sidebar floor; the
  // switch's labels go before the foot can overflow it.
  expect(css).toContain("@container (max-width: 256px)");
  expect(css).toContain("@container (max-width: 210px)");
  // Past 210px the New route button keeps its word on one line, never wrapped
  // into a second row; a narrower one keeps its icon and its title.
  expect(rule(".nav-new")).toContain("white-space: nowrap");
  expect(rule(".nav-new")).toContain("flex: none");
});

test("the 256px rule belongs to the sidebar's own switch", () => {
  // The sidebar is the container; a theme switch elsewhere (the appearance
  // dialog) must not lose its labels to the sidebar's width.
  const at = css.indexOf("@container (max-width: 256px)");
  expect(at).toBeGreaterThan(-1);
  const block = css.slice(at, css.indexOf("\n}", at));
  const rules = block.split("\n").filter((l) => l.includes("theme-switch"));
  expect(rules).toEqual(["  .sidebar .theme-switch button {", "  .sidebar .theme-switch button span {"]);
});
