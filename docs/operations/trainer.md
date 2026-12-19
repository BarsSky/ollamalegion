# Trainer: domain fine-tuning (SFT/DPO) — optional module

> **Version:** 1.0 (2026-11-27) · **Status:** the skeleton is assembled and verified
> (contract, queue, cancellation, artifacts, VRAM gate); the torch image is built by
> the `torch` target and wired in by the `trainer` service in
> `deployments/docker-compose.stack.yml` (profile `train`); the real run
> (Unsloth/LLaMA-Factory) is phase A1 of the plan
> [`2026-11-25-finetune-and-media-backends.md`](../plans/2026-11-25-finetune-and-media-backends.md).
> **Related documents:** [`gguf-reexport.ru.md`](gguf-reexport.ru.md) (the same
> "Go host + python work + compose profile" scheme),
> [`media-generation.ru.md`](../features/media-generation.ru.md) (the neighboring
> generative worker: the same `genapi`/`genjob` framework).

## 1. The task and why a separate service

The trainer exists to make "fine-tune for a domain" (C++, tools, a companion) an
operation rather than a project: submit a job, see progress, cancel, collect the
adapter and `run.json`. It **must not** live in the inference worker, for three
reasons:

- **VRAM.** 9B in QLoRA on 8 GB fills the whole card (plan §2.2): alongside text
  slots this is an OOM for both. The trainer is the exclusive owner of the GPU.
  **Verified live (2026-11-28, RTX 3070 8 GB, smoke test
  [`tools/trainer-qlora-smoke/qlora_smoke.py`](../../tools/trainer-qlora-smoke/qlora_smoke.py)):**
  training does NOT fit in 8 GB even for 4-bit weights:

  | Base (4-bit NF4) | VRAM load | Training peak (alloc / reserved) | Step | Verdict |
  |---|---|---|---|---|
  | 9B, seq 128 | 8.06 GiB | 11.94 / 15.56 GiB | 10.9–15.5 s | **does not fit** (on Windows it survived via WDDM spill, on Linux — OOM) |
  | 4B, seq 256 | 2.90 GiB | 5.50 / 5.90 GiB | 1.35–2.7 s | **fits with headroom** |
  | 4B, seq 512 | 2.90 GiB | 6.53 / 7.32 GiB | 3.6–5.5 s | fits tightly |

  **Conclusion for A1:** on this card the base is **4B** (a window of up to 512
  tokens), 9B only on a **≥12–16 GB** card. Activation offload (DeepSpeed
  ZeRO-Offload) moves activations and optimizer states, but does not reduce the
  peak on the card. The stand's RAM is **50 GB** (the agent metric showed a trimmed
  25): it is enough to hold the weights and the spill, but it does not reduce the
  VRAM peak — those are different budgets.
- **Dependencies.** A real run needs torch, CUDA libraries and
  Unsloth/LLaMA-Factory — an 8–12 GB image (plan §2.7). The text worker's image
  must not grow because of this.
- **Time.** A run takes hours; it cannot go into the same queue as inference: one
  6-hour run would crowd out all slots.

Hence: a separate image, a separate compose profile `train`, a separate queue and a
**VRAM gate** that refuses BEFORE the start, not after an hour of OOM.

## 2. API contract

The framework is shared with the media worker (`internal/genapi` +
`internal/genjob`): only the prefix (`/api/train`) and the set of capabilities
differ. One framework — so that "media returns 202, the trainer returns 200" does not
drift apart.

```
GET    /health                        → 200 {"status":"ok","active":N}   (HEALTHCHECK, no token)
GET    /api/version                   → baked image identity (R486)
GET    /api/train/capabilities        → surface, engines, limits, vramGate, gpu
GET    /api/train/jobs                → {"jobs":[...],"count":N}
POST   /api/train/jobs                → 202 job card | 400 | 429 | 503
GET    /api/train/jobs/{id}           → card: state, progress, stage, artifacts, error
DELETE /api/train/jobs/{id}           → 200 | 404 job_not_found | 409 job_finished
GET    /api/train/artifacts/{job}/{name} → file (Range supported)
```

Authorization — `X-API-Token` (or `Authorization: Bearer`), like the other workers;
an empty `TRAINER_API_TOKEN` = dev mode without checks (the container is on loopback,
a WARN is written to the log).

`capabilities` — the source of truth for the UI and the operator:

```json
{
  "surface": "/api/train",
  "engines": [{"name":"qlora","kind":"train","status":"ready","methods":["sft"],
               "note":"настоящий прогон: python + transformers + peft + bitsandbytes (QLoRA 4-bit)"}],
  "limits": {"maxActive":1, "methods":["sft"], "vramRequiredMb":6400},
  "vramGate": {
    "enabled": true, "strict": false,
    "requiredMb": 6400, "headroomMb": 512,
    "freeMb": 7308, "freeSource": "nvidia_smi",
    "measuredAt": "2026-11-28T09:31:02Z"
  },
  "gpu": "exclusive",
  "cancel": "queued+running",
  "datasets": ["sft-demo"],
  "baseModel": "/app/models/train/qwen35-4b-bnb4",
  "datasetsDir": "/app/datasets",
  "seqLen": 512,
  "steps": 50
}
```

`vramGate` exists so that `503 insufficient_vram` does not look like a failure: the
operator sees whether the gate is enabled, what number it requires and what it
measured.

**Two engines, one contract.** The engine is chosen by `TRAINER_ENGINE` (the
`-engine` flag overrides env), and this is a deliberate action, not a guess:

| Engine | What it does | Methods | GPU needed | Where it lives |
|---|---|---|---|---|
| `mock` (default) | synthetic: steps + `run.json`, no weights and no python | `sft`, `dpo` | no | lightweight image, `trainer-e2e-smoke.ps1`, contract development |
| `qlora` | real run: `sft_qlora.py` in the torch image (transformers + peft + bitsandbytes) | `sft` (`dpo` → 400) | yes | `trainer` service, `train` profile, a stand with a card |

A typo in `TRAINER_ENGINE` does not silently switch the engine: the binary writes a
WARN and stays on `mock` — otherwise a "real run" would return a synthetic artifact,
and that would look like success. With `qlora`, `capabilities` gains `datasets`,
`baseModel`, `datasetsDir`, `seqLen`, `steps`: the operator sees which datasets are
baked into the image and which base the run will take, without reading the
Dockerfile.

## 3. VRAM gate: rules, codes, numbers

Code: `internal/traingate` (measurement and cache) + `pkg/types.DecideTrainVRAM`
(pure decision, covered by tests). The check sits **between** parsing the body and
creating the job:

- **400 outranks 503.** A typo in the model must return 400 with the list of
  models, not "not enough VRAM": otherwise the operator will go and unload the text
  worker instead of fixing the name.
- **503 before the queue.** Accepting a job (202) and failing it a second later
  would be a lie about accepting the work.

