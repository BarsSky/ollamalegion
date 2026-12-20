# OllamaLegion — a load balancer for the llama.cpp / Ollama stack

[Русская версия](README.ru.md)

OllamaLegion pools one or more consumer-GPU machines into a single inference pool behind one
address. The balancer distributes requests between `llama.cpp` (text) and
`stable-diffusion.cpp` (images) backends, chooses a node by free resources on its own, brings a
model up where it is not in memory, and ships a WebUI for managing the cluster. Clients keep
using the familiar APIs: **Ollama**, **OpenAI**, and A1111 (`/sdapi/v1/*`).

What the balancer takes on:

- **Routing** — backend selection by GPU/VRAM/CPU/RAM, model affinity, and client session
  pinning.
- **Admission queue** — instead of an instant 503, wait for a slot (`LB_ADMISSION_WAIT_SEC`) or
  for a backend (`LB_BACKEND_WAIT_SEC`).
- **Per-slot context window** — with several slots the total window is split between them.
- **Cold load** — a model that is not in memory is brought up on a free backend.
- **WebUI** — nodes and layer layout, queue, sessions, models, logs, diagnostics, `admin`/`viewer`
  roles.

Architecture in brief: client -> balancer (`:18080` Ollama, `:18079` OpenAI) -> backend selection,
window preflight, and queue -> `cppworker` (llama.cpp, `:18092`) or `imageworker` (sd.cpp,
`:18093`); some of the layers can go to a donor node over llama.cpp RPC. For details see the
[request lifecycle](docs/architecture/request-lifecycle-guide.md) and
[balancing and sessions](docs/architecture/balancing-guide.ru.md).

## Current release

| What | Value |
|---|---|
| Version / round | `0.7.623` / R868 (2026-12-10) |
| `cppworker` | image `ollama-legion/cppworker:gpu-r261210-r868`, `sha256:7807349b5347…` |
| `balancer` | image `ollama-legion/balancer:r261210-r868`, `sha256:e688e4edf898…` |
| `webui` | image `ollama-legion/webui:r261210-r868`, `sha256:239354e13331…` |
| llama.cpp in the images | `cd2112da81` (Muse Glimmer 1.5 target, 2026-12-19), `rpc_proto=12.0.0` |

What changed in R868:

- **R868 — split GGUF is transferred with all parts.** "Share model" before copied a
  single file (the first part of a split model), leaving the receiver with a model
  llama.cpp cannot load while the job report stayed green. The worker now serves a
  parts manifest (`GET /api/models/export/manifest`) and per-part files
  (`export?part=N`; a split model without `part` returns 409), and the balancer
  streams the parts one by one, tracks progress over the total bytes, and verifies
  the receiver's composition. An old source worker without the manifest is refused
  instead of silently sending an incomplete model. A single `.gguf` and image
  bundles keep their previous paths. Details:
  [release notes](docs/releases/v0.7.623-release-notes.md).
- **R865–R867** (structured chat parsing, UTF-8 alignment, bundle acceptance) are in
  [v0.7.622 release notes](docs/releases/v0.7.622-release-notes.md).
- **R862–R864** (identity from the image, explicit master↔donor bindings, downloads
  outside the container layer, history without "fetch again") are in
  [v0.7.621 release notes](docs/releases/v0.7.621-release-notes.md).

## Quick start

### Requirements

- Docker 24+ with Compose v2; for the GPU worker, an NVIDIA driver and `nvidia-container-toolkit`.
- Git with submodules: `c/llama.cpp` is a pinned submodule, and `cppworker` cannot be built
  without it.
- The smallest ready preset is 8 GB of VRAM (`rtx30-8gb`); the balancer itself gets by on about
  512 MB of RAM.
- The commands are written for Windows/PowerShell 7 (`pwsh`); bash equivalents are in the
  comments.

### Environment (once)

