# unimateworker native adapter (C++17)

Status: health/version/capabilities, rig asset store with built-in mock
preprocess, built-in synthetic job service with artifacts/cancel, and opt-in
balancer self-registration (2026-12-25). This is the adapter skeleton for the
native `unimateworker`; the Go worker remains the reference and fallback. The
module is a library plus tests and is not part of the Go build or Docker images
yet.

## Scope

Implemented:

- `UnimateWorkerAdapter : ol::worker_runtime::WorkerAdapter` with
  `name() == "unimateworker"`;
- `GET /health` — public, Go genapi shape `{"status":"ok","active":N}`;
- `GET /api/version` — protected by the common `ApiAuth`, Go `pkg/version`
  fields plus the `service` field added by genapi;
- `GET /api/unimate/capabilities` — protected by the common `ApiAuth`, with
  `surface`, `kind`, `version`, the real asset count and truthful asset limits;
- module-owned `UnimateAssetStore` with disk persistence, multipart rig upload
  (`glb`/`gltf`/`fbx`), list/get/delete, the `/api/unimate/assets` read/download
  surface and the built-in synthetic mock preprocess (`cond.npy`, preview,
  summary, canonical GLB);
- module-owned `UnimateJobService` on the common `JobStore` with worker threads,
  built-in mock engine/model resolution (`mock-unimate` / `mock-walk`), job
  validation, progress/stages, queued/running cancellation, mock artifacts and
  artifact downloads;
- `UnimateWorkerConfig` / `UnimateWorkerVersion` / `UnimateWorkerCapabilities`
  for version and capability data; `UnimateWorkerState` as the live JobStore
  snapshot; the inbound API token remains the common `ApiAuth` injected by
  `WorkerRuntime`;
- optional outbound balancer self-registration through the common
  `RegistrationSession` (POST, retry, optional heartbeat, no DELETE on stop),
  disabled by default;
- `start()`/`stop()` lifecycle hooks that own the asset store, job workers and
  the optional registration session;
- CMake static library and four CTest test executables.

The adapter uses `ol_worker_runtime` for transport, routing, `ApiAuth`,
`JobStore`, `RegistrationSession` and response delivery. It does not implement
an external engine catalog or HTTP engine (`unimate-engine` client), real
animation inference, the model/HF store, the assets reviewer workflow,
`/api/unimate/engines` or `/api/unimate/models` admin routes,
metrics/identity/debug routes, or a standalone worker executable. The only
engine/model advertised is the built-in synthetic one.

Reference contracts:

- [cmd/unimateworker/main.go](../../../cmd/unimateworker/main.go)
- [cmd/unimateworker/registration.go](../../../cmd/unimateworker/registration.go)
- [internal/genapi/handlers.go](../../../internal/genapi/handlers.go)
- [internal/unimate/assets.go](../../../internal/unimate/assets.go)
- [internal/unimate/assets_http.go](../../../internal/unimate/assets_http.go)
- [internal/unimate/mock.go](../../../internal/unimate/mock.go)
- [internal/unimate/job.go](../../../internal/unimate/job.go)
- [internal/unimate/engine.go](../../../internal/unimate/engine.go)
- [internal/unimate/names.go](../../../internal/unimate/names.go)
- [internal/unimate/validate_glb.go](../../../internal/unimate/validate_glb.go)
- [internal/genartifact/artifact.go](../../../internal/genartifact/artifact.go)
- [internal/genjob/store.go](../../../internal/genjob/store.go)
- [pkg/version/version.go](../../../pkg/version/version.go)
- [unimateworker architecture](../../../docs/architecture/workers/unimateworker.ru.md)

## Routes

| Method | Path | Auth | Notes |
|---|---|---|---|
| `GET` | `/health` | public | `{"status":"ok","active":N}`; `N` is 0 until the job store is wired. |
| `GET` | `/api/version` | common `ApiAuth` | Go version fields; 401 without a valid token. |
| `GET` | `/api/unimate/capabilities` | common `ApiAuth` | `surface`, `kind`, `version`, `source`, `cancel`, built-in `engines`/`formats`, asset count and limits. |
| `GET` | `/api/unimate/assets` | common `ApiAuth` | `{assets,total}`, newest first. |
| `POST` | `/api/unimate/assets` | common `ApiAuth` | `multipart/form-data` field `file=<rig>`; 201 asset card. |
| `GET` | `/api/unimate/assets/{id}` | common `ApiAuth` | Asset card. |
| `DELETE` | `/api/unimate/assets/{id}` | common `ApiAuth` | 409 while preprocessing; deletes the asset directory. |
| `POST` | `/api/unimate/assets/{id}/preprocess` | common `ApiAuth` | Optional JSON `{annotation,faceR,faceL,engine}`; built-in mock only. |
| `GET`/`HEAD` | `/api/unimate/assets/{id}/files/{name}` | common `ApiAuth` | Only `preview.png` and `summary.json`. |
| `POST` | `/api/unimate/jobs` | common `ApiAuth` | JSON job request; 202 + job card; `Location` header. |
| `GET` | `/api/unimate/jobs` | common `ApiAuth` | `{jobs,count,stats}`, newest first; `?status=`; limit 100. |
| `GET` | `/api/unimate/jobs/{id}` | common `ApiAuth` | Unimate job card. |
| `DELETE` | `/api/unimate/jobs/{id}` | common `ApiAuth` | Cancel queued/running; 409 if finished. |
| `GET` | `/api/unimate/artifacts/{job}/{name}` | common `ApiAuth` | Artifact bytes (GLB/FBX/PNG); no Range yet. |

