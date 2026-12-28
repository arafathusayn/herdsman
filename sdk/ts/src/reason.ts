import type { HerdsmanError } from "./client";

/**
 * The code of the herdsman.core.v1.Error that came with a failure, such as "denied".
 * Empty when there is none. It says more than `error.code`, which the binding needs.
 */
export function reasonOf(error: HerdsmanError): string {
  const detail = error.details.find(({ type }) => type === "herdsman.core.v1.Error");
  if (detail === undefined) return "";
  let bytes: Uint8Array;
  try {
    bytes = Uint8Array.from(atob(detail.value), (character) => character.charCodeAt(0));
  } catch {
    return "";
  }
  // The code is field 1, a text, and a server writes the fields in order. It is short, so
  // its length is one byte.
  const [tag, length] = bytes;
  if (tag !== 0x0a || length === undefined || length > 0x7f || bytes.length < 2 + length) return "";
  return new TextDecoder().decode(bytes.subarray(2, 2 + length));
}
