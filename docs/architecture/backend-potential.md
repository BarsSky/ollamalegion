# Backend potential and level (R908)

> **Version:** 2.0 (2026-12-16)
> **Status:** v2 - provisional score; GPU cores + capability clocks; R908.1/R908.2 add measurements and shadow mode; backend choice unchanged
> **Applies to:** `internal/backendpotential`, `internal/agent`, WebUI
> **Related documents:** [`balancing-guide.md`](balancing-guide.md),
> [`layer-sharding.md`](layer-sharding.md),
> [`../plans/2026-12-16-vram-first-tiered-allocation.ru.md`](../plans/2026-12-16-vram-first-tiered-allocation.ru.md),
> [`../api/metrics.md`](../api/metrics.md)

## 1. Why a backend level is needed

The balancer already checks whether a model fits a specific memory budget
(`memfit`, R906) and can split layers across RPC nodes. That check has a blind
spot: it answers "will it fit" but not "what class of hardware is this node".
As a result, the situation that motivated R908 is possible:

- a heavy model picks a small GPU as the master;
- a serious backend with more VRAM/RAM becomes its donor;
- the placement fits on paper, but the master and donor have swapped
  performance roles: the bottleneck becomes the coordinator while the strong
  node services the weak one.

Operators need a stable, understandable indicator of node class. In the first
stage it is only shown in the WebUI. After calibration against live
measurements it will guide backend selection: heavier models to higher-level
nodes, lighter models to lower-level nodes. The hard memory check and the
VRAM-first priority from R906 remain: the score never permits overcommit and
never replaces `memfit`.

## 2. What matters for generation: a short study

LLM generation on llama.cpp has two phases with different bottlenecks.

- **Prefill.** Matrix multiplies over all layers. Higher GPU compute and faster
  data delivery increase speed. Long prompts care about the number and
  frequency of compute units, architecture, and memory bus width/frequency.
- **Decode.** Every token reads model weights and the KV cache. This is
  normally memory-bound: memory bandwidth matters more than peak FLOPS. A
  24 GiB VRAM card at 600 GB/s and an 8 GiB card at 448 GB/s are not merely
  "three times more memory"; they are different node classes.
- **Capacity.** VRAM decides what fits locally. RAM is needed for partial
  offload, KV cache, and fallback; it saves a load when VRAM is short, but then
  slower CPU/RPC paths take over.
- **CPU.** It affects prefill during partial offload, prompt processing, and
  service work. CPU threads do not replace a GPU, so CPU weight is lower.
- **Multiple GPUs.** Aggregate memory and parallel compute are higher, but the
  assessment needs homogeneous configuration and correct metric aggregation.
- **RPC and network.** RPC link and PCIe matter for donor placement. They do
  not describe the local potential of one node and are deliberately excluded
  from v2. They belong in placement planning.

Therefore the v2 inputs are VRAM, RAM, memory bandwidth, GPU frequency and
CUDA-core count, and CPU threads. Compute capability is stored as an
architectural input for diagnostics and future calibration. Current
utilization, temperature, and throttling are excluded: the level describes
hardware, not what is running at the moment.

## 3. Available metrics and their source

The score is computed on the balancer side from a `types.BackendMetrics`
snapshot:

| Input | Metric | Source |
|---|---|---|
| VRAM | `gpu.memoryTotal` | agent: nvidia-smi / NVML; llama.cpp: local probe or worker `/api/gpu` |
| RAM | `system.memoryTotal` | agent system metrics |
| GPU clock | `gpu.gpuClockMax`, fallback `gpu.gpuClock` | nvidia-smi `clocks.max.graphics` / NVML `GetMaxClockInfo` |
| Memory clock | `gpu.memClockMax`, fallback `gpu.memClock` | nvidia-smi `clocks.max.memory` / NVML `GetMaxClockInfo` |
| Memory bus width | `gpu.memoryBusWidthBits` | R908: NVML `DeviceGetMemoryBusWidth`; nvidia-smi has no such field |
| GPU count | `gpu.count` | R908: device count from nvidia-smi/NVML; fallback is `gpu.uuids` length or 1 when VRAM is present |
| GPU model | `gpu.model` | R908: nvidia-smi name / NVML `GetName`; shown to the operator |
| CUDA cores | `gpu.cores` | R908 v2: NVML `DeviceGetNumGpuCores`; nvidia-smi does not expose it |
| Compute capability | `gpu.computeCapability` | R908 v2: NVML `GetCudaComputeCapability` / nvidia-smi `compute_cap`; input/diagnostic only |
| CPU | `system.cpu.threadCount`, `coreCount`, `model` | agent system metrics |

