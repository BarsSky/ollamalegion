# R892 — stand performance: plan, measurements, decisions

Status: **in progress** (2026-12-2026). This is a tracking document: it records
questions, measurements, and decisions, not a finished optimization.

## Goal

Separate the Cline step latency into prefill, generation, RPC/placement,
idle-load, and client-side compaction, then optimize the dominant term.

## E0: context boundary and token estimate (new)

Balancer uses an exact tokenizer (R473); Cline uses its own estimate. On
2026-12-12 request `req706b011c`: Cline estimated ~62 993 tokens, exact prompt
32 404, client window 32 768, required 33 024 → balancer returned 413
`client_context_window_exceeded` before prefill. This is a compaction/context
failure source, separate from generation speed.

## Open questions

1. How much of a 27k-token request is prefill vs generation?
2. Does prefix reuse ever work on hybrid qwen35?
3. Is the 29-layer RPC arm the generation bottleneck?
4. How much does the near-limit 32k context cost?
5. How much does idle unload add?
6. Which Cline compaction/counter effects are client-side only?

## Baseline measurements

| Metric | Value |
|---|---|
| Placement | 65/65: CUDA0=36, RPC0=29, CPU=0 |
| VRAM | 6.7 / 8.2 GB |
| GPU util | 0–25% samples |
| Worker CPU | ~30% |
| Warm generation | 8.36 tok/s |
| Prompt eval, 21 tokens | 11.1 s |
| Cline request | 27 362 prompt / 84 output / 336 389 ms |
| Average request | 127 869 ms |
| `tokenLatencyMs` | 1 379 ms (includes prefill) |
| Idle reload | 70 982 ms |

## Experiments

- **E1 (deployed):** `prompt_eval_*`, `eval_*`, `load_ms`, `total_ms`,
  `generation_tps`, `prefill_share_pct` are in the R889 trace/summary on the
  tools path. Live echo request: 282 prompt / 17 927 ms prefill, 24 tokens /
  5 283 ms eval (4.54 tok/s), prefill share 77%.
- **E2 (partial live data):** `scripts/perf_stand_r892.ps1` measured
  66/1592/6319/12620/18922-token prompts: prefill 12.3/14.1–27.4/75.3/
  141.9/230.0 s, i.e. ~82–89 tok/s for long prompts. Clean generation is
  **4.93 tok/s** (77 tokens / 15.6 s); the 8.36 number came from a 4-token
  sample.
- **E3 (first data):** RPC vs local layers. `/api/v1/backends` reports donor
  RPC link **50 Mbps**, main GPU 9%, donor GPU 0%, 29 RPC layers. Manual
  8 MiB probes (`scripts/perf_rpc_link_r892.ps1`): Windows host → donor
  396 Mbps, balancer/cppworker containers → donor 56/75 Mbps, host-network
  container 53 Mbps. A temporary Windows TCP proxy gave host→proxy→donor
  404 Mbps but container→host.docker.internal→donor only 64 Mbps; a direct
  host HTTP test gave 588–601 Mbps locally but 44–58 Mbps from the cppworker
  container. The cap is container↔Windows-host (Docker/WSL2), not the LAN.
  The real RPC path is ~50–75 Mbps;
  RPC is a strong generation bottleneck candidate, separate from prefill.
  Practical test: `/api/models/load` with `tensorSplit:[0.65,0.35]` gave
  43 CUDA / 22 RPC (65/65, VRAM 87%). At 6 333 prompt prefill improved
  75.3→59.7 s, but at 18 936 it was 230.0→234.7 s and generation
  4.93→4.41 tok/s. Not consistent, VRAM headroom 1.05 GB; baseline 36/29
  restored. No stable win from simply moving layers.
- **E4 (live, partial):** same 8 212-token prompt: prefill 95.5 s → 65.0 s →
  66.7 s (31% faster but not full reuse). Prefix state is not a magic fix.
- **E5 (verified):** `.env` sets `CPPWORKER_IDLE_UNLOAD_MINUTES=120` (was
  10). After ~11 min idle the model stayed loaded; a short request paid
  `load_duration=11 058 805 ns` (~11 ms) instead of 70 982 ms.
- **E6 (script ready):** `scripts/perf_traces_r892.ps1` exports R889 traces.
  First post-reset sample: prompt 3 983 → 15 724 tokens over 9 continuation
  steps; task active, no guard/terminal. Preliminary estimates (assuming
  8.36 tok/s): prefill is 73–97% of elapsed even at 6–16k prompt.

## Decision rules

- Prefill > 70% → optimize prompt/history, not GPU.
- Generation < 5 tok/s with GPU < 50% → investigate RPC/placement.
- `load_duration` > 10 s in an active session → keep-alive/idle policy.
- Cline compaction issues → client layer, tracked separately.
- Exact prompt near 30k → shorten history first; otherwise a 413/compaction
  loop follows; do not trust Cline's estimate.

## Bottleneck conclusion

1. **Context prefill** dominates long requests: 6 319/12 620/18 922 tokens
   cost 75.3/141.9/230.0 s (~82–89 tok/s); 27k ≈ 5.5 min.
2. **Generation** is ~4.9 tok/s (77 tokens / 15.6 s).
3. Fixed per-request overhead is ~12 s even for a 30-token prompt.
4. **RPC path** is 53–75 Mbps from containers; GPUs idle (9%/0%).
5. Prefix reuse is partial: 8 212 tokens 95.5 → 65.0/66.7 s (−31%).

Practical order: shrink prompt/history first, then reduce RPC layers/network.
4.9 tok/s generation and 82–89 tok/s prefill are the current physics of this
layout, not "the model is slow" in the abstract.

## Final state

On 2026-12-13 `gpu-r893-local` is deployed; model 65/65 (CUDA 36 / RPC 29),
`CPPWORKER_IDLE_UNLOAD_MINUTES=120`. E1 is verified on tools and non-tools
paths; E2/E4/E5 were measured. The 43/22 split was tested and reverted to
36/29 as inconsistent.

## Decision log

- 2026-12-12: plan fixed; E1 started.
- 2026-12-12: E1 code/test ready; E2/E4/E6 scripts added.
- 2026-12-12: first E6 trace: prompt 3 983 → 15 724 over 9 continuations.
- 2026-12-12: E1 image `gpu-r892-local` built; deploy and live E1/E2/E4
  measurements wait for the active Cline request.
- 2026-12-12: E3 — container-to-donor 53–75 Mbps (Windows host direct
  396 Mbps); 29 RPC layers, GPU 9%/0%; `scripts/perf_rpc_link_r892.ps1`.
- 2026-12-12: E6 — prefill is 73–97% even at 6–16k prompt; exact E1 timings
  wait for deployment. Two bottlenecks: prompt/prefill and the RPC path.
- 2026-12-13: `gpu-r893-local` deployed; E1 live on both paths.
- 2026-12-13: E2 — prefill 82–89 tok/s at 6–19k; generation 4.93 tok/s.
- 2026-12-13: E4 — 8 212 prompt: 95.5 → 65.0/66.7 s (partial reuse).
- 2026-12-13: E5 — idle 120: `load_duration` 11 ms vs 70 982 ms.
- 2026-12-13: E3 — 43/22: 6k prefill 59.7 s (better), 18.9k 234.7 s
  (worse), generation 4.41; baseline 36/29 restored.
