# OpenBone player bundle (vendored)

- Package: `@openbone/player` **0.4.21** (MIT).
- Upstream: https://github.com/UXCentury/open-bone
- File: `openbone-player.js` — classic script (IIFE); defines
  `<openbone-player>` and `window.OpenBone`.
- Build: `buildWebBundle({ format: "iife", scripts: false, minify: true })`
  (without the QuickJS sandbox). Documents with scripts still load, but their
  scripts are skipped with a console warning; the 2D-studio prototype uses
  frame animations and embedded audio only.
- License copy: `OPENBONE-PLAYER-LICENSE.txt`.

The bundled prototype demo `webui/js/examples/studio2d/demo.obonb` (served as
`js/examples/studio2d/demo.obonb`) is the
synthetic 8-frame/8-fps OpenBone spike document (8 PNG frames + WAV, events and
state machine); it is generated test data, not a third-party asset.

Rebuild from a checkout with the package installed:

```js
import { buildWebBundle } from "@openbone/player/bundle";
import { writeFile } from "node:fs/promises";
await writeFile(
  "webui/js/vendor/openbone-player.js",
  await buildWebBundle({ format: "iife", scripts: false, minify: true }),
);
```

The current package.json in this working tree does not declare
`@openbone/player` yet (the parallel OpenBone work added the core/runtime/CLI
packages). The vendored artifact matches 0.4.21; when the dependency is added
formally, rebuild with the command above.
