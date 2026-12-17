# R892 — stand performance: plan, measurements, decisions

Status: **complete** (2026-12-13). This is a tracking document: questions,
measurements, and accepted decisions, so that context is not lost between
iterations.

## Goal

Understand what exactly limits the speed of a Cline step on the stand
(`Ternary-Bonsai-2.5-27B-Q2_0`, RTX 3070 8 GB + RPC donor), and bring the
optimization to a measurable result:

- prefill separately;
- generation separately;
- RPC/placement separately;
- idle-load and client compaction separately.

## Initial complaints and questions

1. A Cline step takes minutes with a small visible answer.
2. `tokenLatencyMs` shows ~1.4 s/token — but this is the total request time
   divided by output tokens, that is, mostly prefill.
3. Context is often 27k with a 32k window; Cline compaction triggers around 30k.
4. Model 65/65: 36 layers on `CUDA0`, 29 on the RPC donor; GPU util 0–25%.
5. After an idle pause the first request gets `load_duration` ~70 s.
6. Need to understand where Cline-specific effects are (compaction skipped,
   context counter) and where real model speed is.

## Current measurements (before optimization)

| Metric | Value | Source |
|---|---|---|
| Placement | 65/65: CUDA0=36, RPC0=29, CPU=0 | `/api/info` |
| VRAM | 6.7 / 8.2 GB | `/api/gpu`, nvidia-smi |
| GPU util | 0–25% in samples | nvidia-smi |
| CPU worker | ~30% | docker stats |
| Generation, warm short test | 8.36 tok/s | `/api/chat` response |
| Prompt eval 21 tokens | 11.1 s | `/api/chat` response |
| Cline request | 27 362 prompt / 84 output / 336 389 ms | trace + summary |
| Average duration | 127 869 ms/request | `/api/info` |
| `tokenLatencyMs` | 1 379 ms | `/api/info` (includes prefill) |
| Idle reload | `load_duration` 70 982 ms | `/api/chat` response |

### E0. Window boundary and token estimate (new, important)

The balancer already counts the prompt with an exact tokenizer (R473), while
Cline uses its own estimate. On 2026-12-12 in `req706b011c`:

```text
Cline estimate:      ~62 993
exact prompt:         32 404
client window:        32 768
required + output:    33 024
result:               413 client_context_window_exceeded
```

That is, Cline estimated the prompt almost 2 times larger than the exact value,
but at that moment the prompt was still at the limit: `32 404 + 512 + 64 >
32 768`. The balancer rejected it before prefill. After that the history shrank
to 14–16k.

This is not "slow generation", but a direct source of compaction/skipped/413.
Conclusion: context decisions must be made by the balancer's exact number, not
by the Cline counter.

## Hypotheses in priority order

1. **Context prefill** — the main contribution: 27k tokens with small output.
2. **No prefix reuse** on hybrid qwen35 — every turn is a full prefill.
3. **RPC arm** (29 layers) limits generation; the GPU is underloaded.
4. **Context near the limit** (83%) increases both latency and compaction risk.
5. **Idle unload** adds tens of seconds to the first request.
6. **Client compaction/Cline accounting** confuses the counters, but is not
   itself the cause of slow generation.

## Experiments

### E1. Timing in the trace (code ready, waiting for deployment)

In R889 `response/summary` added:

```text
prompt_eval_count, prompt_eval_ms
eval_count, eval_ms
load_ms, total_ms
generation_tps, prefill_share_pct
```

Implementation: `traceTimingFieldsR892` in `turn_trace.go`, called from
`handlers_chat_stream_generation.go`. Test:
`TestR892_TimingSplitFields`.

Without this it is impossible to distinguish prefill from generation. Criterion:
for every `/api/chat` in `response/summary` all fields are present. Image
`gpu-r893-local` is deployed, the model is loaded 65/65; both paths (tools and
non-tools) were checked. Live check of a tools request (echo):

