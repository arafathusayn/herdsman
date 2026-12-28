// Preloaded before every test file (bunfig.toml): compiled TSX components
// need a document before app imports. Tests install a fresh one as needed.
import { afterEach } from "bun:test";

import { registerReactreTests } from "../reactre.ts";
import { installFakeDocument } from "./test-dom-core.ts";

installFakeDocument();
registerReactreTests();
// A hook in an imported module only applies to the first file that loads it;
// registered here, it disposes mounted roots after every test in every file.
const { disposeMounted } = await import("./test-mount.ts");
afterEach(disposeMounted);
// A toast changes the page seconds later, in whichever test then runs.
const { clearToasts } = await import("./components/toasts.tsx");
afterEach(clearToasts);
