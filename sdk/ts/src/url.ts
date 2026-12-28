/** The base address without its trailing slashes, in one pass over it. */
export function trimSlashes(address: string): string {
  let end = address.length;
  while (end > 0 && address[end - 1] === "/") end--;
  return address.slice(0, end);
}
