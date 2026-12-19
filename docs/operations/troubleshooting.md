# OllamaLegion Troubleshooting Guide

> **Version:** 3.1 (2026-06-29) — added §10 "Live metrics = 0 for cppworker backend" + link to [`cppworker-metrics-collection.md`](../api/cppworker-metrics-collection.md)
> **Related documents:** [`runbook-tools.md`](runbook-tools.md) — detailed runbook for tools/tool_calls, [`cppworker-model-params.md`](../features/cppworker-model-params.md) — n_ctx/Per-Model Profiles, [`cppworker-metrics-collection.md`](../api/cppworker-metrics-collection.md) — metrics architecture, [`audit-2026-06.md`](../../.cline/audit-2026-06.md), [`../.clinerules`](../../.clinerules)

## Table of Contents

1. [Common Load Balancer Errors](#1-common-load-balancer-errors)
2. [n_ctx Overflow: Diagnostics and Resolution](#2-n_ctx-overflow-diagnostics-and-resolution)
3. [ReloadLoopLimitError (HTTP 413)](#3-reloadlooplimiterror-http-413)
4. [Backend Marked as Unhealthy](#4-backend-marked-as-unhealthy)
5. [HTTP 5xx / "Server disconnected" on Heavy Models](#5-http-5xx--server-disconnected-on-heavy-models)
6. [Tools/tool_calls — Reset or Empty Response](#6-toolstool_calls--reset-or-empty-response)
7. [TransferEncodingError During Streaming](#7-transferencodingerror-during-streaming)
8. [NVIDIA Container Toolkit Issues](#8-nvidia-container-toolkit-issues)
9. [Agent → Ollama: Limitations](#9-agent--ollama-limitations)
10. [Live metrics = 0 for cppworker backend](#10-live-metrics--0-for-cppworker-backend)
11. [Logging and Debugging](#11-logging-and-debugging)
12. [AutoTune, Streaming and Large Loads (R230–R231)](#12-autotune-streaming-and-large-loads-r230r231)
13. [Related Documents](#13-related-documents)

---

## 1. Common Load Balancer Errors

### 1.1 Agent does not connect to the load balancer

**Symptoms:**
- The agent does not appear in the backends list.
- The agent logs show `connection refused` / `timeout`.

**Solution:**

```bash
# 1. Verify the load balancer is reachable
curl -v http://<balancer-ip>:18081/api/v1/health

# 2. Check the firewall
sudo ufw status  # Linux
netsh advfirewall show allprofiles  # Windows

# 3. Inspect the agent logs
docker logs deployments-agent-1

# 4. Check BALANCER_URL inside the container
docker exec deployments-agent-1 sh -c 'echo $BALANCER_URL'
```

**Possible causes:**
- Incorrect URL.
- Firewall blocking port 18081.
- The load balancer is not running.
- Docker network issue between containers (for cppworker auto-registration).

### 1.2 Backend is marked as unhealthy

**Symptoms:** `b.status === 'unhealthy'` or `'offline'` in `/api/v1/backends`.

**Solution:**

```bash
# 1. Check Ollama directly
curl http://<ollama-host>:11434/api/tags

# 2. Check the agent (if present)
curl http://<agent-host>:18032/health

# 3. Check the network
ping <ollama-host>
telnet <ollama-host> 11434
```

**See also:** [`agent-deployment.md`](agent-deployment.md), Troubleshooting section.

### 1.3 503 "model is loading"

**Symptom:** Right after the first request to a large model, the response is 503.

**Cause:** cppworker is blocked on `LoadModel` (30-60 sec), so the next request sees `errModelIsLoading`.

**Solution:**
- Wait for the model to finish loading (cppworker will return `loading: true, retryAfterMs: 3000`).
- Or increase `Balancing.RequestTimeout` to 300-600 sec (see [`configuration.md`](../getting-started/configuration.md)).

---

## 2. n_ctx Overflow: Diagnostics and Resolution

### 2.1 Symptoms

```
"requested n_ctx=128000 exceeds model's effective n_ctx=4096"
```

or

```
HTTP 400 / 413: n_ctx too large for current load
```

### 2.2 Full Problem Flow

```
Cline → {"model":"gemma-4-E4B-...","options":{"num_ctx":128000}}
  ↓
Load balancer:
  1. ExtractNumCtxFromBody(body) = 128000
  2. ResolveNumCtx(model, body, backendID):
     - Tier 1 (body): 128000
     - Tier 2 (maxNumCtxForModel):
       ├─ GetModelProfileNumCtx() = 0 → skip
       ├─ GetDefaultModelProfileNumCtx() = ??? ← ⚠️ If 4096 — clamping!
       └─ getModelLoadedCtxFromMetrics() — not reached
     - Result: clamped 128000 → 4096
  3. ApplyCppCtxHeader → X-Cpp-Ctx: 4096
  ↓
CppWorker:
  1. buildGenerationParams: NCtxOverride = 128000 (from body)
  2. applyCppCtxHeader: body 128000 > headerLimit 4096 → CLAMP → 4096
  3. Inference with n_ctx = 4096
  4. Prompt > 4096 → bridge code 2 (ErrNCtxNeedsReload)
  ↓
Load balancer:
  1. ParseCppWorkerError → NCtxError
  2. handleNCtxReload → DecideReloadBackend:
     - AutoReloadNCtx = false → DecisionNoOp
  3. HTTP 413/400 to client
```

### 2.3 Step-by-Step Diagnostics

```bash
# 1.1 Check defaultModelProfile.contextLength in config
curl -s http://localhost:18081/api/v1/config | jq '.defaultModelProfile.contextLength'
# Expected: 0 or null
# If 4096 — config was not updated!

# 1.2 Check the RAM fallback on cppworker
docker exec deployments-cppworker-gpu-1 sh -c 'echo $CPPWORKER_RAM_FALLBACK_N_CTX'
# Expected: "true"

# 1.3 Check n_ctx auto-reload on the load balancer
curl -s http://localhost:18081/api/v1/config | jq '.balancing.nctxReload'
# Expected: an object with autoReloadNCtx: true

# 1.4 Direct generation test with a large num_ctx
curl -X POST http://localhost:18081/api/generate \
  -H 'Content-Type: application/json' \
  -H 'X-API-Token: <token>' \
  -d '{"model":"<model.gguf>","prompt":"Hello","options":{"num_ctx":32000}}'
```

### 2.4 Resolution

#### Option A: Per-Model Profile

```bash
# Create a profile for a specific model
curl -X PUT http://localhost:18081/api/v1/cppworker/model-profiles/gemma-4-E4B-it-Q4_K_M \
  -H "Content-Type: application/json" \
  -d '{"contextLength": 32768, "batchSize": 1024, "numGpuLayers": -1}'

# Apply (reload on all backends)
curl -X POST http://localhost:18081/api/v1/cppworker/model-profiles/gemma-4-E4B-it-Q4_K_M/apply
```

See also: [`cppworker-model-params.md` §3-4](../features/cppworker-model-params.md).

#### Option B: Update `config.json`

Remove `defaultModelProfile.contextLength` (or set it to 0):

```diff
- "defaultModelProfile": {
-   "contextLength": 4096,
-   ...
- }
+ "defaultModelProfile": {
+   "contextLength": 0,
+   ...
+ }
```

#### Option C: Enable RAM fallback + auto-reload

```env
# .env.bundled
CPPWORKER_RAM_FALLBACK_N_CTX=true
CPPWORKER_RAM_FALLBACK_MAX_N_CTX=128000
LB_NCTX_RELOAD_ENABLED=true
LB_NCTX_RELOAD_MAX_N_CTX=131072
LB_NCTX_RELOAD_VRAM_SAFETY_FACTOR=0.85
```

### 2.5 "The client asks for 131072, but the model loads with 32768" (R397)

**Symptom.** On an idle backend, a request with `options.num_ctx=131072` raises
the model with a window of 32768, while the request itself receives `413 n_ctx_infeasible`:
`requested num_ctx=131072 exceeds operator limit auto_reload_max_n_ctx=32768`.

**Decision chain (visible in the balancer logs, one line per link):**

```
ResolveNumCtx / maxNumCtxForModel: profile is a load hint, clamping to physical ceiling
  profile_hint_n_ctx=32768  physical_ceiling=131072
ensureModelLoadedOnBackend: auto-loading model
  requestedNumCtx=131072  contextPerSeq=...      ← the window the load will use
preflightNCtxReload: num_ctx decision
  body_num_ctx=131072  profile_num_ctx=32768  chosen_source=body
```

Where the window can be "eaten" (all four places are checked in turn):

1. **The auto-growth ceiling.** `LB_NCTX_RELOAD_MAX_N_CTX` (env) prevents a
   client request from raising the window by itself. The ceiling is raised by the
   window declared by the operator: `contextLength` in the model profile. R397 added a
   second source — `contextLengthMax` with `contextLengthAuto: true` (until then the
   "auto" mode was dead: the maximum was not used anywhere, and a request for 131072 always
   ran into env).
2. **The profile key.** R397.1: the profile `Qwen3.8-27B` is now also found for the model
   `Qwen3.8-27B-UD-Q4_K_M` (previously `GetModelProfile` required an exact key, and
   the profile ceiling simply did not see it — loading found the profile, but the ceiling did not).
3. **Substituting the profile window into the load.** R397: the profile fills the window ONLY
   if the request did not set a single field. Previously `contextLength` from the profile
   was substituted even with an explicit `contextPerSeq`, and then rule R255 chose the
   total (32768) and discarded per-seq — the model loaded smaller than requested.
4. **`primary: true` in the profile** — "the model settings are fixed by the operator,
   the client request does not change them". R401 (2026-11-05) disabled this mode: the flag
   no longer forbids window growth and does not substitute the client's `num_ctx` (it was our
   invention from R83 and contradicted the balancing policy, see §2.7). The value in
   the old profile remains, but has no effect and is removed when the profile is saved
   from the WebUI.

**What to check:**

```bash
# 1. Does your model have a profile of its own (the key may be shorter than the file name)
curl -s -H 'X-API-Token: <token>' http://localhost:18081/api/v1/cppworker/model-profiles | jq '.models["Qwen3.8-27B"]'

# 2. Which window will go into the load and what bounds the ceiling
curl -s 'http://<host>:18092/api/models/effective?model=<model>&ctx=131072&kvCacheType=q4_0' \
  -H 'Authorization: Bearer <token>' | jq '.effective, .memory'
```

In the log after the fix, the load looks like this: `contextPerSeq=131072`,
`physical_ceiling=131072`, and the worker writes `n_ctx=262144, n_ctx_seq=131072`
(with `parallel=2`, the total window = the client window × slots).

### 2.6 "Apply and reload" does not apply / affects another backend (R398)

**Symptoms.** The "Apply and reload" button reports success, but the model did
not reload; or other nodes appear in the response and the dialog
(`cppworker-donor`, `fake-donor`, `10-126`, `ASTR-19`, `WIN-19`) with
`dial tcp ... connection refused`; the window settings from the model card are not
applied.

**Causes and what was done.**

1. `GetAllBackends()` builds a slice from a map, and the order differs between calls.
   The reload loop of apply checked the filter against `GetAllBackends()[i]`, and
   loaded `GetAllBackends()[i]` from a SECOND call — the index could point to another
   node: the selected backend was not reloaded, and a different one was reloaded. R398: one
   snapshot of the composition for the whole apply, iteration by value.
2. Known-offline nodes are no longer poked: in the dialog they are marked `skipped`
   ("backend is offline"), not with a red cross.
3. Deleting a backend now reaches `config.json`. Previously `RemoveBackend`
   cleaned only the runtime and `state.json`, so after a restart the deleted node
   came back and apply/loads poked it again.
4. With `primary: true`, the "fixed window" is taken from the metrics of the SPECIFIC
   model (otherwise from its profile). Previously it was read as
   `LastKnownNCtx(backendID)` — a per-backend value, so after reloading
   another model the primary model was "fixed" at its 32768, and the client's
   `num_ctx` was silently substituted downward. The flag itself is disabled in R401 (§2.7).

**How to check where the apply went:**

```bash
curl -s -X POST -H 'X-API-Token: <token>' -H 'Content-Type: application/json' -d '{}' \
  'http://localhost:18081/api/v1/cppworker/model-profiles/<model>/apply?backend=<selected-backend-id>' | jq .backends
# exactly the selected backendId with status=reloaded is expected; other nodes must not appear
```

`primary: true` is the operator's policy: the client's `num_ctx` does not change the model's
window. If the client must be able to raise the window, clear the flag in the model
card.
**Fast full settings sweep:** `scripts/audit-webui-settings.ps1` (R399).
It runs the SAME HTTP calls that the WebUI makes: all hot settings
(save → read → restore), all model profile fields (on a real profile
and on a temporary one with all fields), load-defaults, backend labels/role, cluster
config, the "Load" and "Apply and reload" buttons (with `-Apply`).
Destructive operations (config import, terminating sessions, image apply) are skipped
deliberately and printed as SKIP.

```bash
powershell -NoProfile -ExecutionPolicy Bypass -File scripts/audit-webui-settings.ps1 `
  -Token <CPPWORKER_API_TOKEN> -Model gemma-4-E4B-it-Q4_K_M -Apply
# RESULT: PASS=96 FAIL=0 SKIP=11
```

### 2.7 "Raised the window in the card, but the balancer stops at 131072" (R400/R401)

**Symptom.** The model profile has the window (`contextLength`) raised, for example to
262144, while the client still receives `413` with the text "the model supports
131072"; the logs show `physical_ceiling=131072` or
`resolveModelMaxContext ... clamped to context_length_max=131072`.

**Cause.** The profile card has two different fields:

| Field | What it sets |
| --- | --- |
| `contextLength` (window) | the window the model should work with |
| `contextLengthMax` (maximum context) | the upper bound of AUTO-growth |

The ceiling was taken ONLY from `contextLengthMax`, so the "maximum" left from
previous settings (131072) trimmed the just-declared window 262144 — and this
looked like a "hardcoded 131072 cap". R400: ceiling = `max(contextLengthMax,
contextLength)`; the declared window can no longer be trimmed by the maximum; the
maximum itself continues to raise the auto-growth ceiling. When saving, the WebUI raises
the maximum to the window and shows this in a hint under the field.

**What to check:**

```bash
# The ceiling the client request will see (profile + env + GGUF)
curl -s -H 'X-API-Token: <token>' http://localhost:18079/api/v1/cppworker/model-profiles | jq '.effectiveContext["<model>"]'
# If limitedBy=env and envCeiling is less than the declared window: R400 raises
# the ceiling to the window; check that contextLength in the profile is really the right one.
```

**R401: the `primary` flag is disabled.** It appeared in R83 (commit `1999663a`) at
the operator's request: the client sent its own `num_ctx`, and the balancer silently
reloaded the model for a larger window, while the required answer was "the settings
are fixed by the administrator". The flag forbade window growth, substituted the client's
`num_ctx` with the fixed one, and disabled AutoTune. On a stand with multiple
backends this gets in the way: the policy is now different — a cold
request loads the model with its own parameters, an idle copy's window is grown if
it fits in VRAM/RAM, and a copy with a larger window is not reloaded down for
a smaller request. The flag remains in the JSON for compatibility, but affects no
single decision and is removed when the profile is saved from the WebUI.

**Full scheme of processes and answers:** WebUI → Settings → Help → "Request lifecycle: request, window, response"
(`/scheme.html`, available in every image offline, with code references);
the technical document is `docs/architecture/request-lifecycle.md`, the version with
diagrams is `docs/architecture/request-lifecycle-guide.md`.

### 2.8 "The client does not receive Think markers, then the turn breaks on a long session" (R404)

**Symptoms.** Cline/OpenWebUI, when requesting with `tools[]`, receives nothing for
minutes: neither answer deltas nor `thinking` (although the Cline UI usually has
a Think marker); then the turn breaks. In the worker log:

```
writeChatStreamResponseWithTools: reasoning отделён ...
  reasoning_len=16647  content_len=12
R188 повтор ограничен ... n_predict=4096
/api/chat stream response summary ... thinking_len=16647 final_content_len=10
  generated_tokens=4096 budget_exhausted=true done_reason=length elapsed_ms=362261
AbortWatcher: per-infer abort set ... context canceled
```

**Cause (R404).** On the tools path, the start of the reasoning block enabled holding
all output until the block CLOSED. If the `num_predict` budget ran out inside
the reasoning (a typical outcome at 4096 tokens), the block never closed:
the client did not receive a single byte, then received an empty final chunk and a **repeat
R188** with the same budget (another dose of silence). Some clients fail while
parsing such a final frame ("text part … not found"), because thinking arrived
only in the done frame, without deltas.

**What was done.** `thinking` is now streamed as deltas immediately
(`message.thinking`, `done:false`) — it cannot be a tool call;
holding remains only for `content` (where tool call markup is possible).
No generation repeat is started if at least one frame has already gone to the client.
If there is no visible answer, the final chunk carries an explanation
(`done_reason=length`), not empty content.

**R406: the budget was eaten by reasoning.** If the client's `n_predict` is exhausted and there is
no visible text (only `thinking`), the worker makes **one repeat with
reasoning disabled** (`enable_thinking=false`, the same request and budget),
so that the model still answers. Without this, `done_reason=length` on an empty answer
is interpreted by Cline as "output token limit" and triggers `overflow-recovery`:
`compacting` → `compacted` → part of the conversation disappears, the client crashes with
"text part … not found". In the worker log:

```
reasoning exhausted the output budget — retrying with thinking disabled (R406)
no-thinking retry produced output (R406) ... visible_len=...
```

If after the update Cline still shows `overflow-recovery-compacting` —
increase `max_tokens` (Cline → Advanced) or check that the new worker
is actually deployed: the R406 line in the log must appear on reasoning-only
exhaustion.

**What to check:**

```bash
# the stream must contain message.thinking frames BEFORE the final done
curl -sN -H "Authorization: Bearer <token>" -H 'Content-Type: application/json' \
  -d '{"model":"<model>","stream":true,"messages":[{"role":"user","content":"hi"}],
       "tools":[{"type":"function","function":{"name":"noop","parameters":{"type":"object"}}}]}' \
  http://localhost:18080/api/chat | head -20
# in the worker log when the budget is exhausted inside reasoning:
#   retry skipped — stream already started (R404)
```

If the client still writes "text part … not found", that is already its own parser's
issue: attach the client version and the exact frame on which it
fails (the stream above shows that thinking goes in separate frames).

### 2.9 "Part of the text disappeared after context compaction" (R405 — diagnostics)

**First, separate two different things.**

1. **Compaction is done by the client, not the balancer.** We have NO server-side compaction
   of history: cppworker does not drop messages from the prompt and does not do context
   shift — on overflow it returns a refusal (413) instead of silently cutting the beginning.
   When Cline sees an error that looks like a window overflow, it shows "context
   window exceeded — compacting and retrying", **replaces old turns with a brief
   retelling** and repeats the request. The old text then disappears from the conversation
   by the client's design, not because we lost it.
2. **Loss inside the current answer** is already our stream. It is checked by the worker
   log: `streamed_content_bytes` (sent as deltas) versus
   `final_content_len` (text only in the final frame). If
   `streamed_content_bytes=0` and `final_content_len>0`, the answer arrived ONLY in the
   done frame: a client that assembles the answer from deltas may not show it.
   This is a separate class (holding from the start of the answer: JSON/service token/reasoning
   block), and it must be fixed pointwise based on such a log.

**Why compaction could start "suddenly".** Before R402/R403 the client saw
`/api/show.context_size` as the TOTAL window (twice what is available per slot) and
`eval_count` without reasoning: it underestimated how full the window was, sent too
long a history, got a real overflow/413 — and started compaction
(losing old turns). After the image update:
- `/api/show.context_size` = window per slot; `context_size_total` and `parallel` exist;
- `eval_count` includes reasoning;
- `parallel=1` by default (slots no longer split the window in half).

Therefore, after updating the worker and reloading the model, compaction must
come later and only at the real limit.

**What to send if text keeps disappearing:**

```bash
# 1. The worker summary line at the moment of loss (streamed_content_bytes vs final_content_len)
docker logs --since 10m <cppworker> 2>&1 | grep 'stream response summary' | tail -5

# 2. Balancer lines about auto-continuation (if the answer was length and the balancer
#    was gluing a continuation; a gluing error also causes a "missing" piece)
docker logs --since 10m <balancer> 2>&1 | grep -iE 'auto.continue|continuation' | tail -20

# 3. If the answer arrived ONLY in the done frame (nothing in deltas), the balancer writes:
#    "done-chunk is the only carrier of the answer (no deltas) — R405 diagnostic"
docker logs --since 10m <balancer> 2>&1 | grep 'only carrier of the answer' | tail -5

# 4. What window the client considers its own: Cline → Advanced → Context Window
#    and /api/show.context_size (they must match, otherwise the client compacts for no reason)
```

If step 2 shows that a continuation was glued and a piece of text was lost —
this is a gluing defect (`auto_continue.go`), and it is treated separately by specific
lines. Without this data, changing the stream/gluing at random is not allowed: it is easy to get
duplicated text instead of loss.

### 2.10 How to trace Cline requests (CLI and VS Code) and run the acceptance

**Why.** When Cline shows COMPLETE / a break / compaction, you need to see what
exactly the client sent and what it received, rather than guessing from the balancer logs.

**Trace proxy** (no dependencies, changes nothing in the response):

```bash
node scripts/cline-trace-proxy.js --port 18090 --target http://127.0.0.1:18080 --out C:\temp\cline-trace.ndjson
```

In Cline, set the base URL to `http://127.0.0.1:18090` (both the OpenAI and Ollama paths
are forwarded as is). `cline-trace.ndjson` will contain request bodies
(`request_body`) and response bodies (`response_body` / `response_stream` + the raw stream in
`cline-trace.streams/<id>.ndjson`). In VS Code this field is at the provider
(OpenAI-compatible / Ollama) in the Cline settings.

**Cline CLI** (verified on 3.0.74):

```bash
cline auth openai -b http://127.0.0.1:18090/v1 -k local-test-key -m <model> \
  --config %TEMP%\cline-e2e-config --data-dir %TEMP%\cline-e2e-data
cline -P openai-compatible -m <model> --config %TEMP%\cline-e2e-config \
  --data-dir %TEMP%\cline-e2e-data -c <workdir> --json --auto-approve true \
  --compaction agentic -t 900 "Create hello.txt with 'hi', read it back and report."
```

`--compaction off` disables client-side context compaction (useful to separate
model/balancer behavior from compaction). In VS Code the same mode is in the Cline
settings.

**Full acceptance (what the operator asked for):** the session must exhaust the context,
go through compaction, create a file, edit a file and produce a final answer.
At minimum, the following must be recorded:

1. in the trace — `request_body` growing to the window threshold and request(s) after compaction;
2. in the worker log — `stream response summary`: `done_reason`, `budget_tokens`,
   `budget_exhausted`, `streamed_content_bytes`, `final_content_len`;
3. in the responses to the client — no `done_reason=stop` on a truncated answer
   (R394/R409), no empty answer with `length` (R406);
4. the file is created/modified and the final answer contains the result.

Note: the Cline message "The model generated only reasoning …
(finish_reason=tool_calls)" is **its own** warning for
reasoning + empty content, even when tool_calls are valid. The calls are executed
in that case; this is not a break.

**Cline in VS Code: Plan mode does not write files.** In Cline's storage
(`%USERPROFILE%\.cline\data\sessions\<id>\<id>.json`) the `prompt` field contains
`<user_input mode="plan">`. In this mode Cline does not execute `write_file`
(files do not appear in the project), although the model generates them. For the
"create a file / edit a file" acceptance, switch Cline to Act/Code mode —
this is a client setting, not a balancer one.

**Losing a turn on `write_file`.** If the model produced `tool_calls` with
`write_file`, and this pair is absent from `messages.json` entirely (the next message is
another tool), look at context compaction in `.compaction.json`: Cline could
have performed overflow-recovery (`reason: overflow_recovery_compaction`) and dropped
part of the turn. The cause is in the worker log — `done_reason=length` with
`budget_exhausted=true`; since R411 the reasoning model budget was raised to 8192 and
the server default no longer understates the client-declared `max_output_tokens`.

### 2.11 "The worker is stuck: active_queries=1, the GPU is idle, no answers" (R413)

**Symptoms.** In the worker's `/api/models`, `active_queries=1` and
`active_query_age_sec` is growing; GPU utilization is a few percent; in
`docker logs <cppworker>` there are no new `stream response summary` lines; the balancer holds
a slot (`activeRequests=1`), new requests wait in the admission queue with
`wait_max_sec=900` and eventually receive 503.

**Cause (R413).** A client waiting in the queue for the only slot was cancelled
at the moment the slot was freed: `releaseInternal` reserved the slot for the
waiter, but that waiter had already gone into the `ctx.Done()` branch, and nobody freed the slot.
Before R413, waiting went through `Acquire(context.Background())`, so cancellation did not
even remove the wait itself.

**What to look at.**

```bash
curl -s http://127.0.0.1:18092/api/models | jq '.models[0] | {active_queries, active_query_age_sec}'
docker logs --since 30m <cppworker> 2>&1 | grep -E "all slots busy|slot acquired|stream response summary"
```

On R413+, while waiting, `inference: all slots busy, request will wait` appears,
and after granting — `inference: slot acquired after waiting`.

**What to do.** On a build before R413, restart cppworker (the model
will load again). On R413+ the state is not reproduced; if you see it
again — take the worker goroutines (`kill -QUIT` the cppworker process) and attach
the stack: this is a new defect.

### 2.12 AutoTune reload: `unload failed: cppworker error (HTTP 401)` (R412)

**Symptoms.** The balancer log repeats:

```
autotune: triggering async reload … reason: kv_cache q4_0 → f16
autotune reload failed … unload failed: cppworker error (HTTP 401): {"error":"invalid or missing API token"}
```

The token in `.env` is the same for the balancer and the worker.

**Cause (R412).** `ApplyAutoTunePlan` passed the model name instead of the backend ID to
`ModelManager.executeLlamaCppUnload(host, port, backendID, req)`. `workerAdminToken()` did not find the backend, the
`X-API-Token` header was not set — the worker honestly answered 401. The load (`load`) received the same
ID correctly, so "unload 401, load did not even start".

**Check.** The log must not contain 401; after a successful apply, in the model
card `kv_cache_type` changes to the recommended one (for example `f16`).

**If 401 is still there.** Check that the backend has a token at all:
`curl -b cookies http://127.0.0.1:18080/api/v1/backends | jq '.backends[] | {id, hasAgent}'`
and `docker exec <balancer> printenv | grep LB_API_TOKEN`; compare with
`docker exec <cppworker> printenv | grep -E "API_TOKEN|CPPWORKER_API_TOKEN"`.

### 2.13 `<channel|>` / `</think>` is visible in the response (R414)

**Symptom.** The answer text ends with a template service marker:

```
…and finally run the check command.<channel|>
```

Cline saves it in the history, and the next turn gets corrupted context.

**Cause (R414).** On the tools path (`/api/chat` + `tools[]`), content is cut
as a raw buffer and does not pass through `ReasoningStreamState`; the closing gemma-4
channel marker did not get into the tool-marker holdback window and went out as text.

**Check.** In `streamed_content_bytes`/the raw stream there is no `<channel|>`,
`</think>`, `<|turn>`; reasoning markers remain in `thinking`
(the `message.thinking` field), not in `content`.

**R418 (2026-11-03): template tokens in the middle of the text.** A separate case —
not a reasoning marker but a turn token (`<|user|>`, `<|im_start|>`, `<|im_end|>`,
`<|assistant|>`…). A live Qwen3.8-9B answer: `"ок\n<|user|>\nОтветь одним словом:
нет. Кон"` — `trailingToolTokens` cleaned only the TAIL, and the token in the middle went out
to the client. Now: it is cut from the finished text (`cleanFinalContent`), from
streaming deltas (`stripServiceTokensKeepSpaces`), and a partially assembled token at the tail
is held by the same holdback as R414.

### 2.17 Qwen3.8: the model thinks even with `think=false`, and `num_predict` is eaten by reasoning

**Symptom.** A request with `"think": false` and `num_predict: 140` returns
`content: ""` + `thinking` of 140 tokens and the explanation "only reasoning".
With `num_predict: 600` — 600 tokens, of which about 150 are visible, the answer is truncated.

**Cause.** This GGUF build has **no chat_template** (`/api/show` →
`"template": ""`): the worker builds the prompt the legacy way, and `enable_thinking=false`
is applied only through the native template. The model (Qwen3.8 distill) keeps
reasoning, and the client budget goes into thinking.

**What to do.**

- Do not set a small `num_predict` on the client (Cline): with the reasoning-policy
  budget of 8192 (R411/R415), thinking + the answer fit.
- For short answers, install the model's native chat_template (from
  `tokenizer_config.json` in HF); then `enable_thinking=false` will start working;
  until then `think=false` only means "do not show reasoning", not "do not think".
- `done_reason=length` is honest in this case: the budget is exhausted; the R406 repeat
  (without reasoning) works on the tools path; for requests without `tools` it does not exist.

### 2.14 Cline cuts the answer at 4096 tokens and "compacts" an almost empty history (R411)

**Symptom.** In a Cline session: `usageBefore.inputTokens ≈ 1700`,
`reason: overflow_recovery_compaction`, part of the conversation disappeared; in the worker log
`n_predict=4096, budget_exhausted=true, done_reason=length`.

**Cause (R411).** Native `/api/chat` left `n_predict` at the bridge default
4096 even for reasoning models; `/v1` for the same models already gave 8192.
Gemma-4 with thinking (~2 KB) hit 4096 in the middle of the answer, and Cline treats
`done_reason=length` as "output token limit" and starts overflow-recovery.

**Check.** In the summary, `n_predict=8192` now (if the client did not set
`num_predict`/`max_tokens`); with an explicit `num_predict` — exactly it; with
`max_output_tokens < 8192` — the client's bound.

**Configuration.** `CPPWORKER_DEFAULT_N_PREDICT_REASONING` (default 8192).
Lowering it brings the cuts back; raising it increases turn time on a weak card.

### 2.15 AutoTune reloads the model after every answer (R416)

**Symptoms.** A cycle in the balancer log:

```
autotune: triggering async reload … kv_cache q8_0 → q4_0 (quality fix)
autotune: triggering async reload … kv_cache q4_0 → q8_0 (quality fix)
```

Each reload is unload + load (~80 s). The client sees "the model is slow"; in
the worker's `/api/models`, `state=loading` almost constantly, the request counter grows,
and `loaded_at` changes after every answer.

**Cause.** The analysis builds the "optimal" KV-cache from the FREE VRAM at the moment
of measurement: after q8_0 there is less free → "optimal is q4_0"; after q4_0 there is more →
"optimal is q8_0". Both states are non-optimal relative to each other. The same
loop existed for layers (`-1`/`-2` with already full offload), for an unknown `n_ctx`
(0 in the metrics) and for the "saved" context (ContextSize = the current one, but
`NeedsReload` considers it a change).

**What was done (R416, R416b, R416c, R416d).**

- an explicit `kvCacheType` in the model profile is not challenged by AutoTune;
- the KV type changes no more than once per 30 minutes per (backend, model) pair;
- `layers=-1` is not a reload target if the model is already fully on GPU;
- a window recommendation is not built if the actual window is not yet known (0);
- after the guards, a plan with no real change (only the saved context) is not
  applied.

**Check.** In the log after requests there are only `autotune: … suppressed (R416)` /
`layers=-1 skipped … (R416b)`; `triggering async reload` lines are absent;
the model's `loaded_at` does not change between answers.

**R419: AutoTune no longer changes the KV-cache itself.** Changing the KV type is a quality
choice, not a consequence of "how much VRAM is free now", so by default
(`LB_AUTOTUNE_KV_MODE=recommend`) AutoTune only shows a recommendation in the
panel, and it can be applied manually (the "apply plan" button /
`POST /api/v1/admin/autotune/{id}/apply`). To restore the previous behavior:
`LB_AUTOTUNE_KV_MODE=auto` (then the profile and the R416 hysteresis apply).
Any other value = `recommend`.

### 2.16 A model on 8 GB VRAM: what fits, the VRAM reserve and switching models

Short practice (details in `docs/operations/model-8gb.md`):

1. **Arithmetic.** Full offload is possible if
   `weights + KV + compute ≤ memoryFree − CPPWORKER_VRAM_OVERHEAD_MB`.
   The default reserve is 2048 MB: on an 8 GB card that leaves ~5.0 GB, so
   9B-Q4 (5.38 GB) loads partially (29/32 layers) and generates ~1.5 tok/s.
   A reserve of 512 MB gives ~6.5 GB — 9B-Q4 loads with all layers and gives ~8-15 tok/s.
2. **Where to change it.** `CPPWORKER_VRAM_OVERHEAD_MB` in `deployments/.env`
   (passed by compose into the worker container). A smaller reserve means a larger window and
   more layers on the GPU, but less protection against OOM at very large `n_ctx`.
3. **How to switch the model.** The `.gguf` file is placed in
   `D:\ollama-legion-models` (bind `/app/models`); the model profile with
   `contextLength`/`kvCacheType`/`numGpuLayers` is set via
   `PUT /api/v1/cppworker/model-profiles/{name}` (or the card in the WebUI);
   the old model is unloaded with `POST /api/…/models/unload`.
4. **Check after loading.** `/api/models`: `gpu_layers_actual` must be
   `>= n_layers` (full offload), `state=loaded`, `context_size` — the desired
   window; in the worker log — `model loaded … gpuLayers=N`.

---

## 2a. `llama_build_env_ignored=true` in `/api/info`: the llama.cpp version comes only from the image (R862)

**What this means.** Since R862 the llama.cpp version (commit, date and RPC protocol version)
is set **only when the image is built**: the build arguments `LLAMA_BUILD` /
`LLAMA_BUILD_DATE` / `RPC_PROTO` are baked into the image as
`ENV CPPWORKER_LLAMA_BUILD_BAKED` and into the binary via ldflags
(`-X pkg/version.LlamaCommit`). The worker reads its identity FROM THE IMAGE
(`pkg/version`), not from the runtime env, so `CPPWORKER_LLAMA_BUILD` and
`CPPWORKER_LLAMA_BUILD_DATE` are **ignored** at startup. If they are still
set (compose/`.env`), the log will contain a WARN
`CPPWORKER_LLAMA_BUILD/_DATE заданы, но ИГНОРИРУЮТСЯ`, and `/api/info` will return
`llama_build`/`llama_build_date` (what is baked into the image), `llama_build_source`
(the source is the baked identity, not the runtime env), `llama_build_env`
(only if the variable is set), `llama_build_env_ignored=true` and
`llama_build_mismatch=false`: the version cannot be overridden at startup, and
the env ↔ image mismatch does not affect compatibility.
RPC compatibility is still checked by the separate gate R115/R486 against the baked
"commit + `RPC_PROTO`" pair (`internal/cppbackend/rpc_version_gate.go`).

**Live trace (before R862).** In the second stand's archive (2026-11-16) there was
`llama_build=b1b770d90` versus `llama_build_env=0eadefebd` and
`llama_build_mismatch=true` — exactly the case R862 removed: `.env`
overrode the version, and the panel showed a mismatch. Now such a line must not be
kept in `.env`: `scripts/check-image-tags.ps1` fails if
`deployments/.env` contains `CPPWORKER_LLAMA_BUILD` or `CPPWORKER_LLAMA_BUILD_DATE`
(the version is set only when the image is built). `deployments/.env.example` and
`deployments/docker-compose.stack.yml` do not have these variables, and they are not
passed into the container.

**How to fix it (operator side):**

```bash
# 1) what is really baked into the image and what is set in env
curl -s :18092/api/info | jq '{llama_build, llama_build_date, llama_build_source, llama_build_env, llama_build_env_ignored, llama_build_mismatch}'

# 2) remove CPPWORKER_LLAMA_BUILD/_DATE from deployments/.env and recreate the service:
docker compose --profile full --profile worker up -d cppworker-gpu

# 3) only rebuilding the image on the required c/llama.cpp pin changes the version:
scripts/build-containers.ps1   # passes build args LLAMA_BUILD / LLAMA_BUILD_DATE / RPC_PROTO
```

**Why it is not fixed in the repository.** The stand values (`CUDA_BASE` and others)
live in `deployments/.env` (not versioned); the repository only contains the baked fact
(`docker/cppworker/Dockerfile.gpu`, `ENV CPPWORKER_LLAMA_BUILD_BAKED`). Legacy path:
an old image without a baked identity still falls back to the env value, but marks it as
legacy — such an image must be rebuilt.

## 2b. Logical repetitions in model answers (R864)

**Symptom.** The agent repeats the same reads/commands, the model "answers the same
thing", a long session goes in fits and starts. Before R864 this was explained by three different
defects in the mechanics, not by model settings.

**Diagnostic chain (in order, do not skip).**

1. **The client repeats the request, not a model "loop".** Look in the balancer log:

   ```bash
   docker logs loadbalancer 2>&1 | grep 'R758'
   # R758: первый байт пришёл поздно — клиент может отвалиться по таймауту и повторить ход
   #   first_byte_ms=68492 stage=upstream backend=... model=...
   # R758: клиент ПОВТОРАЕТ тот же запрос (второй и следующий ответ модели — это
   #   новая генерация по тому же телу) ... repeat_count=2 elapsed_sec=... last_status=503
   ```

   If there is R758, it is treated by waiting (queue, window, layers), not by "looping":
   see [repeated-answers-r758.md](repeated-answers-r758.md). The repeat counts
   without grep are in `GET /api/v1/diag/summary` → section `repeats`.

2. **The repeat detector and "weak turns".** The same `R758` tracker counts repetitions
   of turns (`repeat_count`), and `R776` counts repetitions of TOOL CALLS:

   ```
   R776: инструмент вызывается повторно с теми же аргументами — цикл остановлен
     signature=... repeat_count=3
   ```

   `R776` is the only case where the balancer/worker intervenes in the answer:
   the third identical call is not returned to the client; instead, a regular
   `done=true` with an explanation arrives.

3. **`reasoning_sent=false` — the model does not see its own plan.** In the worker log:

   ```
   writeChatStreamResponseWithTools: reasoning отделён от ответа
     reasoning_len=9400 content_len=... reasoning_echo=false reasoning_sent=false
   ```

   In the live A10 archive this was the case in **47 of 47** turns: 9.4K characters of reasoning (up to
   34.8K) reached neither the client nor the history. After R864 the input side
   is fixed: if the client returned `thinking`/`reasoning`/`reasoning_content` in
   the history, the think-block is restored in the prompt before `content`. The echo TO THE CLIENT
   remains opt-in (R470: Cline puts `thinking` into the answer text).

4. **`R838` — history compaction.** Look for:

   ```
   R838: тела закрытых вызовов сжаты до стабильного дайджеста
     messages_changed=... bytes_removed=... boundary=last_user_turn tool_results=kept_verbatim
   ```

   After R864 the line MUST contain `boundary=last_user_turn` and
   `tool_results=kept_verbatim`: compaction does not enter the active chain, and
   tool results are not cut out. Argument bodies are replaced with a stable
   digest `[тело аргумента было передано инструменту: N символов, sha256=…]` —
   without the former "get it again", which provoked repeated reads. If
   `bytes_removed` grows on every turn with an unchanged history — look at
   `CPPWORKER_HISTORY_COMPACT` and `CPPWORKER_PREFIX_STATE` (§3 in
   [history-and-repetition.md](history-and-repetition.md)).

5. **`503` from a window reload.** Live A10 archive: the worker reported
   `loaded_n_ctx=131072` with `required=131072`, the reload was skipped, but
   the coordinator did not learn the actual window (`known_n_ctx=0`), the R771 wait
   could not prove coverage — and the client received `503 + Retry-After` for a turn that
   was already being served. After R864, skipping the reload is **success**:

   ```
   nctx_reload: окно уже покрывает цель — перезагрузка не нужна, запрос будет обслужен (R864)
   ```

   That is, `503` on an already covered window is a defect, not the norm; details —
   [nctx-reload-wait-serve-r771.md](nctx-reload-wait-serve-r771.md).

6. **`409 assistant_modified`.** The line `R765: контекст расходится — запрос
   отклонён (409)` with the reason in the body. On an agent turn the client appended its own
   assistant answer (tool-call echo), and the former strict 409 forced it to
   rebuild the history and repeat the turn. After R864, for turns with tools this is
   a `warn`:

   ```
   R864: assistant-сообщение изменено на агентском ходу — обслуживаем без 409
     (тело истории проверяется отдельно)   AcceptedBy=agent_tools_r864
   ```

   A strict `409` remains for prose — there the divergence really means
   substitution of the context.

7. **The whole stand snapshot.** `GET /api/v1/diag/bundle` — a zip with
   `summary.json` (it has the `repeats` section), `balancer-logs.txt`, `flags.txt` and
   worker archives (`backends/<id>.bundle.zip`). That is enough to
   analyze the case without copying logs manually.

**What is NOT implemented.** Canonical session history on the server (option A) and
keepalive in the stream while reasoning is held; full transfer of reasoning to the client
remains opt-in. Details — [history-and-repetition.md](history-and-repetition.md)
§7.

## 3. ReloadLoopLimitError (HTTP 413)

### 3.1 Symptoms

```
"reload attempts exceeded maximum of 3 per 60 sec window"
```

or in cppworker logs:
```
RAM fallback: cycle limit reached, refusing reload
```

### 3.2 Cause

cppworker tried to reload 3 times within 60 sec, but every time it hit the same error (n_ctx overflow). This is a guard against infinite reload loops.

### 3.3 Resetting the Counter (R-6)

**Current state:** the only way is `docker restart deployments-cppworker-gpu-1`.

**After R-6** (in progress):

```bash
# Load balancer (counter on the balancer side):
curl -X POST http://localhost:18081/api/v1/nctx-reload/cppworker-gpu-1/reset

# CppWorker (counter on the cppworker side):
curl -X POST http://localhost:18081/api/v1/cppworker/reset-reload-counter
```

### 3.4 Before Resetting

1. Eliminate the root cause (e.g. lower `num_ctx` in the request, add VRAM, unload other models).
2. Check `max_vram_n_ctx` in the logs.
3. Restart only after the cause is resolved.

### 3.5 422 `n_ctx_infeasible` when RAM is less than the model weights (mmap)

**Symptom.** A 27B model (16.4 GB) on a machine with 20 GB RAM, `n_ctx=131072`, `kvCacheType=q4_0`,
and `useMmap` enabled in the WebUI — the load is refused:

```
422 n_ctx_infeasible: requested n_ctx=131072 exceeds the physically feasible max 82824
(max_vram_n_ctx=0, max_ram_n_ctx=82824, gguf_max_context=262144)
```

**Rule (R396, 2026-11-04).** The memory check considers RESIDENT in RAM:

- the KV cache and buffers — always (they cannot be evicted);
- model weights — only without mmap.

With `use_mmap`, the model file is page cache: pages are not dirtied and
can be evicted under pressure, so their permanent presence in RAM cannot be required.
KV and buffers, as well as the system reserve (`RAM − 4 GiB`), remain mandatory.

**The price is honest.** If RAM does not hold the working set of weight pages, part of the weights will be
re-read from disk on every token — the answer becomes slower. This is the operator's conscious
choice: they make it by enabling mmap.

**How to check that the mode is accounted for** (the endpoint is informational and loads nothing):

```bash
curl -s 'http://<host>:18092/api/models/effective?model=Qwen3.8-27B-UD-Q4_K_M&ctx=131072&kvCacheType=q4_0' \
  -H 'Authorization: Bearer <token>' | jq '.effective, .memory | .stage?, .feasible?, .max_ram_n_ctx?, .memory_breakdown.mmap_weights?'
```

In the response, `effective.use_mmap` is the applied mode (`request` / `profile` / `default`
/ `loaded`), and in `memory.memory_breakdown` there is `mmap_weights: true` and the
`memory breakdown` line has the explanation `weights via mmap (file-backed, RAM counts KV only)`.

If `useMmap` in the model profile/settings is really enabled, and the refusal remains —
it means the KV cache and buffers already do not fit in RAM: reduce `n_ctx`, enable
`kvCacheType=q4_0` (saves KV about 2.6 times versus f16) or add RAM.

---

## 4. Backend Marked as Unhealthy

### 4.1 Diagnostics

```bash
# Status of all backends
curl -H 'X-API-Token: <token>' http://localhost:18081/api/v1/backends | jq

# Specific backend (by ID)
curl -H 'X-API-Token: <token>' http://localhost:18081/api/v1/backends/cppworker-gpu-1
```

### 4.2 Causes and Solutions

| Cause | Symptom | Solution |
|---|---|---|
| Ollama is not running | `curl 11434` → connection refused | `systemctl restart ollama` |
| Firewall | timeout | open the port |
| Wrong host/port | 503 on health check | fix in WebUI → Backends → Edit |
| Backend is overloaded | `status=healthy`, but responses return 503 | lower `MaxConcurrentRequests` |
| Agent is not registering | `b.hasAgent === false` | verify `BALANCER_URL` |

---

## 5. HTTP 5xx / "Server disconnected" on Heavy Models

### 5.1 Cause

`Balancing.RequestTimeout` (default 30 sec) fires before `clampNPredictToFitContext` finishes a long generation.

### 5.2 Solution

```json
// config/config.json
{
  "balancing": {
    "requestTimeout": 600   // 10 minutes
  }
}
```

Or via ENV: `LB_REQUEST_TIMEOUT=600`.

You can also increase `CPPWORKER_WRITE_TIMEOUT`:

```env
CPPWORKER_WRITE_TIMEOUT=1800  # 30 minutes
```

---

## 6. Tools/tool_calls — Reset or Empty Response

**This is the most common problem when working with OpenWebUI / Cline / Roo Code.** A detailed step-by-step runbook is in [`runbook-tools.md`](runbook-tools.md).

### 6.1 Quick Scenario Summary

| Symptom | Scenario | Where to look |
|---|---|---|
| HTTP 413 on the first request with tools | **A** — RAM fallback disabled for tools | `cmd/cppworker/inference.go:491` |
| First request OK, second one returns empty NDJSON | **B** — clamping n_predict with `has_tools=true` | `cmd/cppworker/nctx_clamp.go`, `cmd/cppworker/inference.go` (clamp) |
| Infinite reload loop, 503 | **C** — `ReloadLoopLimitError` | `cmd/cppworker/inference.go` |
| Tool_call appears in `content`, but `tool_calls=null` | **D** — Hermes/Mistral detection | `internal/balancer/llamacpp_toolcall_detector.go` |
| HTTP 5xx / "reset by peer" | **E** — WriteTimeout/RequestTimeout timeouts | see §5 |

### 6.2 Acceptance Criteria (Before Debugging)

1. `CPPWORKER_VERBOSE=true` on cppworker.
2. `data/state.json` (balancer) — list of backends and their statuses.
3. Load balancer logs: `parsed request`, `[BALANCER → BACKEND]`, `heartbeat write failed`.
4. cppworker logs: `clamping n_predict`, `RAM fallback`, `bridge code N`.
5. Basic transport tests:
   ```bash
   go test ./tests -run "TestDebugOpenWebUI_ToolCalls_Scenario" -tags llama_stub -count=1 -v
   ```
6. Inference tests:
   ```bash
   go test ./cmd/cppworker -run "TestApplyCppCtxHeader|TestClampNPredict|TestReloadDisabledForTools|TestParseToolCalls" -tags llama_stub -count=1 -v
   ```

### 6.3 "Answer arrived in one piece / empty content while the turn took minutes" (R867)

**Symptom.** The turn summary `stream response summary` shows
`streamed_content_bytes` about 2, `final_content_len=0`, `emitted_len` of
1.1–1.6 KB, sometimes `content_sealed=true` or `hold_kept_reasoning=true`. The
client (Cline) receives an empty answer or everything in one frame at the end,
although the model generated thousands of characters. Live A10 archive
(2026-12-09, Qwen3.8-27B): 33 of 33 turns looked like this, and in 8 of them the
client received about 2 bytes while 1.1–1.6 KB sat in the buffer.

**Cause (before R867).** The `reasoning_content` / `content` / `tool_calls`
boundaries were guessed by text markers. While the reasoning block stayed open,
output was held (R471/R482); after the 20 s / 32 KB timeout `content` was
"sealed" (R827) and the final frame zeroed it. The text was generated and sat in
the buffer, but never reached the client.

**What to check after the upgrade (R867).** The chat template now defines the
channels (`common_chat_session` of llama.cpp), and `content` is streamed
immediately.

| Summary field | Value | Meaning |
|---|---|---|
| `chat_parse` | `true` | the turn was parsed structurally: content/reasoning/tool_calls come from the template parser |
| `chat_parse` | `false` + `chat_parse_fallback` | the previous text path ran; the reason is in the field |
| `chat_parse_content_bytes` | >0 | bytes of content that passed through the parser (regardless of delivery) |
| `streamed_content_bytes` + `final_content_len` | = visible text | invariant: nothing lost, nothing duplicated |
| `content_sealed` | `false` | the structured path never seals content |

Fallback reasons (`chat_parse_fallback`): `content_only` — the template produced
no PEG parser; `tools_not_supported` — the template does not describe structured
calls (we stay on the heuristic, otherwise the call would be lost);
`reasoning_not_modeled` — the template does not describe the reasoning block
with `think:true`; `generation_prompt_mismatch` — the prompt tail did not match
the session generation prompt (see `session_prompt_tail`/`prompt_tail` in the
WARN); `create: ...` — the template failed to render for this message set.

**Unclosed call block.** If the model stops before `</tool_call>`, the markup
lands in `content` (the PEG parser does not treat such a block as a call). The
content tail is held by a small window; when the marker appears, streaming stops
and the call itself is recovered by the text parser (turn events:
`chat_parse_markup_in_content` → `chat_parse_call_recovered`). If recovery is
impossible, the client receives the `chat_parse_markup_unrecovered` explanation
and the call body never reaches the answer.

**Kill switch.** `CPPWORKER_CHAT_PARSE=0` (values `0/off/false/no/legacy`)
returns the previous text path in full — no image rebuild needed. Use it when
the llama.cpp auto-parser mis-parses a specific template.

**Regression test (no GPU, no weights).** The Qwen3.8 template is loaded from
`c/bridge/testdata/qwen38_9b_chat_template.jinja`, and fixtures repeat A10
turns:

```bash
cd c/bridge/tests && mkdir -p build && cd build
cmake .. && make test_chat_parse_r867 && ./test_chat_parse_r867
```

CI runs it in the `test-c-bridge` job through ctest. It also checks the
"sum of deltas = final field" invariant on chunks of 1/2/3/5/17/64 bytes:
without UTF-8 alignment the partial parse flipped channels and the client saw
the reasoning twice (details in `docs/architecture/bridge-api.md`, R867
section).

---

## 7. TransferEncodingError During Streaming

### 7.1 Symptoms

```
Error: write tcp: ..."write: broken pipe"
or
TransferEncodingError: chunked transfer encoding failed
```

### 7.2 Cause (Fixed on 2026-06-08)

Previously: cppworker returned a JSON error for a streaming request, the load balancer tried to proxy it as NDJSON, but Go added `Transfer-Encoding: chunked`, which broke the client.

### 7.3 Current Behavior

`internal/balancer/llamacpp_transport.go:proxyRequestLlamaCpp` checks the upstream response `Content-Type`:
- If `application/json` (error) → proxy as JSON, **do not** enter the SSE reader.
- If `text/event-stream` → normal streaming.

`resp.Header.Del("Transfer-Encoding")` was removed — Go manages this automatically.

### 7.4 If the Error Persists

Check the `Content-Type` from cppworker:
```bash
curl -v -X POST http://localhost:18092/api/chat -H "Content-Type: application/json" -d '{"model":"x","stream":true}' 2>&1 | grep -E "^< Content-Type"
```

The expected value is `text/event-stream` or `application/x-ndjson`, **not** `text/plain` and not missing.

---

## 8. NVIDIA Container Toolkit Issues

### 8.1 GPU Not Visible Inside the Container

```bash
# Check on the host
nvidia-smi

# Check inside the container
docker run --rm --gpus all nvidia/cuda:12.2.0-base-ubuntu22.04 nvidia-smi
```

If the second command fails → NVIDIA Container Toolkit is not installed.

**Installation:** see https://docs.nvidia.com/datacenter/cloud-native/container-toolkit/latest/install-guide.html

### 8.2 Windows: GPU Is Not Passed Through

1. Docker Desktop → Settings → General → ✅ Use WSL 2.
2. Resources → WSL Integration → ✅ Enable integration.
3. Install the NVIDIA Driver for WSL2: https://developer.nvidia.com/cuda/wsl.

See also: [`agent-deployment.md` §Windows](agent-deployment.md).

---

## 9. Agent → Ollama: Limitations

> **This is an architectural limitation of Ollama, not a bug in OllamaLegion.**

Ollama **does not expose a public REST API** for changing its runtime config. The agent can:
- ✅ Read metrics (`/api/ps`, `/api/tags`, `/api/show`).
- ✅ Send metrics to the load balancer.
- ✅ Apply limits via heartbeat.
- ❌ Change Ollama's `numGPU`, `num_parallel`, `num_threads` directly.

The only ways to change Ollama config:
- Environment variables when Ollama is started (`OLLAMA_NUM_PARALLEL`, `OLLAMA_MAX_LOADED_MODELS`).
- The `~/.ollama/config.json` file.
- CLI arguments when running `ollama serve`.

**What is NOT implemented (and not planned):** an Agent → Ollama config mechanism via heartbeat.

---

## 10. Live metrics = 0 for cppworker backend

> **This is expected poller behavior, not a bug.** Detailed architecture: [`cppworker-metrics-collection.md`](../api/cppworker-metrics-collection.md).

**Symptom:** on the Dashboard / Backends / Models / GGUF Models tabs, the `cppworker-gpu` backend shows `GPU Usage: 0%`, `VRAM Used: 0 MB`, `CPU: 0%`, `RAM: 0 MB`. The list of loaded models (LoadedModels) **may** still be populated.

**Root cause:** the poller in the load balancer (`internal/balancer/llamacpp_metrics_poller.go`) only collects `GET /api/models` and `GET /api/models/load/progress`. It has no NVML access to the cppworker GPU, it does not sample CPU/RAM from the cppworker host, and it does not publish `requests_per_second`. For live hardware metrics, an **agent sidecar** is required.

**Quick diagnostics:**

```bash
# 1. Check whether the backend has an agent
curl -H "X-API-Token: $LB_TOKEN" http://localhost:18081/api/v1/backends | \
  jq '.backends[] | select(.id | contains("cppworker")) | {id, type, hasAgent}'
# If hasAgent=false — the agent is not running, see below.

# 2. If hasAgent=true but metrics are 0:
docker exec <agent-container> nvidia-smi
# If "command not found" — the image was built without nvidia-container-toolkit.
```

**Solution:** deploy an agent alongside cppworker:

| Scenario | Compose file |
|---|---|
| Sidecar to an existing balancer | `deployments/examples/docker-compose.cppworker-with-agent.yml` |
| Standalone (all-in-one) | `deployments/examples/docker-compose.cppworker-with-agent.standalone.yml` |

For the full architecture of poller vs agent, the legacy `BackendType=""`, and all troubleshooting scenarios — see [`cppworker-metrics-collection.md`](../api/cppworker-metrics-collection.md).

**NB:** do **not** modify the poller (`llamacpp_metrics_poller.go` is read-only). This is an intentional separation of responsibilities: the poller handles models, the agent handles hardware.

---

## 11. Logging and Debugging

### 11.1 Log Levels

| ENV | Level |
|---|---|
| `LOG_LEVEL=debug` | maximum verbosity |
| `LOG_LEVEL=info` (default) | basic |
| `LOG_LEVEL=warn` | warnings only |
| `LOG_LEVEL=error` | errors only |

### 11.2 Format

| ENV | Format |
|---|---|
| `LOG_FORMAT=json` (default) | structured JSON |
| `LOG_FORMAT=text` | human-readable |

### 11.3 Viewing Logs

```bash
# Load balancer
docker logs -f deployments-loadbalancer-1

# CppWorker with verbose
docker logs -f deployments-cppworker-gpu-1 2>&1 | grep -E "clamping|RAM fallback|bridge code|tool_calls"

# PowerShell
docker logs -f deployments-loadbalancer-1 2>&1 | Select-String "tools|chat_id|stream|/v1/chat"
```

### 11.4 NVML Debugging (Linux)

```bash
# Check nvidia-smi in the agent
docker exec deployments-agent-gpu-1 nvidia-smi

# Enable NVML verbose
docker exec deployments-agent-gpu-1 sh -c 'NVML_DEBUG=1 ./agent'
```

### 11.5 Useful Debug ENV Variables

```bash
# Load balancer
LOG_LEVEL=debug LOG_FORMAT=text
BALANCING_DEBUG=true  # does not exist; example only

# CppWorker
CPPWORKER_VERBOSE=true
```

---

## 12. AutoTune, Streaming and Large Loads (R230–R231)

Three live symptoms that look like "a bug in the model", but each one has a concrete
cause in the stack. All three are closed and are checked by scripts.

### 12.1 AutoTune reports "0 GB free" and suggests `num_gpu_layers=-2` / `q4_0`

**Symptom (A10 24 GB, ctx 131072, KV q8_0, 16 layers):** the recommendations show
`free=0.0GB`, `-2` in the layers and `q4_0`; after the reload it became worse than on
the first load.

**Why it happened:** GPU/System metrics arrive in **MB**, while the analysis expected
**bytes** (20000 MB turned into 0.0 GB); besides, the budget was computed from what is
left with the model already loaded instead of the reload budget (`free + occupancy` of
that model); `n_kv_heads`/`head_dim` are absent from `/api/models`, and without them KV
cannot be computed.

**What to do:**
1. Update the images to R230+ (`balancer:r230+`, `cppworker:gpu-r231+`).
2. Check the report: `GET /api/v1/backends` → `autoTune.models[].recommendations`.
   Signs of correctness: there is a "budget N GB" with numbers, there is no `-2`, no `0.0GB`.
3. Live check: `pwsh -File scripts/verify-autotune-r230.ps1`
   (PASS — the budget is computed, the recommendations are explained, `-2` is absent).
4. If there are no recommendations at all while a model is loaded — check that
   `autoTuneEnabled=true` and that `/api/models` returns `n_layers` (otherwise the
   analysis conservatively leaves the layout alone — this is expected).

**Important:** in streaming, autotune is applied AFTER the response (the model is idle),
and the actual configuration is verified against the plan. Under continuous traffic a
reload may be declined as "busy" — that is an honest refusal with cool-down, not a
silent success.

### 12.2 Cline: `</think>` in the response body, duplicated text, session aborted

**Symptom:** the response shows `</think>` (or `<end_of_turn>`), the reasoning text is
repeated in the main answer, the stream ends without `[DONE]` — Cline waits for the end
and aborts the session.

**Causes (R231):**
- the R91 fallback "unclosed reasoning → content" was applied to the stream: reasoning
  went out through a second channel and then as a copy into `content`;
- extra closing markers stayed in the visible text;
- the balancer's SSE filter received bare JSON instead of `data: {...}` and in fact
  cleaned nothing; the "modified" bool was treated as "drop the chunk";
- the trailing `[DONE]` was emitted only with auto-continue enabled.

**What to do:**
1. Update the balancer and the worker to R231+; the client does not need a restart.
2. Check: `node scripts/verify-stream-r231.js` — 3 runs, criteria:
   content does not duplicate reasoning, no markers, `[DONE]` exactly once and last,
   empty content only with `finish_reason=length`.
3. Client contract (OpenAI+Ollama, including tools): `node scripts/clients/contract-suite.js`.
4. If the symptom remains after the update — look in the worker log for the line
   `блок размышлений не закрыт` (it shows why `length`) and check that the client does
   not switch on its own "stream parser" that expects a different format.

### 12.3 Loading a 15+ GB model is aborted ("model load cancelled")

**Symptom:** `runAsyncLoad: background load failed ... stopped at 0% of weights`,
and earlier in the log — `загрузка модели не завершилась за отведённое время` and a
goroutine stack.

**Cause:** the load watchdog (`CPPWORKER_LOAD_STALL_SEC`, default 300 s) considers the
load stalled if the progress callback does not move for a long time. On a slow disk a
15 GB GGUF takes 280–480 s to read, and the default kills it — even though the load was
going normally.

**Solution:** in `deployments/.env` set
`CPPWORKER_LOAD_STALL_SEC=1200` and recreate the worker
(`docker compose ... up -d --force-recreate cppworker-gpu`). Check:
`/api/models` → `state=loaded`, and in the log `model loaded successfully`.

---

## 13. Related Documents

- [`runbook-tools.md`](runbook-tools.md) — **detailed step-by-step runbook for tools/tool_calls** (scenarios A-E).
- [`cppworker-model-params.md`](../features/cppworker-model-params.md) — n_ctx + Per-Model Profiles.
- [`cppworker-metrics-collection.md`](../api/cppworker-metrics-collection.md) — **architecture of cppworker metrics collection: poller vs agent**.
- [`rpc-benchmark-qwen38.md`](../features/rpc-benchmark-qwen38.md) — RPC gain measurement (methodology and numbers).
- [`agent-deployment.md`](agent-deployment.md) — agent deployment.
- [`installation.md`](../getting-started/installation.md) — installation.
- [`audit-2026-06.md`](../../.cline/audit-2026-06.md) — implementation status.
- [`../.clinerules`](../../.clinerules) §14 — common pitfalls.

---

## Connection Issues

### Cannot connect to load balancer

**Symptoms:** `curl http://localhost:18081/api/v1/health` fails

**Solutions:**
1. Verify the balancer is running:
   ```bash
   docker ps | grep loadbalancer
   # or
   ps aux | grep ollama-balancer
   ```
2. Check logs:
   ```bash
   docker logs ollamalegion_loadbalancer_1
   ```
3. Verify the port is not in use:
   ```bash
   netstat -tuln | grep -E '18080|18081'
   ```
4. Check firewall rules:
   ```bash
   sudo ufw status  # Ubuntu
   sudo firewall-cmd --list-all  # CentOS/RHEL
   ```

### CORS errors in WebUI

**Symptoms:** Browser console shows CORS errors

**Solutions:**
1. Access via nginx proxy (not directly as `file://`)
2. Use Docker Compose which includes the nginx reverse proxy
3. If accessing directly, add the API base:
   ```
   http://localhost:18080/?api_base=http://localhost:18081
   ```

---

## Backend Problems

### Backend shows as unhealthy

**Symptoms:** Backend status is "unhealthy" in WebUI

**Solutions:**
1. Verify Ollama is running on the backend:
   ```bash
   curl http://backend-ip:11434/api/tags
   ```
2. Check if the agent is running:
   ```bash
   curl http://backend-ip:18032/metrics
   ```
3. Verify network connectivity:
   ```bash
   ping backend-ip
   telnet backend-ip 11434
   ```
4. Check backend logs:
   ```bash
   docker logs ollama-agent-1
   ```

### Models not appearing in the list

**Symptoms:** The Models tab shows no models or an incomplete list

**Solutions:**
1. Verify models are loaded on the backends:
   ```bash
   curl http://backend-ip:11434/api/tags
   ```
2. Restart backend registration:
   ```bash
   # Delete and re-add the backend
   curl -X DELETE http://localhost:18081/api/v1/backends/backend-id
   curl -X POST http://localhost:18081/api/v1/backends -d '{"id":"...","host":"..."}'
   ```

---

## Performance Issues

### High queue depth

**Symptoms:** Many requests waiting in the queue

**Solutions:**
1. Check whether the backends are overloaded:
   ```bash
   curl http://localhost:18081/api/v1/cluster | jq '.backends[].activeRequests'
   ```
2. Force a rebalance:
   ```bash
   curl -X POST http://localhost:18081/api/v1/queue/rebalance
   ```
3. Add more backends
4. Increase `maxConcurrentRequests` on the backends:
   ```bash
   curl -X PUT http://localhost:18081/api/v1/backends/backend-id \
     -d '{"maxConcurrentRequests": 16}'
   ```

### Slow response times

**Symptoms:** Requests take unusually long

**Solutions:**
1. Check GPU metrics:
   ```bash
   curl http://localhost:18081/api/v1/cluster | jq '.backends[].gpu'
   ```
2. Verify the model is loaded (not swapping):
   ```bash
   curl http://backend-ip:11434/api/ps
   ```
3. Check disk I/O on the backends
4. Reduce `maxConcurrentRequests` if GPUs are overloaded

---

## Docker Issues

### Container won't start

**Symptoms:** `docker compose up` fails

**Solutions:**
1. Check port conflicts:
   ```bash
   netstat -tuln | grep -E '18080|18081|6379|5432'
   ```
2. Verify Docker Compose version (2.0+):
   ```bash
   docker compose version
   ```
3. Pull latest images:
   ```bash
   docker compose pull
   ```
4. Rebuild:
   ```bash
   docker compose build --no-cache
   ```

### GPU not available in the container

**Symptoms:** The agent shows no GPU metrics

**Solutions:**
1. Verify the NVIDIA Container Toolkit:
   ```bash
   nvidia-ctk --version
   ```
2. Test GPU access:
   ```bash
   docker run --rm --gpus all nvidia/cuda:12.0-base nvidia-smi
   ```
3. Check the Docker GPU runtime:
   ```bash
   docker info | grep -i runtime
   ```
4. Add `--gpus all` or use `docker-compose.agent.gpu.yml`

### Build fails with `short read: expected N bytes ... unexpected EOF`

**Symptoms:** any `docker build` of an image based on the CUDA base
(`cppworker:gpu-*`, `imageworker:cuda-*`) fails while resolving layers:

```
#14 ERROR: short read: expected 2343401679 bytes but got 580885939: unexpected EOF
ERROR: failed to build: failed to solve: failed to compute cache key: short read ...
```

Identical failures on several stages at once mean neither code nor free space: this
is a **truncated base-image layer** in the local store. `docker pull` reports
`Already exists` and fails with the same `short read` — the local blob is shorter
than the manifest declares.

**Confirm it is the base layer, not the project:**

```powershell
docker pull dockerhub.timeweb.cloud/nvidia/cuda:12.2.0-devel-ubuntu22.04
# short read ... → the layer really is broken locally
```

**Fix — fetch the same digest from another mirror:**

```powershell
docker pull mirror.gcr.io/nvidia/cuda:12.2.0-devel-ubuntu22.04
# Pull complete, Digest: sha256:c4e81887e4aa...  (exactly what the build asks for)
docker build -t ollama-legion/cppworker:gpu-<sha> -f docker/cppworker/Dockerfile.gpu .
```

The build then uses the local layer and does not touch the network for the base. If
`mirror.gcr.io` is unreachable, any other registry with the same digest works too
(`--build-arg CUDA_BASE=<registry>/nvidia/cuda`).

### C: drive is almost full — move the Docker disk (Windows)

**Symptoms:** `docker system df` shows tens of GB while the system disk has a few GB
left, and builds start failing with `no space left on device`.

**What matters (verified on Docker Desktop 4.4x / engine 29.6.2):**

- Engine data lives in one file, `%LOCALAPPDATA%\Docker\wsl\disk\docker_data.vhdx`
  (44.6 GB in our case).
- The "Disk image location" setting in `settings-store.json` (`"DataFolder"`) is
  **ignored by this version**: the key is stored, but the disk is still mounted from
  the old path. Verify by fact: the file at the new location must be locked by the
  running engine while the old copy is free.
- The working approach is a **junction for the data directory** on another disk.

**Procedure (data preserved, stack returns by itself — `restart: unless-stopped`):**

```powershell
docker desktop stop                 # both WSL distros must report Stopped
robocopy "$env:LOCALAPPDATA\Docker\wsl" "D:\Docker" /E /COPY:DAT /R:2 /W:2 /NFL /NDL /NP
Rename-Item "$env:LOCALAPPDATA\Docker\wsl\disk" "disk.old"
cmd /c mklink /J "$env:LOCALAPPDATA\Docker\wsl\disk" "D:\Docker\disk"
docker desktop start
```

Verify the move actually happened:

```powershell
# the file on D: must be locked, and the old copy free
docker info --format '{{.DockerRootDir}}'
docker images --format '{{.Repository}}:{{.Tag}}' | Measure-Object   # images survived
```

Only then delete `disk.old` (otherwise C: does not gain any space). `docker desktop
start` restarts the containers that were running according to their restart policy;
profile-only services (`agent`, `rpc-node`) that are not part of the usual set must be
stopped: `docker stop ol-stack-agent ol-stack-rpc-node`.

**Caveats.** The junction survives Docker Desktop restarts but not a reinstall; after
an upgrade, re-check that the disk is still on D: (`LinkType: Junction` on the
directory, and the D: file locked by the engine). Move the whole `wsl\disk` directory,
not just the `.vhdx`: the engine looks the file up by the relative path
`disk\docker_data.vhdx`.

---

## WebUI Issues

### Blank page or incomplete rendering

**Symptoms:** WebUI page is empty or only partially loaded

**Solutions:**
1. Clear the browser cache (Ctrl+Shift+R)
2. Check the JavaScript console for errors (F12)
3. Verify the API is accessible:
   ```bash
   curl http://localhost:18081/api/v1/health
   ```
4. Force a refresh: add `?v=2` to the URL

### Monitor page shows "No data"

**Symptoms:** The Monitor tab displays no information

**Solutions:**
1. Wait for the first data fetch (2-5 seconds)
2. Click the "Retry" button
3. Enable demo mode to verify the UI works:
   - Open the browser console: `enterDemoMode()`
4. Check the CORS configuration
5. Verify the API base URL:
   - Open the console: `API_BASE`
   - Set it manually: `localStorage.setItem('monitorApiBase', 'http://localhost:18081')`

### Theme not applying correctly

**Symptoms:** The dark/light theme does not switch

**Solutions:**
1. Clear `localStorage`:
   ```javascript
   localStorage.removeItem('ollamalegion_theme')
   ```
2. Hard refresh (Ctrl+Shift+R)
3. Check whether `localStorage` is enabled in the browser

### Icons missing after copying the WebUI to an offline host

**Symptoms:** Some or all Font Awesome icons are blank; text and layout are fine.

**Causes and checks:**
1. **All icons are blank** — the `webfonts/` directory was not copied. The fonts
   live in `webui/webfonts/fa-*.woff2` and are requested by
   `css/font-awesome.min.css`. Copy `webui/css`, `webui/js`, `webui/img` and
   `webui/webfonts` next to the pages (the Docker images copy them by directory
   mask). Check:
   ```bash
   curl -I http://<host>/webfonts/fa-solid-900.woff2   # must be 200
   ```
2. **One specific icon is blank** (for example HuggingFace) — Font Awesome 6 Free
   has no brand glyph for it. Since R238c it is drawn by a local SVG mask
   `webui/img/huggingface.svg`; make sure `webui/img/` was copied too.
3. Run the static check:
   ```bash
   python scripts/check_webui_assets.py
   ```
   It fails on external CDNs, missing local assets and unknown `fa-*` classes
   (an unknown class renders as an empty icon).

---

## Getting Help

1. **Check logs first:**
   ```bash
   docker compose logs loadbalancer
   docker compose logs agent
   ```

2. **Verify API health:**
   ```bash
   curl -v http://localhost:18081/api/v1/health
   ```

3. **Enable debug logging:**
   ```bash
   LOG_LEVEL=debug docker compose up
   ```

4. **Report issues:** [GitHub Issues](https://github.com/BarsSky/ollamalegion/issues)

## Docker Desktop does not start: the data disk is full (2026-10-31)

A live case on this stand, which happened twice in one day (the second time during a cppworker
build, `failed to receive status: rpc error ... EOF`, then
`Docker Desktop is unable to start`).

**Symptoms.** `docker ps` answers `request returned 500 Internal Server Error` or
`Error response from daemon: Docker Desktop is unable to start`; containers are stopped;
`wsl -l -v` shows the distributions as `Stopped`; in
`%LOCALAPPDATA%\Docker\log\host\com.docker.backend.exe.log` an endless
`still waiting for the engine to respond to _ping ... HTTP 503` repeats. Restarting Docker
Desktop does NOT always help; `wsl --update` may fail with `HTTP_E_STATUS_FORBIDDEN`
(no network/proxy).

**Cause (check FIRST).** The Docker data disk is full: on this stand it is moved
to `D:` through a junction `%LOCALAPPDATA%\Docker\wsl\disk` → `D:\Docker\disk`, and the disk itself
is occupied by the data image `docker_data.vhdx` (we had 107 GB with 400 GB used on `D:`).
With zero free space, the WSL distribution can neither grow nor start, and the engine
does not come up — while the message "Docker Desktop is unable to start" does not name
the cause.

```
Get-PSDrive C,D | Select-Object Name,@{n='freeGB';e={[math]::Round($_.Free/1GB,1)}}
Get-ChildItem D:\Docker\disk | Select-Object Name,@{n='GB';e={[math]::Round($_.Length/1GB,1)}}
```

**What to do.**

1. Free space on the disk that holds the `.vhdx` (move large files to another
   volume — reversible), then start Docker Desktop again. A restart WITHOUT free space
   will not help: the engine has nowhere to write.
2. Once the engine comes up — free space INSIDE it:
   `docker system df`, `docker builder prune -f`, `docker image prune -a -f`
   (on our stand, each cppworker build under CUDA adds several GB).
3. After freeing space, run the cppworker build with `--build-arg CUDA_ARCH=86`
   (for an RTX 3070): the full set of architectures takes hours to build and eats tens of GB.

**A side effect worth knowing.** If the image build failed and
`deployments/.env` is already switched to the new tag, `docker compose up` will not find the image and
the worker will stay down. Rule: a successful `docker build` first, only then edit
the tag in `.env`. In this incident the tag was returned to the last built image (`bfd4b753`).
