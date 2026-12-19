# Model tuning reference: knobs, values and why

**Purpose.** A single document with which one can (a) understand what each model
profile knob does, (b) take a ready profile for an already analyzed model, and
(c) transfer the rule to a new model. Numbers come from live measurements where they
exist; where there was no measurement, it is said directly.

**Where the settings live:**

1. **Model profile** (`model_profiles` of the balancer, WebUI → "Models" or
   `PUT /api/v1/cppworker/model-profiles/<name>`) — permanent load parameters:
   window, KV cache, layers, batch, slots, reasoning. Applied via
   `POST …/apply` (model reload on backends).
2. **Worker env** (`CPPWORKER_*`) — what cannot be changed per model:
   `CPPWORKER_PREFIX_CACHE` (prefill cache, R493), `CPPWORKER_ENABLE_REASONING`
   (global reasoning switch). llama.cpp identity
   (`CPPWORKER_LLAMA_BUILD`) no longer belongs here: since R862 it is set only
   at image build (build argument `LLAMA_BUILD`), and env is ignored.
3. **Balancer env** (`LB_*`) — window/queue policy: `LB_NCTX_RELOAD_MAX_N_CTX`,
   `LB_AGENT_WINDOW_BUDGET`, `LB_AGENT_OUTPUT_RESERVE_TOKENS`,
   `LB_NCTX_GROW_FOR_AGENTS`, `LB_PLACE_OVER_RELOAD`, `LB_SESSION_STICKINESS`.
4. **Client** — what the server cannot change: "Reasoning Effort" and "Model
   Context Window" in Cline and similar agents. The instruction "Reasoning effort is
   set to xhigh" is written by the CLIENT itself into the system prompt; the server does not remove it.

---

## 1. Profile knobs: what each does and how to choose

| Field | What it does | How to choose | The error it catches |
|---|---|---|---|
| `contextPerSeq` | window PER CLIENT (per slot) | no more than actually fits in VRAM; for an agent — with room for the answer | too large a window moves layers to CPU (slow); too small gives 503+reload in the middle of a turn |
| `contextLength` / `contextLengthMax` | total window / ceiling for auto-growth | ceiling ≤ the physical limit (KV+weights); otherwise the balancer tries to grow into the impossible | `LB_NCTX_RELOAD_MAX_N_CTX=262144` with 22 GB VRAM — a promise that is not kept |
| `parallel` | slots per model | 1 for agents (predictable speed); 2 — if parallelism is needed and the window is divided | `parallel=2` silently divides the window: each client gets `contextPerSeq`, and the sum is twice as much VRAM |
| `kvCacheType` | `f16` / `q8_0` / `q4_0` | `q8_0` — the balance (default for long contexts); `q4_0` — when VRAM is tight (27B on 24 GB) | `f16` on a 100k+ context eats VRAM and pushes layers out |
| `numGpuLayers` | how many layers in VRAM (`-1`/`-2` = all / by memfit) | do not restrict manually; check that in `/api/models`, `device_layers` = all CUDA | "silent" partial_offload: 4 layers on CPU give −30…50 % speed on every token |
| `batchSize` | prefill batch | 512 — base; 1024 — if VRAM allows (prefill speeds up by 10–20 %) | 2048 with 2 GB VRAM free → layer eviction |
| `flashAttn` | flash attention | `true` always, if the card supports it | without it, KV memory and speed are worse |
| `useMmap` | weight mmap | `true` (faster start, lower RAM peak) | — |
| `enableReasoning` | native reasoning (`<think>`) | `false` for agent loops (Cline/Roo): reasoning eats the turn budget; `true` — when a human needs analysis of a complex task | 2169 tokens into reasoning → `done_reason=length` and an empty answer (live case) |
| `maxTokens` | upper output bound | ≥ the budget the tool actually needs; less — cuts the call | a tool call is cut → the client does not recognize tool_call |
| `primary` | "settings are fixed by the admin" | `true` for production models: a client `num_ctx` does not raise the window | a client request silently raises the context and survives the slots |
| `notes` | human-readable note (visible in WebUI and API) | write a short "model reference" here (see §3) | — |
| `advanced` | extended llama.cpp parameters (R861/R862): `n_ubatch`, `n_threads_batch`, `load_mode`, `offload_kqv`, `op_offload`, `kv_unified`, `swa_full`, `no_perf`, `n_rs_seq`, `ctx_type`, `pooling_type`, `rope_scaling_type`, `rope_freq_base/scale`, `yarn_*` | empty = llama.cpp default (the right default). Change deliberately: `n_ubatch` — for the VRAM peak, `kv_unified` — only if slots share the window, `load_mode` — for the weight delivery method (mmap/direct_io), RoPE/YaRN — only if the window is larger than trained | `n_ubatch=0`, an unknown `load_mode`, `rope_scaling=yarn` without `yarn_orig_ctx` → load refusal with text (not a silent default); `{}` removes all extended settings |