| Condition | Decision | Code (error body) | HTTP |
|---|---|---|---|
| `TRAINER_VRAM_GATE=false` | allowed | `gate_disabled` | — |
| requirement not set (`0`), soft mode | allowed | `ok` | — |
| requirement not set, `TRAINER_VRAM_STRICT=true` | refused | `unknown_vram_estimate` | 503 |
| free VRAM not measured, soft mode | allowed | `ok` | — |
| free VRAM not measured, strict mode | refused | `unknown_free_vram` | 503 |
| `потребность + запас > свободно` | refused | `insufficient_vram` | 503 |

A refusal returns the numbers, a hint and `Retry-After: 60`:

```json
{"error":{"code":"insufficient_vram",
  "message":"прогону не хватит VRAM: потребность + запас больше свободной памяти карты",
  "hint":"остановите текстовый воркер …",
  "required_mb":7000,"headroom_mb":1024,"free_mb":4000,"free_source":"nvidia_smi"}}
```

**Why soft by default.** A stand without a card (laptop, CI, a container without
`nvidia-smi`) is obliged to test the contract, not to refuse everything. "I don't
know" ≠ "it doesn't fit". Strict mode is a deliberate opt-in.

**Where the numbers come from:**

| Source | Variable | Meaning |
|---|---|---|
| run requirement | `TRAINER_VRAM_REQUIRED_MB` (flag `-vram-required-mb`) | peak of the run; only the operator knows it (base, method, batch, context) |
| headroom | `TRAINER_VRAM_HEADROOM_MB` (1024) | allocator fragmentation, workspace |
| free VRAM | `nvidia-smi --query-gpu=memory.free` | **minimum across cards**: "20 GB free on the second card" is no reason to allow a run on an occupied first one; cache 5 s |
| override | `TRAINER_FREE_VRAM_MB` | checks without a GPU and a stand without `nvidia-smi` inside the container |
| path to the utility | `TRAINER_NVIDIA_SMI` | if `nvidia-smi` is not in `PATH` |

**What the gate does not do:** it does not reserve the card for the whole run and
does not hold a lock. Parallelism is limited by `TRAINER_MAX_JOBS` (default 1), and
the question "reservation + exclusion from backend selection + recording in
`/api/v1/metrics`" is phase A4 of the plan (§2.9): then the backend will also get a
`draining` state.

## 4. The image: two build targets

`docker/trainer/Dockerfile` — multi-stage, **two** runtime targets:

| Target | Base | Size | Purpose |
|---|---|---|---|
| `light` | `alpine:3.20` + Go binary | ~30 MB | contract without a GPU: queue, codes, cancellation. Used by `deployments/docker-compose.trainer.yml` (a separate dev project, phase 0) |
| `torch` | `nvidia/cuda:12.6.3-runtime-ubuntu24.04` + python3.12 + torch (cu126) + training stack (transformers/peft/bitsandbytes/accelerate) + `sft_qlora.py` + demo dataset + the same binary | 10–14 GB | the real trainer (A1). Used by the `trainer` service in `docker-compose.stack.yml` |

The layer order in `torch` is chosen for rebuild time: large immutable layers
(CUDA base → torch → training packages) come first, mutable ones (the run script and
the dataset) come last. Editing `sft_qlora.py` does not re-download 2.5 GB of torch
wheels.

Training package versions are set as **ranges**, not exact pins: the exact versions
are written into every `run.json` (`torch`, `cuda`), while the build prints the
actual `transformers/peft/bitsandbytes/accelerate`. A pin in the Dockerfile would be
a third truth about versions that nobody checks.

Why **runtime**, not **devel**: for `nvidia-smi` and torch's CUDA libraries, the
runtime base is enough, `nvcc` is not needed — torch wheels already contain
sm_86/89/90/120 kernels. Devel would add ~3 GB with no benefit.

Identity (R486) is present in both targets: the guard `GIT_COMMIT not supplied`
fails the build with an empty build-arg, the binary is built with `-X pkg/version.*`,
and `/app/identity.json` is written in every runtime stage (ARGs are visible only in
their own stage, so the block is duplicated: the base images are different).

```powershell
# lightweight target (seconds) — verify that the Dockerfile is alive
docker build -f docker/trainer/Dockerfile --target light `
  --build-arg SERVICE=trainer --build-arg VERSION=dev --build-arg IMAGE_TAG=dev `
  --build-arg GIT_COMMIT=$(git rev-parse --short HEAD) `
  --build-arg GIT_COMMIT_FULL=$(git rev-parse HEAD) `
  --build-arg BUILD_DATE=2026-11-27T00:00:00Z -t ollama-legion/trainer:dev .

# real image (15–25 minutes, ~2.5 GB of wheels)
docker compose -f deployments/docker-compose.stack.yml --profile train build trainer
```

The usual path is `scripts/release-all.ps1` / compose: `build.args` are already set
there (`scripts/build-identity.ps1` computes the values).

## 5. Compose: the `train` profile

The `trainer` service in `deployments/docker-compose.stack.yml`:

- **profile `train` and no other**: `full` does not bring it up; `--profile
  full --profile train` brings it up only if the text worker is stopped or lives on
  another card;
- **loopback-only port** `127.0.0.1:${TRAINER_PORT_HOST:-18097}:18097`: the module is
  not published externally, access is from the operator's machine; the balancer
  reaches it over the `ol-net` network (`TRAINER_ADVERTISE_HOST`, default `trainer`);
- **self-registration with the balancer** (R853): `TRAINER_BALANCER_URL` (default
  `${BALANCER_URL:-http://loadbalancer:18081}`), `TRAINER_BALANCER_TOKEN`,
  `TRAINER_BACKEND_ID=trainer`, `TRAINER_ADVERTISE_HOST`, `TRAINER_REGISTER_DISABLE`.
  Without it the balancer knows only `TRAINER_URL`, and the "Training" page cannot
  select the trainer — see §10.1;
- **volumes:** `${MODELS_DIR}:/app/models:ro` (the base is read-only),
  `trainer_data:/app/data/train` (adapters, checkpoints, `run.json`),
  `trainer_hf_cache:/root/.cache/huggingface` (base weights are downloaded once);
- **GPU:** `deploy.resources.reservations.devices` with `driver: nvidia`,
  `capabilities: [gpu]`;
- **healthcheck** with its own binary (`/app/trainer -healthcheck`), no `curl`:
  `/health` responds even when the gate refuses — "alive" and "ready to accept a run"
  are different questions, the second one is answered by `/api/train/capabilities`;
- **`stop_grace_period: 60s`**: a checkpoint is written step by step; SIGKILL in the
  middle of a write leaves a corrupt file.

```powershell
# trainer only (the text worker is untouched — but the GPU is not shared with it during this time)
docker compose -f deployments/docker-compose.stack.yml --profile train up -d --build
docker compose -f deployments/docker-compose.stack.yml --profile train logs -f trainer

# stop and release the card
docker compose -f deployments/docker-compose.stack.yml --profile train down
```

The volumes are declared in `volumes:` of the same file (`ol-trainer-data`,
`ol-trainer-hf-cache`) — named volumes, **not** Windows bind mounts: on a bind
mount the dataset is read at 11–30 MiB/s, and training slows down 5–10 times
(`gguf-reexport.ru.md` §9).

