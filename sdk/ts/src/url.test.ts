import { expect, test } from "bun:test";
import { trimSlashes } from "./url";

test("only the slashes at the end go", () => {
  expect(trimSlashes("http://daemon/a//")).toBe("http://daemon/a");
  expect(trimSlashes("http://daemon")).toBe("http://daemon");
  expect(trimSlashes("///")).toBe("");
  expect(trimSlashes("")).toBe("");
});

test("slashes in the middle stay", () => {
  const address = `${"/".repeat(1_000_000)}a`;
  expect(trimSlashes(address)).toBe(address);
});
