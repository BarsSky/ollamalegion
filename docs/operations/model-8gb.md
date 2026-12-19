# A model on 8 GB VRAM: choice, loading, switching (R415/R416)

Practice for a stand with one 8 GB card (for example, RTX 3070 / A10 8 GB) and
`cppworker` managed by the balancer. The numbers are from the live stand on 2026-11-03
(Qwen3.8-9B-Distill-uncensored-heretic.Q4_K_M, 5.38 GB).

## 1. What fits: simple arithmetic

Full offload (all layers on GPU) is possible if

```
weights + KV-cache + compute buffers  ≤  memoryFree − CPPWORKER_VRAM_OVERHEAD_MB
```

- **weights**: the `.gguf` size minus tensors that stay on CPU
  (token_embd/output — a few percent);
- **KV-cache**: for hybrid models (SSM/Mamba layers) it is small; for ordinary
  attention models ≈ `2 × n_layers × n_kv_heads × head_dim × ctx × bytes`;
  `q8_0`/`q4_0` reduce it by 2/4 times;
- **compute buffers**: ~0.5-0.7 GB with `batch=256` and flash-attention;
- **reserve** (`CPPWORKER_VRAM_OVERHEAD_MB`, default 2048): subtracted from
  free VRAM before the calculation; memfit uses it to decide how many layers go to GPU.

On an 8 GB card (~7.05 GB free after unloading), the 2048 reserve leaves ~5.0 GB:
that means **9B-Q4 (5.38 GB) does not load completely** — memfit picks
29-33 layers out of 32+ and computes part on CPU (≈1.5 tok/s). A reserve of 512 gives ~6.5 GB:
9B-Q4 loads all layers (33/32) and delivers **8-15 tok/s**.

Practical guidelines for 8 GB (reserve 512, ctx 16k, KV q8_0):

| Class | Q4_K_M | Full offload | Speed (≈) |
|---|---|---|---|
| 4B | ~2.5 GB | yes | 20-40 tok/s |
| 9B | ~5.4 GB | yes (just fits) | 8-27 tok/s |
| 14B | ~9 GB | no (partial, 60-70 % layers) | 3-6 tok/s |
| 27B | ~15 GB | no (a few layers) | <1 tok/s |

**Verified live on Qwen3.8-9B (hybrid, small KV):** a 32k and even a
**64k** window load all layers (`gpu_layers=33/32`) with reserve 512 — for hybrid
models KV barely grows with the window. A short answer at 16k takes ≈5-8 s, at 32k ≈9 s;
prefill of ~12k tokens ≈30 s (≈400 tok/s). The first request after idle-unload (10 min)
pays ~90-170 s for loading.

⚠️ **The balancer's prompt estimate is conservative for Cyrillic** (1 character ≈ 1 token
in `pkg/tokencount`): on repeated Russian text it overestimates by ~5 times
(12k real tokens → 59k estimate) and may trigger an unnecessary window growth to the
cap. For now this is handled by the cap reserve (`LB_NCTX_RELOAD_MAX_N_CTX`), not by
a better estimate; the exact fix is to count the prompt with the model tokenizer near
the window boundary (see the plan in troubleshooting §2.16).

## 2. Where models live and how to download

`/app/models` inside the worker container is a **bind** to `D:\ollama-legion-models`.
Downloading can be done any way; the worker itself will see a new `.gguf` (scanner
`/api/models/files`, TTL 30 s). Check:

```bash
curl -s http://127.0.0.1:18092/api/models/files | jq '.files[].name'
```

Direct HF link (example):

```bash
curl -L -C - -o "D:\ollama-legion-models\<name>.gguf.part" \
  "https://huggingface.co/<repo>/resolve/main/<file>.gguf?download=true"
# after completion rename .part -> .gguf
```

Keep an unfinished file under the `.part` name: the scanner sees a `.gguf` only
after the rename.

## 3. Model profile (window, KV, layers)

The profile is set through the API (or the model card in the WebUI):

```bash
curl -b cookies -X PUT \
  "http://127.0.0.1:18080/api/v1/cppworker/model-profiles/<model-name>" \
  -H "Content-Type: application/json" -H "X-CSRF-Token: <csrf>" -d '{
    "contextLength": 16384,
    "batchSize": 256,
    "numGpuLayers": -1,
    "flashAttn": true,
    "useMmap": true,
    "kvCacheType": "q8_0",
    "contextLengthAuto": true,
    "contextLengthMax": 32768,
    "parallel": 1,
    "notes": "8 GB: 16k ctx, q8_0 KV, full offload"
  }'
```

- `numGpuLayers: -1` — "all layers"; `-2` — "auto" (memfit decides);
- `kvCacheType: q8_0` saves VRAM; `q4_0` is even more frugal, but quality is lower;
- an explicit `kvCacheType` in the profile is **not challenged** by AutoTune (R416);
- `contextLength: 16384` — a compromise for 8 GB; `contextLengthMax: 32768`
  allows auto-growth if VRAM permits.

## 4. Loading and switching

The first request lazily loads the model:

```bash
curl -s http://127.0.0.1:18080/api/chat -H "Content-Type: application/json" -d '{
  "model":"<model-name>",
  "messages":[{"role":"user","content":"Say OK"}],
  "stream":false,"think":false,"options":{"num_ctx":16384}
}'
```

Unload the old model to free VRAM:

```bash
curl -X POST "http://127.0.0.1:18092/api/models/unload?name=<old-model>" \
  -H "X-API-Token: $CPPWORKER_API_TOKEN"
```

Check that everything loaded:

```bash
curl -s http://127.0.0.1:18092/api/models | jq '.models[] | {name,state,gpu_layers_actual,n_layers,context_size,kv_cache_type}'
# gpu_layers_actual >= n_layers  → full offload
```

Worker log: `model loaded … gpuLayers=33` and
`auto-adapting GPU layers … stage=exact_fit`.

## 5. Typical errors

| Symptom | Cause | What to do |
|---|---|---|
| `state=loading` after the answer, `loaded_at` changes | AutoTune reload loop | R416+: check that there is no `triggering async reload`; use a profile with an explicit `kvCacheType` |
| `gpu_layers_actual` < `n_layers`, ~1.5 tok/s | VRAM reserve 2048 leaves no room | `CPPWORKER_VRAM_OVERHEAD_MB=512` and reload the model |
| loading fails, log says `~llama_context` | OOM on unload/load (two models in VRAM) | unload the old model, then load the new one |
| `413 n_ctx_infeasible` at ctx 32k | 32k does not fit on 8 GB with this KV/layers | reduce `contextLength`/`kvCacheType` to q4_0 |
| Cline "only reasoning, no visible answer" with valid tool_calls | before R417 content received an explanation | R417+: content is empty, tool calls execute |
| answer cut off at 4096 tokens | `n_predict` default (R411/R415) | the reasoning model must be in `ReasoningArchPrefixes` (qwen3.8, gemma-4, etc.) |