## 6. Checks

```powershell
# unit tests: gate decision, nvidia-smi measurement, cache, refusal shape
go test -race ./pkg/types/ ./internal/traingate/ ./internal/genapi/ ./internal/genjob/

# real run without a GPU: PROGRESS parsing, body validation, argv, artifacts
go test -race ./internal/trainrun/

# end-to-end check without Docker and without a GPU (13 checks)
powershell -ExecutionPolicy Bypass -File scripts\trainer-e2e-smoke.ps1
```

`internal/trainrun` is tested by substituting the process (`Runner`): a fake python
prints `PROGRESS`, writes `run.json` and an adapter — the test sees the same
transitions `queued → running → completed` as a live run, and needs neither torch
nor a card. This is what allows keeping `mock` in CI and `qlora` only on the stand.

**Live run (A1) — procedure:**

```powershell
# 1) the card belongs to the trainer: stop the text worker
docker compose -f deployments/docker-compose.stack.yml stop cppworker-gpu

# 2) the trainer with the real engine (paths are inside the container)
$env:TRAINER_ENGINE='qlora'
$env:TRAINER_BASE_MODEL='/app/models/train/qwen35-4b-bnb4'
$env:TRAINER_VRAM_REQUIRED_MB='6400'
$env:TRAINER_VRAM_HEADROOM_MB='512'
docker compose -f deployments/docker-compose.stack.yml --profile train up -d --build trainer

# 3) capabilities: engines[0].name == "qlora", status == "ready", datasets contains sft-demo
# 4) POST /api/train/jobs (see §8), wait for completed, fetch run.json:
#    GET /api/train/artifacts/{job}/run.json

# 5) give the card back to inference
docker compose -f deployments/docker-compose.stack.yml --profile train stop trainer
docker compose -f deployments/docker-compose.stack.yml --profile full --profile worker start cppworker-gpu
```

`trainer-e2e-smoke.ps1` checks: health, capabilities, 401 without a token, 202 for a
job, `completed` + `run.json`, active limit (429), DELETE in flight and `canceled`,
the `vramGate` state in capabilities, **503 `insufficient_vram` with numbers** when
free VRAM is overridden, an empty queue after the refusal and 202 when the card is
sufficient.

Docker check of the skeleton (no GPU):

```powershell
docker compose -f deployments/docker-compose.trainer.yml --profile train up -d --build
docker ps --filter "label=ollama-legion.dev=true"
docker compose -f deployments/docker-compose.trainer.yml --profile train down
```

## 7. Traps

1. **Bringing the trainer up next to the stand.** `--profile full --profile worker --profile train up` on
   one card = OOM for both: the text worker holds 5–6 GB of weights, the trainer
   needs the whole amount. The right order: `docker compose stop cppworker-gpu`,
   run, then back.
2. **Empty requirement with the gate enabled.** `TRAINER_VRAM_REQUIRED_MB=0`
   means "do not check": the gate is soft and will let through a run that will not
   fit on the card. For real work the number must be set (the run peak from the
   first successful launch); `nvidia-smi` during the run will show the actual peak.
3. **`nvidia-smi` is unavailable inside the container.** Docker Desktop/WSL2
   sometimes does not pass the utility through even with a working card. Then the
   gate is soft (or strict if `TRAINER_VRAM_STRICT=true`) and writes the reason to
   `vramGate.probeError`; the override is `TRAINER_FREE_VRAM_MB`.
4. **The first run is long.** Building the torch image takes 15–25 minutes (CUDA
   base + torch + training packages); the first launch with an HF base id downloads
   weights (4–10 GB) into `trainer_hf_cache`. A local checkpoint in `MODELS_DIR`
   does not need this step. This is not a hang: `docker compose logs -f trainer`
   will show layer progress, and the run will show the `loading` stage in the job
   card.
5. **Cancellation is not instant.** `DELETE` in flight cancels the ctx; a synthetic
   run stops on the next step. A real run (torch) will stop at an optimizer step
   boundary — promising "instantly" is not possible.
6. **Is `run.json` written on cancellation too?** No: a canceled run creates no
   artifacts, a partial checkpoint is not saved — an unfinished `safetensors` is
   worse than a missing one. Saving every N steps is a separate task (not A1).
7. **`TRAINER_ENGINE` left on `mock`.** Then the run "succeeds", but the artifact
   is a synthetic `run.json` without an adapter. There is one check:
   `capabilities.engines[0].name == "qlora"` and `status == "ready"`. A typo in the
   env value does not silently switch the engine: a WARN goes to the log, the
   engine stays `mock`.
8. **The base is a path INSIDE the container.** `TRAINER_BASE_MODEL=/app/models/...`
   — the `MODELS_DIR` volume is mounted read-only at `/app/models`; a host path
   (`C:\...`) is not resolved and will give a load error. An HF id
   (`Qwen/Qwen3.5-4B`) works, but requires network and space in `trainer_hf_cache`.
9. **The lightweight image and `nvidia-smi`.** The `light` target is alpine (musl):
   the `nvidia-smi` utility that nvidia-toolkit passes through is linked against
   glibc and does NOT run in such an image (`exec /usr/bin/nvidia-smi: no such file
   or directory` is a loader error, not a missing file). Consequence: in the
   lightweight image the gate is always soft. For a real VRAM measurement use the
   `torch` target (Ubuntu, glibc) or set `TRAINER_FREE_VRAM_MB`.
   Verified on the stand (RTX 3070, 8 GB): the `light` binary on a host with a real
   `nvidia-smi` refuses `503 insufficient_vram` at requirement 9000+1024 MB and
   accepts a run at 4000+1024 MB (`202` → `completed`).
10. **Rebuilding the torch image.** It used to be not free: BuildKit counted the
    identity build-args as part of the layer environment, and the `COPY` of the Go
    binary stood BEFORE `pip install torch` — the binary depends on `GIT_COMMIT`,
    so every code edit invalidated the wheel cache and the build downloaded ~2.5 GB
    (live fact R801: 20 minutes and +13 GB on the Docker disk). **R803:** `COPY` was
    moved after the wheels and data — rebuilding the trainer is now seconds, even
    after a Go code edit. Edits to `sft_qlora.py` and the dataset are still after
    the wheels.
11. **A run may not survive everything.** Live incident R803 (2026-11-29): a v4 run
    went for 138 minutes, reached step 7141/7592 (94%) and died together with a
    machine hang (`Kernel-Power 41`, no bugcheck dump and no TDR; the trainer API
    stopped responding at 17:02, the machine was rebooted at 17:10). No adapter
    remained because `save_pretrained` was called only after the loop.
    **Since R803** the adapter is saved every `TRAINER_SAVE_EVERY` steps (default
    500; in the v4 run — 400) to `<out>/adapter` via `adapter.tmp` and a directory
    swap: an interrupted write does not kill the previous intact checkpoint, and
    `merge_generic.py` sees it by `adapter_config.json`. Next to it,
    `<out>/checkpoint.json` with the step is written. Resuming from a checkpoint
    ("continue from step N") is NOT available yet — the checkpoint saves the
    adapter, not the run.
    **Hypothesis about the cause of the hang (with numbers, but without a dump):**
    WSL2 does not return page cache to the host by itself. At 1% of the run,
    `vmmemWSL` was already using 18.3 GB against a `memory=25GB` limit
    (`.wslconfig`, host 50 GB); over 2.3 hours the VM almost certainly approached
    the limit, and Windows was left without memory. The treatment (requires
    `wsl --shutdown`, i.e. Docker downtime): `[wsl2] memory=16GB` and
    `[experimental] autoMemoryReclaim=gradual`.

