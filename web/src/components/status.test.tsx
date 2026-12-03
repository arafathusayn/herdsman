import { beforeEach, expect, test } from "bun:test";

import { signal } from "@reactre/core";

import type { Member } from "../model.ts";
import { ops, resetOps } from "../test-dom-core.ts";
import { mount } from "../test-mount.ts";
import { installDom } from "../testdom.ts";
import { Pill } from "./status.tsx";

beforeEach(installDom);

// A push carries new member objects, so the pill renders again with the same
// status. Its text must be left alone then, and follow a real status change.
const member = (status: Member["status"]) => ({ status }) as unknown as Pick<Member, "status">;

test("a push with the same status writes no text; a new status does", () => {
  const [current, setMember] = signal(member("working"));
  const pill = mount(() => <Pill status={current().status} />);
  expect(pill.className).toBe("pill s-working");
  expect(pill.textContent).toBe("Working");

  resetOps();
  setMember(member("working"));
  expect(Object.values(ops).reduce((x, y) => x + y, 0)).toBe(0);

  setMember(member("blocked"));
  expect(pill.className).toBe("pill s-blocked");
  expect(pill.textContent).toBe("Needs input");
  expect(ops.textWrites + ops.inserts + ops.removes).toBeGreaterThan(0);
});