```text
prompt_eval_count=282  prompt_eval_ms=17 927
eval_count=24          eval_ms=5 283
generation_tps=4.54   load_ms=0
prefill_share_pct=77
```

`response/summary` contains all fields; E1 is done on the tools path.

### E2. Prompt × output matrix (script ready)

`scripts/perf_stand_r892.ps1` — direct `/api/chat`, saves
`prompt_eval_count/ms`, `eval_count/ms`, `load_ms`, `tokens_per_second` into
`artifacts/perf-r892/matrix-*.json`.

Short run:

```powershell
pwsh -File scripts/perf_stand_r892.ps1 -Prompts 64,2048,8192 -Outputs 1,64
```

Full matrix (long):

```text
prompt: 64, 2048, 8192, 16384, 24576
output: 1, 64, 256
temperature: 0
```

Criterion: a table of prefill tok/s and generation tok/s by sizes.

Live measurements on `r892-local`, 65/65:

```text
prompt  prefill_ms  prefill_tok/s  output  generation
    66      12 332        5.4          1     —
 1 592      27 372       58.2          1     —
 1 592      14 141      112.6         64     (answer is short)
 6 319      75 294       83.9          1     —
12 620     141 865       88.9          1     —
18 922     229 984       82.3          1     —
  282      17 927       15.7         24     4.54 tok/s
   30      12 061        2.5*        77     4.93 tok/s
```

`*` for 30 tokens the fixed overhead ~12 s dominates, not throughput.
Pure generation on 77 tokens — **4.93 tok/s**; on a short 4-token test it was
8.36, so short measurements overestimate.

Conclusion: with a 27k prompt prefill ≈ 5.5 minutes; output of 84 tokens ≈ 17 s.
Prefill is the main component, generation is second.

### E3. RPC vs local layers (first data)

Compare placements on the same prompt:

- 36 local + 29 RPC (current);
- more local / fewer RPC, if VRAM allows;
- donor off + CPU;
- donor off + GPU only.

First data from `/api/v1/backends` (2026-12-12):

```text
main worker link:   4455 Mbps
donor RPC link:       50 Mbps   ← measured by lb-rpc-link-probe
main GPU:              9% util, memBusy 12%, 1178 MB free
donor GPU:             0% util, 4822/8151 MB used
rpc layers:           29 (donor), 36 local
active requests:       1
```

`scripts/perf_rpc_link_r892.ps1` (8 MiB via `/api/rpc-link-probe`):

```text
host PowerShell → donor:        396 Mbps
balancer container → donor:      56 Mbps
cppworker container → donor:     75 Mbps
host-network container → donor:  53 Mbps
```

Check via a temporary TCP proxy and direct HTTP on the Windows host:

```text
host → proxy → donor:                       404 Mbps
container → host.docker.internal:15092 → donor: 64 Mbps
host local HTTP (8 MiB):                    588–601 Mbps
cppworker container → host local HTTP:       44–58 Mbps
```

So the limitation is not in the LAN and not in the donor, but in the
**container ↔ Windows-host path (Docker/WSL2)**: even a host-network container,
a host proxy, and direct HTTP from the host give ~50–64 Mbps. This is the RPC
arm ceiling. Exactly this path is used by the RPC placement: 29 layers on the
donor, the GPUs of both nodes are idle (9% / 0%). A proxy does not solve the
problem; reduce the number of RPC layers or move the RPC client out of the
container.

This is a strong candidate for the generation bottleneck; context/prefill
remains a separate bottleneck for a long prompt. Checking host-network did not
help: the container is still in the Linux VM, not on the Windows network.

Criterion: understand whether the RPC channel, rather than the GPU, is the
bottleneck.

Practical placement test (after E1 deployment, on idle):

```text
POST /api/models/load-with-params
{"name":"Ternary-Bonsai-2.5-27B-Q2_0",
 "gpuLayers":-1,"contextSize":32768,
 "tensorSplit":[0.65,0.35]}
```

