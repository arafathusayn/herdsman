import { expect, test } from "bun:test";

import { latest } from "./latest.ts";

test("only the newest read may write", () => {
  const reads = latest();
  const first = reads.begin();
  const second = reads.begin();
  expect(reads.current(first)).toBe(false);
  expect(reads.current(second)).toBe(true);
});

test("a page that went refuses every read still out, and every read made after", () => {
  const reads = latest();
  const early = reads.begin();
  const late = reads.begin();
  reads.stop();
  expect(reads.current(early)).toBe(false);
  expect(reads.current(late)).toBe(false);
  // A read made after the page went is the newest of nothing.
  expect(reads.current(reads.begin())).toBe(false);
});
