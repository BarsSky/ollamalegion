# OpenBone core browser bundle (vendored)

- Package: `@openbone/core` **0.4.21** (MIT), entry `@openbone/core/lite`.
- Upstream: https://github.com/UXCentury/open-bone
- File: `openbone-core.js` — classic script (IIFE); defines `window.OpenBoneCore`
  with exactly the helpers used by the 2D-studio prototype:
  `createDocument`, `newId`, `serialize`, `serializeBinary`, `parseDocument`,
  `gridSheetFrames`, `parseSheetJson`.
- The `lite` entry excludes the editor op registry and `DocumentStore` (which
  pull in zod); esbuild tree-shakes the rest down to the small bundle used by
  the page.
- License copy: `OPENBONE-CORE-LICENSE.txt`.

Rebuild from a checkout with `@openbone/core@0.4.21` installed:

```js
// entry.mjs
export { createDocument, newId, serialize } from "@openbone/core/lite";
export { serializeBinary, parseDocument } from "@openbone/core/lite";
export { gridSheetFrames, parseSheetJson } from "@openbone/core/lite";

import { build } from "esbuild";
await build({
  entryPoints: ["entry.mjs"],
  bundle: true,
  format: "iife",
  globalName: "OpenBoneCore",
  platform: "browser",
  target: "es2020",
  minify: true,
  outfile: "webui/js/vendor/openbone-core.js",
});
```

The player bundle (`openbone-player.js`) remains the runtime for preview;
`openbone-core.js` is only used to build a document from a PNG sprite sheet and
to serialize/download it. Neither bundle involves a server request.