Expect ~42 local / 23 RPC instead of 36/29; check `device_layers_exact`, VRAM
(must not OOM), and a short prompt. Then return `[0.542,0.458]`. If 42/23 fits,
compare generation/prefill.

**Check 2026-12-13:** direct `/api/models/load-with-params` with
`gpuLayers=65` and `-2` + `tensorSplit` still gave **21 GPU layers**
(CUDA 12–14, RPC 7–9, CPU 44): memfit of this handler sees only local VRAM.
Full 65/65 is obtained only via balancer `operation=load` (`gpuLayers=-2`, auto
memfit with RPC).

Via `/api/models/load` with `tensorSplit:[0.65,0.35]` it was possible to get
**43 CUDA / 22 RPC** (65/65, VRAM 87%):

```text
6 333 prompt: prefill 59.7 s  (was 75.3 s on 36/29) — better
18 936 prompt: prefill 234.7 s (was 230.0 s) — worse
generation 77→74 tok: 4.41 tok/s (was 4.93) — worse
```

The improvement is unstable, VRAM headroom 1.05 GB; the placement was returned
to 36/29. Conclusion: simply moving layers does not give a stable win; a faster
container→donor path is needed, or prompt reduction.

### E4. Prefix reuse (script ready)

`scripts/perf_prefix_r892.ps1` sends the same prompt several times and compares
`prompt_eval_duration` (on the current image these fields are already in
`/api/chat`).

```powershell
pwsh -File scripts/perf_prefix_r892.ps1 -PrefixTokens 8192 -Runs 3
```

- the same prefix twice;
- `CPPWORKER_PREFIX_STATE=1` and without it;
- `prefix cache: reused ...` in the logs.

Criterion: hit/miss and the prefill difference between turns.

Live result (8 212 tokens, the same prompt 3 times):

```text
run 1: prefill 95 529 ms
run 2: prefill 65 013 ms
run 3: prefill 66 729 ms
```

The second/third are ~31% faster, but prefill does not disappear: this is
**partial** warm-up/cache, not full prefix reuse. For 27k minutes still remain.

### E5. Idle unload

Current setting: `CPPWORKER_IDLE_UNLOAD_MINUTES=10`. After a pause,
`load_duration=70 982 ms` has already been observed on a short request; this is
a pure penalty for an interactive session.

- `keep_alive` / `idleUnloadMinutes`;
- the first request after a pause vs right after the previous one;
- `load_duration`.

Action: in `deployments/.env`, `CPPWORKER_IDLE_UNLOAD_MINUTES=120` was set
(was 10).

**Check 2026-12-13:** after ~11 minutes of idle the model stayed `loaded`, a short
request gave `load_duration=11 058 805 ns` (~11 ms) vs the previous
`70 982 ms`. The improvement is confirmed: the reload penalty is gone.

### E6. Cline end-to-end (script ready, first data)

`scripts/perf_traces_r892.ps1` exports the latest R889 traces to JSON/CSV.

Current example after a clean reset (without E1 fields, they will appear after
deployment):

```text
reset:        6 messages / 3 983 prompt tokens
continuation: 6 messages / 4 373
continuation: 8 messages / 6 156
continuation: 10 messages / 7 214
continuation: 12 messages / 8 773
continuation: 14 messages / 10 925
continuation: 16 messages / 12 178
continuation: 18 messages / 13 291
active:       28 messages / 15 724
```

That is, after reset the prompt grows 4k → 15.7k as new tool steps appear,
rather than immediately returning to 27k. The model continues working
(`run_commands`, `read_files`), guard/terminal do not trigger.

Preliminary prefill estimate (from `elapsed_ms` and 8.36 tok/s, before E1
fields):

```text
prompt  generation  total_ms  est prefill  share
 6156      57         81424      74606       92%
 7214      57         92611      85793       93%
 8773      56        117970     111271       94%
10925      83        125021     115093       92%
12178      43        121863     116719       96%
13291      51        176209     170109       97%
15724     218        294611     268534       91%
16220     121         94750      80276       85%
16489     328        142834     103600       73%
```