**Application order:** profile → `POST …/apply` → check
`/api/models` (`contextLength`, `device_layers`, `kvCacheType`,
`reasoningEnabled`, `advanced`) and only then measure.

---

## 1.1 Invariant: `contextLength` ≤ `contextLengthMax`

This is not a wish, but a consequence of how the balancer reads the profile.

- With `contextLengthAuto: false` (Tier 1) the window is set by **`contextLength`**, and
  `contextLengthMax` **does not trim it**. If the maximum is less than the declared window,
  the balancer logs a warning and still takes the declared one:
  `internal/balancer/nctx_reload_handlers.go:2140-2146` —
  `declared window exceeds contextLengthMax, honouring declared window`.
- With `contextLengthAuto: true` (Tier 2) the auto-growth ceiling =
  `max(contextLengthMax, contextLength)` and additionally limited by the GGUF maximum
  (`:2168-2178`), so it also cannot trim the declared window.

**Why the mismatch is dangerous.** The same model name on two nodes with different
`contextLength`/GGUF maxima gives DIFFERENT loaded windows, and a request that
fits on one node gets a refusal or a reload on the other. Live
case (second stand, archive 2026-11-16): the profile had `contextLength=194296` with
`contextLengthMax=131072`; the nodes came up with windows `194304` (all layers in VRAM) and
`131072` (A10) — for one model. Sign in the log:
`grep 'declared window exceeds contextLengthMax' logs.txt`.

**Rule.** Set `contextLength` and `contextLengthMax` **equal** — then the
declared window and the auto-growth ceiling say the same thing, and node behavior does not
depend on which profile/GGUF maximum was encountered first. For the agent
stand of the second stand this is `131072` and `131072` (see §3.1, §3.7).

---

## 2. Env: what affects speed and "silence"

| Variable | Action | Recommendation |
|---|---|---|
| `CPPWORKER_PREFIX_CACHE` | **R493:** reuse of the prefill KV cache between requests (default `1`) | `1`; `0` — if the cache must be excluded when analyzing an anomaly. Expected: agent turn 213 s → 30–40 s (second stand) |
| `CPPWORKER_ENABLE_REASONING` | global reasoning switch (`0` — disable) | `0` for agent stands; the profile `enableReasoning` overrides pointwise |
| `CPPWORKER_REASONING_BUDGET` | **R493:** token threshold for reasoning: on reaching it — a retry without thinking | `512` for agents; `0` — no threshold |
| `LB_NCTX_RELOAD_MAX_N_CTX` | up to which window auto-growth is allowed | set by the physical limit of the hardware (for 27B Q4 on A10 — 188416), not 262144 |
| `LB_AGENT_WINDOW_BUDGET` | how to compute the agent's "needed window" (`minimal` — prompt+256 only) | `minimal` (fewer reloads); `client` — only if the client's full `max_tokens` is needed at the cost of reloads |
| `LB_AGENT_OUTPUT_RESERVE_TOKENS` | output reserve in the window calculation | 4096 for agents |
| `LB_SESSION_STICKINESS` | binding a session to a backend | `true`: without it, switching nodes zeroes the prefill cache |
| `CPPWORKER_LLAMA_BUILD` | not used: llama.cpp identity is baked into the image (R862), env is ignored | do not set it in `.env`; to change the version — rebuild the image on the needed `c/llama.cpp` pin (build argument `LLAMA_BUILD`). `scripts/check-image-tags.ps1` fails if the line remains |

