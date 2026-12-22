# LayoutPlan: an independent memory-class and tensor-split planner

> **Version:** 1.0 (2026-12-17)
> **Applies to:** cppworker, `internal/layoutplan`, R906/R906.1
> **Related:** [`layer-sharding.md`](layer-sharding.md),
> [`parallelism.md`](parallelism.md),
> [`backend-potential.md`](backend-potential.md),
> [`../plans/2026-12-16-vram-first-tiered-allocation.ru.md`](../plans/2026-12-16-vram-first-tiered-allocation.ru.md)

## 1. Why this layer exists

R906 already computes a tiered plan: VRAM first (local and RPC GPU), then local
RAM, then RPC donor RAM. `internal/memfit` decides how many offload units go to
each class.

A separate concern is converting that decision into **per-device fractions**
for llama.cpp's `tensor_split`, while ensuring that:

* RPC CPU/RAM is never mistaken for a GPU device;
* device order matches the order the C bridge will see;
* the logic can be tested without a live GPU, RPC peer or HTTP endpoint;
* the new and old calculations can be compared without changing the balancer,
  profiles, queues or R908 workflows.

`internal/layoutplan` is that independent package. It knows nothing about
`cppbackend`, `bridge`, the logger, HTTP or `GPUManager`, and it never decides
whether a model fits. It only maps already-decided `memfit` units to devices.

## 2. Data flow

```text
GGUF geometry (scanner / header / lazy resolver)
                  │
                  ▼
        memfit.Evaluate(...)
                  │ Verdict: VRAMGPULayers, RemoteCPULayers, LocalCPULayers
                  ▼
  layoutplan.FromVerdict(verdict, bridge-order devices)
                  │
                  ▼
  layoutplan.Allocation: ratio + expected units for each device
                  │
                  ▼
     llama.cpp tensor_split
```

The RPC load path uses `layoutplan.Allocate` at the `backend_load.go` boundary,
with the **actual** device list after donor filtering. A plan computed earlier
in `checkVRAMForModel` may see more devices than will actually be passed to the
bridge.

## 3. Device classes and formula

| Class | Source | Receives |
|---|---|---|
| `local_gpu` | local `GPUManager` GPUs, free VRAM | VRAM units (`VRAMGPULayers`) |
| `remote_gpu` | RPC devices with `Type != 0` | VRAM units (`VRAMGPULayers`) |
| `remote_ram` | RPC devices with `Type == 0` | only `RemoteCPULayers` (RAM fallback) |

Local RAM is not a `tensor_split` device: layers left on the master CPU are
not part of `n_gpu_layers`. `LocalCPULayers` remains in the verdict and
diagnostics, but gets no tensor-split fraction.

For `VRAMGPULayers = V` and `RemoteCPULayers = R`:

* the GPU class receives `V / (V + R)`;
* the RPC CPU/RAM class receives `R / (V + R)`;
* inside a class, each device's fraction is proportional to its free memory;
* if all free-memory values are zero, the class is split equally;
* all device fractions sum to `1`.

This is what prevents the original defect: 191 GiB of RPC RAM no longer enters
the common denominator of the GPU class.

## 4. Geometry acquisition

Without complete geometry, `memfit` returns `StageUnknown` and the R906 branch
is not enabled. The diagnostic archive showed:

```text
R900: load plan skipped ... model catalog has no nLayers geometry
tensor split calculated (local + RPC) ... rpcGPUs=6 totalFreeMB=246251
```

Three geometry-loss sources were fixed:

1. **GGUF scalar types.** `ReadGGUFHeader` now reads `int8`, `uint16`,
   `int16` and `float64` in addition to the previously supported scalars.
   Any such scalar used to return `unsupported GGUF metadata type` and lose the
   whole header (`TestR9061_GGUFHeaderSupportsAllScalarTypes`).
2. **Split GGUF.** `mergeSplitGGUFModels` preserves the first shard's geometry
   when building the inventory entry, instead of dropping it.
3. **Lazy loading.** `GetModelMeta` reads the header when `NKvHeads` is
   missing, not only when `NLayers/NEmbd/NHeads/KeyLength` are missing. Header
   read failures are now logged.

If geometry is still unknown (for example an unknown `general.architecture` or
a corrupt header), after R1095 loading **does not pass AUTO `-2` to the C
bridge**: for `GPULayers=-2` or local-only planning it returns a structured
`unknown_geometry_no_local_fit`/`load_plan_unresolved` error with
`n_layers/n_heads/n_kv_heads/n_embd/kv_layers/kv_head_dim`. An explicit
operator value (`0`, positive, `-1`) keeps the legacy path, but R909 still
drops RPC nodes, so remote RAM without RPC is never counted. The local fallback
rules are in the [R1095 plan](../plans/2026-12-22-load-fallback-geometry-r1095.ru.md).
R1095 also parses `nemotron_h`, `nemotron_h_moe`, and `muse-glimmer`: Nemotron
KV is counted only on attention layers (`head_count_kv` array), Muse uses an SWA
plan from `sliding_window`/pattern period. These families no longer reach
`StageUnknown` before load.

