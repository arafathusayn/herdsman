import { expect, test } from "bun:test";
import { HerdsmanError } from "./client";
import { reasonOf } from "./reason";

const failure = (...details: { type: string; value: string }[]) => new HerdsmanError("unknown", "", { details });
const core = "herdsman.core.v1.Error";

test("reads the code and nothing after it", () => {
  // code = "denied", message = "words"
  const value = btoa("\x0a\x06denied\x12\x05words");
  expect(reasonOf(failure({ type: "other", value: "" }, { type: core, value }))).toBe("denied");
  expect(reasonOf(failure({ type: core, value: value.replaceAll("=", "") }))).toBe("denied");
});

test("finds the code wherever it stands", () => {
  const long = "x".repeat(200);
  for (const text of [
    "\x12\x05words\x0a\x06denied", // the message first
    `\x12\xc8\x01${long}\x0a\x06denied`, // with a length of two bytes
    "\x18\xff\xff\xff\xff\xff\xff\xff\xff\xff\x01\x0a\x06denied", // a number that nobody knows
    "\x21\x0a\x01a\x0a\x01b\x0a\x01\x2d\x0a\x01c\x0a\x0a\x06denied", // of 8 and of 4 bytes
    "\x82\x7d\x03abc\x0a\x06denied", // a field with a large number
    "\x0a\x03old\x0a\x06denied", // the last one counts
    "\x0a\x06denied\x08\x05", // field 1 as a number is another one
  ]) {
    expect(reasonOf(failure({ type: core, value: btoa(text) }))).toBe("denied");
  }
  expect(reasonOf(failure({ type: core, value: btoa(`\x0a\xc8\x01${long}`) }))).toBe(long);
});

test("is empty for anything else", () => {
  expect(reasonOf(failure())).toBe("");
  for (const value of ["", "%", btoa("\x0a"), btoa("\x0a\x06den"), btoa("\x12\x05words"), btoa("\x0a\x80\x01x"), btoa("\x0b"), btoa("\x80".repeat(20)), btoa("\x0a\x06denied\x19x")]) {
    expect(reasonOf(failure({ type: core, value }))).toBe("");
  }
});
