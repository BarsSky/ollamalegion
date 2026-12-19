# Media generation (music/3D): the `media_gen` media backend

> **Version:** 1.2 (2026-11-27) · **Status:** the backend is integrated (type,
> routing, self-registration, compose profile `media`, VRAM gate, WebUI page,
> counters in metrics and Monitor); the engine layer is built — catalog,
> HTTP adapter, fake engine and an ACE-Step-compatible python mock, while the
> ACE-Step/Hunyuan3D engines themselves are disabled until their images are built.
> **Related documents:** [`media-engines.ru.md`](media-engines.ru.md) (engine catalog
> and `http_json` protocol), [`2026-11-25-finetune-and-media-backends.md`](../plans/2026-11-25-finetune-and-media-backends.md) (plan and economics), [`image-generation.md`](image-generation.md) (template for backend classes), [`backend-type-isolation.md`](../architecture/backend-type-isolation.md) (the rule "an explicit request attribute"), [`gguf-reexport.md`](../operations/gguf-reexport.md) (precedent for an optional profile)

## 1. What this is

`media_gen` is a separate class of backends for generating **music and 3D**. It has
nothing in common with the text pool: its own port (18096), its own model catalog, its
own async contract. Text and images do not go to it, and vice versa — routing
is by an explicit path attribute only.

Inside the worker there are two layers: the **job contract** (queue, progress, cancel,
artifacts — this document) and the **engine layer** (which engine computes and how it talks
to the worker — [`media-engines.ru.md`](media-engines.ru.md)). The second layer was added
so that an engine can be replaced by editing the catalog rather than worker code.

| Surface | Port | Paths | Who calls it |
|---|---|---|---|
| Client | 18080 (universal proxy) | `/v1/media/*` | scripts, agents, the future WebUI |
| Native | 18096 (worker) | `/api/media/*` | balancer, diagnostics |
| Admin | 18081 | `/api/v1/backends` | backend registration and list |

`/v1/media/X` on the balancer is rewritten to `/api/media/X` on the worker — the worker
has **one** surface, not two.

## 2. Backend registration

The worker registers itself (like `sdworker`/`cppworker`): `POST /api/v1/backends` with
`backendType=media_gen`, `mediaPort=18096`, tag `auto-registered`. Liveness is then
checked by the balancer health-check via `GET /health` on that port.

Manual registration (if autostart is disabled):

```bash
curl -X POST http://localhost:18081/api/v1/backends \
  -H "Content-Type: application/json" -H "X-API-Token: $TOKEN" \
  -d '{"id":"media-1","name":"media worker","host":"192.0.2.30","mediaPort":18096,"backendType":"media_gen"}'
```

Check:

```bash
curl -s -H "X-API-Token: $TOKEN" http://localhost:18081/api/v1/backends \
  | jq '.backends[] | select(.type=="media_gen") | {id,status,mediaPort,media}'
```

## 3. Job contract

| Method and path | What it does |
|---|---|
| `POST /v1/media/jobs` (or `/api/media/jobs`) | enqueue a job: `{"model":"...","format":"wav|glb","steps":N}` → `202 {id,state}` |
| `GET /v1/media/jobs/{id}` | status, progress, artifacts |
| `DELETE /v1/media/jobs/{id}` | cancel: `queued` immediately, `running` — via the job context |
| `GET /v1/media/artifacts/{id}/{name}` | file (WAV/GLB/JSON), Range is supported |
| `GET /v1/media/capabilities` | engines, models, limits, formats |
| `GET /api/media/engines` | engines with a live health probe (diagnostics) |
| `POST /api/media/engines/{id}/load\|unload` | load/unload a model (501 if the engine does not support control) |

The `model` field understands four forms — `engine/model`, model id, engine id, or
empty (default model). An unknown model — `400` with a list of what is available, without
a silent substitution. Details and the protocol for talking to the engine —
[`media-engines.ru.md`](media-engines.ru.md) §3–§4.

Example end-to-end run through the balancer:

