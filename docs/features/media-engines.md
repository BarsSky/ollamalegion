# Media generation engines: catalog and the `http_json` protocol

> **Version:** 1.1 (2026-11-27) · **Status:** the engine layer is built (catalog,
> adapter, fake engine, ACE-Step-compatible python mock, operational surface); the real
> engines are disabled in the catalog until their images are built
> **Related documents:** [`media-generation.md`](media-generation.md) (the `media_gen`
> backend: job contract, compose profile), [`2026-11-25-finetune-and-media-backends.md`](../plans/2026-11-25-finetune-and-media-backends.md)
> §3.4 and §4.3 (plan and engine matrix), [`image-generation.md`](image-generation.md)
> (template for the model catalog)

## 1. Why a separate layer

The media worker (`cmd/mediaworker`) does not know how to compute diffusion and should not:
ACE-Step and Hunyuan3D pull `torch`, `CUDA` and 10–20 GB of dependencies, and each engine
has its own conflicting requirements (plan §4.4). Therefore the engine is a **separate image**, and
the worker knows only the protocol:

```
client ──► balancer ──► mediaworker ──HTTP──► engine (ACE-Step / Hunyuan3D / fake)
                          queue,                    diffusion,
                          progress,                 weights,
                          artifacts                 VRAM
```

Consequences that justify this separation:

- the worker image stays ~30 MB and builds without a GPU;
- the engine can be rebuilt, moved to another machine or replaced without touching the
  job contract or the WebUI;
- a second engine is a catalog edit, not worker code (phases B2/C2 of the plan);
- the contract is verified without a GPU: built-in synthetic data and
  [`cmd/mediaengine-fake`](../../cmd/mediaengine-fake/main.go) write real
  WAV/GLB files.

## 2. Where everything lives

| File | What it does |
|---|---|
| `config/media-engine-catalog.json` | engine catalog: who, what kind, at what address, which models and how much VRAM |
| `internal/mediaengine/catalog.go` | catalog parsing and validation (`${VAR:-default}`, BOM, unknown fields forbidden) |
| `internal/mediaengine/engine.go` | engine interface, registry, engine selection for a job, `capabilities` |
| `internal/mediaengine/mock.go` | built-in synthetic engine (wav/glb without GPU) |
| `internal/mediaengine/http_json.go` | external engine adapter for the §4 protocol |
| `internal/mediaengine/admin.go` | `GET /api/media/engines`, `POST /api/media/engines/{id}/load|unload` |
| `cmd/mediaengine-fake` | reference engine for checks: implements the protocol, writes WAV/GLB |
| `tools/mock-media-engine` | ACE-Step-compatible mock in python3 (standard library): responds with one JSON object, `501` on `/load`, `404` on `/cancel`; a working sample for the adapter of a real engine |
| `tools/ace-step-bridge` | bridge "our `http_json` ↔ ACE-Step 1.5 REST API": `/generate` → `/release_task` + `/query_result`, file — downloaded by the `/v1/audio` link and put into the job directory (§7.1) |
| `tools/mock-ace-step-api` | fake ACE-Step REST API (their contract: envelope `{data,code,error}`, statuses 0/1/2, `/last_request` for checking field translation) — the bridge is verified without a GPU or weights |
| `docker/ace-step-bridge/Dockerfile`, `deployments/docker-compose.ace-step.yml` | bridge image (python3-slim, seconds) and a separate compose project: the engine is heavy and is not part of the stand project |
| `internal/genartifact` | artifact writers (WAV/GLB/JSON), shared by the worker and the fake engine |
| `internal/hfpull` | HuggingFace weight download without cgo: search, files (LFS sha256), patterns, resumable download, install manifest (§7.2) |
| `internal/mediahf` | HTTP surface of weight sources: `GET /api/media/hf/status\|files\|search\|pulls\|progress`, `POST /api/media/hf/pull\|cancel\|cleanup` (§7.2) |
| `cmd/mediaworker` | worker assembly: catalog → engine registry, weight volume (`MEDIA_HF_ROOT`), gate "weights are not on disk" |

The catalog is looked up as follows: `--catalog` (its default is variable
`MEDIA_ENGINE_CATALOG`), then `config/media-engine-catalog.json` relative to the
working directory, then the same path next to the executable. **If there is no catalog at all**,
the worker starts on built-in synthetic data, writes about it to the journal and
honestly reports in `capabilities`: `"source": "builtin"`. If the catalog is **specified
but invalid** — the worker does not start (see §8, trap 1).

## 3. How the engine is selected

The format determines the kind, the kind selects engines; the prompt text does not influence
selection (the "explicit request attribute" rule — [`backend-type-isolation.md`](../architecture/backend-type-isolation.md)).

| `format` | kind | artifact formats |
|---|---|---|
| `wav` (default), `audio`, `flac`, `mp3` | `audio` | `wav`, `flac`, `mp3` |
| `glb`, `mesh`, `3d`, `obj`, `stl` | `mesh` | `glb`, `obj`, `stl` |