R908 adds `model`, `count`, and `memoryBusWidthBits` to `GPUMetrics`. Bus
width is needed because memory clock alone is not comparable across GDDR and
HBM: HBM can run at a lower clock while delivering a multiple of the bandwidth.
An agent built with the `nvml` tag fetches the bus width through NVML even on
the nvidia-smi path. If the bus width is unknown, the memory-speed component
is not estimated; it is not replaced with a guess.

R908.1b: at idle `gpuClock`/`memClock` drop to P8 (on a live RTX 3070 that is
210/405 MHz versus capability 2100/7001), so the potential uses
`gpuClockMax`/`memClockMax`; the current values remain for the monitor and
diagnostics. If an older agent does not report max, the estimate falls back to
current values. NVML library discovery now also covers the WSL path
`/usr/lib/wsl/drivers/*/`: without it NVML did not initialize and bus width
stayed unknown even in an image built with the `nvml` tag. The GPU `cppworker`
image now also builds its embedded agent with `-tags nvml`; previously bus width
was always 0 on a GPU worker.

R908 v2: frequency alone is insufficient. RTX 3070 (2100 MHz) and RTX 5060
Laptop (3090 MHz) both hit the 12-point ceiling of `gpu_compute`, despite
different CUDA-core counts. The component now uses `GPUCores * GPUClockMax`,
converted to an effective frequency through a reference of 6144 cores; when
`gpu.cores` is absent (older agent), it falls back to frequency alone.
`computeCapability` is stored but is not scored yet. NVML
`GetNumGpuCores` returned `NOT_SUPPORTED` on the live RTX 3070/WSL, so known
models (RTX 3070, RTX 5060 Laptop, A10/A100) get a small fallback table;
unknown models fall back to frequency.

The formula produces a derived `types.BackendPotential`:

```json
{
  "version": "v2-provisional",
  "known": true,
  "provisional": true,
  "score": 64.8,
  "level": "A",
  "confidence": 1,
  "components": [
    {"key": "vram", "max": 40, "points": 25.8, "known": true, "value": 24, "unit": "GiB"},
    {"key": "ram", "max": 15, "points": 9, "known": true, "value": 64, "unit": "GiB"},
    {"key": "memory_speed", "max": 20, "points": 12, "known": true, "value": 600, "unit": "GB/s"},
    {"key": "gpu_compute", "max": 15, "points": 12, "known": true, "value": 2542.5, "unit": "MHz-eq"},
    {"key": "cpu", "max": 10, "points": 6, "known": true, "value": 32, "unit": "threads"}
  ],
  "inputs": {
    "vramTotalMB": 24576,
    "ramTotalMB": 65536,
    "gpuModel": "NVIDIA A10",
    "gpuCount": 1,
    "gpuClockMHz": 1695,
    "gpuClockCurrentMHz": 1695,
    "gpuCores": 9216,
    "computeCapability": "8.6",
    "gpuComputeMHz": 2542.5,
    "memClockMHz": 6250,
    "memClockCurrentMHz": 6250,
    "memoryBusWidthBits": 384,
    "memoryBandwidthGBs": 600,
    "cpuThreads": 32
  }
}
```

## 4. v2 formula

The score is additive with a maximum of 100 points. Capacity and bandwidth use
a logarithmic scale: the difference between 8 and 24 GiB matters more than
between 48 and 64 GiB, and "64 times more" must not become "64 times better".

| Component | Weight | Normalization |
|---|---|---|
| VRAM | 40 | `40 * log2(VRAM_GiB / 4) / log2(64 / 4)`, clamped to 0..40 |
| RAM | 15 | `15 * log2(RAM_GiB / 8) / log2(256 / 8)`, clamped to 0..15 |
| Memory speed | 20 | `20 * log2(BW_GBs / 100) / log2(2000 / 100)`, clamped to 0..20 |
| GPU | 15 | `12 * (GPU_eff_MHz - 700) / (1800 - 700)`, where `GPU_eff = GPUCores * GPUClockMax / 6144`; clamped to 0..12, plus up to 3 points for multiple GPUs |
| CPU | 10 | `10 * log2(threads / 4) / log2(128 / 4)`, clamped to 0..10 |

Formula details:

- **BW_GBs** = `MemClockMax_MHz * 2 * MemoryBusWidth_bits / 8 / 1000 * GPUCount`
  (if `memClockMax` is absent, the current `memClock` is used).
  The factor of 2 accounts for DDR transfers; for homogeneous cards aggregate
  bandwidth is multiplied by GPU count. When bus width is unknown, the component
  gets `known=false` and 0 points.
