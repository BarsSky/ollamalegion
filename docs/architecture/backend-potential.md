# Backend potential and level (R908)

> **Version:** 1.0 (2026-12-16)
> **Status:** v1 - provisional score, WebUI display only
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
  from v1. They belong in placement planning.

Therefore the v1 inputs are VRAM, RAM, memory bandwidth, GPU frequency/count,
and CPU threads. Current utilization, temperature, and throttling are excluded:
the level describes hardware, not what is running at the moment.

## 3. Available metrics and their source

The score is computed on the balancer side from a `types.BackendMetrics`
snapshot:

| Input | Metric | Source |
|---|---|---|
| VRAM | `gpu.memoryTotal` | agent: nvidia-smi / NVML; llama.cpp: local probe or worker `/api/gpu` |
| RAM | `system.memoryTotal` | agent system metrics |
| GPU clock | `gpu.gpuClock` | nvidia-smi / NVML |
| Memory clock | `gpu.memClock` | nvidia-smi / NVML |
| Memory bus width | `gpu.memoryBusWidthBits` | R908: NVML `DeviceGetMemoryBusWidth`; nvidia-smi has no such field |
| GPU count | `gpu.count` | R908: device count from nvidia-smi/NVML; fallback is `gpu.uuids` length or 1 when VRAM is present |
| GPU model | `gpu.model` | R908: nvidia-smi name / NVML `GetName`; shown to the operator |
| CPU | `system.cpu.threadCount`, `coreCount`, `model` | agent system metrics |

R908 adds `model`, `count`, and `memoryBusWidthBits` to `GPUMetrics`. Bus
width is needed because memory clock alone is not comparable across GDDR and
HBM: HBM can run at a lower clock while delivering a multiple of the bandwidth.
An agent built with the `nvml` tag fetches the bus width through NVML even on
the nvidia-smi path. If the bus width is unknown, the memory-speed component
is not estimated; it is not replaced with a guess.

The formula produces a derived `types.BackendPotential`:

```json
{
  "version": "v1-provisional",
  "known": true,
  "provisional": true,
  "score": 63.7,
  "level": "A",
  "confidence": 1,
  "components": [
    {"key": "vram", "max": 40, "points": 25.8, "known": true, "value": 24, "unit": "GiB"},
    {"key": "ram", "max": 15, "points": 9, "known": true, "value": 64, "unit": "GiB"},
    {"key": "memory_speed", "max": 20, "points": 12, "known": true, "value": 600, "unit": "GB/s"},
    {"key": "gpu_compute", "max": 15, "points": 10.9, "known": true, "value": 1695, "unit": "MHz"},
    {"key": "cpu", "max": 10, "points": 6, "known": true, "value": 32, "unit": "threads"}
  ],
  "inputs": {
    "vramTotalMB": 24576,
    "ramTotalMB": 65536,
    "gpuModel": "NVIDIA A10",
    "gpuCount": 1,
    "gpuClockMHz": 1695,
    "memClockMHz": 6250,
    "memoryBusWidthBits": 384,
    "memoryBandwidthGBs": 600,
    "cpuThreads": 32
  }
}
```

## 4. v1 formula

The score is additive with a maximum of 100 points. Capacity and bandwidth use
a logarithmic scale: the difference between 8 and 24 GiB matters more than
between 48 and 64 GiB, and "64 times more" must not become "64 times better".

| Component | Weight | Normalization |
|---|---|---|
| VRAM | 40 | `40 * log2(VRAM_GiB / 4) / log2(64 / 4)`, clamped to 0..40 |
| RAM | 15 | `15 * log2(RAM_GiB / 8) / log2(256 / 8)`, clamped to 0..15 |
| Memory speed | 20 | `20 * log2(BW_GBs / 100) / log2(2000 / 100)`, clamped to 0..20 |
| GPU | 15 | `12 * (GPU_MHz - 700) / (1800 - 700)`, clamped to 0..12, plus up to 3 points for multiple GPUs |
| CPU | 10 | `10 * log2(threads / 4) / log2(128 / 4)`, clamped to 0..10 |

Formula details:

- **BW_GBs** = `MemClock_MHz * 2 * MemoryBusWidth_bits / 8 / 1000 * GPUCount`.
  The factor of 2 accounts for DDR transfers; for homogeneous cards aggregate
  bandwidth is multiplied by GPU count. When bus width is unknown, the component
  gets `known=false` and 0 points.
- **GPUCount** comes from `gpu.count`, then from the number of UUIDs, then 1
  when VRAM is present. The multi-GPU frequency bonus is
  `3 * min((count - 1) / 3, 1)`: a small correction, not a FLOPS estimate.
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
formula version. v1 does not use the level for routing.

### Examples

The values below illustrate the formula with a complete set of metrics. Real
scores depend on actual `MemoryTotal`, RAM, clocks, bus width, and GPU count.