The `model` field in the job body understands four forms:

| Form | Example | Meaning |
|---|---|---|
| empty | — | default model of the first suitable engine |
| `engine/model` | `ace-step-1.5/acestep-v15-turbo` | explicit pair |
| model id | `acestep-v15-turbo` | searched among engines of the required kind |
| engine id | `ace-step-1.5` | its default model |

The decoded pair is written back into the job card (`model`, `engine`) —
so that "it was taken by default" is visible rather than found out by ear. Unknown
model, wrong kind or a format the model does not have — **HTTP 400** with a list of
available ones. There is no silent substitution: exactly it once led to
"an unknown type went to ollama" in the image path (plan §5.4, trap 1).

## 4. `http_json` protocol

The engine must implement five things. The reference is `cmd/mediaengine-fake`.

### 4.1 `GET /health` (or `healthPath` from the catalog)

`2xx` — alive. The probe is short (2 s) and is made only on operator request
(`GET /api/media/engines`), not on every `capabilities`: otherwise the balancer's VRAM gate
would pay seconds for someone else's diagnostics.

### 4.2 `POST /generate`

Body:

```json
{
  "jobId": "job-1a2b3c4d5e6f",
  "model": "acestep-v15-turbo",
  "format": "wav",
  "steps": 30,
  "seed": 0,
  "prompt": "lo-fi beat, 120 bpm",
  "lyrics": "",
  "durationSec": 30,
  "outputDir": "/engine/out/job-1a2b3c4d5e6f",
  "params": { "format": "wav", "steps": 30, "model": "ace-step-1.5/acestep-v15-turbo" }
}
```

- `outputDir` — **where to put the files**. An engine in another container sees a shared
  volume under its own path; then `outputDirEnv` is declared in the catalog, and the worker
  sends the engine's path (`<root>/<jobId>`), not its own (§7, trap 3).
- `params` — the original request body: the engine may understand its own fields
  (`cfgScale`, `textureResolution`) that the worker does not know.
- `prompt` and `lyrics` go to the engine as-is; the worker never logs them
  (R761: client text does not enter logs or diagnostics). In the job card
  they remain as the client sent them: this is the response to the same client, not
  a log entry.

The response is a stream of JSON objects (**NDJSON**) or **one** JSON object (an engine on
FastAPI/Gradio does not need to support streaming):

```json
{"event":"progress","percent":40,"stage":"diffusion"}
{"event":"progress","percent":90,"stage":"vae"}
{"event":"done","artifacts":[{"name":"output.wav","format":"wav","bytes":5284432}]}
```

Error:

```json
{"event":"error","code":"cuda_oom","message":"CUDA out of memory"}
```

Parsing rules:

| What arrived | What the worker does |
|---|---|
| `progress` | updates the job percentage and stage (`job.progress`, `job.stage`) |
| `done` + artifacts | checks that every file **exists** in `outputDir`, takes the size from disk |
| `error` | job → `failed`, the engine's text and code go into `job.error` |
| unknown event | ignored (forward compatibility: metrics of a new engine) |
| stream closed without `done` | `failed`: "closed the stream without a done event" |
| `done` without artifacts / file missing | `failed`: "did not create an artifact" |

The size is taken from disk, not from the response: a discrepancy "engine said 5 MB, file
is absent" would otherwise surface at the client that downloaded emptiness.

### 4.3 `POST /cancel`

```json
{"jobId": "job-1a2b3c4d5e6f"}
```

A real cancel is a **closed connection**: the worker drops the request, and the engine
sees the client leave. `/cancel` is a polite request for engines that compute in
a separate process and can interrupt it themselves. The response does not matter (2 seconds, without
retries).

Honesty: if the engine cannot cancel in flight, it declares
`"cancelGenerating": false` in the catalog — this is visible in `capabilities`, and the client
is not promised an immediate stop (plan §5.4, trap 6). Cancellation in the queue
(`queued`) does not depend on the engine and always works.

### 4.4 `POST /load` and `POST /unload`

Body `{"model":"..."}`, response `2xx` — success. `501` or `404` mean
"the engine does not manage the lifecycle" (it loads the model lazily itself) — the worker
answers its own endpoint with `501 lifecycle_unsupported`, instead of lying "loaded".
Hot-switching a model is not promised: most media engines have one model per
process (plan §5.4, trap 5).

### 4.5 Authorization

The catalog declares `tokenEnv` — the **name** of the variable with the token, not the token itself.
The worker sends it in `X-API-Token`. An empty variable — request without a token
(engine on loopback).

## 5. Catalog: fields

