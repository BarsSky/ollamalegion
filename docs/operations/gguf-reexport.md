# GGUF re-export: optional module (R709, D10 closed; Phase 4 — image-bundle)

**Composition:** `services/gguf-reexport/` (Go host) + `py/reexport_job.py` (driver), image
`ollama-legion/gguf-reexport`, compose profile `reexport`. **Status:** metadata/repacking
verified on a live 16.6 GiB file (§6); Phase 4 ("file set → image-bundle") on a live
FLUX set (§7); full re-export built (`full`, §5) and verified on a synthetic checkpoint.

## 1. Task and why a separate service
`Inkling-2-Mini` declares `architecture=inkling2` and `block_count=48` with 24 physical blocks —
loop export; the loader expects a SEPARATE architecture `inkling2_loop`. `normalize` repacks
metadata and lays out query matrices, `convert` runs an HF checkpoint through
`convert_hf_to_gguf.py`, the `image_bundle` target assembles an image-model directory (roles per R696).
Separate service, not a worker endpoint: torch (+2.5 GiB), 16.6 GiB I/O, and a single-slot worker
would occupy the inference slot. Go — HTTP/state/cancel, python — work.

## 2. API contract
```
GET    /health                      → 200 {"status":"ok"} (HEALTHCHECK)
GET    /api/version                 → baked image identity (R486)
GET    /api/reexport/capabilities   → what it can do RIGHT NOW (targets[]: available/reason)
GET    /api/reexport/models         → GGUF model volumes + scheme verdict
POST   /api/reexport/jobs           → {model_dir, target, options} → 202 job
GET    /api/reexport/jobs           → job list (newest first)
GET    /api/reexport/jobs/{id}      → status/progress/error/log tail
DELETE /api/reexport/jobs/{id}      → cancel: process killed, unfinished file removed
```
`capabilities` — source of truth for the WebUI: `inkling2_loop` (python + patch), `hf_to_gguf` (torch +
converter; in light `available=false`), `image_bundle` (always: roles read by the Go parser). Errors —
`{"error":{"code","message","detail"}}`, §8; jobs — files on the `reexport_jobs` volume (survive
restart, `running` → `interrupted`, parallelism 1).

## 3. Where the result is written, how much space is needed, cancellation
**Output is always inside `${MODELS_DIR}`.** File targets: `out_path` — name/subdirectory INSIDE the
model directory (`filepath.Rel`, not a "string prefix"), empty — next to the model. `image_bundle`
writes into the image-model directory (`GGUF_REEXPORT_IMAGE_MODELS_DIR`, default `<MODELS_DIR>/image`;
for the worker — `SDWORKER_IMAGE_MODELS_DIR`): the worker will not see a bundle outside it, so a path
outside the directory is `path_not_allowed`. An empty name = the set's directory name; a match with it =
"manifest in place" (no copying). `REEXPORT_OUT_DIR` — legacy fallback and does not go outside the
volume (otherwise a startup warning and `out_dir_ignored=true`). **Space — BEFORE start** (`Statfs`/
`GetDiskFreeSpaceEx`): `normalize` — input + 1 GiB, `convert`/`image_bundle` — input + output
("manifest in place" needs no space); not enough — `insufficient_space`. **Progress** —
`stage` = `reading → writing → validating` (for a bundle — copied bytes). **Cancel** removes the
unfinished file; an incomplete DIRECTORY remains (gigabytes already copied — the operator decides).

## 4. How the WebUI learns about the module and what it calls
The models page creates an empty `#ggufReexportHost` (backend tab), and `gguf-reexport.js` does
`GET /api/reexport/capabilities` through nginx: 200 → the block is drawn, 424/502/timeout →
**no tab at all** (a flag in `.env` would be a second source of truth). nginx: upstream is a
**variable** (`set $reexport_upstream ...`): a static `proxy_pass` is resolved at startup and
without the container takes down the ENTIRE panel (R229); check —
`webui/tests/reexport-nginx-proxy-r709.test.js`.