- **GPUCount** comes from `gpu.count`, then from the number of UUIDs, then 1
  when VRAM is present. The multi-GPU frequency bonus is
  `3 * min((count - 1) / 3, 1)`: a small correction, not a FLOPS estimate.
  `GPU_eff` uses `gpuCores` and `gpuClockMax`; if `gpuCores` is missing (older
  agent), `GPU_eff = gpuClockMax` (and current `gpuClock` without max). The
  reference of 6144 cores is a provisional scale, not a physical constant.
  `computeCapability` is stored in `inputs` but is not scored in v2 yet.
- **CPU**: use `threadCount` when positive, otherwise `coreCount`.
- **Score** is the sum of component `points`; each component is rounded to one
  decimal. An unknown component contributes 0 points and does not increase
  `confidence`.
- **Known** means at least one component is known. `known=false` means "no
  data", not "zero potential".
- **Confidence** is the sum of maximum weights of known components divided by
  100. It reflects input completeness, not calibration accuracy.

### Levels

| Level | Score | Meaning for the operator |
|---|---|---|
| `S` | >= 80 | top node: large VRAM/RAM and high bandwidth |
| `A` | >= 55 | strong node: confidently runs large models |
| `B` | >= 40 | medium node: typical models and limited heavy ones |
| `C` | >= 25 | basic node: small models, partial offload |
| `D` | < 25 | minimal node or CPU-only |

Thresholds live in `internal/backendpotential/potential.go` and change with the
formula version. v2 does not use the level for routing.

### Examples

The values below illustrate the formula with a complete set of metrics. Real
scores depend on actual `MemoryTotal`, RAM, clocks, bus width, and GPU count.

| Node (example) | VRAM | RAM | Memory | GPU | CPU | Score | Level |
|---|---:|---:|---:|---:|---:|---:|---|
| A10, 24 GiB, 64 GiB RAM, 9216 cores | 25.8 | 9.0 | 12.0 | 12.0 | 6.0 | 64.8 | A |
| RTX 3070, 8 GiB, 32 GiB RAM, 5888 cores (max clock 2100/7001) | 10.0 | 6.0 | 10.0 | 12.0 | 4.0 | 42.0 | B |
| A100, 80 GiB, 256 GiB RAM, 6912 cores | 40.0 | 15.0 | 18.3 | 9.7 | 8.0 | 91.0 | S |
| CPU-only, 64 GiB RAM, 32 threads | 0 (known) | 9.0 | no data | no data | 6.0 | 15.0 | D |

For an A10 without bus width (an older agent), the memory-speed component is
unknown: `Score = 52.8`, `Confidence = 0.80`, level `B`. This is expected: v2
does not replace HBM/GDDR-specific bandwidth with a common guess. After the
agent update the bus width appears and the same node receives full points.

## 5. Boundaries and deliberate v2 limitations

1. **Local hardware only.** RPC memory and donors are not part of the score.
   Otherwise a weak master with a strong donor would get a high level and
   attract heavy models. Each donor has its own evaluation.
2. **Not a measured benchmark.** This is a calculation from hardware parameters,
   not a benchmark. GPU clock is not FLOPS; CPU threads are not inference speed.
   After calibration, coefficients must be based on live measurements.
3. **Bandwidth is a theoretical peak.** `MemClock * 2 * bus / 8` gives
   nameplate bandwidth, not achieved bandwidth on a specific model. Real
   bandwidth depends on architecture, ECC, load, and memory access patterns.
4. **Multiple GPUs.** R908.1 sums `memoryTotal/used/free` across all GPUs in the
   nvidia-smi and NVML paths. Bus width, clocks, model, temperature, and power
   still come from the first GPU and are multiplied by `gpu.count`, so a
   heterogeneous configuration remains approximate; v2 exposes this through
   `inputs.gpuCount` and `confidence`.
5. **RAM speed is not measured.** System RAM counts by capacity only.
6. **CPU by threads only.** The CPU model is shown in `inputs.cpuModel`, but its
   class does not affect the score. A future version may add a CPU performance
   table and/or a prefill measurement.
7. **Runtime state is excluded.** Utilization, temperature, throttling, PState,
   and memory load deliberately do not affect the level. They are already in
   the metrics and are used by other mechanisms.
8. **Bus width and model need an updated agent.** The agent image must be built
   with `-tags nvml`; otherwise `memoryBusWidthBits` stays 0. That is missing
   input data, not a formula bug: look at `confidence` and the WebUI hints.