---

## 2.1 Reasoning budget, turn cost and retries (R864)

**The connection is direct.** Reasoning is tokens generated BEFORE the answer.
Every token pays turn time, and saved reasoning is also returned to the next turn's
prompt (R864), i.e. it increases the prefill too. Therefore "the model thinks for a long time"
and "the model repeats the same thing" are usually two sides of one setting, not two different
defects.

**Live numbers (A10 archive, 2026-12-07).** 225 chat turns: 211×`200`, 12×`503`,
2×`409`; turn duration p50 **164 s**, p90 **519 s**; **47/47** turns —
`reasoning_sent=false` with 9.4K characters of reasoning (up to 34.8K). The client did not receive
that reasoning, it did not enter history, and on the next turn the model produced the plan
anew. After R864 the same reasoning, if the client returned it in history
(`thinking`/`reasoning`/`reasoning_content`), is restored in the prompt as a think block
before `content` — the plan stops being generated from scratch.

**What to do about the budget.** `CPPWORKER_REASONING_BUDGET` (the token threshold for
reasoning, §2) remains the main knob: on agent stands `512` gives a predictable
turn cost, `0` — "think as much as you want", and then p90 drifts into minutes.
`enableReasoning=false` in the profile is the radical option for agent loops (§1, §3.0).

**Why before R864 history compaction was part of the problem, not the cure.** R838
triggered also INSIDE an active agent chain: in the same archive — 98 triggers
and 10.58 MB of removed history (`keep_last_calls=2`). Tool results were replaced by a
"get it again" hint, the model repeated the same reads and commands, and the turn cost
grew even more. Now the compaction boundary is the last `user` message:
the current chain is not changed at all, tool results stay verbatim
(`tool_results=kept_verbatim`), and argument bodies are replaced by a stable digest
without an invitation to re-read. Consequence for tuning: "reduce history" is no longer a way
to speed up a turn — speed must be increased with the window, KV cache and layers (§1), while history
is touched only by the client.

**How to make sure reasoning is not the cause.** In the worker log — the line
`writeChatStreamResponseWithTools: reasoning separated from the answer` with `reasoning_len`
and `reasoning_sent`; in the balancer log — `R758: client REPEATS the same request`
(the client did not wait and repeated the turn, rather than the model looping). Step-by-step analysis —
[history-and-repetition.ru.md](history-and-repetition.ru.md) and
[troubleshooting.ru.md](troubleshooting.ru.md) §2b.

---

## 3. Ready profiles with explanations

### 3.0 Summary table of recommended values

All numbers below come from §3.1–3.7; `contextLength` is deliberately equal to
`contextLengthMax` (see §1.1). Units: windows — tokens, `batchSize` — tokens,
`numGpuLayers` — layers (`-1`/`-2` = all/by memfit).