```powershell
git clone --recurse-submodules https://github.com/BarsSky/ollamalegion.git
cd ollamalegion
Copy-Item deployments/.env.example deployments/.env              # bash: cp deployments/.env.example deployments/.env
Copy-Item deployments/.env.bundled-with-agent.example deployments/.env.bundled-with-agent
```

Required in `deployments/.env`:

| Variable | Why |
|---|---|
| `CPPWORKER_API_TOKEN` | the single stack token (balancer, workers, WebUI); the public default `changeme-bundled-with-agent-token` — change it |
| `LB_ADMIN_USER`, `LB_ADMIN_PASSWORD` | the first WebUI administrator (the login lives in the balancer, not in the WebUI) |
| `BALANCER_TAG`, `WEBUI_TAG`, `CPPWORKER_GPU_TAG`, `IMAGE_WORKER_TAG`, `AGENT_TAG` | image tags; the release script writes them itself |

`CUDA_ARCH` (in the example `75;86;120`) is set in the same place and decides which `cppworker`
build architectures are compiled.

**The llama.cpp version is never set in `.env`.** The llama.cpp commit/date and the RPC
protocol version are baked into the image at build time (build args `LLAMA_BUILD` /
`LLAMA_BUILD_DATE` / `RPC_PROTO` → `ENV CPPWORKER_LLAMA_BUILD_BAKED` + ldflags). If
`CPPWORKER_LLAMA_BUILD` or `CPPWORKER_LLAMA_BUILD_DATE` is added to `deployments/.env`, the
worker logs a WARN ("set but IGNORED") and `scripts/check-image-tags.ps1` fails: the version is
changed only by rebuilding the image. The actual value is in `/api/info`
(`llama_build`, `llama_build_date`, `llama_build_source`, `rpc_proto`).

### Launch

```powershell
pwsh -File scripts/release-all.ps1 -Tag <tag>   # build with identity, tags into .env, roll out
```

When images with the required tags already exist, compose alone is enough:

```bash
docker compose -f deployments/docker-compose.stack.yml --profile full --profile worker up -d
```

**From scratch (no images yet):** run `pwsh -File scripts/up-stack.ps1` (or
`./scripts/up-stack.sh`) instead of a raw `docker compose up -d`. It computes the git build
identity (required by the R486 guard in the Dockerfiles), builds only the images that are missing
and brings the stack up; see [up-from-scratch.md](docs/operations/up-from-scratch.md).

A plain `up -d` on a machine without images builds them itself. Compose passes the identity
build-args with `dev` defaults, so a clean clone builds without extra steps — such an image honestly
reports `commit=dev`. To stamp the real commit (and see it in Diagnostics → versions), set the
identity first:

```bash
# Linux / macOS: export into the current shell, then build
eval "$(./scripts/build-identity.sh)"
docker compose -f deployments/docker-compose.stack.yml --profile full --profile worker up -d

# …or write the block into deployments/.env once (compose reads it automatically)
./scripts/build-identity.sh --write
```

```powershell
# Windows: the same values are computed by the PowerShell version
pwsh -File scripts/build-identity.ps1 -Service cppworker -BuildArgs   # --build-arg lines
pwsh -File scripts/up-stack.ps1                                        # или сразу собрать с идентичностью
```

`GIT_COMMIT`, `GIT_COMMIT_FULL`, `GIT_COMMIT_DATE`, `BUILD_DATE`, `BUILD_AUTHOR` are read from the
environment and are never taken from `.env` by the Dockerfile itself — the identity must be baked
into the image (R486 guard).

### Model downloads: on the models volume (R863)

The download directory now defaults to `<modelsDir>/.downloads` — the same volume as
the models. The old default was `./downloads` INSIDE the container: on Windows/Docker
Desktop a model file stayed in `docker_data.vhdx` even after deletion, and space was
released only by compacting the virtual disk. An explicit `CPPWORKER_DOWNLOADS_DIR` (or
`downloadsDir` in the worker config) still wins — downloads can be moved to a separate
fast disk. Where it downloads is visible in the worker startup log
(`huggingface: downloads dir` with `dir` and `models_dir`); the hidden `.downloads`
directory never appears in the model inventory. Details and the one-time compaction of
an already inflated vhdx — in
[docs/operations/docker-disk-full.ru.md](docs/operations/docker-disk-full.ru.md).