## 8. The real run (phase A1)

## 8. The real run (phase A1)

With `TRAINER_ENGINE=qlora` the trainer does not simulate training, it trains: the
Go binary launches `python3 /app/train/sft_qlora.py` (transformers 5.x + peft +
bitsandbytes, QLoRA 4-bit), parses its `PROGRESS` lines into the job card and
returns the run artifacts. The contract, the gate and the response codes are the
same as for the synthetic run; only "who computes" changes.

**What exactly is trained.** The base weights are frozen in 4-bit (NF4), only LoRA
adapters are trained (`r=16`, `alpha=32`, `target_modules="all-linear"`).
`gradient_checkpointing` is enabled, the sequence length is fixed (padding): on
8 GB the VRAM peak is determined by the longest example in the batch, and "random
length" turns the measurement into a lottery.

**Dataset.** `/app/datasets/sft-demo.jsonl` — 43 pairs from the project's own
documentation (tool-call format, routing, response codes, build traps). The line
format is either `{"messages":[…]}` (the last message must be `assistant`; we train
on it, the question is masked with `-100`), or
`{"prompt":"…","response":"…"}`. The set is a demo: 43 examples change behavior on
those 43 examples, not "C++ knowledge" — this is a check of mechanics and memory
arithmetic, not of quality.

**Run request:**

```powershell
$tok = (Select-String -Path deployments\.env -Pattern '^CPPWORKER_API_TOKEN=(.*)$').
    Matches[0].Groups[1].Value
Invoke-RestMethod -Uri http://127.0.0.1:18097/api/train/jobs -Method Post `
  -Headers @{ 'X-API-Token' = $tok; 'Content-Type' = 'application/json' } -Body (@{
    model   = 'qwen35-4b-bnb4'
    dataset = 'sft-demo'                                  # name from capabilities.datasets
    base    = '/app/models/train/qwen35-4b-bnb4'          # path INSIDE the container
    method  = 'sft'
    steps   = 50
    seq     = 256
    lr      = 0.0002
    batch   = 1
  } | ConvertTo-Json -Compress)
```

Optional fields take default values (`TRAINER_SEQ_LEN`, `TRAINER_STEPS`,
`TRAINER_LR`, `TRAINER_BASE_MODEL`, `TRAINER_SEED`). `method` supports only `sft`:
`dpo` returns 400 before the job is created — promising nonexistent training is
worse than refusing.

**Measurement on a live card (RTX 3070 8 GB, 2026-11-28, image `trainer:dev`,
transformers 5.24.1 / peft 0.22.0 / bitsandbytes 0.50.2 / torch 2.14.1+cu126):**

| Run | seq | steps | load | step (min/avg/max) | tok/s | peak VRAM alloc/reserved | loss (first → last) | total |
|---|---|---|---|---|---|---|---|---|
| 50 steps | 256 | 50 | 64.1 s | 1.19 / 1.49 / 3.36 s | 34.7 | **5.50 / 5.90 GiB** | 3.2611 → 0.7415 | 140.4 s |
| 30 steps | 512 | 30 | 43.3 s | 2.24 / 3.04 / 4.72 s | 16.7 | **6.53 / 7.32 GiB** | 3.2593 → 2.8829 | 136.1 s |

Adapter: `adapter_model.safetensors` **129 927 008 B** (32 464 896 trainable
parameters out of 2 453 670 912 = **1.32%**, fp32), plus `adapter_config.json`.
`run.json` — 2 634 B. The numbers match the host smoke measurement (there it was
5.50/5.90 and 6.53/7.32 GiB) — that is, the container adds neither VRAM nor
slowdown, and the measurement is reproducible.

**The gate on this stand.** `TRAINER_VRAM_REQUIRED_MB=6400` +
`TRAINER_VRAM_HEADROOM_MB=512` = 6912 MB ≤ 7118 free → `202`. With the default
headroom of 1024 (7424 MB) the gate would refuse `503 insufficient_vram`: on an
8 GB card a one-gigabyte headroom eats half of 4B's advantage over 9B. This is
policy, not a defect — the headroom can only be reduced on a free card.

**What is in `run.json`.** `engine`, `method`, `base`, `dataset`, `dataset_samples`,
`steps`, `seq_len`, `batch`, `lr`, `warmup_ratio`, `lora {r, alpha,
target_modules}`, `trainable_params`, `total_params`, `trainable_pct`, `losses[]`,
`step_seconds[]`, `tokens_per_second[]`, `avg_tokens_per_second`,
`peak_alloc_gib`, `peak_reserved_gib`, `rss_gb`, `load_seconds`, `train_seconds`,
`total_seconds`, `device`, `cuda`, `torch`, `adapter_dir`, `adapter_files`,
`created_at`. Library versions are in the file, not "in the README": the next run on
a different combination is visible from `run.json`, and there is no need to believe
the Dockerfile.

**Artifacts and the volume.** The run directory is
`ol-trainer-data:/app/data/train/<job>`: `run.json`, `adapter/` (the full
`save_pretrained` output), copies of `adapter_model.safetensors`/`adapter_config.json`
in the root (so they can be served via `/api/train/artifacts/{job}/{name}`) and
`train.log` (python stdout+stderr). `Range` is supported (`206`, `Content-Range`):
a 130 MB adapter does not need to be downloaded in full just to check that it
exists.

### Exporting the adapter to GGUF (phase A2, verified 2026-11-28)

The adapter from the A1 run is converted with the native llama.cpp tool
(`c/llama.cpp/convert_lora_to_gguf.py`) — the "adapter, not merge" path is blocked
by neither the hybrid architecture nor the format.

```powershell
# the interpreter needs torch+transformers+safetensors; gguf-py comes from the
# llama.cpp repository itself (sys.path in the converter), no separate gguf install is needed
& 'C:\Ollama\trainer-smoke\Scripts\python.exe' c\llama.cpp\convert_lora_to_gguf.py `
    D:\ollama-a1\adapter-4b-seq256 `
    --base D:\ollama-a1\base-config `
    --outfile D:\ollama-a1\adapter-4b-seq256.gguf --outtype f16
```

