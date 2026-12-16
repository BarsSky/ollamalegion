# The llama.cpp version in the project: what is pinned and what an update would give

> **Current as of R904 (2026-12-16):** the project pin is stable **v1.1.1**
> (`1579b02545`, 2026-12-04, RPC 11.0.0); the previous pin was b12969
> (`74e7f44650`, 2026-12-03). Sections 1–5 below are the historical analysis of the
> b10731 → b11844 move, not the current state. The current verification and
> upstream check are in §6; tests and boundaries are in `CHANGELOG.md` (R861, R896,
> R904) and `docs/architecture/split-gguf.ru.md`.

**Date:** 2026-11-07 · **Verified against the local clone of `c/llama.cpp`** (no
assumptions about an external repository: every number below comes from the git of
this submodule).

---

## 1. Where we stand

```
$ git submodule status
 0eadefebd3f8f92a86d634a0e5b8fffc9dc792c0 c/llama.cpp (b10731)
```

| Parameter | Value |
|---|---|
| Our commit | `0eadefebd` ("qwen4exp: support recurrent state rollback", #28123) |
| Tag | **b10731** |
| Commit date | **2026-09-01** |
| What the worker sees | `llama_build=0eadefebd`, `llama_build_date=2026-09-01` |
| The last tag available locally | **b11844**, 2026-10-23 |
| Commits between them | **1113** |

## 2. What would go into the update (per the local history)

```
1113 commits, b10731 → b11844 (2026-09-01 → 2026-10-23)

jinja (chat templates)      21   template engine fixes
server                      66   handlers, rerank, realtime API
chat/template/tool          34   call parsing and the message format
kv cache                    32   cache, slots, memory
flash-attn (fattn)          47   attention kernels
cuda/metal/vulkan/sycl     304   backends and kernels
qwen                        31   architecture/optimizations
gemma                       12
deepseek/glm/nemotron/…     29   new architectures
tokenizer/vocab             15   tokenization
rpc                         11   layout onto a donor
```

**Why this matters to us specifically.** Our sore spots R426–R471 are exactly the
subsystems that were fixed most often in those 1113 commits:

1. **Tool-call parsing.** `chat : name tool and argument parser rules by
   index` (#30088), `chat-peg-parser: clear current_tool when pending_tool_call is
   reset` (#29942), `chat: fix jinja parser for TranslateGemma` (#30096). Our
   R428/R430/R432/R441 are a manual compensation for the parser not always firing;
   some of those crutches may turn out to be unnecessary after the update.
2. **The jinja template engine** — 21 fixes (`unique` filter, `tojson` for
   nan/inf and float like in Python, hex-escape, scope in loops, the speed of
   copying the context). We have R434 — "tools into the template": the more
   accurate the template, the less often the model sees the wrong call format.
3. **New architectures** (gemma/qwen/deepseek/glm/nemotron/minicpm) — the models
   that simply do not load today will start loading without changes to our code.
4. **RPC** (11 commits) — layer layout onto a donor: our only way to raise 27B on
   two 8-GB cards.
5. **The KV cache and flash-attn** (79 commits) — a direct effect on which window
   fits into VRAM, that is, on the R466/R472 arithmetic.
6. **Tokenization** (15) — the accuracy of `POST /api/tokenize`, which now feeds
   preflight (R473): the window choice depends on it directly.

## 3. Compatibility with our bridge (verified against the headers)

Our C bridge uses (`c/bridge`):

```
llama_model_load_from_file / llama_model_free / llama_init_from_model
llama_model_get_vocab / llama_tokenize / llama_token_to_piece
llama_batch_init / llama_batch_get_one / llama_batch_free
llama_decode / llama_get_logits_ith / llama_get_memory
llama_memory_clear / llama_memory_seq_rm
llama_sampler_chain_init and the samplers
llama_chat_apply_template (C API)
common_chat_templates_init / common_chat_templates_apply / common_chat_format
```

The b10731 ↔ b11844 comparison across `include/llama.h`, `common/chat.h`,
`common/common.h`:

- **the signatures we call have not changed**, including
  `common_chat_templates_apply(..., const common_chat_templates_inputs&) →
  struct common_chat_params` and the `common_chat_format` enum;
- the changes in `common/chat.h` (+166 lines) are **additive**:
  `common_chat_msg_content_parts`, `common_chat_msg_diff::compute_diffs`, growth of
  `common_chat_params`;
- the renaming risk in the `chat` API was announced by the commits
  `chat : refactor API` (#30210) and `chat: replace output string with parts`
  (#30389) — in fact the entry points we call survived.

**Honest about the limit of the check:** this is a comparison of HEADERS, not a
build. Real compatibility is confirmed only by compiling our bridge against
b11844 — and that is the first step of the checklist below.

## 4. The update checklist (if we decide to go)

1. `git -C c/llama.cpp checkout b11844` → `git add c/llama.cpp` (the submodule).
2. `docker compose -f docker-compose.stack.yml build cppworker-gpu` — three CUDA
   architectures (`75;86;120`), a full build ~40–50 min, longer after a cache clean.
3. Compiling the bridge — the expected edit sites: `common_chat_params` (the fields
   `prompt`/`format`/`grammar`), and, if needed, access to `content_parts`.
4. The regression set (mandatory, before the stand):
   - `R434` — the tools really reach the template (`tool_format=3` on gemma);
   - `R432/R441` — the native call forms are parsed (live fixtures);
   - `RPC` — layer layout onto a donor (27B: was 20/66 → 48/66);
   - `POST /api/tokenize` — the token count matches the worker's
     `prompt_eval_count`;
   - `n_ctx`/KV cache — the same window fits into the same VRAM (compare
     `context_size`).
5. Only after that — the image, the manifest, the `.env` tags, checking
   `/api/version` and `llama_build` in `/api/info`.

## 5. Recommendation

**Going is worth it, but not together with a release of functional fixes.** The
update gives a direct benefit in our most problematic places (call parsing,
templates, KV/RPC) and expands the list of supported models for free. The risk is
bridge incompatibility and a full rebuild of three architectures; therefore it is a
separate branch/PR with the regression from item 4, not "while we are at it".

For now b10731 is pinned: release v0.7.235 was built and verified on it, and the
llama.cpp update is not required by any of the R448–R473 fixes.

## 6. Current state and upstream check (R904, 2026-12-16)

**Pinned:** `c/llama.cpp` → `1579b02545` = tag **v1.1.1** (2026-12-04), RPC
**11.0.0**. Confirmed by the upstream peeled tag
`refs/tags/v1.1.1^{}` = `1579b02545` (`git ls-remote`), the submodule status,
and the identity/labels of the running `cppworker:gpu-r902` image.

**What b12969 → v1.1.1 gives (8 commits):**

- `rpc : fix stale alloc_size cache entry reused for larger src tensor` (#33611)
  — directly relevant to our RPC layout path;
- `sync : ggml` and `ggml : bump version to 1.2.0`;
- Vulkan `pool1d`, Hexagon CONV2D_DW moves/optimizations, UI slideshow.
- RPC protocol is unchanged (11.0.0), so v1.1.1 master/donor nodes are compatible.
- The stand's `GET /api/v1/backends` reports `llamaBuild.latestStable = v1.1.1`
  and `relation = up_to_date`.

**Upstream master on 2026-12-16:** `3f4c934b95` (2026-12-16), **385 commits**
ahead of v1.1.1; the latest **stable** GitHub release is still **v1.1.1**, with no
v1.1.2/v1.2 tag. Notable in master:

- `RPC_PROTO_MAJOR_VERSION` **11 → 12**;
- RPC: erase cached graphs when a buffer is freed (#34669), single-op
  `SUPPORTS_OP` (#34414), large transport refactor;
- CUDA/CPU: BF16 kernels/fusions (SSM_CONV/GATED_DELTA_NET, MMVQ/MMVF, RMS_NORM,
  RoPE), MoE tiles/MMQ, AVX-VNNI Q4_K repack, tiled flash-attn with
  quantized/asymmetric KV;
- speculative/MoE: draft/target compute buffers sharing, expert cache; new model
  support (Qwen4-Exp Hadamard, DSpark/Spark2.5, Clef-2, Qwen3.5 fixes, etc.).

**Candidate check (temporary context, pin unchanged):**

- Project patches: `0003-rpc-session-loss.patch` applies; `0001-rpc-tcp-keepalive.patch`
  **does not** — `transport.cpp` was refactored, the patch had to be rebased.
- New upstream dependency: `libmtmd.a` now requires **libvendor-wuffs.a**
  (stb → Wuffs). The CPU image built only after adding `-lvendor-wuffs` to
  `CGO_LDFLAGS`; GPU `go-builder` also needs `COPY build/vendor/wuffs`, and the
  C-bridge tests need wuffs linkage.
- With those two adjustments the CPU image `cppworker:candidate-cpu` built;
  `/info` reported `llama_build=3f4c934b95`, `rpc_proto=12.0.0`; on CPU the
  `food-0.5b-v2-f16` model loaded and produced valid `/api/chat` output.
- CUDA build/benchmark of the candidate and a live GPU run were not performed:
  the pin was not changed, and the second stand's GPU was left alone.

**Recommendation:** stay on v1.1.1. Moving to master now requires a major RPC
update (12.0.0; mixed nodes are rejected by R115/R486), rebasing the local patch,
and wuffs linkage in every build/test stage; master is not a release yet. Take the
next stable tag as a separate task: update the submodule, port the keepalive patch,
add wuffs to the build/tests, then update all nodes together and rerun the
RPC/chat/KV regression.