### Layout: explicit "master ↔ donor" bindings (R862.1)

Which donor gives memory to which master is decided by the operator, not inferred from
roles. On the "Backends" page, the "Master ↔ donors binding" card: pick the master,
tick the donors (the row shows node status, build and "bound to"), press "Check status
and plan" — a `dryRun` that changes nothing — and apply only from the confirmation
block. The result is a separate block with the actual composition and the degradation
reason. Structural rejections (node not found / not `llama_cpp` / self-donor / donor
already a master / different llama.cpp builds or RPC protocols) do not apply the
binding at all; "the node has not reported yet" is a warning. The same API is
`GET/POST /api/v1/backends/bindings`; rules and the rejection matrix —
[docs/architecture/rpc-layout-rules.md §6c](docs/architecture/rpc-layout-rules.md),
the page and its fields — [docs/webui/backends/README.ru.md](docs/webui/backends/README.ru.md).

### Addresses after startup

| Address | What it is |
|---|---|
| `http://localhost:18080` | Ollama-native: `/api/chat`, `/api/generate`, `/api/tags`, `/api/ps` |
| `http://localhost:18079` | OpenAI: `/v1/chat/completions`, `/v1/models`, `/v1/images/*`, `/sdapi/v1/*` |
| `http://localhost:18081` | admin API: backends, queue, metrics, WebSocket; do not expose it publicly |
| `http://localhost:18083` | WebUI |
| `:18092`, `:18093` | `cppworker` and `imageworker` — service ports for the internal network |
| `:18095`, `:18096`, `:18097`, `:18100` | `gguf-reexport`, `mediaworker`, `trainer`, `unimateworker` — loopback-only module ports |
| `:18101` | `unimate-engine` — animation engine (stack profile `unimate-engine` or separate compose, loopback) |

The external ports are `LB_PORT`, `LB_OPENAI_PORT`, `LB_ADMIN_PORT`, `WEBUI_PORT`,
`CPPWORKER_PORT_HOST`, `SDWORKER_PORT`, `MEDIA_WORKER_PORT`, `TRAINER_PORT_HOST`,
`UNIMATE_WORKER_PORT_HOST`, `UNIMATE_ENGINE_PORT_HOST`.

### Module map

Eight stand components: `--profile all` raises seven services (balancer, WebUI,
cppworker, imageworker, mediaworker, trainer, gguf-reexport), while the metrics agent is
a separate service/node role. Animation (`unimateworker` + `unimate-engine`, ~8-10 GB
engine image and CC BY-NC 4.0 weights) is available through explicit stack profiles
`unimate` / `unimate-engine` and as a separate compose project; it is not part of
`--profile all`. Detailed work on each — follow the link in the last column.