**Trap 1: the base checkpoint is quantized.** If `--base` points to a bnb-4bit
checkpoint, the converter fails with
`NotImplementedError: Quant method is not yet supported: 'bitsandbytes'` — it sees
`quantization_config` in `config.json`. Workaround (for the converter only): a
directory with the same `config.json` without `quantization_config` and a
**hardlink** to `model.safetensors` (adapter tensors do not depend on the base
weights; removing the quant config for MODEL LOADING is not allowed — the forward
pass fails with "inner dim does not match", already verified on the smoke test).

**Trap 2: BOM.** Editing `config.json` via `Set-Content -Encoding utf8` in Windows
PowerShell adds a BOM, and the converter fails with
`JSONDecodeError: Unexpected UTF-8 BOM`. Write via
`[System.IO.File]::WriteAllText($p, $raw, (New-Object System.Text.UTF8Encoding($false)))`.

**Result:** `adapter-4b-seq256.gguf` — **64.9 MB**, **496 tensors**,
`adapter.type = lora`, `adapter.lora.alpha = 32.0`, `general.architecture = qwen35`,
names `blk.N.<module>.weight.lora_a/b`. Shape check on layer 9 / `ffn_gate`: PEFT
`lora_A (16, 2560)`, `lora_B (9216, 16)` ↔ GGUF `(2560, 16)`, `(16, 9216)` —
reversed (ggml) order, matches. `target_modules` also included hybrid modules
(`in_proj_qkv`, `in_proj_a/b/z`, `ssm_out`) — the converter mapped them, so the risk
of §2.11 "hybrid architecture does not convert" did NOT materialize at this step.

**What is missing for loading into the cluster** (verified, not assumed):
`cppworker` does not implement `--lora` at all (0%); the worker image has no
llama.cpp CLI (only `cppworker` and `rpc-server`), so there is no way to make a live
"adapter picked up" check; there is no base GGUF for `qwen35` locally, and a
bnb-4bit checkpoint cannot be converted — bf16 weights are needed (~8 GB download).
The order of the next step: `--lora` in `cppworker` → converting the base from bf16
→ a live run with the adapter.

**Path A does not work on this architecture; path B works (verified 2026-11-28).**
Comparison of the GGUF adapter with the base GGUF (the same conversion from bf16):
**192 of 496** adapter tensors have no pair in the base — the adapter converter
takes module names from PEFT (`attn_qkv`, `attn_gate`, `ssm_alpha`, `ssm_beta`),
while `convert_hf_to_gguf` for `qwen35` fuses them into `attn_qkv_gate`, `ssm_a`,
`ssm_beta_alpha`. llama.cpp will not be able to apply such an adapter: the names do
not match, so `--lora` in `cppworker` makes no sense until the name mapping is
fixed.

So **path B** of plan §2.6 was verified: `peft.merge_and_unload` in HF space (49.7 s
on CPU: base 4.206B, adapter applied, merged saved) → normal conversion →
**GGUF 7.85 GB**. Numerical comparison of merged against the base: the target
tensors changed (`blk.9.ssm_out` mean|diff| 6.1e-5, `blk.9.ffn_gate` 8.0e-5,
`blk.9.attn_qkv_gate` 7.7e-5), while the norms did not (`attn_norm`, `output_norm` —
exactly 0). The adapter landed exactly where LoRA aimed it, and nowhere else.

A side fact that cannot be hushed up: the merged model **lacks 15 tensors
`blk.32.*`** (the MTP/nextn head) — HF `save_pretrained` does not save them because
they are not part of the model class. For inference this is acceptable (MTP is a
speculative decoding layer), but one cannot claim "merged = the base in everything".

**Consequence for the cluster:** path B does not require `--lora` in the worker at
all — the output is an ordinary GGUF that the current `cppworker` loads as a model.
`--lora` remains needed only for path A (adapter as a separate file).

**Live load of the merged GGUF (verified 2026-11-28).** POST /api/models/load with
gpuLayers: 20: state loaded in **140.7 s**, layout CPU 0–13 / CUDA0 14–32
(20 layers, **5.0 GiB** VRAM, offload_degraded: true), head_dim_source: gguf (256),
kv q8_0, contextSize: 2048. Generation of 32 tokens — **13.2 s and 11.7 s**
(≈2.4–2.7 tok/s with 20/32 layers on the card), responses are coherent;
/api/models/unload returned the VRAM (0 models, background 950 MiB). Important for
expectations: **the effect of 50 steps on 43 examples is not visible in the
responses** — this is a check of the mechanism (the model loads and responds), not
of quality; quality needs data and eval (see plan §A3).

**What this run does NOT prove.** Model quality has not been checked: 43 examples
and one pass is a check of training, not eval (eval needs a held-out set and a
metric, plan §2.3).

## 8.1. v4 retraining result (2026-11-29): production switched

Run: 1 epoch (7592 steps) on rebuilt Food labels, base
`qwen25-1.5b-instruct`, seq 1024, lr 1e-4 (cosine), LoRA r16 → 2.04 % trainable
weights. Training 122 min, loss 0.78 → 0.002, peak VRAM 4.22 GiB alloc.

Evaluation — **on the same new sample** (1062 examples): v4 against v2, which was
in production.

| task | n | exact v4 | exact v2 | product v4/v2 | numbers v4/v2 |
| --- | --- | --- | --- | --- | --- |
| ingredient_parsing | 311 | 97 % | 98 % | 99 / 100 % | 98 / 98 % |
| price_card | 351 | **76 %** | **0 %** | 81 / 78 % | 100 / 99 % |
| receipt_line | 200 | 96 % | 100 % | 96 / 100 % | 100 / 100 % |
| receipt_parsing | 200 | **84 %** | **6 %** | 84 / 61 % | 100 / 96 % |

Total across all 1062: **87.4 % exact against 48.7 %**. The gain is exactly where v2
failed (`price_card`, `receipt_parsing`); regressions (−1…−4 pts) are on tasks where
v2 was already at the ceiling. `json_ok` for v4 is 100 % across all tasks.

**What was done on the stand.** `food-1.5b-v4-f16.gguf` (2.88 GB, F16) lies in the
root of the model directory (visible in the WebUI with size and quantization). Food
was switched: `D:\Food\.env` → `LLM_MODEL`/`LLM_MODEL_EXTRACT` =
`food-1.5b-v4-f16`, `menu-nedeli` recreated, `/api/health` and `/api/model/test`
respond, and the loaded model is v4. `.env` backup — `D:\Food\.env.bak-v2-2026-11-29`:
rollback to v2 is one line and a restart; the model file stayed in place.

**Side check R801.** Warming up Food (`num_predict=1`) no longer raises the "not
enough size for a full response" warning: `truncations.total = 0` after the
application starts (before R801 the same warm-up gave a warning).
## 9. What is still missing

- **"Adapter → cluster" paths** (phase A2): merge into the base or convert the
  adapter to GGUF and load it into `cppworker`. Right now the run ends with an
  adapter on the volume; the worker does not support `--lora` yet, and converter
  compatibility with `qwen3_5`/DeltaNet has not been verified — that is the next
  step, not "it will just work".