9. **GPU cores and architecture are incomplete too.** `gpu.cores` comes from
   NVML, or from a known-model table when that API returns `NOT_SUPPORTED`;
   v2 stores `computeCapability` but does not weight it. `cores * clock / 6144`
   is a provisional proxy: it knows nothing about tensor cores, issue width, or
   real efficiency. Therefore v2 remains `provisional`, and `soft`/`on` are not
   enabled without separate calibration.

## 6. WebUI

R908 shows the level in three places:

- **Backends page:** a compact badge next to the ID (score ring + level letter).
  In the expanded row, a `Backend potential` card shows a large gauge, Score,
  Confidence, a GPU/CPU caption, and per-component bars with `points / max`.
  An unknown component is explicitly marked "n/a".
- **Dashboard:** the same compact badge in the backend table.
- **Monitor:** the badge in the first table column.

The badge tooltip contains the level, score, confidence, and component
breakdown. Level colors: S is warm gold, A accent, B green, C muted, D red. The
markup and styles live in `webui/js/modules/backend-potential.js` and
`webui/css/backend-potential.css`. Numbers in the ring and bar widths come from
the API, not from a local recalculation, so WebUI and API always show the same
value.

The `potential` field is present in:

- every element of `backends` in `GET /api/v1/cluster`;
- `GET /api/v1/backends` (for records with metrics);
- `GET /api/v1/backends/{id}` (through cluster state).

### 6.1. R908.1/R908.2: measurements and shadow recommendation

**R908.1 — calibration data.**

- `throughput_ema.go` still exposes the per-backend aggregate
  (`PrefillTpsEma`/`DecodeTpsEma`) and now also stores slices by
  `(backend, model, requested context)`. The number of slices is capped at 1024
  keys so arbitrary `num_ctx` values cannot grow memory without bound; beyond
  the cap only the per-backend aggregate is updated.
- `GET /api/v1/admin/throughput` returns these samples (EMA, observation counts,
  backend/model/context). It is read-only calibration material and uses the same
  authentication as other admin endpoints.
- GPU memory bus width, clocks, and model still come from the first GPU, but VRAM
  is summed across all cards in the nvidia-smi/NVML paths.
- R908.1b: the Score uses capability clocks `gpuClockMax`/`memClockMax`, not
  current P8 values; `inputs` expose both. NVML is also searched in the WSL
  path, otherwise bus width stayed unknown on Docker Desktop/WSL.
- R908.1c: the prefill boundary `firstDeltaTime` is transferred into the
  throughput window. Before, the streaming path passed a window without
  `FirstDelta`, so `decodeTps` was always 0 and `prefillTps` included generation
  time.
- Samples do not affect backend selection.

**R908.2 — shadow and soft.**

- The pure `internal/backendplacement` package takes the model burden (weights +
  KV from the profile/catalog) and the potential of already-allowed candidates.
  A light model prefers lower potential, a heavy one higher, a medium one the
  median.
- Flag `LB_POTENTIAL_PLACEMENT`: `off` (default), `shadow`, `soft`, or `on`. In
  shadow the recommendation is compared with the actual choice and logged on a
  transition; **the actual choice does not change**. In soft the recommendation
  is a **tie-breaker** only among candidates with the same primary score
  (stage 3b) or the same loadRatio+score (stage 3c); hard filters and priority
  of already-allowed nodes do not change.
- `on` (R909) applies the potential recommendation among **all** candidates
  that already passed the hard checks; it may change the choice even when the
  primary score differed. A light model goes to the weaker node, a heavy one to
  the stronger node, a medium one to the median. Choice changes are logged.
- Shadow/soft/on are wired into two cold-load paths: choosing a free node for
  load (stage 3b) and cold start by a file on disk (stage 3c). P1/P2 (already
  loaded/warming model) is not touched.
- The v2 scale and active `soft`/`on` require separate live acceptance: on the
  R908 v2 set the Score order matched decode in 5/6 groups (Qwen3-4B ctx 1024
  is a mismatch), and prefill is noisier. Enabling `on` in production should
  wait for a decision on this mismatch.
- **Calibration decision (2026-12-17):** the two-node v2 set is closed for the
  current stand. In group Qwen3-4B ctx 1024 the Score order put the local node
  first (37.1 vs 32.7) while decode did the opposite (61.1 vs 65.4 TPS); with
  only two nodes, any rank correlation of ±1 is arithmetic rather than proof,
  and prefill remains noisier than decode. `LB_POTENTIAL_PLACEMENT=soft` stays
  active as the safe tie-breaker; `on` remains disabled until independent data
  from a third node or the second stand exists. No coefficients are changed.
  The unknown-geometry fallback, placementPolicy HTTP semantics and the
  partial-offload live run are closed as recorded in the R909 closeout plan.

