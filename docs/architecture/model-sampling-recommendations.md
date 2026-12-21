# Per-model sampling recommendations (R1092)

This document describes per-model `temperature`, `top_p`, `top_k`
recommendations: where they live, how they are applied to requests, how a client
overrides them, and why changing them does not require a model reload.

## 1. Storage

Recommendations are part of the balancer's per-model profile
(`LlamaCppModelProfile.RecommendedSampling`), not hidden worker constants and
not a heuristic based on the model name.

```json
{
  "contextLength": 32768,
  "recommendedSampling": {
    "temperature": 0.6,
    "topP": 0.95,
    "topK": 20
  }
}
```

Fields are pointers: absent means "no recommendation"; an explicit `0` is a
meaningful value. A `PUT` replaces the object as a whole; omitting
`recommendedSampling` preserves the old value, explicit `null` clears it. Valid
ranges: `temperature` `[0, 2]`, `topP` `[0, 1]`, `topK` `[0, 200]`.

## 2. Precedence

One order is used on all text surfaces:

1. explicit client sampling;
2. the model profile's `recommendedSampling`;
3. the worker's current fallback/default.

Explicitness follows the protocol:

- **OpenAI** (`/v1/chat/completions`, `/v1/completions`): fields are pointers, so
  the presence of a field, including `0`, is an explicit client decision;
- **native `/api/chat`/`/api/generate`**: `options.* = 0` is Ollama's "not set"
  semantics (Cline sends zeros for every option). An explicit zero is possible
  through top-level `temperature: 0`; a non-zero `options.*` value is explicit;
- an operator recommendation `temperature: 0` is stored and passed as an
  explicit value; other recommendations are injected into the request body and
  the corresponding native `options.*`.

No separate top-level field for explicit `top_p/top_k = 0` on the native surface
was introduced (user decision: discuss extra parameters later).
`options.top_p/top_k = 0` remains "not set" there, and a recommendation of `0`
for these two native fields is indistinguishable from absence. On the OpenAI
surface field presence, including `0`, is preserved.

The balancer never rewrites `tools`, messages, tool names, descriptions or
arguments. It only fills missing sampling fields.

## 3. R249 and sampling

R249 (greedy on tool follow-up) remains a fallback only: it applies when the
history contains a tool result and no effective sampling is set. If the client
sent explicit sampling or the model recommendation was applied, R249 does not
override it. Every R249 activation emits a separate info log line
(`R249: tool follow-up greedy fallback...`) so a sampling reset is immediately
visible.

## 4. Reload policy

| Parameter | Changes model | Reload required |
|---|---:|---:|
| `recommendedSampling.temperature/topP/topK` | no | **no** |
| `contextLength`, `contextPerSeq`, `parallel` | yes | yes |
| `numGpuLayers`, `batchSize`, `flashAttn`, `numa`, `useMmap`, `kvCacheType` | yes | yes |
| `enableReasoning` and other load parameters | yes | yes |

Recommendations are read by the balancer on every request. The WebUI saves them
through `PUT /api/v1/cppworker/model-profiles/{name}` without calling `/apply`;
the save does not interrupt active requests or reload the model. Launch
parameters in the same editor still require "Apply and reload".

## 5. WebUI

On the GGUF **Models** tab, each model's information shows
`sampling recommendations: temperature=... · top_p=... · top_k=...` or "not
set". The expanded model-parameters editor has a separate "Sampling
recommendations" block with "Save recommendations (no reload)". An empty field
means no recommendation; `0` means an explicit zero.

## 6. Verification

- API: profile round-trip, explicit `0`, `null`, preservation when the field is
  omitted, validation.
- Balancer: matrix "client absent / 0 / non-zero / recommendation / no
  recommendation" for native and OpenAI; `messages`/`tools` preservation.
- Worker: exact values in `buildGenerationParams`, explicit `0`, R249 does not
  override effective sampling, R249 fallback remains without sampling.
- WebUI: card line, recommendation fields, `PUT` without `/apply`, explicit `0`.
- Live check: Qwen profile with `0.6/0.95/20`, Cline-like request, info log
  `sampling resolved`, no reload when recommendations change.

## 7. Boundaries

Recommendations are not a safety net replacing R776 and not a substitute for
fixing the model. R776 still stops identical calls. Empty tool-result semantics
belong to the client/adapter layer and are not rewritten in core. The second
stand is not affected by this change.