- **Resuming from a checkpoint.** Done in R806: the job body accepts
  `resumeFrom: "<job-id>"` — the adapter is taken from `<runs>/<job>/adapter`, the
  step from `checkpoint.json` (or from `progress.jsonl`), the LR cosine continues
  from the global step. The "nothing to continue from" check comes as 400 BEFORE
  the start. Cancellation/crash still leaves no partial adapter, but there is now a
  checkpoint every `TRAINER_SAVE_EVERY` steps (R803) from which one can continue.
- **DPO/ORPO/GRPO.** The method is only `sft`; `dpo` responds 400, not "someday".
- **Eval.** Neither a held-out set, nor a metric, nor a comparison with the base:
  `run.json` records training, not "it got better".
- **Tabs in the WebUI.** Done in R802: the "Training" page (`#training`), 200 on
  `GET /api/v1/train/capabilities` → the tab exists, 503 → no tab at all (a flag in
  `.env` would be a second source of truth, `gguf-reexport.ru.md` §4).
- **Backend type `trainer`** — DONE in R853 (see §10.1): the trainer registers
  itself (`POST /api/v1/backends`, `backendType: "trainer"`, `trainerPort: 18097`)
  and is routed by `TrainRouter` (`/v1/train/*`, `/api/train/*`), but text and the
  inference VRAM pools do not see it: it remains a control plane.
- **Run schedules** (start at 02:00, stop at 08:00, continue from a checkpoint).
- **Trainer metrics** in `/api/v1/metrics`: history counters (total/queued/
  running/completed/failed/canceled) are returned by the worker in the `/jobs`
  response (R806) and shown on the page — but are not aggregated by the balancer
  into a separate `trainer` section. External monitoring will require that section;
  this is deliberately not done. (R853: the trainer itself is now a backend of type
  `trainer` and is visible in `/api/v1/cluster` / `/api/v1/metrics` as an entry —
  but without GPU metrics: it has no agent.)
- **Translating messages to an i18n catalog** (Russian literals — as in the entire
  generative framework; see the media-layer debt in
  [`media-engines.ru.md`](../features/media-engines.ru.md) §10).

### 9.1. Debts of the "Training" tab — registry

Closed earlier: R802 — page, proxy, gate by `capabilities`, job form, list,
cancellation, artifact links; R803 — checkpoints; R805 — job history survives a
restart; R806 — resuming from a checkpoint and history counters.

| debt | what it means in practice | cost |
| --- | --- | --- |
| ~~Progress curve~~ | DONE R807: `GET /api/train/jobs/{id}/progress?tail=N` + loss chart on the page | — |
| ~~Log tail~~ | DONE R807: `GET /api/train/jobs/{id}/log?tail=N` + view in the "Job progress" card | — |
| ~~Selecting a job for resume~~ | DONE R807: `capabilities.resumable` + dropdown | — |
| **Merge/GGUF from the UI** | merging the adapter into the base and conversion is still a script (`merge_generic.py` + `convert_hf_to_gguf.py`), although this is the next step after every run | large |
| **Run schedules** | start/stop by time, auto-continue from a checkpoint | medium |
| **Pausing an active run** | only cancellation (DELETE) exists; pause/resume of an active job is absent | medium |
| **More than one job** | `TRAINER_MAX_JOBS=1`: the queue waits until a slot frees up | medium |
| **Metrics and indication** | `stats` is in `/jobs`, but there is no `trainer` section in `/api/v1/metrics`, no "training in progress" card on the dashboard/monitor, no VRAM-gate refusal counter | medium |
| **Finish notifications** | the trainer does not publish events to the balancer bus: the page learns about completion by polling, the bell is silent | medium |
| **Unbounded history** | `jobs.json` grows: no TTL/purge and no "clear history" button | small |
| **Eval from the UI** | evaluation is done by a script (`eval_food_model.py`); the page has neither launch nor model comparison | medium |
| **Page i18n** | texts are Russian literals (only `nav.training` is translated), like the media layer | medium |

**The order I consider right** (cheap and visible before expensive): log tail →
progress curve → selecting a job for resume → finish notification → bounded history.
Merge/GGUF and eval are separate features, not "tab debt".

## 10. The "Training" page in the WebUI (R802)

WHY. Before R802 a run could only be launched by a script from PowerShell: the
worker had long had `capabilities` and `jobs` with progress, but they were not
visible in the WebUI ("I didn't see forms for new modules displayed in webui").

WHAT IS ON THE PAGE (`#training`, module `webui/js/modules/training-page.js`):

- **Worker state** — version, engine (`qlora`, status), base, default
  `seqLen`/`steps`, datasets directory, limits (`limits.maxSteps`), VRAM gate
  (enabled/free/required/headroom/strict).
- **Job form** — model name, dataset (from `caps.datasets`), steps, seq, lr →
  `POST /api/v1/train/jobs` (202). The base is filled in from capabilities.
- **Job list** — state (badge), stage, progress (bar + %), parameters, error,
  cancellation (`DELETE /api/v1/train/jobs/{id}`), links to artifacts of a finished
  run (`/api/v1/train/artifacts/{job}/{name}`).
- **Where training runs** (R807) — worker (service/version/image/commit/host),
  address from the `X-Trainer-URL` header, GPU busy/total and who occupies the card
  (`/api/v1/backends`: loaded models of text workers), warnings from
  `capabilities.warnings` (the VRAM gate will refuse with numbers, no datasets,
  base not set).
- **Job progress** (R807) — loss curve from `progress.jsonl`, last step/loss/tok_s,
  ETA by actual pace, `train.log` tail (50/200/500 lines).
- **Help on the page** (R807) — base, data, parameters, what to do after the run,
  warnings; paths are taken from `capabilities` (`baseModel`, `datasetsDir`).
- **Trainer selection** (R853) — a dropdown in the page header if the registry has
  more than one backend of type `trainer`; the choice goes into `?backend=` of
  every training endpoint (capabilities, jobs, datasets, artifacts). In detail —
  §10.1.
- **Gate** — the menu item and the page are visible only while
  `/api/v1/train/capabilities` returns 200; checked every 15 s, so the container can
  be started/stopped without reloading the WebUI. If the operator was on a hidden
  page, they are returned to the dashboard.

HOW IT TRAVELS. Browser → balancer (`/api/v1/train/*`, WebUI session) → trainer
(`/api/train/*`, `X-API-Token`). There is no token in the browser and there must
not be (R222). The address is chosen like this: `?backend=<id>` → first healthy
backend of type `trainer` → first registered → `TRAINER_URL` (compose:
`http://trainer:18097`). The token — `TRAINER_API_TOKEN` → `CPPWORKER_API_TOKEN` →
`LB_API_TOKEN`, and if the backend record has its own token, it wins.

LIVE CHECK:

```powershell
$t = (Select-String -Path deployments/.env -Pattern '^CPPWORKER_API_TOKEN=(.*)$').Matches[0].Groups[1].Value.Trim()
Invoke-RestMethod -Uri 'http://127.0.0.1:18080/api/v1/train/backends' -Headers @{ 'X-API-Token' = $t }
# source=registry|env, selected=<id>, backends[].trainerPort
Invoke-RestMethod -Uri 'http://127.0.0.1:18080/api/v1/train/capabilities?backend=trainer' -Headers @{ 'X-API-Token' = $t }
# without a token — 401: the proxy does not open training to everyone who reached the WebUI
```