| UI step (D11 + F4) | Button | What is actually called |
|---|---|---|
| 1. Model and scheme verdict | (click on the row) | `GET /api/reexport/models` — headers read by the Go parser |
| 2. Check | "Check" | `POST /api/reexport/jobs` with `options.dry_run=true` (target `inkling2_loop`) |
| 3. Normalize | "Normalize (loop scheme)" | the same `POST` without `dry_run`; "Cancel" — `DELETE /jobs/{id}` |
| 4. Rescan models | "Rescan models" | `POST /api/models/refresh` on workers + `GET …/models?refresh=1` |
| 5. Check loading | "Check loading" | `POST /api/v1/backends/{id}/models` `{operation:"load"}`, status — `/models/load/progress` |
| 6. Build bundle (F4) | "Check set" / "Build bundle" | `POST /api/reexport/jobs`, target `image_bundle` (`dry_run` for the check) |

**"Check" is `dry_run`, not a `mode` field** (`DisallowUnknownFields`; an extra field would give 400).
**Where the block lives (R746):** it is the "Re-export" TAB in the panel of the backend selected on the
left (next to "Models"), not a block above the page: work is done with the node's model volume, and the
tab is visible only when the module is up. The model is selected by radio button, the choice is named by
the line "selected: file"; step 5 names the check node. **Help (R745):** a collapsed `<details id="rxHelp">` —
capabilities targets with the reason for unavailability, 5 steps, limits, typical failures, path to the
document. **Three files of the block:** `gguf-reexport.js` (steps), `-help.js` (help/labels), `-jobs.js`
(jobs); tag order in `index.html` is mandatory — guard R628 (1500 non-empty lines per file).

**The write token is supplied by nginx, not the browser (R743).** The panel with R222 does not embed a
token into the page (the browser uses a session), so `location /api/reexport/` adds `X-API-Token`.
One source — `CPPWORKER_API_TOKEN` in `.env` (and `REEXPORT_API_TOKEN` of the module is taken from it).
Symptom: 401 on "Check".

## 5. Workers, profile, versions, image targets
After success the WebUI shows "Rescan models" → `POST /api/models/refresh` (R93) plus a reset of the
facts cache (the worker keeps an inventory with a TTL). For the image worker this is
`POST /api/image/models/scan` (Phase 4: GET re-reads the registry only when the directory set changes,
so writing `profile.json` into an existing directory remained invisible).
Compose: `profiles: ["reexport"]`, `${MODELS_DIR}:/app/models:rw`, volume `reexport_jobs`, healthcheck
with its own binary, port on `127.0.0.1` only; without the profile nothing is created. Variables
(`.env.example`): `GGUF_REEXPORT_TAG`, `GGUF_REEXPORT_BUILD_TARGET` (light|full),
`GGUF_REEXPORT_WITH_TORCH`, `GGUF_REEXPORT_PORT_HOST`, `GGUF_REEXPORT_OUT_DIR` (legacy, §3),
`GGUF_REEXPORT_SCAN_DEPTH`, `GGUF_REEXPORT_LOG_LEVEL`, `GGUF_REEXPORT_IMAGEWORKER_URL` (empty —
local check, `worker_checked=false`), `GGUF_REEXPORT_IMAGE_MODELS_DIR`.
Versions: `release-all.ps1` knows `gguf-reexport` and augments the manifest, `check-image-tags.ps1` compares the tag and `llamaCommit`; **light** — python3 + stdlib + patch, **full** (`WITH_TORCH=1`) — converter, `conversion/`, `gguf-py` (+2.5 GiB).

## 6. Live run (2026-11-23, CPU): `Inkling-2-Mini-UD-Q4_K_M.gguf`
File 16 610 543 328 B (15.47 GiB), 58 KV, 734 tensors, data from byte 11 978 464.