```json
{
  "id": "ace-step-1.5",
  "kind": "audio",
  "protocol": "http_json",
  "endpoint": "${MEDIA_ACE_STEP_URL:-http://127.0.0.1:18098}",
  "tokenEnv": "MEDIA_ACE_STEP_TOKEN",
  "outputDirEnv": "MEDIA_ACE_STEP_OUTPUT_DIR",
  "enabled": false,
  "cancelGenerating": false,
  "timeoutSec": 900,
  "healthPath": "/health",
  "models": [
    { "id": "acestep-v15-turbo", "vramMb": 4000, "maxDurationSec": 600,
      "formats": ["wav", "flac", "mp3"], "default": true, "steps": 30,
      "source": {
        "repo": "ACE-Music/Ace-Step1.5",
        "revision": "main",
        "files": ["config.json", "acestep-v15-turbo", "vae"]
      } }
  ]
}
```

| Field | Required | Meaning |
|---|---|---|
| `id` | yes | engine name, unique in the catalog |
| `kind` | yes | `audio` or `mesh` |
| `protocol` | yes | `builtin_mock` (built-in synthetic) or `http_json` |
| `endpoint` | for `http_json` | base URL; supports `${VAR}` and `${VAR:-default}` |
| `tokenEnv` | no | name of the variable with the engine token |
| `outputDirEnv` | no | name of the variable with the output root **on the engine side** |
| `enabled` | no | absent = enabled; `false` = declared but not used |
| `cancelGenerating` | no | whether the engine can cancel in flight (synthetic always `true`) |
| `timeoutSec` | no | one-run ceiling; expired — `failed` with text about `timeoutSec` |
| `healthPath` | no | probe path (default `/health`) |
| `models[].id` | yes | model name; unique **across the whole catalog** (otherwise a bare name is ambiguous) |
| `models[].vramMb` | yes | **peak estimate** for the gate, not the file size |
| `models[].formats` | yes | formats of this model; checked against `kind` |
| `models[].maxDurationSec` | no | duration ceiling (music) |
| `models[].default` | no | default model (otherwise the first) |
| `models[].steps` | no | how many steps to request by default |
| `models[].source` | no | where weights come from: `{repo, revision, files[]}`; absent = "weights in the image/manually", the gate does not check such a model (§7.2) |

Validation is strict and collects **all** findings at once: unknown field
(`vramEstimateMb` instead of `vramMb`), duplicate `id`, format of the wrong kind,
`http_json` without `endpoint`, `vramMb <= 0`, synthetic with `flac`, "all engines
disabled". A typo in the catalog is a startup error, not "an engine without VRAM".

## 6. What the client sees