```bash
TOKEN=...; LB=http://localhost:18080
JOB=$(curl -s -X POST "$LB/v1/media/jobs" -H "X-API-Token: $TOKEN" \
  -H 'Content-Type: application/json' -d '{"format":"wav","steps":3}' | jq -r .id)
curl -s -H "X-API-Token: $TOKEN" "$LB/v1/media/jobs/$JOB" | jq '{state,progress}'
curl -s -H "X-API-Token: $TOKEN" -o out.wav "$LB/v1/media/artifacts/$JOB/output.wav"
```

Errors are in the envelope `{"error":{"code","message"}}`: `media_backend_unavailable`
(no healthy media_gen), `queue_full` (429), `job_finished` (409 when cancelling a
finished job), `unauthorized` (401 without a token).

### 3.1 Admin surface for the WebUI

The browser uses the WebUI **session**, and it has no worker token (R222). Therefore the
page has a separate server-side surface: the balancer accepts the session and inserts
the worker token itself.

| Method and path | What it does |
|---|---|
| `GET /api/v1/media/backends` | list of `media_gen` backends (id, host, mediaPort, status) **and `requests`** — pool counters |
| `GET /api/v1/media/capabilities?backend=` | engines/limits of the selected backend |
| `GET /api/v1/media/engines?backend=` | engine diagnostics: live health probe (`ready`/`unreachable`/`disabled` + error text). Synchronous (2 s per engine), so the page calls it, not every tick |
| `POST /api/v1/media/jobs?backend=` | enqueue a job → `202` |
| `GET /api/v1/media/jobs/{id}?backend=` | status, progress, artifacts |
| `DELETE /api/v1/media/jobs/{id}?backend=` | cancel |
| `GET /api/v1/media/artifacts/{job}/{name}?backend=` | result file (Range) |

Without `?backend=`, the first healthy `media_gen` is used; an explicit id is checked
for type (a typo will not send a media request to a text worker). These endpoints are
under `AuthMiddleware` + `RateLimitMiddleware`, like the image surface.

The `requests` field in `GET /api/v1/media/backends` contains the same counters that
`GET /api/v1/metrics` → `media.requests` and `GET /api/v1/cluster` →
`media.requests` return: it is ONE snapshot (`balancer.MediaStatsSnapshot`), not three
copies. The "Media" page and Monitor read it and label it with one line (see §5).

## 4. Compose profile `media`

The `mediaworker` service is declared in `deployments/docker-compose.stack.yml` with
profile `media` — **and no other**. The `full` profile does not change: enabling is
explicit only.

```bash
# stand + media module
docker compose -f deployments/docker-compose.stack.yml --profile full --profile media up -d
# module only
docker compose -f deployments/docker-compose.stack.yml --profile media up -d
# stop (the artifact volume is preserved)
docker compose -f deployments/docker-compose.stack.yml --profile media down
```

| Variable (`deployments/.env`) | Default | Meaning |
|---|---|---|
| `MEDIA_WORKER_TAG` | `dev` | image tag; a release writes it via `release-all.ps1` |
| `MEDIA_PORT_HOST` | 18096 | external worker port (inside always 18096, loopback) |
| `MEDIA_ADVERTISE_HOST` | `BACKEND_HOST` → `mediaworker` | address under which the worker is visible to the balancer |
| `MEDIA_BACKEND_ID` | `mediaworker` | id of the backend record |
| `MEDIA_MAX_JOBS` | 8 | maximum simultaneous jobs |
| `MEDIA_BALANCER_TOKEN` | stack token | token for registration/calls |
| `MEDIA_REGISTER_DISABLE` | false | disable self-registration |
| `MEDIA_ENGINE_CATALOG` | `config/media-engine-catalog.json` in the image | path to the engine catalog; without a catalog the worker starts on built-in synthetic data (`source: builtin`) |
| `MEDIA_ACE_STEP_TOKEN`, `MEDIA_HUNYUAN3D_TOKEN` | empty | engine tokens; the variable names are declared in the catalog by the `tokenEnv` field |

