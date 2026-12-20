# UniMate: 3D animation service (`unimateworker` + `unimate-engine` + WebUI)

> **Version:** 1.1 (2026-12-19, R911) · **Status:** contract, worker, engine bridge,
> mock, WebUI, and compose are ready; without a GPU, verified on the built-in
> synthetic mode and the Python mock. On 2026-12-19 `unimateworker` and
> `unimate-engine` were started locally, and real `preprocess` plus a GPU run on
> RTX 3070 (8 GB) were verified with UniMate's `Eagle.glb` example; cross-stand
> acceptance remains separate.
>
> **Related documents:** [technical specification plan](../plans/archive/2026-12-16-unimate-animation-service.ru.md),
> [media-engines.ru.md](media-engines.ru.md) (`http_json` protocol),
> [backend-type-isolation.md](../architecture/backend-type-isolation.md),
> [trainer-engines.ru.md](trainer-engines.ru.md) (worker queue).

## 1. What it is

```
клиент ──► балансер ──► unimateworker ──HTTP(http_json)──► unimate-engine ──► UniMate
 /v1/unimate/*            очередь, риги,                   /preprocess        rig_preprocess
 /api/v1/unimate/*        прогресс, отмена,                /generate          unimate.inference.sample
 (WebUI)                  артефакты                        /cancel            data_process.mesh_animation
                                                            /load /unload      .animate_motion
```

- **`unimateworker`** (`cmd/unimateworker`) - a lightweight Go binary without cgo/GPU.
  Holds the engine catalog, the rig (asset) catalog, the job queue, progress,
  cancellation, artifacts, and self-registers in the balancer as `backendType: "unimate"`.
- **`unimate-engine`** - a heavy Python image (torch CUDA 12.4, bpy 4.0, UniMate).
  Works over the `http_json` protocol. The image and weights are separate from the stand project.
- **WebUI** - the "Animation" menu item (`#unimate`), page
  `webui/js/modules/unimate-page.js`: worker/model selection, rig upload and
  annotation, generation form with presets, jobs with progress/cancel/artifacts.