| Module | Service | WebUI page | What it does | Documentation |
| --- | --- | --- | --- | --- |
| Balancer | `loadbalancer` | all | routing, admission queue, context window, layout, API compatibility (Ollama/OpenAI/A1111), WebUI auth | [request-lifecycle-guide.md](docs/architecture/request-lifecycle-guide.md), [balancing-guide.ru.md](docs/architecture/balancing-guide.ru.md) |
| Text (cppworker) | `cppworker-gpu` | Models / GGUF | llama.cpp on GPU: window, KV cache, layers, multi-node layout, reasoning | [cppworker-model-params.ru.md](docs/features/cppworker-model-params.ru.md), [layer-sharding.ru.md](docs/architecture/layer-sharding.ru.md) |
| Metrics agent | `agent` (and the embedded one) | Monitor | GPU/CPU/RAM metrics of the node for the balancer: external agent or embedded in the worker | [agent-deployment.ru.md](docs/operations/agent-deployment.ru.md), [cppworker-metrics-collection.ru.md](docs/api/cppworker-metrics-collection.ru.md) |
| Images | `imageworker` | Image models | stable-diffusion.cpp generation and editing, model bundles | [image-generation.ru.md](docs/features/image-generation.ru.md) |
| Media | `mediaworker` | Media | music (ACE-Step) and 3D (Hunyuan3D) via engine adapters | [media-engines.ru.md](docs/features/media-engines.ru.md) |
| Animation | `unimateworker` + `unimate-engine` (profiles `unimate` / `unimate-engine` or separate compose project) | Animation | UniMate 3D animation: rig + prompt -> GLB/FBX/preview; UniMate engine (torch/CUDA/bpy), CC BY-NC 4.0 weights | [unimate.ru.md](docs/features/unimate.ru.md) |
| Training | `trainer` | Training | QLoRA/SFT runs: form, progress, log, checkpoints, resume | [trainer.ru.md](docs/operations/trainer.ru.md), [trainer-engines.ru.md](docs/features/trainer-engines.ru.md) |
| GGUF | `gguf-reexport` | GGUF | re-export / convert model files | [gguf-reexport.ru.md](docs/operations/gguf-reexport.ru.md) |
| WebUI | `webui` | — | cluster management: users and roles, models, queue, logs, diagnostics | [webui/README.ru.md](docs/webui/README.ru.md) |

`--profile all` starts every stand module at once. Media, training and animation are
first-class backend types (`media_gen`, `trainer`, `unimate`) with their own port, surface
and health check. If a stand has more than one media worker, trainer or unimateworker, the
WebUI page has a worker selector and every request carries `?backend=` — the balancer picks
the first healthy worker when no explicit choice was made. Trainer and unimate records also
appear in the cluster view; they never enter the text pool or the inference VRAM pools.
Animation is enabled explicitly: `--profile unimate` starts `unimateworker` (built-in
synthetic backend by default), and `--profile unimate-engine` adds the heavy GPU engine
(~8-10 GB image, CC BY-NC 4.0 weights; not part of `full`/`all`). The same module is also
available as a separate compose project `deployments/docker-compose.unimate.yml`.

Multi-node layout: a donor node lends VRAM to the master over RPC (`rpc-node` profile,
`CPPWORKER_RPC_SERVER_ENABLED`); the GGUF page shows donor used/free memory, its role and a
"holds its own models" warning. Which donor belongs to which master is now stated
explicitly (see "Layout: explicit master ↔ donor bindings" above).

Modules live in separate profiles (`media`, `train`, `reexport`) for single-GPU machines,
where they are enabled one at a time: training and media engines take the GPU exclusively.
`--profile all` is for a roomy/multi-GPU box or a showcase stand. Node roles (`rpc-node`,
`legacy-agent`, `ollama`) are deliberately NOT part of `all`: a node cannot be a full stack
and a donor/collector at the same time.

**CUDA image worker.** The default `imageworker` build is Vulkan (AMD/Intel and NVIDIA
where the ICD is passed through). Where Vulkan-NVIDIA does not reach the container
(Windows + Docker Desktop/WSL2), build the CUDA variant:

```bash
# deployments/.env
IMAGE_WORKER_BUILD_TARGET=imageworker-cuda
IMAGE_WORKER_RUNTIME_BASE=nvidia/cuda:12.2.0-runtime-ubuntu22.04
IMAGE_WORKER_CUDA_DEVEL_BASE=dockerhub.timeweb.cloud/nvidia/cuda:12.2.0-devel-ubuntu22.04
IMAGE_WORKER_CUDA_ARCH=86        # RTX 30xx; add ;120 for Blackwell and CUDA 12.8+
cd deployments && docker compose -f docker-compose.stack.yml --profile full --profile worker build imageworker
```

Measured on RTX 3070 8 GB: sd15-q4 512x512/6 steps — CPU 236 s vs CUDA 3.65 s;
qwen-image-2.1 (16 GB of weights) runs on 8 GB only with
`SDWORKER_EXTRA_ARGS=--offload-to-cpu --backend te=cpu` (248.6 s cold, 44.8 s warm for
512x512/4 steps). Details: `docs/features/image-generation.ru.md` §11.