| Model class | `contextLength`=`contextLengthMax` | `contextPerSeq` | `parallel` | `kvCacheType` | `batchSize` | `numGpuLayers` | `flashAttn` | `enableReasoning` |
|---|---|---|---|---|---|---|---|---|
| 27B Q4 on 24 GB (A10) | 131072 | 131072 | 1 | `q4_0` | 1024 | `-2` | `true` | `false` |
| 4B Q4 on 8+ GB | 32768 | 32768 | 1 | `f16` | 512 | `-1` | `true` | `false` |
| 30B+ class on 24 GB | 16384 | 16384 | 1 | `q8_0` | 512 | `-2` | `true` | `false` |
| gemma-4 / gemma-4-E4B | 32768 | 32768 | 1 | `q8_0` | 512 | `-1` | `true` | `false` |
| DeepSeek-R1-Distill 7–32B | 32768 | 32768 | 1 | `q8_0` | 512 | `-2` | `true` | `true` + `maxTokens: 8192` |
| 8B–14B class (Qwen3-8B, Llama-3.1-8B, Mistral-Nemo, Phi-4-14B) | 32768 | 32768 | 1 | `f16` | 512 | `-1` | `true` | `false` |

Two rules on top of the table:

- `useMmap: true` — everywhere (faster start, lower RAM peak);
- `primary: true` — for production models: a client `num_ctx` no longer raises the
  window silently.

### 3.1 `Qwen3.8-27B-UD-Q4_K_M` — 27B Q4 on A10 24 GB (second stand, analyzed)

```json
{
  "contextLength": 131072, "contextPerSeq": 131072, "contextLengthMax": 131072,
  "contextLengthAuto": true, "primary": true, "parallel": 1,
  "kvCacheType": "q4_0", "batchSize": 1024, "numGpuLayers": -2,
  "flashAttn": true, "useMmap": true, "enableReasoning": false
}
```

- `q4_0` — because a 100k+ context with `q8_0` does not fit together with weights
  (15.3 GiB) in 22.5 GB.
- `enableReasoning: false` — the agent (Cline) sends an 80–90k prompt per turn; the output
  budget in the worst case was 2169 tokens, and all went into `<think>`: 8 minutes and
  an empty answer. Reasoning does not pay off here.
- `batchSize: 1024` — prefill is ~200 s out of 213 s of the turn.
- Client: Model Context Window **96k** (with server 131k) and Reasoning Effort
  **minimal** — then there is always room for the answer and no 503+reload.
- Verified on the stand: window 180224/188416 loads, 2 nodes with 1 slot each.

### 3.2 `Qwen3-4B-Instruct-2507` — 4B on GPU 8+ GB (master stand, analyzed)

```json
{
  "contextLength": 32768, "contextPerSeq": 32768, "parallel": 1,
  "kvCacheType": "f16", "batchSize": 512, "numGpuLayers": -1,
  "flashAttn": true, "enableReasoning": false
}
```

- `f16` KV: with a 32k context and 4B weights memory allows it, quality is better.
- `enableReasoning: false` by default: on 4B, reasoning more often spoils a
  tool-call than helps.

### 3.3 `Qwen3-32B-Instruct-2507` / `Qwen3.6-35B-A3B-UD-Q4_K_M` — 30B+ class

```json
{
  "contextLength": 16384, "contextPerSeq": 16384, "parallel": 1,
  "kvCacheType": "q8_0", "batchSize": 512, "numGpuLayers": -2,
  "flashAttn": true, "useMmap": true, "enableReasoning": false
}
```

- Modest window: on 24 GB the 30B class holds ~16k with `q8_0`; more — offload of
  layers and a 2–3× speed drop. MoE (`35B-A3B`) carries the window more easily
  (fewer active parameters), but KV is counted by the full number of layers.

### 3.4 `gemma-4` / `gemma-4-E4B-it-Q4_K_M` — reasoning tags in content

```json
{
  "contextLength": 32768, "contextPerSeq": 32768, "parallel": 1,
  "kvCacheType": "q8_0", "batchSize": 512, "numGpuLayers": -1,
  "flashAttn": true, "enableReasoning": false
}
```

- In gemma-4 reasoning arrives with `<|channel>thought` tags, not `<think>`;
  the parser understands them, but with `enableReasoning: true` the tags got into `content`
  (R216/R219). The default profile is disabled; enable only manually.

