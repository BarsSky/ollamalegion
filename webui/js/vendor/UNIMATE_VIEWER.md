# UniMate GLB viewer bundle

`unimate-viewer.bundle.js` is a local, offline bundle of:

- Three.js 0.160.0 (`three`)
- `examples/jsm/loaders/GLTFLoader.js`
- `examples/jsm/controls/OrbitControls.js`

It exposes `window.UnimateThree = { THREE, GLTFLoader, OrbitControls }` for
`webui/js/modules/unimate-viewer.js`. The license is in
`THREE-LICENSE.txt`.

Rebuild from a checkout with `esbuild` (already a dev dependency):

```js
// entry.js
import * as THREE from 'three';
import { GLTFLoader } from 'three/examples/jsm/loaders/GLTFLoader.js';
import { OrbitControls } from 'three/examples/jsm/controls/OrbitControls.js';
window.UnimateThree = { THREE, GLTFLoader, OrbitControls };
```

```sh
esbuild entry.js --bundle --format=iife --minify --target=es2018 \
  --outfile=webui/js/vendor/unimate-viewer.bundle.js
```

The viewer only reads GLB artifacts through the existing admin surface
`/api/v1/unimate/artifacts/...` with session headers; it does not embed or expose
worker tokens.