Building the stand from scratch (no images, identity, profiles) —
`docs/operations/clean-host-build.ru.md` (Russian) and `deployments/README.md`.
### Check and first model

```bash
TOKEN=$(grep '^CPPWORKER_API_TOKEN=' deployments/.env | cut -d= -f2)
# PowerShell: $TOKEN = ((Get-Content deployments/.env | ? { $_ -match '^CPPWORKER_API_TOKEN=' }) -split '=',2)[1]
curl -s http://localhost:18081/api/v1/ping                                # 200 — the balancer is alive
curl -s http://localhost:18081/api/v1/health                              # health, no token needed
curl -s -H "X-API-Token: $TOKEN" http://localhost:18081/api/v1/backends   # backends and statuses
curl -s http://localhost:18080/api/tags | jq -r '.models[].name'          # models on disk
```

The WebUI is at `http://localhost:18083`; sign in with the
`LB_ADMIN_USER`/`LB_ADMIN_PASSWORD` pair. The first request to a model that is not loaded is served
for as long as loading takes (a 27B Q4 on an A10 — minutes): the balancer waits up to
`LB_AUTO_LOAD_WAIT_SEC` (900 s in this compose), then returns `503` with `Retry-After`.

```bash
curl -s -H "X-API-Token: $TOKEN" -H 'Content-Type: application/json' \
  -d '{"model":"<name>","messages":[{"role":"user","content":"hi"}],"stream":false}' \
  http://localhost:18080/api/chat
```

**What to attach to a diagnosis.** `GET /api/v1/diag/bundle` — a zip with
`summary.json`, the balancer logs and the worker archives (tokens and passwords are
excluded). For "the agent repeats the same thing" this is enough: the archive contains
`R758` (client repeated the turn), `R838` (history compaction), `reasoning_sent`,
`nctx_reload` and `409`; the walkthrough is in
[docs/operations/history-and-repetition.ru.md](docs/operations/history-and-repetition.ru.md)
and [docs/operations/troubleshooting.ru.md §2b](docs/operations/troubleshooting.ru.md).

### Stop and upgrade

```bash
docker compose -f deployments/docker-compose.stack.yml --profile all down      # volumes are kept
docker compose -f deployments/docker-compose.stack.yml --profile full --profile worker down -v  # together with the state
```

To upgrade, cut a new release with `scripts/release-all.ps1 -Tag <new-tag>`; to re-pin the tags
only, without a build and rollout, use the same script with `-SkipBuild -NoDeploy`.

## Documentation

The table of contents for all documentation is [docs/README.ru.md](docs/README.ru.md).

