import type { HerdsmanError } from "./client";

/**
 * The code of the herdsman.core.v1.Error that came with a failure, such as "denied".
 * Empty when there is none. It says more than `error.code`, which the binding needs.
 */
export function reasonOf(error: HerdsmanError): string {
  const detail = error.details.find(({ type }) => type === "herdsman.core.v1.Error");
  if (detail === undefined) return "";
  try {
    return textAt(1, Uint8Array.from(atob(detail.value), (character) => character.charCodeAt(0)));
  } catch {
    return "";
  }
}

/**
 * The text of one field of an encoded message, wherever it stands among the others. The
 * last one counts, and it is empty when there is none. Throws when the message is broken.
 */
function textAt(wanted: number, bytes: Uint8Array): string {
  let at = 0;
  let text = "";
  const varint = (): number => {
    // Longer numbers lose digits here. Only tags and lengths are used, and those fit.
    let value = 0;
    for (let place = 1; ; place *= 128) {
      const byte = bytes[at++];
      if (byte === undefined) throw new Error("broken");
      value += (byte & 0x7f) * place;
      if (byte < 0x80) return value;
    }
  };
  while (at < bytes.length) {
    const tag = varint();
    const start = at;
    switch (tag % 8) {
      case 0:
        varint();
        break;
      case 1:
        at += 8;
        break;
      case 2: {
        const length = varint(); // This moves the place, so it stands alone.
        at += length;
        break;
      }
      case 5:
        at += 4;
        break;
      default:
        throw new Error("broken");
    }
    if (at > bytes.length) throw new Error("broken");
    if (Math.floor(tag / 8) !== wanted || tag % 8 !== 2) continue;
    const end = at;
    at = start;
    varint();
    text = new TextDecoder().decode(bytes.subarray(at, end));
    at = end;
  }
  return text;
}