| Check | Result |
|---|---|
| `GET /api/reexport/models` (10 files) and dry-run | 3.5 s; `scheme=inkling2_loop_export`, `block_count=48`, `physical_blocks=24`, `patchable=true`; plan — `succeeded` in **576 ms** (7 metadata changes, 144 renames) |
| **re-export** (fuse) | `succeeded` in **22 min 57 s**; 16 610 544 736 B (+1 408); `block_count` 48→24, `loop.*`, 12 `loop_msg_query`; 62 KV / 744 tensors |
| negative (Qwen3-4B) and queue | `failed` / `model_not_patchable` ("expected architecture=inkling2, got 'qwen3'"); three jobs strictly one at a time, the rest `queued` |
| result load (local volume) | `state=loaded` in **50 341 ms** (ctx 8192, 6/49 layers on GPU), 0.2 tok/s; ctx 32768 — 32 119 ms |

## 7. Phase 4 on a live set (2026-11-24): FLUX → bundle
Set `image/flux-schnell-q3-k`: 4 files, 8 790 448 988 B (hardlink copy, original intact).

| Check | Result |
|---|---|
| roles by headers (WITHOUT `profile.json`), dry-run | `diffusion`, `vae`, `clip_l`, `t5xxl`; family `flux`; verdict **ready** (`--diffusion-model`) |
| set `profile.json` and the `roles` hint | roles are not overridden by content: VAE stays VAE (arch "Flux.1-AE" — a hint, not a verdict) |
| build `sd15-set` (1 file, 1 566 768 416 B) | `succeeded` in **970 ms**; `profile.json` + `sd-server.config.json`; verdict ready; the worker sees the bundle (`compat.verdict=ready`) |
| "manifest in place" (`out_path` = set directory) | `succeeded` in **72 ms**, no copy; verdict ready; the worker sees the bundle |
| set of one text encoder (live case R696); worker unavailable | `failed` / `bundle_not_ready` (diffusion role occupied by an encoder) and `worker_unavailable`/`bundle_not_visible` — "built and not checked" is not a success |

## 8. What to do on failure
| Code | What happened | What to do |
|---|---|---|
| `insufficient_space` | less than "input (+ output) + 1 GiB" | free the volume or take a smaller input; numbers are in the message |
| `path_not_allowed` | a path outside the model directory/volume (for a bundle — outside the image-model directory) | remove `..` and absolute paths; bundle `out_path` — a directory name inside `image/` |
| `model_not_found`, `out_of_models_dir`, `input_missing` | the source is not in the volume or has no weights | choose the model/directory from `GET /api/reexport/models` |
| `model_not_patchable` | a foreign arch or no loop controllers | full re-export (target `hf_to_gguf`, image `full`) |
| `bundle_not_ready` | the set is built, but the engine will not start it: missing roles / role occupied by an encoder | add role files (`roles`) or take another set; the reason is in the failure |
| `bundle_not_visible`, `worker_unavailable` | the worker does not see the directory or did not answer | the same volume (`GGUF_REEXPORT_IMAGE_MODELS_DIR` = `SDWORKER_IMAGE_MODELS_DIR`), worker is up |
| `dst_exists`, `target_unavailable` | the result exists (for a bundle — a non-empty directory) / target is disabled in this build | `force` or another name; `targets[].reason` in `capabilities` (for `convert` the `full` image is needed) |
| `converter_failed`, `verify_failed`, `canceled`, `interrupted`, `queue_full` | converter failed / scheme mismatch / cancel or restart / queue > 64 | reason in `log_tail`; restart or wait (parallelism 1); the unfinished FILE is removed, an incomplete bundle directory remains |

## 9. What remains
1. **A real HF checkpoint was not downloaded** (conversion verified on a synthetic one — the registry is deferred); a worker from an old build cannot `scan` → honest `worker_stale_possible`. Read speed matters: Windows bind mount 11–30 MiB/s, keep models on a local volume.