| Document | What it covers |
|---|---|
| [installation.ru.md](docs/getting-started/installation.ru.md) | hardware requirements, build, stub mode |
| [deployment.ru.md](docs/getting-started/deployment.ru.md) | deployment: profiles, environments, ports |
| [configuration.ru.md](docs/getting-started/configuration.ru.md) | the balancer's `config.json` and env overrides |
| [hardware-presets.ru.md](docs/getting-started/hardware-presets.ru.md) | presets for RTX 30xx/40xx/50xx and A10 |
| [deployment-stack.ru.md](docs/operations/deployment-stack.ru.md) | profiles, ports, remote workers, checks |
| [docker-compose-guide.ru.md](docs/operations/docker-compose-guide.ru.md) | which compose file is responsible for what |
| [deployment-troubleshooting.ru.md](docs/operations/deployment-troubleshooting.ru.md) | live outages and environment traps |
| [troubleshooting.ru.md](docs/operations/troubleshooting.ru.md) | general failure triage by symptom |
| [deployments/README.md](deployments/README.md) | what lives in `deployments/`, which file is canonical |
| [request-lifecycle-guide.md](docs/architecture/request-lifecycle-guide.md) | the request lifecycle and its stages |
| [balancing-guide.ru.md](docs/architecture/balancing-guide.ru.md) | backend selection and session pinning |
| [context-numbers.ru.md](docs/architecture/context-numbers.ru.md) | the context window: where the numbers come from |
| [availability-first-r493.ru.md](docs/architecture/availability-first-r493.ru.md) | why a request waits while nodes are free |
| [window-align-r494.ru.md](docs/architecture/window-align-r494.ru.md) | aligning the windows of one model's copies |
| [feature-switches.ru.md](docs/architecture/feature-switches.ru.md) | switches: what turns on what |
| [env-vars.ru.md](docs/api/env-vars.ru.md) | every environment variable with its default |
| [api.ru.md](docs/api/api.ru.md) | the management REST API |
| [rpc-benchmark-qwen38.ru.md](docs/features/rpc-benchmark-qwen38.ru.md) | layer layout over RPC, benchmarked on 27B |
| [webui-auth.ru.md](docs/features/webui-auth.ru.md) | login, roles, CSRF, sessions |
| [webui-demo.ru.md](docs/features/webui-demo.ru.md) | demo mode: the WebUI without a cluster |
| [image-generation.ru.md](docs/features/image-generation.ru.md) | image generation on the same balancer |
| [rpc-coordinator.ru.md](docs/architecture/rpc-coordinator.ru.md) | the RPC coordinator: roles, state, limits |
| [rpc-layout-rules.ru.md](docs/architecture/rpc-layout-rules.ru.md) | layout rules; §6c — explicit master↔donor bindings and the rejection matrix |
| [layer-sharding.ru.md](docs/architecture/layer-sharding.ru.md) | layer layout across nodes; R864: a skipped reload is a success |
| [history-and-repetition.ru.md](docs/operations/history-and-repetition.ru.md) | dialogue history, R830/R838, reasoning and "logical repeats" |
| [model-tuning-reference.ru.md](docs/operations/model-tuning-reference.ru.md) | profile knobs, the reasoning budget and turn cost |
| [nctx-reload-wait-serve-r771.ru.md](docs/operations/nctx-reload-wait-serve-r771.ru.md) | waiting instead of a `503` on a window reload |
| [docker-disk-full.ru.md](docs/operations/docker-disk-full.ru.md) | Docker disk full; where models are downloaded (R863) |
| [webui/README.ru.md](docs/webui/README.ru.md) | WebUI pages and their blocks |
| [debts.ru.md](docs/architecture/debts.ru.md) | the register of deliberately undone work |

Release and image-tag history is in [CHANGELOG.md](CHANGELOG.md).

## Operations and management

The key variable groups (the complete list is in [env-vars.ru.md](docs/api/env-vars.ru.md)):

| Group | Variables |
|---|---|
| Routing and queue | `LB_MODEL_AFFINITY`, `LB_SESSION_STICKINESS`, `LB_ADMISSION_WAIT_SEC`, `LB_BACKEND_WAIT_SEC`, `LB_UNIFIED_ADMISSION` |
| Context window | `LB_NCTX_RELOAD_ENABLED`, `LB_NCTX_RELOAD_MAX_N_CTX`, `LB_NCTX_PREFLIGHT_ENABLED`, `LB_PREFLIGHT_EXACT_TOKENS`, `LB_R459_NEED_RESERVE`, `LB_WINDOW_ALIGN_MAX_N_CTX` |
| Access | `CPPWORKER_API_TOKEN`, `LB_ADMIN_USER`, `LB_ADMIN_PASSWORD`, `LB_ADMIN_ENV_SYNC`, `LB_SESSIONS_FILE` |
| Worker | `CPPWORKER_CTX_SIZE`, `CPPWORKER_GPU_LAYERS`, `CPPWORKER_N_PARALLEL`, `CPPWORKER_VRAM_OVERHEAD_MB` |
| Image tags | `BALANCER_TAG`, `WEBUI_TAG`, `CPPWORKER_GPU_TAG`, `IMAGE_WORKER_TAG`, `AGENT_TAG`, `CUDA_ARCH` |