Artifacts live in the named volume `ol-media-artifacts` (`/app/data/media` in the
container): they survive recreation and do not bloat the image layer.

## 5. Limitations of the current phase

- **There are no real engines.** The synthetic engine works (valid WAV/GLB): it proves
  the contract, queue, cancel, artifacts and the whole path through the engine layer.
  ACE-Step 1.5 (music) and Hunyuan3D (3D) are declared in the catalog
  (`config/media-engine-catalog.json`) and **disabled** until their images are built
  (phases B0/C0); enabling — `enabled: true` and a running engine, without code edits.
- **The VRAM gate exists.** `balancing.media` + `types.DecideMediaVRAM`: the balancer takes
  the estimate from `limits.vramEstimateMb` in the worker's `capabilities` and refuses before
  starting the run (`503` with `required_mb/free_mb/headroom_mb`), while a busy card is
  held by a lock (`429 media_gpu_busy`). On one card the media worker and text inference
  cannot coexist — they still have to be split across profiles.
  **Free VRAM: live defect and fix (2026-11-28).** The gate looked for free memory
  by the media backend's `host`, but in the container stand the hosts differ
  (`cppworker-gpu`, `imageworker`, `mediaworker`) on one card — the neighbor was not
  found, VRAM was "unknown", and the gate silently let everything through. A
  single-device fallback was added (`imageResources.poolFreeVRAM`): if all fresh
  metrics name ONE GPU UUID — the minimum free across them is taken, source
  `gpu:<uuid>`; two or more UUIDs — "we do not know" (soft gate). Verified live on
  the stand: estimate 8000 MB with 6.8 GB free → `503 insufficient_vram`
  (`free_source: gpu:GPU-6f8d…`), estimate 4000 MB → `202` + job `completed`.
  For ACE-Step `vramMb` is now **the engine's own measurement** — **6500 MB**
  (peak on the card 7347 on 8 GB minus the desktop background ~900; see
  `media-engines.ru.md` §7.1, B1): the gate already subtracts the background from free
  VRAM, and adding it to the requirement would double-count — a live run got
  `503` at a configuration that actually worked. With a reserve of 512 (`balancing.media`
  in the stand config) on a free card the gate allows it; with the default 1024 it
  rejects it, and that is reserve arithmetic, not a defect.
- **The WebUI page exists** ("Media", RU/EN, gated by the presence of `media_gen`):
  backend list, a counters line (see §5 below), job form, status, result.
  Audio (wav/flac/mp3) is **played in the browser** by a player, 3D is returned as a link;
  the file name is taken from the job card (`artifacts[].name`), not guessed by
  format — the engine may name it differently (for ACE-Step formats the guess
  `output.wav` produced 404 on a finished result). **Engine and model selection exists**
  (`webui/js/modules/media-page.js`):
  the list is built from `GET /api/v1/media/capabilities`, grouped by engine,
  disabled engines are visible as `disabled` with a mark (their models cannot be selected —
  but it is visible that they are declared). The choice goes into the job as `engine/model`,
  and the formats in the form are limited to what the selected model supports (ACE-Step:
  wav/flac/mp3, mesh engine: glb) — otherwise a request for a format the model does not
  have would return `400` after sending. **The engine's live state is visible too**: the form
  reads `GET /api/v1/media/engines` (admin proxy, the server inserts the worker token)
  and marks an engine "not responding" with the probe error text — this is a third
  state that `capabilities` lacks ("declared/disabled"). The artifact name is
  computed by format
  (`output.flac`, `output.mp3`): before this fix the page always opened
  `output.wav` and showed 404 on a finished ACE-Step result.