| Node (example) | VRAM | RAM | Memory | GPU | CPU | Score | Level |
|---|---:|---:|---:|---:|---:|---:|---|
| A10, 24 GiB, 64 GiB RAM | 25.8 | 9.0 | 12.0 | 10.9 | 6.0 | 63.7 | A |
| RTX 3070, 8 GiB, 32 GiB RAM | 10.0 | 6.0 | 10.0 | 11.5 | 4.0 | 41.5 | B |
| A100, 80 GiB, 256 GiB RAM | 40.0 | 15.0 | 18.3 | 7.7 | 8.0 | 89.0 | S |
| CPU-only, 64 GiB RAM, 32 threads | 0 (known) | 9.0 | no data | no data | 6.0 | 15.0 | D |

For an A10 without bus width (an older agent), the memory-speed component is
unknown: `Score = 51.7`, `Confidence = 0.80`, level `B`. This is expected: v1
does not replace HBM/GDDR-specific bandwidth with a common guess. After the
agent update the bus width appears and the same node receives full points.

## 5. Boundaries and deliberate v1 limitations

1. **Local hardware only.** RPC memory and donors are not part of the score.
   Otherwise a weak master with a strong donor would get a high level and
   attract heavy models. Each donor has its own evaluation.
2. **Not a measured benchmark.** This is a calculation from hardware parameters,
   not a benchmark. GPU clock is not FLOPS; CPU threads are not inference speed.
   After calibration, coefficients must be based on live measurements.
3. **Bandwidth is a theoretical peak.** `MemClock * 2 * bus / 8` gives
   nameplate bandwidth, not achieved bandwidth on a specific model. Real
   bandwidth depends on architecture, ECC, load, and memory access patterns.
4. **Multiple GPUs.** Homogeneous configuration is assumed: bus width and clock
   come from the first GPU and are multiplied by `gpu.count`. `gpu.memoryTotal`
   is used as received; if a specific metrics path reports only the first
   card's memory, the VRAM component is underestimated. Separate per-GPU memory
   aggregation is left for the next phase; v1 exposes this through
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

## 7. Next steps: calibration and placement

This section records the plan; R908 does not enable any of it in routing.

1. **Collect measurements.** Use `prefillTpsEma`/`decodeTpsEma` and actual loads
   by model, quantization, and context. Store the measurement context: model,
   weight size, KV, slot count, GPU count.
2. **Calibrate coefficients.** Choose weights and scales so the predicted Score
   ranks nodes close to measured decode/prefill. Remember that decode is
   memory-bandwidth-bound, while prefill benefits more from GPU compute.
3. **Account for the model.** Introduce a "model burden" for a specific load:
   weights + KV + buffers + context. Place heavy models on higher-level nodes
   and light models on lower-level nodes, but only among nodes that pass the
   hard `memfit` check from R906.
4. **Master and donor.** For RPC placement, do not pick a master that is
   noticeably weaker than its donor. A candidate policy rule: the master's
   level must not be below the donor's level; on ties prefer higher
   bandwidth/Score. This is a future scheduler policy, not R908 behavior.
5. **Keep existing guarantees.** Explicit `numGpuLayers` and `Pinned` profiles
   are not recalculated. R906 priority VRAM -> local RAM -> donor RAM remains.
   The score can only be a preference/tie-breaker.
6. **Roll out gradually.** Start in shadow mode (compare recommendations with
   current choice), then a flag, then enforcement. A kill switch must restore
   previous routing.
7. **Verify.** Stand scenarios: A10 + small card, A10 + RTX 3070, A10 with a
   strong donor, CPU-only, an older agent without bus width. Check that a heavy
   model never lands on a lower-level node and that a donor does not become
   "stronger" than the master.

## 8. Verification

```powershell
go test ./internal/backendpotential
go test -tags llama_stub ./internal/agent
go test -tags llama_stub ./internal/balancer ./internal/api
node webui/tests/backend-potential-r908.test.js
node scripts/run-webui-tests.js
```

Key tests:

- `internal/backendpotential/potential_test.go` - A10/3070/A100 examples,
  unknown bus width, CPU-only, empty snapshot, level boundaries;
- `internal/agent/collector_gpu_test.go` and `gpu_merge_test.go` - GPU model and
  preservation of the new fields during metric merge;
- `webui/tests/backend-potential-r908.test.js` - badge, card, unknown data, and
  escaping.

## 9. Open questions for the next version

- How to aggregate VRAM/RAM and bandwidth for heterogeneous multi-GPU.
- Whether PCIe and network belong in the node level or only in placement.
- How to calibrate Score from live measurements without leaking current load
  into the node's "nameplate" level.
- How to show the level in the model card and load recommendations.
- Whether image/media backends need a separate evaluation (the formula is
  shared now, but their load profiles differ).
