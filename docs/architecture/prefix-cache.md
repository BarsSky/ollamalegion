# Prefix-KV reuse: what works and what does not (R836/R860, 2026-12-05)

This document is the result of a measurement, not of a fix. The R836 code (aligning
the history with an empty `<think>` block) was written, tested and **rolled back**:
the model's template cuts that block out of the history itself, so the prompt did
not change (details below).

## How our cache works

`c/bridge/prefix_cache.h` + `pc_prepare` in `c/bridge/bridge.c`:

1. After a successful prefill the bridge remembers the prompt tokens (`im->pc_tokens`).
2. On the next request the common prefix is computed (`bridge_prefix_common_len`).
3. If the common prefix ≥ `PREFIX_CACHE_MIN_REUSE` (a constant in
   `c/bridge/prefix_cache.c`, exposed as `bridge_prefix_cache_min_reuse()`; it has
   no env variable), the KV is truncated to it:
   `llama_memory_seq_rm(mem, seq, common, -1)`.
4. The truncation **failed** → the cache is marked invalid and a full prefill is
   performed (R658: otherwise `llama_decode` crashed on "failed to initialize
   batch").

## Measurements (stand RTX 3070 8 GB, all layers on the GPU, window 32768)

| model | memory | first content, cold turn | repeat/continuation | bridge log |
|---|---|---|---|---|
Qwen3-4B-Instruct-2507 (ordinary attention) | q8_0 | 759 ms | **78 ms** | `prefix cache: reused 797 of 798 tokens` |
Qwen3.8-9B (qwen35: 8 KV layers + recurrent) | q8_0 | 2336 ms | 2331 ms (continuation) | `partial rollback unsupported (recurrent/hybrid memory) — full prefill, no reuse` |

Conclusion: the prefix-cache mechanism in our stack works (the 4B reuses 797 of
798 tokens and answers 10 times faster). What blocks it is the model's **memory
type**.

## Why it is not reused on qwen35

1. `llama_memory_recurrent::seq_rm` supports a partial rollback only within the
   snapshots of the last ubatch (`rollback <= cell.rs_max`). After generation (steps
   of one token) about 1 token can be rolled back; our gap is bigger.
2. The gap is created by the Qwen3.5 template itself. With `enable_thinking=false`
   it draws an empty `<think>\n\n</think>\n\n` block **into the generated message
   only**:

   ```jinja
   {%- if loop.index0 > ns.last_query_index %}
       ... '<|im_start|>assistant\n<think>\n\n</think>\n\n' + content
   {%- else %} ... '<|im_start|>assistant\n' + content
   ```

   That is, the model generated its answer AFTER the block, while in the history
   the same answer is rendered WITHOUT the block. The next prompt diverges from
   the cache by exactly those ~6 tokens → a partial rollback is needed → on hybrid
   memory it is impossible.

## Why R836 (append the block to the history) did not work

The template **parses** the assistant's content and cuts the reasoning block out
itself:

```jinja
{%- if '</think>' in content %}
    {%- set reasoning_content = content.split('</think>')[0] ... %}
    {%- set content = content.split('</think>')[-1].lstrip('\n') %}
{%- endif %}
```

Instrumented measurement: after appending the block to the history
`aligned_len == prompt_len` and `think_blocks == 1`, that is, the block does not
appear in the prompt. This can only be influenced by patching the template at load
time (`chat_template_override`), and that changes the model's training format — a
separate fix with a quality check, not "aligning the history".

## R860: a full state snapshot for hybrid memory

A partial rollback for the GDN/recurrent state is impossible, but llama.cpp can
save and restore **the whole sequence state**:
`llama_state_seq_get_size/get_data/set_data`. That is the workaround for the
limitation.

- At the end of a successful turn the bridge saves the state (attention KV +
  recurrent state) and the exact list of tokens `pc_tokens[0..pc_count)`.
- On the next request, if the new prompt **starts exactly with those tokens** and
  contains at least one new token, the state is restored, and only the tail goes
  into the prefill.
- If the prefix diverged before the snapshot, the snapshot is not used: an ordinary
  full prefill is done. A snapshot cannot be partially truncated.
- The snapshot is not saved if `llama_state_seq_get_size` returned 0 or the size is
  above `CPPWORKER_PREFIX_STATE_MAX_MB`.

The switches:

| variable | meaning |
|---|---|
| `CPPWORKER_PREFIX_STATE` | `0` — disable; `1/force/always` — save from the first turn; empty — auto (a snapshot after the first failed `seq_rm`, or after a successful restore). R861: the force mode also disables automatic history compaction (R838): compaction changes the prefix and the exact snapshot stops matching; an explicit `CPPWORKER_HISTORY_COMPACT=on` wins |
| `CPPWORKER_PREFIX_STATE_MAX_MB` | the limit of one snapshot, MB; `0` — do not save; the default is 8192 |

Metrics: `/metrics` (`cppworker_prefix_state_*`) and `/api/infer/metrics` →
`totals.prefix_state`. The key ones: `saves`, `restore_hits`, `restore_misses`,
`restore_errors`, `bytes`, `reused_tokens`, `save_ms`, `restore_ms`.
`restore_misses` is a normal refusal (there is no snapshot or the prefix did not
match); `restore_errors` is a defect of a specific seam (`set_data` could not
restore).

Limitations: with an RPC layout the snapshot may travel over the network — that has
to be measured; the snapshot lives in host RAM and takes a few gigabytes on a long
context; when the model/window/template changes it must be invalidated.

## Options and what to choose

1. **Agent sessions — on a model with ordinary attention.** Reuse already works:
   on the 4B it is 78 ms against 759 ms, and on a long history the difference grows
   linearly (a full prefill of 30k tokens ≈ 26 s against ~1 s with the cache).
2. **Shorten the history** (R830 + cutting the bodies of old `tool_calls` out of the
   history): it reduces the cost of a full prefill when the model is hybrid. It
   also reduces the KV.
3. **Patch the template at load** — remove the `<think>` gap. The A/B was made
   (R840): with the patch (`docs/experiments/qwen35-think-align-r840.jinja`) turns
   2-4 on the hybrid 9B: **152/156/192 ms** against **1057/1124/1035 ms**, and the
   bridge writes `reused 1171 of 1192 tokens`. The quality on the tool sample is no
   worse (a valid `tool_call`, content 47 characters). It is enabled by
   `CPPWORKER_CHAT_TEMPLATE_OVERRIDE_FILE=<path to .jinja>` (empty — the template
   from the GGUF). The prompt format changes relative to the training — verify on a
   long session.
4. **Wait for llama.cpp**: rollback support for hybrid memory beyond the last
   ubatch. Our submodule is `74e7f44650` / b12969 (2026-12-03). For Qwen4/Qwen3.8 a
   full state snapshot works instead of a partial rollback (R860).

## How to reproduce

```bash
# 1. load the model, all layers on the GPU
curl -X POST 'http://127.0.0.1:18092/api/models/load?wait=true' \
  -H "X-API-Token: $TOKEN" -H 'Content-Type: application/json' \
  -d '{"name":"Qwen3-4B-Instruct-2507-Q4_K_M","contextSize":8192}'

# 2. send the same prompt twice (num_predict=8)
#    and look into docker logs:
#      prefix cache: reused N of M tokens   → reuse works
#      prefix cache: partial rollback unsupported ... → it does not work
```

The live artifacts of R836 (measurements, request bodies) are in
`%TEMP%\olldiag-20261202\`.
