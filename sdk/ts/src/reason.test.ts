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

test("is empty for anything else", () => {
  expect(reasonOf(failure())).toBe("");
  for (const value of ["", "%", btoa("\x0a"), btoa("\x0a\x06den"), btoa("\x12\x05words"), btoa("\x0a\x80\x01x")]) {
    expect(reasonOf(failure({ type: core, value }))).toBe("");
  }
});