## 10.1. Trainer as a backend and multiple trainers (R853)

WHY. Before R853 the trainer had EXACTLY ONE address (`TRAINER_URL`): on a stand
with several trainers (different cards/queues) one could neither choose whom to
give a job to, nor see in "Cluster" who exists at all. One address does not describe
a stand, and "why did the job go elsewhere" had no answer.

WHAT WAS DONE:

- **Backend type `trainer`** (`pkg/types`): its own port `TrainerPort` (default
  18097), engine `EngineTrainer`, `EffectiveTrainerPort()`, label/emoji, the type
  is allowed in all modes. The record does NOT get into text selection:
  `getDefaultAllowedTypes` filters out `trainer` just like `image_cpp`/`media_gen` —
  otherwise `/api/generate` could go to the control plane.
- **Self-registration** (`cmd/trainer/registration.go`): `POST /api/v1/backends`
  with `backendType: "trainer"`, `trainerPort`, label `auto-registered`; 12 attempts
  5 s apart, 409 counts as success (the record already exists).
- **Routing** (`internal/balancer/train_router.go`): `TrainRouter` for
  `/v1/train/*` and `/api/train/*`, selection — `selectByResources` →
  `selectFreeBackendAny` by type `trainer`. The balancer has NO VRAM gate on
  purpose: the trainer has its own gate (`internal/traingate`), and a second gate
  would refuse based on a stale cache.
- **Admin surface** (`internal/api/handlers_train.go`): `GET
  /api/v1/train/backends` (list + `selected` + `source`), `?backend=` in every
  endpoint. Unknown id — 404, wrong type — 400: a typo must not silently route
  training to another worker. The response header `X-Trainer-Backend` names the
  record that served the request (`X-Trainer-URL` — its address).
- **WebUI**: a trainer selector in the "Training" page header; the selected id is
  substituted into ALL endpoints, including the datasets card
  (`training-datasets.js` delegates to `TrainingPage.trainURL`), otherwise the
  datasets list would show one worker while the job goes to another.

SELECTION RULES (the same for the page and the proxy): explicit `?backend=` → first
HEALTHY → first registered → `TRAINER_URL`. An empty registry is not an error: this
is a stand where the trainer does not self-register yet, and the behavior is as
before.

ENABLING. In compose the variables are already wired through (§5); for a manual
stand:

```powershell
docker run -d --name trainer --network ol-net -p 127.0.0.1:18097:18097 `
  -e TRAINER_BALANCER_URL=http://loadbalancer:18081 `
  -e TRAINER_BALANCER_TOKEN=$t -e TRAINER_ADVERTISE_HOST=trainer `
  -e TRAINER_BACKEND_ID=trainer ollama-legion/trainer:r261204-r853
```

CHECKS:

```powershell
go test -tags llama_stub ./pkg/types ./cmd/trainer ./internal/api -run "Train"
go test -tags llama_stub ./internal/balancer -run "Train"
node webui/tests/training-backends-r853.test.js
```

WHAT IS STILL MISSING: trainer GPU metrics (no built-in agent — `hasAgent=false`,
the trainer itself shows VRAM in `capabilities.vramGate`), a separate `trainer`
section in `/api/v1/metrics` and balancing by actual queue occupancy (selection is
by active requests, not by job queue length).

WHAT IS NOT ON THE PAGE YET (full registry — §9.1): schedules, pausing an active
run, finish notifications (the page learns by polling), a `trainer` section in
`/api/v1/metrics`. Resuming from a checkpoint, history after a restart, counters,
the progress chart, the log tail and engine selection are DONE (R805–R853).


## 11. Training data: folder, formats, goals, changing the base, your own model (R820–R822)

### 11.1. Where the dataset lives

Datasets are a **host bind mount**, not a named volume: a dataset is prepared
OUTSIDE the container (a notebook, Excel, a script on the machine), and "put a file
in — it is in the list" must work without `docker cp`.

| What | Path on the machine | Path in the container |
|---|---|---|
| datasets (`*.jsonl`) | `datasets/` next to `deployments/` | `/app/datasets` |
| runs (adapter, `run.json`, log) | named volume `trainer_data` | `/app/data/train` |
| HF cache (base weights) | named volume `trainer_hf_cache` | `/root/.cache/huggingface` |

Overridden by `TRAINER_DATASETS_HOST` (compose) and `TRAINER_DATASETS_DIR` (inside
the image). An example of a ready file lies in `datasets/sft-demo.jsonl`, a
description of formats and sizes — `datasets/README.md`.

The cost of a bind mount on Windows is 11–30 MiB/s (`gguf-reexport.ru.md` §9), but
the dataset is read ONCE at run start: 5 MB takes a fraction of a second.
Checkpoints and adapters are still written to the named volume, the bind mount does
not touch them.

### 11.2. Formats and how to check a file before launch

Three formats, one example per line:

```jsonl
{"messages":[{"role":"system","content":"…"},{"role":"user","content":"…"},{"role":"assistant","content":"…"}]}
{"prompt":"вопрос + контекст","response":"эталонный ответ"}
{"text":"длинный текст для продолжения в вашем стиле"}
```

`GET /api/train/datasets` (the "Training" page → "Datasets" card) returns for each
file: size, line count, number of VALID examples, format (including
`messages+prompt` if formats are mixed), the first three examples and warnings:

- `bad_lines` — lines that are not JSON or lack a required field. The most common
  cause is the file being assembled as a JSON array: every object is followed by a
  comma;
- `small` — fewer than 20 examples: enough for style, too few for facts;
- `empty` — not a single line;
- `format` — the format is not recognized.

`GET /api/train/datasets?install=1` places five ready examples by goal into the
directory (`style-chat`, `knowledge-qa`, `tool-calling`, `classification`,
`text-continuation`). Existing files are NOT overwritten.

### 11.3. Goals and volumes

| Goal | What is in the data | Examples | What to expect |
|---|---|---|---|
| tone and style | dialogues in the desired manner | 200–2000 | fast result, does not add knowledge |
| facts from a knowledge base | question + context + answer | 300–3000 | context is needed in `prompt`, otherwise fabrication |
| tools | calls with real names/arguments | 100–1000 | stable tool-calling |
| labeling | a short label answer | 100–1000 | a cheap task, learns fast |
| text continuation (CPT) | raw text | megabytes | this is fine-tuning on text, not instructions |

10–15 % of the data is set aside in a separate file for evaluation. One example —
one turn. 500 clean examples are stronger than 5000 with inconsistent terminology.

### 11.3a. Training engines (R845)

Engine showcase: `GET /api/train/engines` (a list with honest statuses),
`GET /api/train/engines/{id}` (card), `POST /api/train/engines/validate` (dry-run:
assembled argv and problems before launch). In detail —
[`docs/features/trainer-engines.ru.md`](../features/trainer-engines.ru.md).