Even on a 6k prompt prefill is ~92%; on 16k — 73–97% depending on the output
volume. This confirms that the main lever is history/context, not pure
generation.

Criterion: separate server time from client compaction.

## Decision rules

- If prefill > 70% of request time → optimize context/history, not GPU.
- If generation < 5 tok/s and GPU < 50% → check RPC/placement; the current
  candidate is the donor link 50 Mbps.
- If `load_duration` > 10 s with an active session → keep-alive/idle policy.
- If Cline compaction is to blame → it is the client layer, do not change the
  model/generation; record it separately.
- If the exact prompt is close to 30k → history/reset first, otherwise we get
  413 and compaction chaos; do not trust Cline's estimate.

## Open questions

- [ ] How much does reducing the prompt from 27k to 12–16k actually give?
- [ ] Is there prefix reuse on the current qwen35 image?
- [ ] RPC 29 layers — better or worse than more local/CPU?
- [ ] How will `keep_alive` affect the latency of an active session?
- [ ] How much does Cline compaction/skipped distort the counter and decisions?

## Bottleneck conclusion (after E2/E4)

1. **Context prefill** is the main contribution with a long history:
   - 6 319 tokens → 75.3 s (84 tok/s);
   - 12 620 → 141.9 s (89 tok/s);
   - 18 922 → 230.0 s (82 tok/s);
   - 27k → ~5.5 minutes.
2. **Generation** — ~4.9 tok/s (77 tokens / 15.6 s); 84 tokens ≈ 17 s.
3. **Fixed overhead** — ~12 s even on a 30-token prompt.
4. **RPC path** — 53–75 Mbps from containers; GPU 9%/0%; 29 layers on the donor.
5. **Prefix reuse** — partial: 8 212 tokens 95.5 → 65.0/66.7 s (−31%), but it
   does not eliminate the minutes.

Practical conclusion: cut prompt/history first, then RPC layers/network.
Generation of 4.9 tok/s and prefill of 82–89 tok/s is the current physics of
this placement, not a "slow model response".

## State after deployment

On 2026-12-13 `gpu-r893-local` is deployed, the model is loaded **65/65**
(CUDA 36 / RPC 29), `CPPWORKER_IDLE_UNLOAD_MINUTES=120`. E1 is verified on
tools and non-tools paths; E2/E4/E5 measurements were taken. The 43/22 placement
was tested and returned to 36/29 as unstable.

## Decision log

- 2026-12-12: plan fixed, E1 started (timings in the trace).
- 2026-12-12: E1 code and test ready; E2/E4/E6 scripts created.
- 2026-12-12: first E6 traces after reset: prompt 3 983 → 15 724 over 9
  continuation steps; the current task is active.
- 2026-12-12: E1 image `gpu-r892-local` built; deploy and live E1/E2/E4
  measurements await completion of the active Cline request (we do not
  interrupt it).
- 2026-12-12: E3 — from containers the donor channel is 53–75 Mbps (Windows
  host directly 396 Mbps); 29 RPC layers, GPU 9%/0%. Script
  `scripts/perf_rpc_link_r892.ps1`, data in the document.
- 2026-12-12: E6 — prefill 73–97% of time even on a 6–16k prompt; E1 exact
  timings await deployment. Conclusion: two bottlenecks — prompt/prefill and the
  RPC path.
- 2026-12-13: `gpu-r893-local` deployed; E1 live on tools/non-tools.
- 2026-12-13: E2 — prefill 82–89 tok/s at 6–19k; generation 4.93 tok/s.
- 2026-12-13: E4 — 8 212 prompt: 95.5 → 65.0/66.7 s (partial reuse).
- 2026-12-13: E5 — idle 120: `load_duration` 11 ms instead of 70 982 ms.
- 2026-12-13: E3 — 43/22: 6k prefill 59.7 s (better), 18.9k 234.7 s (worse),
  generation 4.41; 36/29 restored.