## 7. Next steps: calibration and placement

This section records the plan; R908 does not enable any of it in routing.

For a first analysis, `scripts/calibrate_backend_potential.py` joins
`/api/v1/cluster` and `/api/v1/admin/throughput`, prints Score-vs-decode/prefill
tables, reports Spearman rank correlation for each `(model, context)` pair, and
correlates individual components (`vram`, `ram`, `memory_speed`, `gpu_compute`,
`cpu`) with TPS. A frozen component (identical `points` across nodes) is marked
separately: that is how v1 exposed `gpu_compute` at its 12-point ceiling; v2
adds GPU cores and removes that ceiling. With two nodes any ±1 correlation is
arithmetic, not proof; the tool shows material and does not change
coefficients.

```powershell
python scripts/calibrate_backend_potential.py `
  --cluster artifacts/cluster.json `
  --throughput artifacts/throughput.json
```

1. **Collect measurements (R908.1: mechanism exists, data is still needed).**
   `GET /api/v1/admin/throughput` already returns slices by
   `(backend, model, context)` with EMA and observation counts. Accumulate data
   across quantizations, contexts, slot counts, and GPU counts, then verify that
   the samples do not mix different load regimes.
2. **Calibrate coefficients.** Choose weights and scales so the predicted Score
   ranks nodes close to measured decode/prefill. Remember that decode is
   memory-bandwidth-bound, while prefill benefits more from GPU compute.
3. **Account for the model.** R908.2 already computes model burden for shadow
   (weights + KV from profile/catalog); enforcement still needs checks for other
   factors (slots, concurrent requests, peak regimes). Place heavy models on
   higher-level nodes and light models on lower-level nodes, but only among
   nodes that pass the hard `memfit` check from R906.
4. **Master and donor.** For RPC placement, do not pick a master that is
   noticeably weaker than its donor. A candidate policy rule: the master's
   level must not be below the donor's level; on ties prefer higher
   bandwidth/Score. This is a future scheduler policy, not R908 behavior.
5. **Keep existing guarantees.** Explicit `numGpuLayers` and `Pinned` profiles
   are not recalculated. R906 priority VRAM -> local RAM -> donor RAM remains.
   The score can only be a preference/tie-breaker.
6. **Roll out gradually.** Shadow and soft are implemented (R908.2:
   `off|shadow|soft`; soft is only a tie-breaker among equal candidates). The
   next step is `on` after v2 is validated on live data. A kill switch must
   restore previous routing.
7. **Verify.** Stand scenarios: A10 + small card, A10 + RTX 3070, A10 with a
   strong donor, CPU-only, an older agent without bus width. Check that a heavy
   model never lands on a lower-level node and that a donor does not become
   "stronger" than the master.

## 8. Verification

```powershell
go test ./internal/backendpotential ./internal/backendplacement
go test -tags llama_stub ./internal/agent
go test -tags llama_stub ./internal/balancer ./internal/api
node webui/tests/backend-potential-r908.test.js
node scripts/run-webui-tests.js
```

Key tests:

- `internal/backendpotential/potential_test.go` - A10/3070/A100 examples,
  unknown bus width, CPU-only, empty snapshot, level boundaries;
- `internal/agent/collector_gpu_test.go` and `gpu_merge_test.go` - GPU model,
  preservation of the new fields during metric merge, and multi-GPU VRAM sum;
- `internal/backendplacement/placement_test.go` - node choice for
  light/medium/heavy models, fit/confidence filters;
- `internal/balancer/potential_placement_r908_test.go` - throughput slices,
  flag, and unchanged choice in shadow, including both cold-load paths;
- `internal/api/handlers_throughput_r908_test.go` - contract of
  `GET /api/v1/admin/throughput`;
- `webui/tests/backend-potential-r908.test.js` - badge, card, unknown data, and
  escaping.

## 9. Open questions for the next version

- How to compute bandwidth/clocks for heterogeneous multi-GPU: VRAM is now
  summed across cards, but bus width and clocks still come from the first one.
- Whether PCIe and network belong in the node level or only in placement.
- How to calibrate Score from live measurements without leaking current load
  into the node's "nameplate" level.
- How to show the level in the model card and load recommendations.
- Whether image/media backends need a separate evaluation (the formula is
  shared now, but their load profiles differ).