- **Metrics are visible in three places, one source.** Media request counters
  (`total/ok/failed/rejected`) are returned in `GET /api/v1/media/backends`
  (`requests`), in `GET /api/v1/metrics` (`media.requests` + `media.gate` —
  gate policy and the number of held card locks), and in `GET /api/v1/cluster`
  (`media.requests`; Monitor takes numbers from this response, without a second request).
  The "Media" page draws the line "Requests: total · ok · errors ·
  rejected" under the backend list, Monitor — the "🎵 Media backend requests" panel,
  which appears only when `media_gen` is present.
  `rejected` grows on **both** gate branches: busy card (`429
  media_gpu_busy`) and insufficient VRAM (`503`). Before this fix the second branch was not
  counted — the most frequent 8 GB rejection did not get into the numbers.
  There are no per-engine metrics in pool metrics; they are in the engines themselves —
  `GET /api/media/engines` (and admin proxy `/api/v1/media/engines`): `runs`,
  `failed`, `avgMs`, `lastErrorCode`. The pool counter and the engine counter are different
  questions: the first "how many requests passed", the second "which engine fails and with which
  code" (`media-engines.ru.md` §10).
- **Cancellation in flight depends on the engine.** For the synthetic engine it works; an engine
  declares `cancelGenerating`, and if it cannot interrupt computation, the client sees this
  in `capabilities` (details — `media-engines.ru.md` §4.3).

## 6. Diagnostics

```bash
# worker health and version
curl -s http://localhost:18096/health
curl -s -H "X-API-Token: $TOKEN" http://localhost:18096/api/version

# what it can do: engines, models, limits. The source field says what the worker
# started on: builtin (synthetic) or catalog:<path>
curl -s -H "X-API-Token: $TOKEN" http://localhost:18096/api/media/capabilities | jq .

# engines and their live health probe (ready | unreachable | disabled)
curl -s -H "X-API-Token: $TOKEN" http://localhost:18096/api/media/engines | jq .

# backend record and its status
curl -s -H "X-API-Token: $TOKEN" http://localhost:18081/api/v1/backends \
  | jq '.backends[] | select(.type=="media_gen")'
```

Live checks without Docker and without GPU:

```powershell
# worker contract on synthetic data (10 checks)
powershell -ExecutionPolicy Bypass -File scripts\media-e2e-smoke.ps1
# end-to-end integration: worker → balancer → /v1/media/*, counters in metrics (16 checks)
powershell -ExecutionPolicy Bypass -File scripts\media-balancer-e2e-smoke.ps1
# engine layer: worker → external HTTP engine (14 checks)
powershell -ExecutionPolicy Bypass -File scripts\media-engines-e2e-smoke.ps1
# engine contract on the PYTHON mock without GPU (11 checks): non-streaming response,
# done without artifacts, 501 on /load, cancellation in flight
powershell -ExecutionPolicy Bypass -File scripts\media-engines-mock-e2e-smoke.ps1
# BRIDGE to real ACE-Step 1.5 (13 checks, without GPU and weights)
powershell -ExecutionPolicy Bypass -File scripts\media-engines-ace-step-e2e-smoke.ps1

# "Media" page: engine/model list, format selection, artifact name (8 checks)
node webui/tests/media-page-models.test.js
```

## 7. Next (phases B1/C1)

1. Measure ACE-Step 1.5 on the card (phase B0): the bridge to its REST API is already built and
   verified without GPU (`tools/ace-step-bridge`, `media-engines.ru.md` §7.1);
   what remains is to bring up the real engine, compare `vramMb` with `nvidia-smi` and enable
   `enabled: true` in the catalog. The worker code does not change.
2. Per-engine metrics: run counters already exist (§5, `media-engines.ru.md`
   §10); what remains is a histogram by code over a period, breakdown by model and RPS.
3. Live engine status in the form already exists (§5); what remains is to show in the job queue
   which engine/model computed it (now — only `model` in the job card, without an explicit column).
4. 3D: build the Hunyuan3D image, enable via catalog, preview via `<model-viewer>`.
   Note: Hunyuan3D-2.1 has no REST API (only Gradio + Python API inside
   the repository), and the shape model requires ≥10 GB VRAM — on an 8 GB stand a
   smaller variant or offload is needed; this is an open question of plan §8.
