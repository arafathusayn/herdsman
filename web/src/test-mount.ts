import { attach } from "@reactre/core";
import type { Child } from "@reactre/core/jsx-runtime";

import type { FakeElement } from "./test-dom-core.ts";

const mounted: (() => void)[] = [];
/** Dispose every root still held. The test preload runs this after every test in every file. */
export function disposeMounted(): void {
  for (const dispose of mounted.splice(0).reverse()) dispose();
}

/**
 * Mount a real component, retaining its owner until the test ends. All tests share the fake document and this one list,
 * so the suite does not run under `--concurrent`: the test that ends first would dispose the components of the others.
 */
export function mount(view: () => Child, box: HTMLElement = document.createElement("div")): FakeElement {
  mounted.push(attach(view, box));
  const root = [...box.childNodes].find((node) => node.nodeType === 1);
  if (!root) throw new Error("The component did not render an element");
  return root as unknown as FakeElement;
}