**License.** The UniMate code is MIT, the `Linzhan/UniMate` checkpoints are **CC BY-NC 4.0**
(non-commercial use). This is written on the WebUI page and duplicated
in the catalog (`notices`, the models' `license` field). For a commercial product,
UniMate checkpoints must not be included.

## 2. Verified UniMate facts

- Repository https://github.com/Friedrich-M/UniMate, MIT code.
- HuggingFace checkpoints `Linzhan/UniMate`:
  - `unimate_uniml3d_f60_v3` - recommended, any skeletons, checkpoint
    `checkpoints/checkpoint_step_150000.pt` (1.19 GB);
  - `unimate_mixamo_f60_v2` - humanoids, `checkpoint_step_120000.pt` (0.77 GB);
  - `unimate_truebones_f60_v2` - animals, `checkpoint_step_80000.pt` (0.77 GB).
- Text encoder `google/flan-t5-base` is downloaded from HuggingFace on first launch.
- Environment: Python 3.10, `torch==2.5.1+cu124`, `torchvision==0.20.1+cu124`,
  `transformers==5.16.1`, `numpy`, `einops`, `torchdiffeq`, `torch-geometric`,
  `accelerate`, `spacy`, `num2words`, `huggingface_hub`, `tyro`, `rich`,
  `loguru`, `imageio`, `imageio-ffmpeg`, `openai`, `google-genai`,
  `Motion` (git), `clip` (git), **`bpy==4.0.0`** (Blender index).
- Commands (from the root of the UniMate repository):
  - `python -m data_process.rig_preprocess run --input RIG --output_dir ASSET --no_review`;
  - `python -m unimate.inference.sample --exp_dir RUN --asset ASSET --prompt "..." --num_repetitions N --output_dir SAMPLES --batch_size 1 [--seed S] [--cfg_scale F]`;
  - `python -m data_process.mesh_animation.animate_motion --dataset_type general --anim_path MOTION.npy --char_path ASSET/<name>.glb --cond_path ASSET/cond.npy --output_dir OUT`.

## 3. Ports and surfaces

| Port | Service | Note |
|---|---|---|
| 18080 / 18081 | balancer (client / admin) | `LB_PORT`, `LB_ADMIN_PORT` |
| 18100 | `unimateworker` | `UnimatePort` / `DefaultUnimateWorkerPort` |
| 18101 | `unimate-engine` | engine address in the catalog, not a balancer backend |

Balancer:

- `/v1/unimate/*` - client surface (rewritten to `/api/unimate/*`);
- `/api/unimate/*` - the worker's native contract;
- `/api/v1/unimate/*` - WebUI admin surface (balancer session/token,
  selects a backend by `?backend=` and injects the worker token).

Type `unimate` is an orthogonal class: it is not part of `ModeBackendTypes` as a
text type, is not selected for `/api/generate` and `/v1/chat/*`, and is excluded
from default allowed types and text VRAM pools. The balancer health check is the
worker's `GET /health` (without a token). The balancer VRAM gate (`balancing.unimate`)
reads `limits.vramEstimateMb` from `capabilities`, free VRAM from the common
metrics (imageResources/pool) and holds the card lock; if VRAM is insufficient -
`503` with numbers, if the card is busy - `409 unimate_gpu_busy`. The gate does
not apply to rig upload, annotation, status, cancellation, and artifacts.

### 3.1 Machine-readable contract (`GET /api/v1/unimate/contract`)

For external agents, the balancer publishes a self-contained contract on the
admin surface (same auth as other `/api/v1/*` endpoints). It returns the three
surfaces (`/v1/unimate`, `/api/unimate`, `/api/v1/unimate`) with actual base
URLs and ports, auth rules (`X-API-Token` on client calls when auth is enabled;
admin token/session on `/api/v1/*`; the worker token is injected by the
balancer), JSON-Schema tools `list_animation_rigs`, `generate_animation`, and
`get_animation_job`, limits (prompt up to 300 chars, repetitions 1–4, seed
default 0, cfgScale 1–10 with default 3, formats `glb` and `glb+fbx`, one rig),
error codes, and curl examples for the full cycle.

Artifacts remain authenticated: external agents use
`/v1/unimate/artifacts/{job}/{name}` with the same client token. Signed public
artifact URLs are not implemented; this is an open decision.

### 3.2 Model-facing balancer tools (variant B, R953–R954)

The balancer declares and executes `list_animation_rigs`, `generate_animation`
and `get_animation_job` in chat, on both `/v1/chat/completions` and `/api/chat`
(including the generic path when `LB_ONE_INFERENCE` is enabled). Tools are added
only when a healthy unimate backend has a ready engine/model and at least one
preprocessed rig. `LB_UNIMATE_TOOL_INJECT=auto` (default) injects only for
clients that sent `tools[]`; `always` injects for everyone; `off` disables the
feature. If the client already declared a tool with the same name, the balancer
backs off.

`generate_animation` returns a `jobId` immediately (asynchronous job);
`get_animation_job` reads status/progress/artifacts. The worker token stays in
the balancer's request header and never reaches the tool result. Server tools
are removed on the model's second turn so it cannot loop on the rig catalog.
A live smoke against a real worker remains a separate next step.

## 4. Worker contract (`/api/unimate/*`)

All endpoints except `/health` require `X-API-Token` (an empty token means dev mode).
Errors: `{"error":{"code","message","hint"?}}`. The worker reuses
`internal/genapi` and `internal/genjob`, adding the unimate card shape
(`JobView`/`JobFilter`).

### 4.1 `GET /api/unimate/capabilities`

```json
{
  "source": "catalog:config/unimate-catalog.json",
  "surface": "/api/unimate",
  "kind": "unimate",
  "formats": {"motion": ["glb", "fbx", "png"]},
  "limits": {
    "maxActive": 4, "vramEstimateMb": 6000, "maxPromptChars": 300,
    "maxAssetMb": 150, "maxRepetitions": 4, "maxJointCount": 70
  },
  "engines": [{
    "id": "unimate-uniml3d", "kind": "motion", "protocol": "http_json",
    "status": "ready", "cancelGenerating": true, "lifecycle": false,
    "models": [{
      "id": "unimate_uniml3d_f60_v3", "formats": ["glb", "fbx", "png"],
      "vramEstimateMb": 6000, "maxFrames": 60, "frames": 60, "fps": 30,
      "license": "CC BY-NC 4.0", "default": true,
      "install": {"ready": false, "reason": "модель не установлена", "dir": "..."}
    }]
  }]
}
```

`status: disabled` means an engine declared in the catalog but disabled
(`enabled` did not resolve to true). `limits.vramEstimateMb` is the maximum over
enabled models; the balancer VRAM gate reads it. `maxFrames`/`frames` is the
UniMate ceiling of 60 frames, `fps` is 30.

### 4.2 Rig assets

| Method | Path | What it does |
|---|---|---|
| GET | `/api/unimate/assets` | list of cards, newest first |
| POST | `/api/unimate/assets` | multipart `file=<rig>` (.glb/.gltf/.fbx), limit `UNIMATE_ASSETS_MAX_MB`, number of assets `UNIMATE_MAX_ASSETS` |
| GET | `/api/unimate/assets/{id}` | card |
| DELETE | `/api/unimate/assets/{id}` | delete (409 `asset_in_use` if a queued/running job references the asset) |
| POST | `/api/unimate/assets/{id}/preprocess` | synchronous annotation; JSON body (all fields optional): `annotation`, `faceR`, `faceL`, `noReview`, `engine` |
| GET | `/api/unimate/assets/{id}/files/{name}` | only `preview.png` and `summary.json`, with Range |

Card:

```json
{
  "id": "humanoid-3f2a", "name": "humanoid", "format": "glb",
  "status": "preprocessed", "joints": 20, "facePair": "Left/Right Thigh",
  "createdAt": "...", "updatedAt": "...", "bytes": 4828, "uploadName": "humanoid.glb",
  "rigName": "humanoid",
  "files": {"preview": "preview.png", "summary": "summary.json"},
  "summary": {"n_joints_export": 20, "n_joints": 20, "face_pair": {...}},
  "error": null
}
```

Statuses: `uploaded` → `preprocessing` → `preprocessed` | `failed`. On
`failed` the card contains `error: {code, message}`; the annotation HTTP response is 200
with this card so the page shows the reason without a second request.
Invalid request (conflict of `annotation` with `faceR/faceL`, unpaired `faceR/faceL`)
- 400. Unknown asset - 404. Annotation in progress - 409 `asset_busy`.

**Where `rig_preprocess` runs.** The worker does not contain bpy, so annotation is
delegated to the engine via an `http_json` protocol extension: `POST /preprocess`.
The built-in synthetic mode performs mock annotation itself. For a real engine this is
the only way to keep the worker lightweight while obtaining a real
`cond.npy`/canonical GLB.

Asset directory: `<assetsDir>/<id>/asset.json`, `upload.<ext>`, `cond.npy`,
`<name>.glb`, `preview.png`, `summary.json`, if needed `annotation.json`.
`cond.npy` and the canonical GLB are not served to the client; `preview.png` and
`summary.json` are served (via the balancer admin surface - `/api/v1/unimate/...`).

**Warning >70 joints.** `UniMate` is trained on a limited number of joints
(cond limit is 71, recommendation is ≤70). The page shows the warning
`unimate.asset.jointWarning`; the worker does not block annotation, but
the engine may reject inference - the rig needs to be simplified.

### 4.3 Jobs

`POST /api/unimate/jobs`:

```json
{
  "assetId": "humanoid-3f2a",
  "prompt": "An object walks forward.",
  "model": "unimate-uniml3d/unimate_uniml3d_f60_v3",
  "format": "glb+fbx",
  "numRepetitions": 1,
  "seed": 42,
  "cfgScale": 3.0,
  "autoPreprocess": false,
  "params": {}
}
```

- `prompt` is required, ≤300 characters after trim; **not logged** (R761).
- `model` - empty (first enabled model), `engine/model`, a bare model id,
  or an engine id. The default is the first enabled model.
- `format`: `glb` (default) or `glb+fbx`; a PNG preview is always created.
  Unknown format - 400 `bad_format`.
- `numRepetitions` 1..4, `seed` integer, `cfgScale` 1..10; otherwise 400.
- `assetId` is required. If the asset is not annotated - 409 `asset_not_preprocessed`
  (or `asset_busy`); with `autoPreprocess: true` the worker itself will call annotation
  before inference. Unknown asset - 400 `asset_not_found` with a list of
  available ids.
- If a model declares `source` and the weights are not ready per the hfpull manifest -
  503 `model_not_installed` before queueing.
- Queue full - **409** `queue_full` (`QueueFullStatus=409`), not 429
  as for media/train.
- Unknown model - 400 `model_unknown`; model without the required format - 400
  `unsupported_format`.

Job card (unified for POST/GET/list/DELETE):

```json
{
  "id": "job-...", "status": "done", "stage": "animating", "progress": 100,
  "assetId": "humanoid-3f2a", "assetName": "humanoid",
  "model": "unimate_uniml3d_f60_v3", "engine": "unimate-uniml3d",
  "prompt": "...",
  "params": {"numRepetitions": 1, "seed": 42, "cfgScale": 3, "format": "glb+fbx"},
  "createdAt": "...", "startedAt": "...", "finishedAt": "...", "durationMs": 1234,
  "error": null,
  "artifacts": [{"name": "humanoid-walks-forward.glb", "format": "glb", "bytes": 5268}]
}
```

Statuses are displayed as `queued | running | done | failed | cancelled`
(internal genjob states remain `completed/canceled`; the mapping is
`unimate.StatusName`/`JobView`). Stages - `preprocess | sampling | animating`;
after completion the stage is shown as `animating`. Error - an object
`{code, message}` (code from `Error.Code()`/`EngineError`, for example
`artifact_contract_violation`, `cuda_oom`, `preprocess_failed`).

Routes:

- `GET /api/unimate/jobs?status=<status>` - list (up to 100, newest first);
  filter by displayed status (`done`, `cancelled`, ...);
- `GET /api/unimate/jobs/{id}` - card;
- `DELETE /api/unimate/jobs/{id}` - cancel: queued → cancelled; running →
  `canceling` + close the engine HTTP connection + polite `POST /cancel`;
- `GET /api/unimate/artifacts/{job}/{name}` - file with Range.

Before returning `done` the worker:

1. recalculates artifact sizes from disk (rather than trusting the engine's numbers);
2. verifies that artifact paths are inside the job directory;
3. requires mandatory formats (glb; fbx for `glb+fbx`) and a PNG preview;
4. runs `validate_glb` on each GLB: exactly one skin, an animation exists,
   all samplers are `LINEAR` (an empty value means LINEAR), no morph targets,
   POSITION and indices are present, accessor references are valid.

Artifact name: `<assetName>-<slug-prompt>[-repN].<ext>`, where slug is the first
up to 4 English words of the prompt, leading "An object" is discarded; with
`numRepetitions > 1` `-rep1`, `-rep2`, ... are added. The same algorithm in
`internal/unimate/names.go`, `tools/mock-unimate-engine/server.py`, and
`tools/unimate-bridge/server.py`.

### 4.4 Service endpoints

- `GET /api/unimate/engines` - engines, live health probe (2 s, in parallel),
  endpoint, `lifecycle`, run counters `stats` (`runs/failed/avgMs/
  lastErrorCode`), `healthError` for unreachable ones.
- `POST /api/unimate/engines/{id}/load|unload` - `{model}` (empty = default
  model); 501 `lifecycle_unsupported` if the engine loads the checkpoint lazily.
- `GET /api/unimate/models` - flat list of models (including disabled
  engines) with weight status.
- `GET /health` - without a token, for the balancer/Docker HEALTHCHECK.
- `GET /api/version` - from genapi.

## 5. `unimate-engine` protocol (`http_json`)

The `config/unimate-catalog.json` catalog declares engines. For an external engine:
`endpoint`, `tokenEnv` (`X-API-Token`), `outputDirEnv` (output path from the
engine's point of view, if the volume is mounted differently) and models. The
catalog is strict: BOM is allowed, unknown fields, duplicate model ids,
`vramMb <= 0`, an unknown format, `http_json` without an endpoint, all engines
disabled - a startup error (all findings are collected at once). `enabled` may be
`true/false` or the string `${VAR:-default}` - this way an engine is enabled
without rebuilding the image.

Protocol:

- `GET /health` - 2xx.
- `POST /preprocess` (a UniMate extension, synchronous):
  `{jobId?, assetDir, assetName, inputPath?, annotation?, faceR?, faceL?, noReview}`.
  2xx means that the files `cond.npy`, `<name>.glb`, `preview.png`, `summary.json`
  are in `assetDir`. Error - non-2xx with `{"error":{"code","message"}}`.
- `POST /generate`:
  `{jobId, model, assetId?, assetDir, assetName, prompt, outputDir, format, seed,
  cfgScale, numRepetitions, params:{...}}`. Response - NDJSON (or one JSON object):
  `{"event":"progress","stage":"preprocess|sampling|animating","percent":N}`,
  `{"event":"done","artifacts":[{"name","format","bytes?"}]}`,
  `{"event":"error","code","message"}`. Files are looked up in `outputDir`.
- `POST /cancel` `{jobId}` - polite cancellation (the real one is closing the connection).
- `POST /load|unload` `{model}` - 2xx or 501 `lifecycle_unsupported`.

`timeoutSec` from the catalog is the shared limit for a run and annotation.
`outputDirEnv` allows passing the engine a different absolute path of the same
volume (in compose the paths deliberately match, `outputDirEnv=/app/data/unimate`).

The built-in synthetic mode (`builtin_mock`) supports the same endpoints at the
worker level, writes a valid animated GLB (1 skin, LINEAR, 60 keys),
a PNG preview and an FBX stub; it is needed for contract checks without a GPU.
`builtin_mock` models can declare only `glb/fbx/png`.

## 6. WebUI: the "Animation" page

Files: `webui/js/modules/unimate-page.js`, `webui/css/unimate.css`, the
`#unimate-page` section in `index.html`, `unimate.*`/`nav.unimate`/`header.unimate`
keys in `ru.js` and `en.js`, the `#unimate` route in `app.js`.

The menu item and the page are visible only when a backend of type `unimate` is
present (`GET /api/v1/unimate/backends`); the check runs on click, hash/popstate
change, and once every 15 s. If the active page disappears along with the last
backend - switch to the dashboard with a notification. All requests go to
`/api/v1/unimate/*`; the worker token is absent in the browser (the balancer
injects the server-side one).

Capabilities:

- collapsible detailed help `#unimateHelp` "How to set parameters"
  (`unimate.help.*`, ru/en): workflow order, rig, prompt, models, format,
  repetitions, seed, CFG scale, limits/VRAM, `autoPreprocess`, and typical errors
  400/409/503;
- unimateworker selection (multiple workers), statuses, catalog source;
- engine table: live probe status, endpoint, models, run statistics,
  load/unload buttons only for engines with `lifecycle`;
- model table: VRAM, frames/fps, formats, license (CC BY-NC 4.0 is
  highlighted), weight availability;
- rigs: multipart upload `.glb/.gltf/.fbx`, cards with preview, joints,
  `facePair`, status, error, "Annotate"/"Delete" buttons; warning
  >70 joints;
- generation: selection of an annotated rig, model, format (`glb` / `glb+fbx`),
  prompt (character counter, limit from capabilities, presets), repetitions, seed,
  cfgScale; errors 400/409/503 are shown as text with code and hint;
- jobs: auto-refresh every 2.5 s while there are active jobs; the common "Refresh"
  button in the header via the `DataRefresh('unimate')` provider (the page has
  no button of its own - the R493 invariant); status/stage/progress/duration, error,
  "Download GLB/FBX/PNG preview" links, embedded static PNG preview, cancellation of
  active jobs; completed jobs with a GLB get a "Preview" button with the local
  Three.js player (replica/clip selection, play/pause, seek, speed, OrbitControls;
  the GLB is fetched through `/api/v1/unimate/artifacts/...`).

Page authorization is the common WebUI session/`Api.getAuthHeaders`; on
`/api/v1/unimate/*` `AuthMiddleware` and the rate limit apply, as for media/train.

**Preview routing (R912, WebUI r912.1).** The nginx static-asset regex
intercepted `/api/v1/unimate/.../preview.png` and returned 404. The
`location ^~ /api/v1/unimate/` block proxies the whole admin surface before
static types and covers rig previews and PNG artifacts. Test -
`webui/tests/unimate-nginx-preview.test.js`.

## 7. Docker and weights

- `docker/unimateworker/Dockerfile` - Go binary without cgo, catalog in the image,
  HEALTHCHECK.
- `docker/unimate-engine/Dockerfile` - CUDA 12.4 runtime, Python 3.10, UniMate
  from git, torch 2.5.1+cu124, `bpy==4.0.0`, bridge. Image ~8-10 GB, not part of the
  stand.
- `deployments/docker-compose.unimate.yml` - separate project
  `name: ollama-legion-unimate`, stand network `ol-net` (external), volumes
  `unimate_data`, `unimate_weights`, `unimate_hf_cache`. The `engine` profile
  brings up the engine; without it the synthetic mode works. `runtime: nvidia` and
  `NVIDIA_VISIBLE_DEVICES` - for the GPU. Needed for isolated development and a
  separate GPU host.
- `deployments/docker-compose.stack.yml` - the same services added to the main
  stack as **explicit profiles**:
  - `--profile unimate` - only `unimateworker` (lightweight, no GPU; the built-in
    synthetic mode by default);
  - `--profile unimate-engine` - `unimate-engine` (heavy GPU image, volume
    `ol-unimate-weights`); for a real run bring up both profiles:
    `--profile full --profile unimate --profile unimate-engine`.
  - Neither `full`, nor `worker`, nor `all` includes UniMate. Container names
    `ol-stack-unimateworker` / `ol-stack-unimate-engine`, volume names match
    the separate project (`ol-unimate-data`, `ol-unimate-weights`,
    `ol-unimate-hf-cache`), so the worker from the stack and the engine from the separate
    project see the same data. Do not run two workers/engines with one GPU and
    one `UNIMATE_BACKEND_ID`.
- `deployments/.env.example` - the `UniMate (R903)` block (UNIMATE_TAG, tokens,
  engine switches, ports, limits); `deployments/.env.unimate.example` -
  an example for the separate project. In the main compose the images can use
  separate tags: `UNIMATE_WORKER_TAG` and `UNIMATE_ENGINE_TAG`; the common
  `UNIMATE_TAG` remains the fallback for both.
- `scripts/setup_unimate_engine.ps1|sh` - downloading selected checkpoints into the
  weights volume in the hfpull layout (`hf-manifest.json`) via `install_weights.py` in
  the engine image.

Weight layout (important - it is checked by the worker gate):

```
ol-unimate-weights/
  Linzhan/UniMate/main/
    hf-manifest.json
    unimate_uniml3d_f60_v3/config.json
    unimate_uniml3d_f60_v3/dataset_stats.npy
    unimate_uniml3d_f60_v3/checkpoints/checkpoint_step_150000.pt
    ...
```

`unimateworker` sees the volume as `/app/data/unimate-hf` (`UNIMATE_HF_ROOT`),
`unimate-engine` as `/weights`, and `UNIMATE_RUNS_DIR` points to
`/weights/Linzhan/UniMate/main`. The same volume lets the worker honestly answer
"weights not installed" before starting the engine.

Order for enabling the real engine:

1. build the image `ollama-legion/unimate-engine:dev`;
2. install weights into `ol-unimate-weights` (the script above);
3. set `UNIMATE_ENGINE_ENABLED=true`, `UNIMATE_MOCK_ENABLED=false`,
   `UNIMATE_ENGINE_TOKEN` in the environment;
4. bring up the engine: either `docker compose -f deployments/docker-compose.stack.yml
   --profile full --profile unimate --profile unimate-engine up -d --build`, or
   with the separate project `docker compose -f deployments/docker-compose.unimate.yml
   --profile engine up -d --build` (the worker may still be from the stack);
5. make sure that `GET /api/v1/unimate/capabilities` shows the model
   `ready`, `install.ready=true`, and `GET /api/v1/unimate/engines` shows the engine
   `ready`.

## 8. Pitfalls and solutions

- **bpy only in the engine.** The worker does not carry bpy; annotation is the engine's
  `POST /preprocess`. The built-in mock annotates itself (for the contract).
- **Prompt is not logged.** Neither the worker nor the mock/bridge prints the prompt; the bridge
  cuts it out of error tails. Only the first words remain in the artifact name
  (slug) - that is a result, not a log.
- **`done/cancelled` statuses** do not change genjob (media/trainer are not affected):
  they are emitted by `JobView`, the `?status=` filter works by the displayed status.
- **Errors with a code**: `genjob` stores `errorCode` if the error implements
  `Code() string`; the unimate card returns `error: {code,message}`.
- **Queue 409**, not 429 - per the unimate specification; configurable via `QueueFullStatus`.
- **PNG preview is mandatory** for a successful job; an engine that did not create
  a preview gets `failed artifact_contract_violation`.
- **FBX** is requested with the `glb+fbx` format; with `glb` the engine may create FBX
  in a temporary directory, but the worker does not publish it (only what was requested
  goes into artifacts). The real bridge copies FBX only with `glb+fbx`.
- **Frame ceiling** 60 frames/clip: long/cyclic motions - several
  repetitions or loop prompts; `motion_expand` is not part of this slice.
- **Non-humanoid rigs** - only `unimate_uniml3d_f60_v3` (the Mixamo checkpoint
  is humanoid). Quality depends on the prompt and the rig.
- **VRAM**: UniMate ~6 GB peak + gate reserve (1024 MB by default). On an 8 GB
  card do not run it together with the `full` profile/media; if VRAM is insufficient the gate
  responds 503, the card lock - 409. `vramMb` in the catalog is an estimate; after the first
  GPU run it must be verified against `nvidia-smi`.
- **Weights**: without the hfpull manifest the gate does not let the model through; the
  `setup_unimate_engine` script writes the manifest atomically last. File sizes and
  source template coverage are checked.
- **Engine image build**: `transformers==5.16.1` requires torch ≥2.6 per
  the experimental statement, so the 5.16.1 pin and torch 2.5.1 were tested
  separately; recheck the import when updating the environment. `imageio-ffmpeg`
  is needed for rendering/visualization; `uv pip install` on the torch wheel may
  hang - use pip, as in the Dockerfile.
- **Paths on the volume**: `outputDirEnv`/`assetDir` must point to one and the same
  volume. In compose the paths match; when spreading the worker/engine across different machines
  a shared volume with identical paths is needed, or a separate env for
  assets (not done in this slice).
- **HY-Motion 1.0** is not included in the catalog: 24-26 GB VRAM (even Lite) and only
  humanoids.

## 9. File map

New:

- `pkg/types/unimate_backend_test.go`; changes to `backend_type.go`, `backend.go`,
  `balancing.go`.
- `internal/unimate/`: `catalog.go`, `engine.go`, `http_json.go`, `mock.go`,
  `assets.go`, `assets_http.go`, `admin.go`, `job.go`, `validate_glb.go`,
  `names.go`, `errors.go`, `stats.go`, `install.go`, `mockdata/mock-animation.glb`,
  tests.
- `cmd/unimateworker/`: `main.go`, `registration.go`, `registration_test.go`.
- `internal/api/handlers_unimate.go`, `handlers_unimate_test.go`; route
  registration and port fields in existing API files.
- `internal/balancer/unimate_router.go`, `unimate_gate.go`, tests; port,
  health, state, type/selector/dispatcher.
- `config/unimate-catalog.json`.
- `tools/unimate-bridge/` (`server.py`, `install_weights.py`,
  `requirements-unimate.txt`), `tools/mock-unimate-engine/` (`server.py`,
  `mock-animation.glb`), `tools/unimate-fixtures/` (`humanoid.glb`,
  `mock-animation.glb`, `make_fixtures.py`).
- `docker/unimateworker/Dockerfile`, `docker/unimate-engine/Dockerfile`,
  `deployments/docker-compose.unimate.yml`, `deployments/.env.unimate.example`,
  `scripts/setup_unimate_engine.ps1|sh`.
- `webui/js/modules/unimate-page.js`, `webui/js/modules/unimate-page.test.js`,
  `webui/css/unimate.css`, `webui/tests/unimate-page-contract.test.js`.
- `docs/features/unimate.ru.md`.

Changed: `internal/genapi/handlers.go` (JobView/JobFilter/JobListLimit/
QueueFullStatus), `internal/genjob/store.go` (`ErrorCode` + `Code()` parsing),
`internal/genartifact/artifact.go` (PNG/FBX/NPY), types/API/balancer/README/
CHANGELOG/i18n/index.html.

## 10. Checks

Without a GPU (performed on the development stand):

```powershell
go test -tags llama_stub ./internal/unimate ./cmd/unimateworker ./internal/genapi ./internal/genjob ./pkg/types ./internal/balancer ./internal/api
node webui/js/modules/unimate-page.test.js
node webui/tests/unimate-page-contract.test.js
node scripts/run-webui-tests.js --filter=unimate
python scripts/check_webui_i18n_keys.py
```

Baseline note as of 2026-12-16: in HEAD before R903 two WebUI tests were already red
(not because of UniMate) - `no-dead-refresh-buttons` (the page button
`testsRefresh`) and `providers-callable` (test environment without
`window.addEventListener`), as well as the i18n lint (`gguf.caps_*`/`gguf.mp_*` without
translations) and an em-dash in `pages.css`. They were fixed along the way in R903: the button
`testsRefresh` was removed (provider `DataRefresh('tests')`), diagnostics listeners
are protected by a check, six `gguf.*` keys were added to ru/en,
CSS comments were converted to a hyphen. Full runs: 194/194 WebUI suites,
`go test -tags llama_stub ./internal/api` - green. End-to-end mock E2E - 31/31.
The full `go test -tags llama_stub ./...` on this HEAD also fails
on pre-existing package `tests` guards unrelated to UniMate:
`TestR506_NoRoundNamedProdFiles` (29 files with `_rNNN`), `TestR761_NoClientTextInLogs`
(`diag_response_*`) and `TestR628_NoNewGiantFiles` (`handlers_chat.go` and `proxy.go`
were already >=1500 non-empty lines before R903). On a machine where a
second stand is running in parallel (port 18092), the full `internal/balancer` run may give two
timing flakes `TestPlacementPlanR96_SingleWhenOnlyOneNode*` (the metrics poller does not
manage to stop within 10 s); in isolation they pass. Our new guards are not
violated: the duplicate `firstNonEmpty` from `internal/unimate/assets.go` was removed in favor of
`strutil.FirstNonEmptyTrimmed`.

End-to-end scenario without a GPU: `scripts/unimate-mock-e2e-smoke.ps1` (worker +
Python mock through the balancer, self-registration, rig upload/annotation,
`glb+fbx`, 2 repetitions, Range artifact, cancellation, errors 400/409/503, gate).

Real GPU (verified locally 2026-12-19 on RTX 3070 8 GB):
`unimate-engine:r911.1` is up with the CUDA 12.4 runtime, `unimateworker:r911.2`
with the engine enabled and the mock disabled. The synthetic `humanoid.glb`
(20 bones) is **not suitable** for real `rig_preprocess` (UniMate drops the clips:
`2 joints outside [4, 180]`); it is a mock fixture. UniMate's example
`assets/examples/eagle/Eagle.glb` was preprocessed (51 joints, asset `eagle-f58a`),
and an `unimate_uniml3d_f60_v3` job finished in 155 s (including the first
`flan-t5-base` download), producing a 1.42 MB GLB and a PNG; both artifacts were
downloaded through the balancer with HTTP 200 and the WebUI shows the job and rig
without page errors. The first real `preprocess` exposed an incompatibility:
`rig_preprocess` does not write into a directory containing `upload.glb`; the
worker now passes a clean temporary output dir and moves the results into the
asset directory (`316c43e1`). Real cancellation of a GPU job was tested: a
2-repetition job was cancelled via `DELETE` (HTTP 200, `cancelled` in 7.1 s,
no artifacts). For second-stand acceptance, upload
a full rig and 2+ prompts; on 8 GB, if VRAM is short, reduce the reserve/unload
neighbors rather than disable the check.

## 11. Open questions

- A separate env for the asset path if the worker and engine are on different machines with
  different mount paths (currently the shared volume path).
- Online weight download from the WebUI (currently `scripts/setup_unimate_engine`).
- Unimate pool metrics in `/api/v1/metrics` and the monitor (gate counters are so far
  only in logs/responses; the VRAM gate and lock work).
- Long/cyclic motions: `motion_expand`, multiple clips per file.