`GET /api/media/capabilities` (also read by the balancer's VRAM gate):

```json
{
  "source": "catalog:config/media-engine-catalog.json",
  "surface": "/api/media",
  "engines": [
    { "id": "mock-audio", "kind": "audio", "protocol": "builtin_mock",
      "status": "ready", "cancelGenerating": true,
      "models": [{ "id": "mock-tone", "formats": ["wav"], "vramEstimateMb": 512,
                   "steps": 4, "default": true }] },
    { "id": "ace-step-1.5", "kind": "audio", "protocol": "http_json",
      "status": "disabled", "cancelGenerating": false, "timeoutSec": 900,
      "models": [{ "id": "acestep-v15-turbo", "formats": ["wav","flac","mp3"],
                   "vramEstimateMb": 4000, "maxDurationSec": 600, "default": true }] }
  ],
  "formats": { "audio": ["wav","flac","mp3"], "mesh": ["glb","obj","stl"] },
  "limits": { "maxActive": 8, "formats": ["wav","glb"], "vramEstimateMb": 512 }
}
```

- `status`: `ready` (enabled) or `disabled` (declared but disabled). The model
  is returned in **one form** in both cases — the client does not need to guess the
  field name.
- `limits.vramEstimateMb` — maximum over **enabled** models: this number is read by
  the balancer's VRAM gate (`internal/balancer/media_gate.go`). Renaming the field
  silently breaks the gate.
- `limits.formats` — only what enabled engines actually support.

`GET /api/media/engines` — diagnostics: live health probe (2 s, in parallel),
`endpoint`, `status: ready|unreachable|disabled`, probe error text and run counters
`stats` (`runs`/`failed`/`avgMs`/`lastErrorCode`/`lastAt` — engine statistics, not the
pool's: balancer counters do not distinguish engines).
`POST /api/media/engines/{id}/load|unload` — load/unload a model (without a body
the default model is taken). Both endpoints are under `X-API-Token`, like the whole
`/api/media/*`.

## 7. Connecting a real engine (procedure)

1. **Engine image.** A Python service implementing §4. Mandatory things: write
   artifacts into `outputDir`, emit `progress`, honestly declare
   `cancelGenerating`. Reference — `cmd/mediaengine-fake`.
2. **Compose.** A separate file with a fixed `name:` (the parallel-development
   isolation rule, plan §7.1) or a separate service with a profile — but not in
   profile `full`, so enabling remains explicit.
3. **Shared volume.** The engine and the worker must see one artifact directory. If
   paths differ, set the engine's `outputDirEnv` (for example
   `MEDIA_ACE_STEP_OUTPUT_DIR=/engine/out`) — the worker will send the engine's path.
4. **Address.** `MEDIA_ACE_STEP_URL=http://ace-step:18098` (the container name) or
   loopback on one machine. The catalog does not change.
5. **Enabling.** `"enabled": true` in the catalog. The worker restarts — no code
   changes.
6. **VRAM calibration.** `vramMb` is a peak estimate; after the first run compare with
   `nvidia-smi` and correct it. The `balancing.media` gate takes the number from there.
7. **Check.** `/api/media/capabilities` → `status: ready`;
   `/api/media/engines` → `ready`; a job through `/v1/media/jobs` produces a file
   of the required format.

Do not remove synthetic engines (`mock-*`) from the catalog: smoke checks without a GPU rely on them,
and they prove that "no engine" differs from "worker broken".

### 7.1 ACE-Step 1.5: a bridge to the real engine

ACE-Step 1.5 already exposes its HTTP API — `uv run acestep-api`, port 8001
([contract](https://github.com/ACE-Step/ACE-Step-1.5/blob/main/docs/en/API.md),
[model](https://huggingface.co/ACE-Step/Ace-Step1.5), MIT). But its contract is
**different**, and it cannot be connected "by catalog":

| Our `http_json` (§4) | ACE-Step REST |
|---|---|
| `POST /generate` → stream `progress/done/error` | `POST /release_task` → `{task_id}`; `POST /query_result` → `status` 0/1/2; no progress |
| artifact lies in `outputDir` | file is served by the `GET /v1/audio?path=…` link |
| `POST /load` / `POST /unload` | `POST /v1/init`; no model unload (`unload` → `501`) |
| cancel — closed connection + `/cancel` | no task cancellation: `cancelGenerating: false` |

Therefore between the worker and the engine there is a **bridge** — `tools/ace-step-bridge`
(python3, standard library, no torch, no weights). It translates fields
(`format` → `audio_format`, `steps` → `inference_steps`, `durationSec` →
`audio_duration` within 10–600 s, `seed` → `use_random_seed=false` + `seed`,
`params.*` — into upstream fields), polls the task, downloads the file by link and
puts it into the job directory.

```
client → balancer → mediaworker ──http_json──► bridge ──REST──► ACE-Step API
                                         (ol-ace-step-bridge)    (uv run acestep-api)
```

**Honesty instead of promises.** ACE-Step has no progress event: the bridge takes
`avg_job_seconds` from `/v1/stats` and shows an estimate capped at 90 %, while 100 %
comes only with a real `done`. Cancellation in flight is impossible — in the engine
`capabilities` there is `cancelGenerating: false`, queue cancellation remains with the worker,
and a started task on the card will finish (this is also written in §4.3 and §8, trap 5).

**Run** (the engine — by their installer, the bridge — by our compose file):

```powershell
# 1) real engine (their official path; needs GPU, ~6-10 GB weights and space)
git clone https://github.com/ACE-Step/ACE-Step-1.5; cd ACE-Step-1.5; uv sync
uv run acestep-api                       # http://127.0.0.1:8001, docs/en/API.md

# 2) bridge — separate compose project, profile media
docker volume create ol-media-artifacts  # if the stand was not raised yet
docker compose -f deployments/docker-compose.ace-step.yml --profile media up -d --build

# 3) stand media worker (the bridge is published on 127.0.0.1:18098 — the default address
#    of the ace-step-1.5 engine in the catalog)
docker compose -f deployments/docker-compose.stack.yml --profile media up -d

# 4) enable the engine: "enabled": true in config/media-engine-catalog.json,
#    restart mediaworker. Worker code does not change.
```

| Variable (`deployments/.env` and compose) | Default | Meaning |
|---|---|---|
| `ACESTEP_API_URL` | `http://host.docker.internal:8001` | address of the real ACE-Step API (engine on the host or another machine) |
| `ACESTEP_API_KEY` | empty | upstream key (`ACESTEP_API_KEY` on their server) → `Authorization: Bearer` |
| `ACESTEP_BRIDGE_TOKEN` | empty | our `X-API-Token`; must match `MEDIA_ACE_STEP_TOKEN` on the worker |
| `ACESTEP_BRIDGE_PORT_HOST` | 18098 | external bridge port (inside always 18098, loopback) |
| `ACESTEP_THINKING` | true | LM planning in ACE-Step: better quality, more VRAM |
| `ACESTEP_TIMEOUT_SEC` | 900 | run ceiling (upstream has no progress — "stuck" differs from "long" only by this) |

**VRAM.** Their matrix (docs/en/INSTALL.md): ≤6 GB — 2B turbo + INT8 + full
offload; 6–8 GB — 2B turbo + LM `acestep-5Hz-lm-0.6B`; 8–16 GB — the same, backend
`vllm`. In the catalog `vramMb: 6500` — **the engine's own measured peak** (card 7347
minus background ~900 MiB, see B0/B1 below), not the "card peak": the free VRAM the
gate compares with already excludes the background. On 8 GB "text + engine" do not
coexist; that is why the `media` profile is separate.

**What was verified.** Without GPU and weights: field translation, artifact download by
link, upstream refusal (`status=2` → `acestep_failed`), `load` → `/v1/init`,
`unload` → `501`, cancellation in flight, **transient poll interruption** (the bridge retries,
the job reaches `completed`) — `scripts/media-engines-ace-step-e2e-smoke.ps1`
(13 checks) against a fake API (`tools/mock-ace-step-api`). The bridge image builds
and starts (verified against a fake upstream on the host via
`host.docker.internal`).

**B0 completed on a live card (2026-11-28, RTX 3070 8 GB, driver 617.42).**
Installed by their official path (`uv` + `uv sync` + `acestep-api`), weights
were downloaded on the first job (~20 min, ~8 GB in `checkpoints/`). Mode — the only one
that fits in 8 GB: **DiT-only** (`ACESTEP_INIT_LLM=false`), `ACESTEP_OFFLOAD_TO_CPU=true`,
turbo 8 steps. Measurements:

| Metric | Value |
|---|---|
| Peak VRAM (3 runs of 10 s, `nvidia-smi` every 2 s) | **7173 / 7319 / 7347 MiB** out of 8192 |
| Peak VRAM, 30 s clip | **7350 MiB**, generation 18 s — duration does not grow the peak (tiled VAE adapts) |
| At rest after model load | ~6.2 GB (VAE offloaded to CPU, DiT on card) |
| 10 s clip through our protocol (worker → bridge → API) | **~12 s**, WAV 3 840 088 B, `RIFF` |
| Diffusion (their log, 8 steps) | 5.3 s; VAE decode — tiled mode (auto, "Effective free VRAM 2.11 GB") |
| `vramMb` in catalog | **6500** — measured peak of the engine itself (7347 on card minus background ~900), `steps: 8` |

**A consequence for the gate that must be known in advance.** The gate threshold is
`vramMb + balancing.media.vramHeadroomMb <= free`. With the measured `vramMb` 6500:
on this stand free is ~7292 MiB with the default reserve 1024 → 7524 > 7292, the run
will be **rejected** — although it actually worked (peak 7347 on the card). The cause
is exactly arithmetic: reserve 1024 was added to a number that already includes
fragmentation and buffers. Operator options: (a) a card ≥12 GB; (b) reserve 512
(`balancing.media.vramHeadroomMb: 512`) → 7012 ≤ 7292 — passes (thus it was verified
live, see B1); (c) `gateDisabled: true` deliberately.
LM (5Hz planning, `thinking=true`) does **not** fit on 8 GB: the bridge removes
thinking by itself if upstream has `llm_initialized=false` — otherwise ACE-Step answers
`status=2` "LLM not initialized" and the client sees an engine refusal instead of music.

**B1 completed: a live chain through the stand (2026-11-28).** Client → balancer →
`mediaworker` (profile `media`) → bridge `ol-ace-step-bridge` (separate project,
`host.docker.internal:8001`) → real ACE-Step API on the host. Measurements:

| Step | Result |
|---|---|
| `POST /v1/media/jobs` through the balancer | **202** (gate: 6500 + 512 ≤ 7292 → admitted) |
| Cold run (model not yet on the card) | **completed in 17.4 s**, artifact `output.wav` `RIFF` **3 840 088 B**, peak on card **6658 MiB** |
| Repeated run after lock TTL (60 s) | **completed in 22.9 s**, peak **6714 MiB** |
| Counters | `GET /api/v1/metrics` → `media.requests {total, ok, failed, rejected}`, `media.gate {headroomMb: 512, activeGpuLocks}`; the same in `/api/v1/cluster` (`media`) and `/api/v1/media/backends` |

**Two live defects found by this run (both fixed):**

1. **A transient poll interruption killed a successful job.** At the 90th second of
   the run the bridge got `upstream_unreachable: Network is unreachable` (upstream
   busy generating, IPv6 fallback after IPv4 failure) and returned `failed`, although the WAV
   was ready in 20 s. Now communication errors DURING POLLING are transient
   (`POLL_TRANSIENT_CODES`: unreachable/busy/bad_json/5xx/429) — the bridge retries with
   ceiling `max(3, 30/poll_sec)`, while task submission (`release`) remains
   fatal. Check: `A9b` in the smoke test — the fake API interrupts the first two polls,
   the job is still `completed`.
2. **The gate counted "card peak" as the engine requirement.** `vramMb: 7400` included
   ~900 MiB of desktop, which the gate already subtracts — that is, background was counted
   twice, and on 8 GB a working run was rejected. Now `vramMb: 6500`
   (the engine's measured peak), the rationale is recorded in the catalog's `notices`.

**Honest limitations visible on this stand:**

- **The engine keeps weights on the card.** After the first clip ~5.7 GB are occupied, ~2.2 GB
  free, and the next `POST` gets **503 `insufficient_vram`** with numbers:
  the gate computes the requirement "as on a cold load", while the engine is already loaded.
  Workaround on 8 GB: restart the engine before a run or `gateDisabled` on a
  dedicated card. The proper solution is to return the "model loaded" state in
  `capabilities` (for ACE-Step that is `/v1/models` → `is_loaded`) and compute the
  requirement from it; this is a separate task (phase A4/metrics).
- **The card lock is a 60 s window, not "until the end of the job".** A repeated submission within this
  window gets **429 `media_gpu_busy`** (verified: right after completion — 429,
  after a minute — 202). This is recorded in the gate code: the async-job watchdog
  will appear together with metrics.
- **No progress and no cancellation in flight** — a property of upstream, not the bridge (`cancelGenerating: false`).

**RAM offload: what it really gives (measurements 2026-11-28).** `ACESTEP_OFFLOAD_TO_CPU`
keeps weights in system RAM and moves only the currently active module to the card.
This removes the limit on the **sum** of weights, but not on the **peak**: VRAM is determined by
the largest module in operation plus activations, and transfers cost time.

| Configuration (8 GB, offload, turbo 8 steps) | Peak VRAM | 10 s audio |
|---|---|---|
| DiT-only (2B), no LM | 7173–7350 MiB | 11–12 s (30 s audio — 18 s) |
| DiT (2B) + LM 0.6B, `thinking=true` | **7429 MiB** | **70.6 s** (cold: ~35–40 s LM initialization) |
| LM 1.7B | not measured | RAM is enough (3.5 GB), but each LM step is transferred longer |
| XL 4B DiT | **does not fit** | vendor requires ≥12 GB VRAM even with offload — the largest module ~9 GB is not shared |

The rule that follows: RAM offload allows **adding modules**
(LM next to DiT), but does not allow **increasing the largest module** beyond VRAM.
For XL-4B a card ≥12 GB is needed; no amount of RAM replaces that; for training
(our trainer) RAM offload works differently — optimizer/activations go to RAM,
and there the stand's 50 GB RAM makes 9B QLoRA realistic (`docs/operations/trainer.ru.md` §1).

**Enabling the measured engine** (without rebuilding the worker image): `MEDIA_ACE_STEP_ENABLED=true`
in `deployments/.env` (the catalog in the image reads this variable as `${VAR:-false}`),
the bridge — `docker compose -f deployments/docker-compose.ace-step.yml --profile media up -d`,
the worker — the stand's `media` profile. The other steps are the same (address, shared volume).

### 7.2 Weight sources: the worker downloads the model itself

**THE PROBLEM THIS SOLVES.** A real engine needs weights, and there is nothing to download them with:
the browser has neither a hub token nor space, while `docker exec` + `huggingface-cli`
is manual work on every stand. At the same time "the model is declared in the catalog" and
"the model is on disk" are different things, and the second was not checked anywhere before:
a job was accepted (202) and failed minutes later while loading the engine.

**CONTRACT.** A model in the catalog gets a `source` (`ModelSource`), and the worker gets
the `/api/media/hf/*` surface:

```
GET  /api/media/hf/status            catalog models + installation state (from disk, no network)
GET  /api/media/hf/search?q=&limit=  repository search on the hub
GET  /api/media/hf/files?repo=&revision=  repository files (sizes, LFS sha256)
POST /api/media/hf/pull              {"engine","model"} | {"ref":"engine/model"} | {"repo","revision","files"}
GET  /api/media/hf/pulls | progress  active and recent downloads, progress
POST /api/media/hf/cancel            {"id"} — cancel; .part remains for resume
POST /api/media/hf/cleanup           {"engine","model"} | {"repo",...} — remove installation
```

`pull` answers **202 immediately**: downloading 10 GB synchronously means a client timeout and
a "hung" screen. Progress is read by polling (`progress.percent` is computed from
bytes), readiness — `status`.

**LAYOUT AND MANIFEST.** `<root>/<owner>/<name>/<revision>/<path in repository>`,
where `<root>` = `MEDIA_HF_ROOT` (in compose `/app/hf`, volume `ol-media-weights`).
After a successful download `hf-manifest.json` is written next to it (files, sizes,
sha256). **A model is considered installed only when the manifest exists and
sizes match**: "directory is non-empty" is not a sign (an interrupted download
leaves `.part` and part of the files).

**LAUNCH GATE.** `POST /api/media/jobs` for a model with `source` checks the disk
BEFORE enqueueing. No weights — **503 `model_not_installed`** with `missing[]`,
`dir`, sizes and a hint `POST /api/media/hf/pull` (the refusal form is the same as
the trainer's VRAM gate: `genapi.Refusal`). For a model **without** `source` there is no gate:
the catalog knows nothing about its weights, and refusing "just in case"
would break engines that carry weights in the image.

**FILES AND PATTERNS.** `files` are patterns: a catalog literal selects the directory
entirely (`vae` = `vae/**`), `*.ext` searches by name at any depth, `**`
crosses `/`, `dir/*.safetensors` — direct children only. Empty — the whole
repository (without `.gitattributes`/`.gitignore`). An unmatched pattern is an **error**:
silently skipping it would mean "installing" a model without weights.

**HONESTY ABOUT SHA256.** For LFS files the hub provides sha256 — it is checked BEFORE
renaming `.part` to the target file (a corrupted `.part` is removed so that
resume does not continue garbage). Ordinary files have no sha256 (git-blob sha1 is there),
so only size is checked — this is also recorded in the manifest (`sha256,omitempty`).

**ERRORS — ACTION, NOT CODE.** Classes (`internal/hfpull`): `gated` (a token/license is needed, the hint leads to the repository page), `auth` (token not accepted), `not_found`, `rate_limited`, `network`/`server` (retried, up to 3
attempts), `integrity`, `limit` (file/source larger than the limit), `path` (a path from the
hub response escapes the installation root — installation is refused).

**UI.** "Media" page → "Weight sources" card: a list of models with
state (`ready`/`downloading`/`missing files`), repo@revision, sizes and
buttons `Download`/`Cancel`/`Delete`; below — active and recent downloads with
the refusal reason. The browser goes through the balancer (`/api/v1/media/hf/*`), the worker
token is inserted by the server (R222) — it is not in the browser.

**VARIABLES.**

| Variable | Meaning |
|---|---|
| `MEDIA_HF_ROOT` | installation root (in compose `/app/hf`) |
| `HF_TOKEN` (or `MEDIA_HF_TOKEN`) | hub token; needed for gated/private and against rate-limit |
| `HF_ENDPOINT` | hub mirror (stands without direct access) |
| `MEDIA_HF_MAX_FILE_MB` / `MEDIA_HF_MAX_TOTAL_MB` | file and source limits (default 65536 / 262144 MiB) |
| `MEDIA_HF_CONCURRENCY` | how many files to download at once (default 2) |
| `MEDIA_HF_SOURCE` (compose) | `named-volume` by default; a host path — bind, if the engine reads weights from the host |

**WHAT THIS DOES NOT DO.** The worker does not lay out weights along paths the
engine expects: it fills the volume, and the path is passed to the engine by its OWN setting
(an image environment variable or a launch argument — the name is given by the engine, not by our
catalog). This is a responsibility boundary: the model catalog must not turn into the
config of every engine.

## 8. Traps

1. **Synthetic instead of an engine.** A worker without a catalog runs on synthetic data and
   looks healthy. Therefore the catalog is put into the image with an explicit `COPY`
   (`docker/mediaworker/Dockerfile`), and an explicitly specified nonexistent catalog —
   a startup error. `capabilities` always has `source` — it shows what the
   worker actually started on.
2. **BOM in JSON.** PowerShell 5.1 (`Set-Content -Encoding UTF8`) and some
   editors write UTF-8 with BOM, and the `json` decoder fails on it. The catalog tolerates BOM
   (there is a test), but if you edit by script — write without BOM.
3. **Different paths to a shared volume.** An engine in a container sees `/engine/out`, the worker
   — `/app/data/media`. Without `outputDirEnv` the engine writes the file "to itself", and the worker
   returns "did not create an artifact". The error is honest, but the cause is not immediately visible.
4. **`vramMb` is an estimate.** For diffusion engines, peak ≠ weight size (activations,
   VAE, pixel buffers). A small reserve in the catalog is better than an OOM in a run.
5. **Cancellation in flight.** `DELETE /api/media/jobs/{id}` on an engine without cancellation
   returns 200 (the job becomes `canceled` when the engine releases the connection), but
   computation on the card may finish. An immediate stop cannot be promised.
6. **Two engines on one card.** 8 GB are not enough for "9B text + engine"
   simultaneously; the catalog does not check this — the `balancing.media` gate and
   the compose profile are responsible.
7. **`model` became strict.** Previously synthetic ignored this field; now
   an unknown model is 400. If an external script sent an arbitrary string, it
   gets a clear error and a list of available ones.

## 9. Checks

```powershell
# layer unit tests (without GPU and Docker)
go test -race ./internal/mediaengine/ ./internal/genartifact/ ./internal/genapi/

# weight sources (R842/R843): hub client, resume, sha256, limits, path-safety,
# the /api/media/hf/* surface and the "no weights" gate — all on httptest, no network
go test -race ./internal/hfpull/ ./internal/mediahf/
go test -tags llama_stub ./internal/api/ -run Media

# "Media" page → "Weight sources" (13 checks, without a browser)
node webui/tests/media-hf-sources.test.js

# end-to-end engine layer check: worker → HTTP engine, Go reference (14 checks)
powershell -ExecutionPolicy Bypass -File scripts\media-engines-e2e-smoke.ps1

# contract on the ACE-Step-compatible python mock (11 checks): one JSON object,
# `done` without artifacts, 501 on /load, cancellation in flight with a streaming response
powershell -ExecutionPolicy Bypass -File scripts\media-engines-mock-e2e-smoke.ps1

# BRIDGE to the real ACE-Step (13 checks): field translation, artifact download
# by /v1/audio link, upstream refusal, load→/v1/init, unload→501, cancellation in flight
powershell -ExecutionPolicy Bypass -File scripts\media-engines-ace-step-e2e-smoke.ps1

# worker contract on synthetic data (10 checks) and through the balancer (16)
powershell -ExecutionPolicy Bypass -File scripts\media-e2e-smoke.ps1
powershell -ExecutionPolicy Bypass -File scripts\media-balancer-e2e-smoke.ps1
```

`media-engines-e2e-smoke.ps1` (Go reference) checks: `source` from the catalog,
a disabled engine as `disabled`, live probe `/api/media/engines`, 401 without a
token, a job through an external engine (WAV/GLB with file magic), 400 on an unknown
model, engine refusal (`failed` with a code), cancellation in flight (`canceled`), `load` →
200 and `vramEstimateMb` over enabled models.

`media-engines-mock-e2e-smoke.ps1` (python mock) checks exactly those §4 branches
that the Go reference does not touch: a response as **one** JSON object instead of NDJSON,
`done` with an empty artifact list → `failed` (not an empty link at the client),
`501 lifecycle_unsupported` on `/load`, an empty `404` response on `/cancel` (cancellation —
closed connection) and cancellation in flight with a python engine's streaming response.
Two implementations of one protocol catch the divergence "the worker accidentally understands
only its own Go reference".

## 10. What is still missing

- **An ACE-Step measurement on the card** — phase B0 of the plan: quality, generation time and
  actual peak VRAM. The bridge (`tools/ace-step-bridge`) and the fake upstream are ready,
  but the engine itself has not yet been raised on the card, so `enabled: false` in the catalog.
  There is no Hunyuan3D 3D engine at all; the protocol for it has already been verified by two
  independent implementations (`cmd/mediaengine-fake` and `tools/mock-media-engine`),
  so the adapter risk reduces to the engine itself, not the worker.
- **Engine and model selection in the "Media" form is done** (`webui/js/modules/media-page.js`):
  the list from `GET /api/v1/media/capabilities`, values — `engine/model`,
  disabled engines are shown as `disabled` with a mark, formats are limited by
  formats of the selected model. The live probe is in the form too: the page reads
  `GET /api/v1/media/engines` (admin proxy with the worker token — there is no token in the browser,
  R222) and distinguishes "disabled in the catalog" from "enabled but not responding"
  (`ready`/`unreachable`/`disabled` + probe error text).
- **Per-engine run counters are done** (`internal/mediaengine/stats.go`):
  `GET /api/media/engines` returns `stats` for each engine
  (`runs`/`failed`/`totalMs`/`avgMs`/`lastMs`/`lastErrorCode`/`lastAt`). Counted
  in exactly one place — around `engine.Generate` in `Factory.Work`, so
  "forgot to account" is impossible. Context cancellation (`canceled`) and timeout
  (`timeout`) are NOT mixed with engine refusal (`cuda_oom`, `http_502`): in one
  column they would blame an engine that nobody crashed.
  What is still missing: histograms by code over a period, breakdown by models, RPS
  (the balancer's pool counter is not the same as engine runs).
- **Catalog message translation to i18n.** Errors of this layer are Russian literals
  (`fmt.Errorf`/`errors.New`), so `scripts/i18n-scan.py` counts them. The whole media worker is written
  the same way; migration to `internal/i18n` (sample —
  `messages_sdworker.go`) — a separate task.
- **Weight sources are done, but with boundaries** (`internal/hfpull`, §7.2):
  download, resume, LFS sha256, limits, path-safety, the "no weights" gate and
  the sources screen exist. What is NOT there: (1) recomputing sha256 of already present files —
  verification happens on download, while readiness is determined by the manifest and
  sizes (otherwise every `status` would read gigabytes); (2) rate limiting and download
  schedules; (3) automatic binding of the installation catalog to a specific engine — the engine's own
  environment sets its path; (4) moving `sdworker`/`trainer` to `internal/hfpull` — they have
  their own loaders in `cppbackend`/`trainrun`, duplication is removed by a separate
  task (in `cppbackend` there is a cgo dependency, so "just import" is not possible — this is exactly the reason for a separate package).
- **ComfyUI as an alternative transport** — an open question of plan §8.8.