Logs and diagnostics (in the WebUI these are the "Backends", "Queue", "Logs", and "Diagnostics"
pages):

```bash
docker compose -f deployments/docker-compose.stack.yml logs -f loadbalancer cppworker-gpu
curl -s -H "X-API-Token: $TOKEN" http://localhost:18081/api/v1/queue/stats
curl -s -H "X-API-Token: $TOKEN" -o diag.zip http://localhost:18081/api/v1/diag/bundle
```

Release and checks:

| Script | What it does |
|---|---|
| `scripts/release-all.ps1` | build, tag, roll out; writes `deployments/.env` and the manifest |
| `scripts/check-image-tags.ps1` | tag consistency across compose, `.env`, and the manifest (no docker needed) |
| `scripts/check_webui_assets.py`, `scripts/check_webui_i18n_keys.py`, `scripts/check_webui_refs.js` | WebUI statics: assets without CDN, i18n keys, function calls |
| `scripts/check_docs_claims.py` | the documentation references no nonexistent files or variables |

## Limitations and known behavior

- **Window growth only on an explicit client declaration.** The prompt does not fit and
  `options.num_ctx` was not sent (Cline does not send it) — the model is not reloaded, and the
  client gets 413 `context_window_exhausted_no_growth_request` with the numbers `prompt_tokens`,
  `loaded_window_tokens`, `required_window_tokens`, `requested_n_ctx` and the caps; a declaration
  above the loaded window grows the window in the background
  ([context-numbers.ru.md](docs/architecture/context-numbers.ru.md)).
- **Non-streaming preflight keeps the old contract:** a declared window above the loaded one means
  a synchronous reload (or `413` when auto-reload is off); there is no background growth there.
- **Slots share the window:** `CPPWORKER_N_PARALLEL=1` by default, and with `parallel=2` a session
  gets half of the total window.
- **Authentication belongs to the balancer:** users and sessions are files on the `balancer_data`
  volume (`LB_USERS_FILE`, `LB_SESSIONS_FILE`); `LB_ADMIN_*` overwrite the password when
  `LB_ADMIN_ENV_SYNC=1`, and deleting the volume means losing the login.
- **Timeouts are off by default:** inference is unbounded (`LB_REQUEST_TIMEOUT_SEC=0`), a stalled
  stream is caught by `LB_STREAM_STALL_ABORT_SEC`, the first byte by
  `LB_FIRST_BYTE_TIMEOUT_DEFAULT_SEC`.
- **A skipped window reload is not a refusal:** when the loaded window already covers the
  requirement, no reload is started, the actual window is recorded at the coordinator and a
  waiting request is served with the same answer. A `503` with `Retry-After` for such a turn is
  a defect (R864, [nctx-reload-wait-serve-r771.ru.md](docs/operations/nctx-reload-wait-serve-r771.ru.md)).
- **The history belongs to the client:** the server builds the prompt from what the client sent
  (R830 — hygiene, R838 — compaction only between user turns, tool results kept verbatim;
  R864 — the think block from `thinking`/`reasoning` is restored into the prompt). A canonical
  server-side session history is **not implemented**; full reasoning echo to the client remains
  opt-in (R470) — [history-and-repetition.ru.md](docs/operations/history-and-repetition.ru.md).
- **A `409` on an agent turn is a warning, not a refusal:** an assistant-hash divergence on a
  turn with tools is served (`AcceptedBy=agent_tools_r864`); the strict `409` remains for prose —
  [troubleshooting.ru.md §2b](docs/operations/troubleshooting.ru.md).

## Status and license

- The last entry in [CHANGELOG.md](CHANGELOG.md) is 0.7.623 (R868, 2026-12-10).
- The version, the images and their `sha256` are in [Current release](#current-release).
- MIT license — [LICENSE.md](LICENSE.md); the documentation is maintained in Russian, and some
  files exist only in that language.