The common `Router` matches paths exactly, ignores the query string for
matching, and checks the method for method-specific routes; `/health`,
`/api/version` and `/api/unimate/capabilities` use the router's any-method
registration. Asset item paths use the common prefix routes.
Wrong methods return 405 with `Allow`; unknown paths return 404. `/health` has
no auth even when a non-empty runtime token is configured. See
[Auth decision](#auth-decision) for the genapi pre-routing 401 behavior.

### Auth decision

`/health` is public because Go genapi checks only `/health` before auth: a
Docker healthcheck must not depend on the API secret. All other routes,
including the asset, job and artifact surfaces, use the common `ApiAuth`
(wrapped per route and enforced before routing by `WorkerRuntime`).
Authentication therefore follows
the genapi rules: `X-API-Token` first, then `Authorization: Bearer <token>`
fallback (case-insensitive header lookup), constant-time comparison, and an
empty configured token disables auth for loopback/dev use, matching Go genapi's
empty-token dev mode.

The inbound token is not duplicated into the adapter: `WorkerRuntime` owns
`ApiAuth` and passes it into `register_routes()`. The adapter config carries
version/surface/kind data, asset-store settings and the separate outbound
registration config; `registration.api_token` is used only as the
`X-API-Token` on outbound balancer requests and is never serialized into
health, version, capabilities, asset, file, job or artifact responses.

Auth is assembled with `make_api_auth(token)`: `X-API-Token` before Bearer,
authentication before routing with `/health` exempt, and the genapi nested 401
envelope. An empty token is dev mode. This matches Go genapi's auth order and
pre-routing check, so unauthenticated unknown paths and wrong-method requests
return 401 before the router sees them.

Remaining differences from the Go worker:

- The adapter selects the common router's genapi error format for `404`/`405`
  (`error.code`/`error.message`), matching the 401 envelope. Asset/preprocess
  error messages are the native adapter's English text; the common runtime
  supplies the Go 401 message and its router 404/405 text. Status codes, code
  names and the envelope match.
- `/health`, `/api/version` and `/api/unimate/capabilities` accept every
  method like genapi; job/asset routes stay method-explicit and return
  405 + `Allow` through the native handlers.
- JSON responses use `application/json; charset=utf-8` (matching Go's
  `writeJSON`) without a trailing newline. Response shapes and field names match.
- Asset-specific remaining differences are listed in
  [Rig asset store](#rig-asset-store) (Range, mock summary details).

## Balancer self-registration (opt-in)

`UnimateWorkerAdapter` owns the common `ol::worker_runtime::RegistrationSession`.
It is created only when `UnimateWorkerConfig::registration.enabled` is true and
`balancer_url`, `backend_id`, `advertise_host` and `advertise_port` are all set.
All these defaults are empty/zero, so registration is disabled by default and no
host, backend-id or port default is synthesized. The registration API token is
outbound-only (`X-API-Token`) and is never serialized into health, version,
capabilities, asset, file, job or artifact responses; it is also not an inbound
`ApiAuth` credential.

Configuration (`UnimateWorkerRegistrationConfig`):

- `balancer_url`, `api_token`, `timeout` (default 5 s, matching the Go client);
- `backend_id`, `advertise_host`, `advertise_port` (explicit `unimatePort`; the
  `WorkerRuntime` listener may still bind port 0);
- `labels` (default `["auto-registered"]`) and an optional `extra` metadata JSON
  object;
- `retry_interval` (default 5 s), `max_attempts` (default 12, the Go
  unimateworker limit; 0 = unlimited in the common schedule) and
  `heartbeat_interval` (default 0, disabled).

The payload mirrors `cmd/unimateworker/registration.go`: `id`, `name`
(`"unimateworker"`, the fixed service name), `host`, `unimatePort` (via
`BackendRegistration::port_field`), `backendType: "unimate"`,
`apiStyle: "openai-compatible"`, `labels`, and extra metadata. Because extra
fields are applied first, known fields such as `id` and `unimatePort` cannot be
overridden by `extra`.

`RegistrationSession` runs `POST /api/v1/backends` with retries and the optional
`GET /api/v1/backends/{id}` heartbeat. The adapter sets
`treat_conflict_as_done = true` and `unregister_on_stop = false` to match the Go
unimateworker: a 409 is an idempotent success (no retry; heartbeats start when
enabled) and the worker never sends `DELETE` for its backend on stop. `start()`
starts the session; `stop()` stops it. Registration does not alter
health/version/capabilities/asset/job/auth behavior.

## Health contract

`GET /health` returns HTTP 200 and `application/json; charset=utf-8`:

```json
{
  "active": 0,
  "status": "ok"
}
```

- `status` is always `"ok"` in this skeleton.
- `active` is the live common `JobStore` active count (queued + running jobs),
  i.e. the same value as `UnimateJobService::active()`. It is 0 before any job
  and returns to 0 after completion/cancellation/failed jobs.
- The response has exactly these two fields, mirroring Go genapi. It
  deliberately contains no version, engine, model or GPU information.

## Version contract

`GET /api/version` returns HTTP 200 and `application/json; charset=utf-8` when authorized.
The shape follows `pkg/version.About.Fields()` plus genapi's added `service`.
With the default skeleton config:

```json
{
  "build": "0.1.0-native-skeleton",
  "build_service": "unimateworker",
  "build_version": "0.1.0-native-skeleton",
  "service": "unimateworker"
}
```

Fields (all omitted when empty; trimmed values equal to `unknown`,
case-insensitive, count as empty, like Go `cleanStampR486`):

| Field | Source (`UnimateWorkerVersion`) | Go source |
|---|---|---|
| `build` | `build()` = version plus optional commit/date suffix | `About.String()` |
| `build_commit` | `commit` | `Commit` |
| `build_date` | `build_date` | `BuildDate` |
| `build_version` | `version` | `Version` |
| `build_commit_full` | `commit_full` | `CommitFull` |
| `build_commit_date` | `commit_date` | `CommitDate` |
| `build_author` | `author` | `Author` |
| `build_image_tag` | `image_tag` | `ImageTag` |
| `build_service` | `service` | `Service` |
| `service` | `service` (added by genapi when non-empty) | genapi's `fields["service"]` |
| `llama_commit` | `llama_commit` | `LlamaCommit` |
| `llama_date` | `llama_date` | `LlamaDate` |
| `rpc_proto` | `rpc_proto` | `RPCProto` |

`build()` mirrors `About.String()`: it returns `"<version>"` when there are no
commit/date parts, otherwise `"<version> ("` plus the comma-joined present parts
(`commit <commit>` and/or `<build_date>`) plus `")"`, with `unknown` used when
the version is empty. The capabilities `version` field uses
this same string, as `main.go` sets `caps["version"] = version.Get().String()`.
The skeleton defaults are `service = "unimateworker"` and
`version = "0.1.0-native-skeleton"`; a real binary must pass its own identity.
No host, GPU or model data is included.

## Capabilities contract

`GET /api/unimate/capabilities` returns HTTP 200 and `application/json; charset=utf-8` when
authorized:

```json
{
  "assets": {"count": 0},
  "cancel": "queued+running",
  "engines": [{
    "id": "mock-unimate",
    "kind": "motion",
    "protocol": "builtin_mock",
    "status": "ready",
    "cancelGenerating": true,
    "lifecycle": false,
    "models": [{
      "id": "mock-walk",
      "formats": ["glb", "fbx", "png"],
      "vramEstimateMb": 256,
      "maxFrames": 60,
      "frames": 60,
      "fps": 30,
      "license": "MIT (mock)",
      "default": true,
      "install": {"ready": true}
    }]
  }],
  "formats": {"motion": ["glb", "fbx", "png"]},
  "kind": "unimate",
  "limits": {
    "maxActive": 4,
    "vramEstimateMb": 256,
    "maxPromptChars": 300,
    "maxAssetMb": 150,
    "maxAssets": 32,
    "maxRepetitions": 4,
    "maxJointCount": 70
  },
  "source": "builtin",
  "surface": "/api/unimate",
  "version": "0.1.0-native-skeleton"
}
```

- `surface`, `kind` and `version` keep the genapi/unimate contract.
- `source` is `"builtin"`: the only engine is the built-in synthetic one. Go
  would print the configured catalog path when a catalog file exists; this
  slice has no external catalog.
- `engines` mirrors the Go `Registry.Capabilities()` engine/model render for
  `mock-unimate`/`mock-walk` (including `vramEstimateMb`, frames/fps, license,
  default and `install.ready`).
- `formats` is `{"motion": ["glb","fbx","png"]}` from the built-in model.
- `cancel` is `"queued+running"`, matching the unimate job service.
- `limits` reports the seven Go limits from real state: `maxActive`;
  `vramEstimateMb` (built-in model maximum); `maxPromptChars`;
  `maxAssetMb`/`maxAssets` (asset store config); `maxRepetitions`;
  `maxJointCount`.
- `assets.count` is the real number of cards in the asset store. Go's
  capabilities has no asset count; this is a native, truthful addition.
- No external engines, models, HF sources or weight-install states are
  advertised. Job/engine service limits are now real values, not fabricated
  placeholders.

## Rig asset store

The adapter owns a module-level `UnimateAssetStore` mirroring
`internal/unimate/assets.go` and `assets_http.go`, with the built-in synthetic
mock from `mock.go` as the only preprocessor. Job execution lives in the
separate [job service](#built-in-synthetic-job-service). The asset store does
not implement an external engine catalog, model/HF store, admin
`engines`/`models` routes or the assets reviewer workflow.

### Configuration and lifecycle

`UnimateWorkerConfig::assets` is `UnimateAssetStoreConfig`:

- `assets_dir` — default `./data/unimate-assets` (Go `--assets-dir` default);
- `max_bytes` — default `150 MiB` (Go `DefaultMaxAssetMB = 150`);
- `max_assets` — default `32` (Go `DefaultAssetCountLimit = 32`);
- `mock_preprocess_delay` — default 0; a synthetic-only delay after the asset
  enters `preprocessing`, used to observe/verify the busy state. It is not a
  host/GPU/model default.

Non-positive `max_bytes`/`max_assets` and an empty `assets_dir` fall back to
those defaults, like Go `NewAssetStore`. There are no host, GPU, backend-id or
model defaults.

The adapter's `start()` opens/creates the asset directory, restores persisted
cards, starts the job workers and then starts optional registration. `stop()`
stops registration, cancels/joins the job workers and marks the asset store
stopped; all are idempotent. The store has no background threads. It marks a
restored `preprocessing` card as `failed` with code `interrupted` (Go
behavior), so a worker restart during preprocessing is visible and the operator
can re-run it. `/health` active comes from the JobStore; asset activity does
not change it.

**Request-body limit:** the common `HttpServerOptions::max_body_bytes` defaults
to 8 MiB. A future executable must set it to at least
`assets.max_bytes + 4 MiB` (the Go multipart `MaxBytesReader` allowance), or the
common transport rejects larger uploads with a text/plain 413 before the
adapter can map them to `asset_too_large`. The adapter independently limits the
whole multipart body to `max_bytes + 4 MiB` and the file part to `max_bytes`.

### On-disk layout

```text
<assets_dir>/<assetId>/
  asset.json      asset card; survives restart
  upload.<ext>    uploaded rig (glb/gltf/fbx)
  cond.npy        mock preprocess output
  <rigName>.glb   canonical GLB
  preview.png     preview image
  summary.json    full mock summary
  annotation.json optional preprocess annotation
```

The ID is generated by the server (`<safe-slug>-<4 hex>`, matching Go
`slugID`/`newIDLocked`) and `<assetId>` is the only path component used under
`assets_dir`. Client-supplied filenames are reduced to their basename and a
safe name; path traversal in a filename, asset id or file name cannot select a
file outside the asset directory.

### Asset card

`GET /api/unimate/assets` returns `{"assets":[...],"total":N}` newest first;
`GET /api/unimate/assets/{id}` and upload/preprocess return the card. Fields
mirror Go `unimate.Asset`: `id`, `name`, `format`, `status` (`uploaded`,
`preprocessing`, `preprocessed`, `failed`), `joints`, optional `facePair`,
`createdAt`/`updatedAt` (RFC3339 UTC), optional `bytes`/`uploadName`/`error`
(`code`,`message`)/`summary`, computed `files` links (`preview`,
`summary`) and optional `rigName`. `summary` in the card is the Go
`filterSummary` subset; the full summary is available through
`files/{name}`. `asset.json` persists the card; `files` is recomputed from
`preview.png`/`summary.json` presence on each read.

### Upload

`POST /api/unimate/assets` accepts `multipart/form-data` with field `file` and
a filename. The extension is case-insensitive `glb`, `gltf` or `fbx`; the file
is validated before the card is created:

- GLB: container magic/version/length, a JSON chunk, and glTF
  `asset.version` 2.x (same checks as Go `validateRigFile`/`ParseGLB`);
- glTF: JSON object with `asset.version` 2.x (UTF-8 BOM tolerated);
- FBX: `Kaydara FBX Binary` magic in the first 1024 bytes or an ASCII
  `; FBX`/`FBXHeaderExtension` header.

Limits: a file over `max_bytes` is `413 asset_too_large`; a new asset over
`max_assets` is `409 assets_limit`. Successful upload returns `201` with the
card. Bad extension/magic is `400 bad_asset`; a non-multipart request, missing
`file` field or missing filename is `400 bad_upload`. The multipart parser is
implemented in the module (no new dependency).

### Preprocess

`POST /api/unimate/assets/{id}/preprocess` accepts an optional JSON object:
`annotation` (object or null), `faceR`/`faceL` (strings), `engine` (string) and
`noReview` (boolean); unknown fields are ignored, an empty body/null and
whitespace-only bodies behave like Go's decoder accepting no options.
`annotation` with non-empty `faceR`/`faceL`, or only one of `faceR`/`faceL`, is
`400 bad_request`. Malformed JSON or wrong field types is `400 bad_json`.

Only the built-in synthetic engine is present. An omitted/blank `engine` or the
default Go catalog id `mock-unimate` is accepted; any other id is
`400 engine_not_found` (there is no external engine catalog in this increment).
The mock mirrors `internal/unimate/mock.go`:

- transitions `uploaded`/`failed`/`preprocessed` → `preprocessing` →
  `preprocessed` (or `failed` with an `error` object);
- for an uploaded `.glb`, copies it as the canonical `<rigName>.glb`; for
  `.gltf`/`.fbx` writes a minimal valid glTF 2.0 GLB;
- writes `cond.npy` (Go `genartifact.WriteNPY` bytes), `preview.png` (the same
  320×180 gradient PNG contract, generated without an image dependency),
  `summary.json` and `asset.json` in the asset directory;
- `summary.json` includes `name`, `n_joints`/`n_joints_export`,
  `model_joint_limit`, `face_pair` (r_hip/l_hip raw+clean plus `source:
  "mock"`), canonical/preview/cond names, `notes`, `n_clips` and
  `stats_dataset`; the card exposes the filtered subset;
- derives joint count and face-pair names from the uploaded GLB/glTF skin when
  readable, otherwise uses the Go mock fallback (2 joints, Left/Right Thigh);
- accepts and validates `faceR`/`faceL`, but the mock derives the face pair
  from joint names exactly like Go's mock; `annotation` is persisted as
  `annotation.json` but is not consumed by the mock; `noReview` has no effect;
- a failure after `preprocessing` starts returns HTTP 200 with a card whose
  `status` is `failed` (Go behavior), while request errors (bad JSON/bad
  options/unknown engine/missing asset/busy) are 4xx;
- an asset in `preprocessing` rejects a second preprocess and DELETE with
  `409 asset_busy`.

The mock summary's `inputs` uses the relative `upload.<ext>` name rather than
Go mock's worker-local absolute path. No engine is spawned and no result is
generated beyond these preprocess artifacts.

### Files and deletion

`GET`/`HEAD /api/unimate/assets/{id}/files/{name}` serves only
`preview.png` (`image/png`) and `summary.json` (`application/json`) from an
existing asset, with `Content-Length`. Other names, unknown assets and missing
files return `404 file_not_found`/`404 not_found` as appropriate; traversal
names are never resolved. `GET` returns the file body; `HEAD` returns the same
headers and `Content-Length` without a body (the common `HttpServer` now
special-cases HEAD). Range requests are not implemented (optional in this
increment).

`DELETE /api/unimate/assets/{id}` deletes the card and its directory. A card in
`preprocessing` returns `409 asset_busy`; a missing card returns
`404 asset_not_found`. Successful deletion returns `{"deleted":"<id>"}`.

### Error mapping

All asset errors use the genapi envelope
`{"error":{"code":...,"message":...}}` (plus optional `hint`). Status/code
mapping: `400 bad_upload`/`bad_asset`/`bad_json`/`bad_request`/
`engine_not_found`, `401 unauthorized`, `404 not_found`/`asset_not_found`/
`file_not_found`, `405 method_not_allowed`, `409 assets_limit`/`asset_busy`,
`413 asset_too_large`, `500 upload_failed`/`delete_failed`, and
`503 asset_store_unavailable` if the store is not started. A mock preprocess
failure after preprocessing starts is reported inside the returned card
(HTTP 200) with card error code `preprocess_failed`.

## Built-in synthetic job service

`UnimateJobService` is owned by the adapter. It uses the common `JobStore` for
state, active limits, progress and artifacts, plus a bounded worker-thread queue.
Only the built-in synthetic engine/model is available in this increment; no
external catalog, `unimate-engine` HTTP client, HF/model store or admin surface
is present.

### Configuration and lifecycle

`UnimateWorkerConfig::jobs` is `UnimateJobConfig`:

- `max_active` — default 4 (Go `DefaultMaxActiveJobs`);
- `artifacts_dir` — default `./data/unimate`;
- `mock_steps` / `mock_delay` — default 4 / 40 ms (Go built-in mock defaults);
- `worker_threads` — default 0 (one per active slot, capped at `max_active`);
- `max_prompt_chars` — default 300; `max_repetitions` — default 4;
  `max_joint_count` — default 70 (Go service limits; reported in capabilities).

There are no host, GPU, model or port defaults beyond the built-in synthetic
model. `start()` starts job workers; `stop()` cancels queued/running jobs,
wakes and joins workers, and is idempotent. The adapter starts assets, then
jobs, then registration, and stops registration, jobs, then assets. Mock-step
cancellation is cooperative (5 ms wait slices). The synchronous asset-store
mock preprocess invoked by `autoPreprocess` is not interrupted mid-wait.

### Request validation

`POST /api/unimate/jobs` follows the Go unimate Factory closely:

- `prompt` is required, trimmed, and limited to `max_prompt_chars` Unicode
  runes; missing/blank is `400 prompt_required`, too long is
  `400 prompt_too_long`.
- `assetId` is required (`400 asset_required`). Unknown assets are
  `400 asset_not_found` with an `available` id list in the error object.
  The asset must be `preprocessed`; otherwise `autoPreprocess: true` allows
  `uploaded`/`failed` assets to run the asset-store mock preprocess in the job
  worker. A `preprocessing` asset is `409 asset_busy`; any other
  non-preprocessed status (or non-bool `autoPreprocess`, which behaves like
  Go's false) is `409 asset_not_preprocessed`. Errors carry `assetId` and
  `assetStatus` fields.
- `format`: empty/`glb` => `glb`; `glb+fbx`, `fbx+glb`, `glb,fbx`, `fbx,glb`,
  `glb_fbx`, `fbx_glb` => `glb+fbx`; anything else is `400 bad_format`.
  As in Go, the top-level `format` is authoritative; nested `params.format` is
  overwritten with the resolved value.
- `model`: empty selects the default; `engine/model`, bare model id or bare
  engine id resolve against the built-in `mock-unimate`/`mock-walk`. Unknown
  model/engine is `400 model_unknown`; a known model without a requested
  format is `400 unsupported_format`.
- `numRepetitions` (default 1, range 1..`max_repetitions`), `seed` (default 0,
  int64) and `cfgScale` (default 3.0, finite, range 1..10) accept JSON numbers
  or numeric strings, from the top level or nested `params` like Go's
  `optionValue`. Violations are `400 bad_num_repetitions` / `bad_seed` /
  `bad_cfg_scale`.
- Unknown top-level fields are preserved in the card's nested `params` (Go
  Factory behavior). `params` is normalized to an object containing
  `numRepetitions`, `seed`, `cfgScale`, `format` plus preserved options.
- The top-level `engine` field is output-oriented in Go and is overwritten by
  the resolved engine. This native slice additionally rejects a non-empty
  explicit `engine` other than `mock-unimate` with `400 engine_not_found` and
  rejects a non-string engine with `400 bad_request`; omit it or use
  `mock-unimate`. This makes the built-in-only boundary explicit.
- A full active queue returns **409 `queue_full`** (unimate's
  `QueueFullStatus`), not 429. Malformed/non-object JSON is `400 bad_json`.

A successful create returns `202`, the queued job card, and a
`Location: <surface>/jobs/{id}` header.

### Job card

`unimate_job_view` mirrors Go `JobView`: `id`, `status` (`queued`, `running`,
`done`, `failed`, `cancelled`), `stage` (`preprocess`, `sampling`, `animating`,
or the internal stage; completed is shown as `animating`), `progress`,
`assetId`, `assetName`, `model` (bare model id, e.g. `mock-walk`), `engine`
(e.g. `mock-unimate`), `prompt`, `params` (nested), `createdAt`, `startedAt`,
`finishedAt`, `durationMs`, `error` (`{code,message}` or null) and `artifacts`
(`{name,format,bytes}` array, always present). The internal `kind`/`state` and
artifact filesystem paths are never serialized. Timestamps are RFC3339 UTC.
`GET /api/unimate/jobs` returns `{jobs,count,stats}` newest first; `?status=`
filters by displayed status (`done`, `cancelled`, ...), and the view is limited
to 100 jobs after filtering; `stats` covers the whole store.

### Mock generation

The only preprocessor/engine is the built-in mock:

- When `autoPreprocess` is needed, the worker sets stage `preprocess`, calls the
  asset-store mock preprocess, checks the returned card and then continues with
  stage `sampling`.
- Generation follows the Go mock progress shape: `mock_steps` and `mock_delay`,
  stage `sampling` up to 55% and `animating` after; completion sets progress
  100 and stage `animating` in the card.
- For each repetition the worker writes into `artifacts_dir/<jobId>/`:
  a GLB (the preprocessed asset's canonical `<rigName>.glb` copied as the
  artifact), an optional FBX (minimal valid ASCII FBX generated by the module)
  when `glb+fbx` was requested, and a PNG preview (the preprocessed asset's
  `preview.png` copied). This slice intentionally reuses the preprocessed rig
  and does **not** synthesize animation. Artifacts are named
  `<assetName>-<prompt-slug>[-repN].<ext>` with the Go `names.go` slug algorithm
  (`An object` prefix dropped, at most 4 words/48 chars, `-rep1`/`-rep2` when
  repetitions > 1).
- Before completion the worker validates artifact names/paths stay inside the
  job directory, files exist with on-disk sizes, required formats (`glb`, and
  `fbx` for `glb+fbx`) plus `png` are present, and performs basic GLB/PNG/FBX
  file checks. A mismatch fails the job with
  `artifact_contract_violation`. The full Go `validate_glb` animation contract
  (exactly one skin, LINEAR animation, no morph targets, POSITION/indices) is
  not enforced here because the built-in mock reuses the preprocessed rig; a
  future real engine increment should add it.
- Asset/model changes after queueing are handled in the worker:
  deletion/`asset_not_found`, unexpected status/`asset_changed`, preprocess
  failures from the asset card, generation failures/`export_failed`.

### Cancellation, artifacts and omissions

`DELETE /api/unimate/jobs/{id}` maps the common `CancelResult`: queued jobs
become `cancelled` immediately; running jobs get a cancellation flag and stage
`canceling`, then the worker marks them `cancelled` at the next checkpoint;
finished jobs return `409 job_finished`; missing jobs `404 job_not_found`.
`GET /api/unimate/artifacts/{job}/{name}` serves a recorded artifact with an
explicit content type (`glb` -> `model/gltf-binary`, `png` -> `image/png`,
`fbx` -> `application/octet-stream`), returning `404 job_not_found`,
`404 artifact_not_found`, `410 artifact_missing` or
`400 bad_artifact_name` as appropriate. Range requests, HEAD on artifacts,
and `/api/unimate/jobs/{id}/log|progress` slices are not implemented in this
increment (Go's genapi has them). Job history lives in the common in-memory
`JobStore` (as in Go unimateworker's `genjob.NewStore`); job cards do not
survive a worker restart, while artifact files and asset cards remain on disk.

## Configuration and state

- `UnimateWorkerVersion` — build identity mirrored from `pkg/version.About`
  (`service`, `version`, `image_tag`, `commit`, `commit_full`, `commit_date`,
  `build_date`, `author`, `llama_commit`, `llama_date`, `rpc_proto`), with
  `build()` and `fields()` implementing the Go transformations. It contains no
  host/GPU/model-specific values.
- `UnimateWorkerConfig` — `version`, `surface` (default `/api/unimate`), `kind`
  (default `unimate`), `assets` (`UnimateAssetStoreConfig`), `jobs`
  (`UnimateJobConfig`) and `registration` (disabled by default). The inbound
  API token is not part of this object; `WorkerRuntime` injects the common
  `ApiAuth` (empty token = dev mode).
- `UnimateAssetStoreConfig` — `assets_dir`, `max_bytes`, `max_assets` and the
  synthetic `mock_preprocess_delay` (see [Rig asset store](#rig-asset-store)).
- `UnimateJobConfig` — `max_active`, `artifacts_dir`, `mock_steps`, `mock_delay`,
  `worker_threads`, `max_prompt_chars`, `max_repetitions` and `max_joint_count`
  (see [Built-in synthetic job service](#built-in-synthetic-job-service)).
- `UnimateWorkerRegistrationConfig` — outbound balancer registration settings:
  `enabled`, `balancer_url`, `api_token`, `timeout`, `backend_id`,
  `advertise_host`, `advertise_port`, `labels`, `extra`, `retry_interval`,
  `max_attempts` and `heartbeat_interval`.
- `UnimateWorkerCapabilities` — `surface`, `kind`, `version`, `source`,
  `cancel`, `assets_count`, asset/job limits, and the built-in `engines`/
  `formats` JSON returned by `capabilities()`.
- `UnimateAssetStore` — `start()`/`stop()` lifecycle, persisted cards, upload,
  list/get/remove, mock preprocess and safe file lookup (see
  [Rig asset store](#rig-asset-store)).
- `UnimateJobService` — `start()`/`stop()` worker lifecycle, submit/list/get/
  cancel/stats/active and the built-in mock generator (see
  [Built-in synthetic job service](#built-in-synthetic-job-service)).
- `UnimateWorkerState` — a snapshot of the live JobStore active count. The
  legacy two-argument adapter constructor accepts it for source compatibility
  but ignores its input; `/health` always reads JobStore.
- `start()` / `stop()` own the asset store, job worker threads and the optional
  registration session; there is no background asset thread.

## Build and test

Boost.Beast/Asio must stay header-only; do not link a compiled Boost library.
The common runtime resolves Boost from `OL_BOOST_INCLUDE_DIR` (preferred) or
`BOOST_ROOT` and exports the include path. No machine path is hardcoded in the
project; paths below are build-time arguments only.

Windows, MinGW:

```powershell
cmake -S native/adapters/unimateworker -B native/adapters/unimateworker/build-mingw -G Ninja `
  -DCMAKE_CXX_COMPILER=C:/MinGW/bin/g++.exe -DOL_BOOST_INCLUDE_DIR=C:/MinGW/include
cmake --build native/adapters/unimateworker/build-mingw -j 4
ctest --test-dir native/adapters/unimateworker/build-mingw --output-on-failure
```

Windows, MSVC 19.44 (from a Visual Studio developer shell; the same Boost
headers are used):

```powershell
cmake -S native/adapters/unimateworker -B native/adapters/unimateworker/build-msvc -G Ninja `
  -DCMAKE_CXX_COMPILER=cl.exe -DOL_BOOST_INCLUDE_DIR=C:/MinGW/include
cmake --build native/adapters/unimateworker/build-msvc -j 4
ctest --test-dir native/adapters/unimateworker/build-msvc --output-on-failure
```

Linux (g++/Makefiles; point CMake at a header-only Boost include tree):

```bash
cmake -S native/adapters/unimateworker -B native/adapters/unimateworker/build-linux \
  -G "Unix Makefiles" -DOL_BOOST_INCLUDE_DIR=<pinned-boost-include>
cmake --build native/adapters/unimateworker/build-linux -j 4
ctest --test-dir native/adapters/unimateworker/build-linux --output-on-failure
```

The adapter CMake adds `../../worker-runtime` with the common runtime's own
tests disabled, so CTest runs four test executables,
`ol_unimateworker_adapter_tests`, `ol_unimateworker_registration_tests`,
`ol_unimateworker_assets_tests` and `ol_unimateworker_jobs_tests`. `build-*`
directories are ignored by the repository `.gitignore`.

## Tests

`ol_unimateworker_adapter_tests` starts `WorkerRuntime` on `127.0.0.1:0`:

- config/version unit checks: default identity, Go field set and omissions,
  `cleanStampR486` trimming/`unknown`, built-in capabilities defaults
  (source/cancel/engines/formats/limits) and JobStore-backed active count;
- with a non-empty runtime token: `/health` is public with arbitrary
  credentials and with a query string; `/api/version` and
  `/api/unimate/capabilities` return 401 without a token, with a wrong
  `X-API-Token` and with a wrong Bearer token; correct `X-API-Token`,
  `Authorization: Bearer`, lowercase `x-api-token`, and query strings are
  accepted; response shapes and the common 401 envelope are checked;
- common router behavior: 405 + `Allow: GET` for wrong methods on authenticated
  requests, 404 for unknown and trailing-slash paths, query ignored for
  matching, and `401` (not `404`) for an unauthenticated unknown path because
  genapi auth runs before routing;
- a second runtime with an empty `ApiAuth` token (dev mode): protected routes
  allow requests without credentials, arbitrary credentials are ignored,
  `/health` reports 0 (no jobs), and the default version is served;
- capabilities expose the built-in `source`/`cancel`/`engines`/`formats`,
  the real asset count (0) and all seven limits (`maxActive`, `vramEstimateMb`,
  `maxPromptChars`, `maxAssetMb`, `maxAssets`, `maxRepetitions`,
  `maxJointCount`).

`ol_unimateworker_registration_tests` starts a fake balancer on the common
`HttpServer` and `WorkerRuntime` on `127.0.0.1:0`:

- registration config defaults: disabled, no balancer URL/id/host/port
  defaults, 5 s timeout, labels `["auto-registered"]`, 5 s retry interval, 12
  max attempts, disabled heartbeat and empty `extra`;
- registration payload/headers: `POST /api/v1/backends` with
  `Content-Type: application/json`, `X-API-Token`, the Go `id`/`name`/`host`/
  `unimatePort`/`backendType`/`apiStyle`/`labels` fields and extra metadata;
  retries after 500 responses until the balancer returns 201; heartbeat GET
  target and token; no DELETE on stop; heartbeats stop with the adapter;
  the outbound token is absent from `/health`, `/api/version`,
  `/api/unimate/capabilities`, `/api/unimate/assets` and
  `/api/unimate/jobs`, and does not authenticate inbound routes;
- 409 is treated as idempotent success: no retry, heartbeats start when
  enabled, and no DELETE on stop;
- optional heartbeat: with `heartbeat_interval == 0`, a successful POST is not
  retried and no GET heartbeat is sent;
- `max_attempts` bounds the retry loop; failed registration does not heartbeat
  or DELETE;
- disabled/missing config (enabled false, missing URL/id/host/port or a blank
  URL) never contacts the balancer and never DELETEs on stop;
- clean lifecycle on an ephemeral listener port with an explicit advertised
  `unimatePort`, configurable labels/extra, `/health` still served, and stop
  without hanging or DELETE.

`ol_unimateworker_assets_tests` uses temp asset directories and starts
`WorkerRuntime` on `127.0.0.1:0`:

- asset auth: pre-routing 401 with the nested genapi envelope, X-API-Token
  before Bearer (wrong X plus valid Bearer is rejected), correct headers,
  query matching and dev-mode empty token;
- multipart upload of a valid GLB with a skin, list/get, mock preprocess,
  canonical/cond/preview/summary files on disk, `preview.png`/`summary.json`
  GET and HEAD (content type and length), summary shape and capabilities asset
  count/limits;
- invalid extension, bad GLB magic, non-multipart request, missing `file`
  field/filename, file over `max_bytes`, asset count over `max_assets`, and
  filename/asset-id/file-path traversal;
- invalid preprocess JSON, unpaired `faceR`/`faceL`, annotation+face conflict,
  unknown engine, missing asset, valid explicit `mock-unimate` engine and
  `annotation.json` persistence;
- glTF and FBX upload/preprocess with generated canonical GLB, and 405/404
  behavior for asset subroutes;
- busy state: a delayed mock preprocess makes the asset observable as
  `preprocessing`; DELETE and a second preprocess return `409 asset_busy`;
  after completion DELETE removes the directory;
- persistence across stop/start, including a simulated interrupted
  `preprocessing` card restored as `failed` with code `interrupted`;
- dev-mode asset list/capabilities without a token.

`ol_unimateworker_jobs_tests` uses temp asset/artifact directories and starts
`WorkerRuntime` on `127.0.0.1:0`:

- job capability/health checks: defaults, `/health` active from JobStore,
  built-in engine/model/formats/limits, auth 401s and no token leakage;
- upload+preprocess an asset, create a `glb+fbx` job with two repetitions,
  check the queued card shape/`Location`, poll to `done`, verify all six
  artifacts and their files on disk, download GLB/FBX/PNG with content types,
  and check 401/404/400/410 artifact paths (including traversal and a deleted
  artifact file);
- list/filter/stats, newest-first ordering, default `glb` job producing only
  GLB+PNG, and DELETE of a finished job returning `409 job_finished`;
- `autoPreprocess`: unprocessed asset returns 409 `asset_not_preprocessed`,
  non-bool `autoPreprocess` behaves like false, `autoPreprocess: true` shows
  stage `preprocess`, completes and leaves the asset preprocessed;
  invalid prompt/asset/format/model/engine/seed/cfgScale/numRepetitions and
  malformed/non-object JSON; nested `params` option fallback and unknown
  top-level option preservation; valid model references `""`, `mock-walk`,
  `mock-unimate`, `mock-unimate/mock-walk`;
- queue and cancellation with one worker: queued and running jobs can be
  cancelled, running cancel is cooperative and ends `cancelled`/`canceled`,
  queue-full returns 409 `queue_full`, health active follows the JobStore,
  and `?status=cancelled` plus stats are checked;
- artifact contract failure: a corrupted preprocessed preview makes the job
  `failed` with `artifact_contract_violation` and no partial artifact list;
- clean stop with a running and a queued job returns promptly, cancels both
  and leaves the adapter snapshot active count at 0.

## Next increments

Expected order:

1. External engine catalog and `unimate-engine` HTTP client; real animation
   generation, the full Go `validate_glb` artifact contract (skin/LINEAR
   animation/mesh), engine selection and model/HF install gates.
2. Remaining job API slices (`/jobs/{id}/log`, `/progress`, streaming) and
   Range/HEAD artifact downloads; model/HF store and downloads; the assets
   reviewer workflow.
3. `/api/unimate/engines` and `/api/unimate/models` admin surfaces, lifecycle
   operations and engine run statistics; capability `source` then becomes the
   catalog path instead of `builtin`.
4. Metrics/identity/debug and observability, env/CLI binding for asset, job and
   registration config (including the larger HTTP request-body limit), and a
   standalone worker executable. The common `HttpClient` currently supports
   `http://` only for the balancer endpoint.

This module adds no standalone binary yet: it is a library plus tests, and
does not modify the Go worker, balancer, Docker files, docs/plans or
`native/worker-runtime/`.