The `trainer:torch` image provides eight engines (R851): `sft-qlora` (LoRA
adapter), `sft-full` (all weights), `dpo` (preferences), `distill` (teacher →
student), `pretrain` (CPT on raw text), `embed` (contrastive embeddings), `classify`
(classification head) and `merge-export` (merging an adapter with the base, CPU —
closes the "trained → launched" loop). Each accepts its own data format
(`messages`/`preference`/`pairs`/`classified`/`text`), and a format mismatch is
rejected by dry-run BEFORE loading the model. The scripts live in `/app/train` next
to each other (`_train_common.py` — data, progress, `run.json`); the path is derived
from the `TRAINER_SCRIPT` directory.

**Your own engine** (R846): directory `<TRAINER_ENGINES_DIR>/<id>/engine.json` plus
a script next to it, or `POST /api/train/engines/custom` (the manifest is written
only after validation; a manifest referencing a missing script is not accepted). A
custom engine immediately appears in the showcase marked "custom" with the manifest
hash; a copy of the manifest (`engine-manifest.json`) remains in the job directory —
the run is reproducible even if the manifest is later edited. Deletion —
`DELETE /api/train/engines/custom/{id}`.

**The engine is selected per job** (R847): the `engine` field in the
`POST /api/train/jobs` body (`{"engine":"merge-export","adapter":"job-x"}`). Without
the field the job uses the active engine (`TRAINER_ENGINE` = `sft-qlora` |
`merge-export` | `mock` | custom engine id). Unknown engine — 400, not ready — 503
`engine_not_ready`. On the "Training" page this is a dropdown: not-ready engines are
visible but cannot be selected.
### 11.4. Open datasets (Hugging Face Hub)

`GET /api/train/datasets/search?q=<тема|язык|задача>` — search the hub
(`TRAINER_HF_URL`, default `https://huggingface.co`);
`GET /api/train/datasets/files?repo=owner/name` — repository files marked
"downloadable"; `POST /api/train/datasets/pull {repo,file}` — download into the
datasets directory. Rules:

- `.jsonl`/`.json` up to 2 GiB and **parquet** are downloaded (R844): the
  `trainer:torch` image has `pyarrow`, the file is converted to jsonl in the same
  step, and the parquet is deleted. CSV is still rejected with an explanation;
- parquet → jsonl conversion (`docker/trainer/parquet_to_jsonl.py`) understands
  the shapes `messages`, `conversations` (`from`/`value`), alpaca
  (`instruction`/`input`/`output`), `prompt`+`response`/`completion` and `text`. A
  column it does not understand is NOT glued into text: it fails with code 2 and a
  list of columns — "garbage dataset" is worse than refusal;
- converter path — `TRAINER_PARQUET_SCRIPT` (default
  `/app/train/parquet_to_jsonl.py`), python — `TRAINER_PYTHON`. If the file is
  missing, the error names the variable, not "exit status 2";
- a partially converted file does not get into the datasets directory: an empty
  jsonl is an error, the parquet is deleted, the list stays as before;
- the file name is `owner__файл.jsonl`: the hub has thousands of `data.jsonl`, and
  without the owner it is unclear where the file came from;
- foreign paths (`..`, absolute) are rejected: a repository is data, not a command
  to the filesystem;
- a private/rate-limited repository requires `TRAINER_HF_TOKEN` (or `HF_TOKEN`) —
  the hub's 401 response is translated into "set a token", not into a code.

### 11.5. What to do if the base model changes

A LoRA adapter is tied to the base (its layers and its tokenizer) and is **not
portable** to another base — the run is repeated.

| What changes | What to do |
|---|---|
| the same family and size, a new version | the dataset stays the same; run on the new base; check the chat template and tokenizer |
| another family (Qwen → Llama) | the dataset stays the same, but the chat template/tokenizer are different: check the `messages` format and retrain |
| another size (1.5B → 7B) | the data is the same, memory is several times larger; seq/lr/steps are the same |
| the application changes | a separate step: merge the adapter → GGUF → evaluate → switch `LLM_MODEL` |

Practice: keep the dataset and the "evaluation reference" separate from the model —
then changing the base costs one run, not re-inventing the data.

### 11.6. Your own model idea: the cost ladder

| Step | What is done | What is needed | Target |
|---|---|---|---|
| LoRA/QLoRA (this page) | behavior and knowledge on top of a ready base | 200–3000 examples, an hour or two on the card | day |
| full fine-tune | all weights change | several times more data and memory (bf16), hours to days | week |
| continued pretraining | the language and facts of the domain on raw texts | billions of tokens, many cards, days | weeks |
| distillation | a large model teaches a small one | teacher, data generator, evaluation | weeks |
| own architecture | a new layer/attention structure | research + support in llama.cpp (converter, GGUF, C++ graph) | months |

"Your own model from scratch" is almost never needed: behavior and domain are
provided by LoRA/CPT on an open base; the architecture is changed when a new
input/output shape is needed and when you are ready to maintain it in llama.cpp.

### 11.7. Hardware, weak machines and Vulkan

`GET /api/train/hardware` returns FACTS (accelerator, cards, CPU, RAM) and contains
not a single "cannot": seq, base and steps are chosen by the operator. The page
shows status chips, not prohibitions.

| Hardware | What actually works | How to proceed |
|---|---|---|
| NVIDIA (CUDA) | the full path: bitsandbytes 4-bit (QLoRA) | a normal run |
| AMD (ROCm) | torch from the ROCm index (`TORCH_INDEX_URL=…/rocm`), bitsandbytes may be absent | bf16, a smaller base and seq |
| no accelerator | CPU run: hours instead of minutes | a small base, seq 256–512, few steps |
| Vulkan | llama.cpp inference on Vulkan works (`-DGGML_VULKAN=ON`, assets in `docker/gguf-reexport/Dockerfile`), training via PyTorch — not yet | train on CUDA/ROCm/CPU, run a ready GGUF on Vulkan |

Vulkan is the path for machines without CUDA (AMD/Intel/old NVIDIA): one image
covers almost all hardware. The limitation is honest: PyTorch training does not run
via Vulkan, so training and inference are separated here — training on
CUDA/ROCm/CPU, inference on Vulkan.

### 11.8. The "Training" page: what changed visually (R822)

- On top — **status chips** (service, engine, VRAM, datasets, accelerator, RAM,
  base) instead of one long line of text: the question "is there a card? are there
  datasets?" is answered at a glance.
- Two columns: **run** and **data** side by side; the form is split into three
  groups ("what we train", "how we train", "continuation") with an explanation
  under each field.
- **Datasets** — a table with the number of examples, format, size and warnings,
  a preview of the first examples on click, buttons "Install examples" and "Find an
  open dataset".
- **Help** — eight sections (goals, formats, volumes, parameters, changing the
  base, your own model, hardware and Vulkan, what to do after the run) with tables
  instead of paragraphs.
- The shared "Refresh" button in the header refreshes this page too: the page is
  registered by the `training` provider in `DataRefresh`.