## 5. Enabling and rolling back

The package is always available. cppworker behavior is controlled by
`CPPWORKER_LAYOUT_PLAN`:

| Value | Behavior |
|---|---|
| `auto` (default) | if `TierPlanSet` and a plan is available, RPC tensor split uses `layoutplan.Allocate` |
| `shadow` | builds and logs the plan, but keeps the legacy tensor split |
| `legacy` / `off` | does not use the new planner |

An unknown value does not fail: it selects `auto` and logs a warning. API,
profiles, request schema, balancer routing and R908 potential are unchanged.

Example for a stand:

```powershell
# observe the new plan while keeping the old layout
CPPWORKER_LAYOUT_PLAN=shadow

# full rollback
CPPWORKER_LAYOUT_PLAN=off
```

### A10 stand checklist

1. Run cppworker with image `gpu-r906.2`; the default is `CPPWORKER_LAYOUT_PLAN=auto`.
2. Load Qwen4 with the same profile (`parallel=2`, total context 262144).
3. The worker log must contain `R906 layout plan` with `remote_ram_units=0`,
   `ratio_sum=1`, and a `tensorSplit` where the GPU class receives the whole
   plan. No `R906 geometry unavailable` warning should appear.
4. In `/api/models`, local `CUDA0` must get more than 4 layers (the incident
   archive had 4 local + 38 RPC), and free A10 VRAM must decrease by the
   model/quantized-KV amount.
5. If behavior diverges, set `CPPWORKER_LAYOUT_PLAN=shadow` and attach the
   `R906 layout plan` / `R906 layout plan shadow` logs; shadow keeps the
   layout unchanged and is safe for comparison.

## 6. Scenario test and benchmark

`internal/layoutplan` needs no GPU. `scenarios_test.go` covers stands from one
small card to a cluster with 12 GPUs and multiple RPC RAM nodes:

* `small_single_gpu` — 1 GPU, 32 GiB RAM;
* `small_rpc_gpu` — local and RPC GPUs plus RPC RAM;
* `qwen4_like` — the incident profile: Qwen4, `parallel=2`, 262144 context,
  one local GPU, three RPC GPUs and 191 GiB RPC RAM;
* `hybrid_ram` — the model does not fit VRAM but fits local RAM;
* `medium_stand` — three GPUs and RPC RAM;
* `giant_cluster` — 4 local + 8 RPC GPUs with large RAM nodes;
* `giant_shortage` — the same cluster, but the model exceeds VRAM and local RAM.

Run:

```powershell
go test -tags llama_stub ./internal/layoutplan -run TestLayoutPlanScenarios -v
go test ./internal/layoutplan -run '^$' -bench BenchmarkLayoutPlanScenarios -benchtime=1x -v
```

Quality metrics from the current run (all scenarios: `ratio_sum=1.0`,
`violations=0`):

| Scenario | Stage | VRAM units | Local RAM | Remote RAM | VRAM fill |
|---|---|---:|---:|---:|---:|
| small_single_gpu | exact_fit | 33 | 0 | 0 | 56.6% |
| small_rpc_gpu | exact_fit | 41 | 0 | 0 | 79.2% |
| qwen4_like | exact_fit | 41 | 0 | 0 | 67.5% |
| hybrid_ram | partial_offload | 25 | 25 | 15 | 98.8% |
| medium_stand | exact_fit | 81 | 0 | 0 | 85.2% |
| giant_cluster | exact_fit | 129 | 0 | 0 | 41.9% |
| giant_shortage | partial_offload | 82 | 43 | 4 | 99.5% |

Benchmark metrics: `vram_units`, `local_ram_units`, `remote_ram_units`,
`vram_fill_pct`, `local_ram_fill_pct`, `remote_ram_fill_pct`,
`gpu_class_pct`, `remote_ram_class_pct`, `gpu_balance_err`, `ratio_sum`,
`violations`. `ns/op` measures calculation cost only; layout quality is judged
by the listed metrics, not by speed.

The end-to-end test `TestR9062_CheckVRAMBuildsTierPlanFromSplitGeometry` covers
a split-GGUF Qwen4 with `uint16/int8/int16` metadata through
`checkVRAMForModel`: the plan must set `TierPlanSet` and stay VRAM-first with
zero remote RAM.

## 7. Deliberately unchanged

* R906.1 `placementPolicy` and `require_full_vram`.
* R908 potential and node selection — a separate contour.
* Balancer, model profiles, API and WebUI contracts.
* Parallel slots (`RuntimeModelSlots`, `maxConcurrentRequests`) — a separate
  capacity setting.
* With unknown geometry, the legacy RPC fallback is no longer a path for AUTO
  `-2`: after R1095 it is fail-closed (see section 4). Explicit operator layer
  values stay explicit; R909 still removes RPC.