### 3.5 `DeepSeek-R1-Distill-*` (7B/14B/32B) — a reasoning model

```json
{
  "contextLength": 32768, "contextPerSeq": 32768, "parallel": 1,
  "kvCacheType": "q8_0", "batchSize": 512, "numGpuLayers": -2,
  "flashAttn": true, "enableReasoning": true, "maxTokens": 8192
}
```

- Here `enableReasoning: true` makes sense (the model reasons by nature), but
  `maxTokens` is mandatory: otherwise reasoning eats the whole budget and the agent gets
  `done_reason=length`. Since R493, when the reasoning budget is exhausted, one retry
  without thinking triggers — the client gets an answer, not emptiness.
- On agent loops `enableReasoning: false` + a smaller `maxTokens` is still recommended:
  turn speed matters more than depth.

### 3.6 Small models: `Qwen3-8B`, `Llama-3.1-8B`, `Mistral-Nemo`, `Phi-4-14B`

```json
{
  "contextLength": 32768, "contextPerSeq": 32768, "parallel": 1,
  "kvCacheType": "f16", "batchSize": 512, "numGpuLayers": -1,
  "flashAttn": true, "enableReasoning": false
}
```

- The rule is simple: if weights + KV at 32k fit in VRAM with ~15 % headroom —
  `f16` and all layers on GPU; as soon as they stop fitting — `q8_0`, then `q4_0`
  (in that order: quality degrades more gently than with layer offload).

### 3.7 Cline on the second stand: `131072` / `131072`

The same profile as §3.1, but written explicitly — as an answer to "which
values to set so there are no 503s and reloads in the middle of a turn":

```json
{
  "contextLength": 131072, "contextLengthMax": 131072,
  "contextPerSeq": 131072, "contextLengthAuto": true, "primary": true,
  "parallel": 1, "kvCacheType": "q4_0", "batchSize": 1024,
  "numGpuLayers": -2, "flashAttn": true, "useMmap": true,
  "enableReasoning": false
}
```

- Both windows are equal to `131072` — otherwise nodes diverge (§1.1).
- In the client (Cline) — Model Context Window **96k** and Reasoning Effort
  **minimal**: the server ceiling is above the client request, so there is always room for
  the answer, and the client's `num_ctx` does not pull the window up.
- `enableReasoning: false`: 2169 reasoning tokens in the worst turn gave
  `done_reason=length` and an empty answer (live case of the second stand).

---

## 4. How to check that the setting worked (without "by eye")

```bash
# the profile was applied and what is actually loaded
curl -s -H 'X-API-Token: <token>' :18081/api/v1/cppworker/model-profiles/<model> | jq .profile
curl -s :18092/api/models | jq '.loadedModels[0] | {contextLength, kvCacheType, numGpuLayers, device_layers_exact, reasoningEnabled}'

# prefill cache works: on the second agent turn a line appears in the worker log
grep 'prefix cache: reused' logs.txt | tail -3
#   expected: reused N of M tokens, where N is almost the whole previous prompt

# reasoning is disabled: in the turn summary thinking_len≈0, hold_kept_reasoning=false
grep 'stream response summary' logs.txt | tail -1
```

## 5. Scope of the document

- §1.1 — a rule with code references (`internal/balancer/nctx_reload_handlers.go`),
  not a measurement: a mismatch of `contextLength` and `contextLengthMax` is indeed
  only logged as a warning.
- §3.0 — a summary of numbers from §3.1–3.7; there are no separate measurements behind it.
- §3.1, §3.2 and §3.7 are based on live measurements (second stand — archive 2026-11-16;
  master — measurements 2026-11-15).
- §3.3–3.6 — rules, not measurements: the exact window ceiling must be taken with
  `cppworker -feasible <model>` and checked against `/api/models`.
- Client settings (Reasoning Effort, Model Context Window) cannot be changed by the server —
  they must be set separately in Cline/Roo/OpenWebUI.
