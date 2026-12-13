# Balancer behaviour: what is expected in which case (R841)

Behaviour map. The task of this document and of the same-named WebUI tab
(`Схема работы` → the **"Balancer behaviour"** tab) — to localize a defect within a
minute: find the case, compare **expectation** with **fact** (log/field), then open
the code and the test that pin this behaviour down.

Interactive version: `scheme.html#scheme-balancer` (next to the
`Жизненный цикл запроса` tab, R402).

> The only source of the structure is `webui/docs/scheme-balancer.json` (the tab
> reads it). The tables below are assembled from it, so a "case" is named the same
> way in the document and in the tab. If you edit the map — edit the JSON and the
> document together: the test `webui/tests/scheme-balancer-map-r841.test.js` makes
> sure they do not drift apart.

## Result of the R824–R841 edits (what exactly is pinned down)

| Change | What it fixes | Check (test / marker) |
|---|---|---|
R824/R828 | a donor by node fact is not selected as the executor and does not receive a model transfer | `donor_self_declared_r824_test.go:: TestR828_SelfDeclaredDonorIsNotExecutor` |
R827 | after the hold is released, the tail of the call markup does not go into content | `chat_stream_hold_seal_r827_test.go`, the `content_sealed` marker |
R829 | `gpu_idle` is not counted as throttling (52 °C is normal) | `webui/tests/monitor-gpu-throttle-r829.test.js` |
R830 | tails of leaked markup are removed from the assistant history | `history_hygiene_r830_test.go:: TestR830_PureMarkupFragmentDropped` |
R831 | tool results go natively (`role=tool` → `<tool_response>`) | `tool_history_standalone_r831_test.go:: TestR831_StandaloneTemplateGetsNativeToolResults` |
R832 | a turn without a call after "continue" gets an anticipatory hint | `turn_guard_r832_test.go:: TestR832_ContinuationAfterCallelessTurnGetsHint` |
R833 | the load window ceiling (65536 → 32768 = 34/34 layers, 169 s → 5.8 s) | `nctx_cap_r833_test.go:: TestR833_ContextSizeCapped` |
R834 | the lazy-load plan computes the EFFECTIVE KV and hands the layers to llama.cpp | `lazyload_layers_r834_test.go:: TestR834_AutoLayersForFitStages` |
R835 | the balancer's window reload does not impose the number of layers | `nctx_reload_layers_r835_test.go:: TestR835_FitStagesSendAuto` |
R836 | measurement: the prefix-KV is not reused on hybrid memory (the conclusion is in `prefix-cache.ru.md`) | `docs/architecture/prefix-cache.ru.md` |
R838 | history compaction (R864: only the argument bodies of CLOSED calls, tool results are not truncated, the active chain is untouched) | `history_compact_r838_test.go:: TestR864_ClosedTurnsCompactedResultsKept` |
R839 | compaction turns on by FACT (the bridge observed a failed rollback), not by the model name | `history_compact_r838_test.go:: TestR839_AutoModeByObservedReuse` |
R840 | a substitute chat template: prefix reuse on a hybrid model too (6-7×) | `chat_template_override_r840_test.go:: TestR840_FileReadAndReload` |
R841 | this map: a WebUI tab + the document + the "map ↔ code" ratchet | `webui/tests/scheme-balancer-map-r841.test.js` |
R863 | model downloads — on the models volume (`<modelsDir>/.downloads`), not in the container layer | `internal/cppbackend/config_downloads_r863_test.go:: TestR863_ResolveDownloadsDir` |
R864 | (1) reasoning from the history is restored in the prompt; (2) a reload skip "the window is already covered" — success, not 503; (3) a 409 on a tool turn does not break the chain | `cmd/cppworker/handlers_chat_reasoning_r864_test.go:: TestR864_ReasoningRestoredInPrompt`<br>`internal/balancer/nctx_reload_wait_serve_r771_test.go:: TestR864_WindowCoversTargetIsServedNot503` |

## How to use

1. A client complains: "slow", "cut off", "the model did not load", "the answer is wrong".
2. Open the `Действия балансера` tab and find the case by the symptoms.
3. Compare: the log line (the "Log markers" column) and the field in `/api/models`
   or `/api/v1/backends` must match the expectation.
4. It does not match — open "Code" and "Check" (the test). If the test is green
   while the fact is different — the divergence is in the DATA (window, VRAM,
   config), not in the logic; if the test is red — a logic regression.

## Reference live numbers (RTX 3070 8 GB, Qwen3.8-9B Q4, kv=q8_0)

- window 65536 → 30/34 layers in VRAM, first content 169 s;
- window 32768 → 34/34 layers, first content 5.8 s;
- prefix reuse: a non-hybrid model — a turn of 96-110 ms; a hybrid one — 1.2-1.4 s
  (full prefill), with the R840 substitute template — 152-192 ms.

## 1. Entry — which route and which numbers arrived from the client

| Case | Expectation | Code | Check | Log markers |
|---|---|---|---|---|
| POST /api/chat (Ollama) | The client sends model, messages, stream, options.num_ctx, num_predict, tools[]. Expectation: an NDJSON stream; content comes in deltas, tool_calls — in a separate final frame, done:true + done_reason. Cline goes here by default (the Ollama provider). | `cmd/cppworker/handlers_chat.go: handleChat`<br>`internal/balancer/llamacpp_transport.go: proxyRequestLlamaCpp` | — | `/api/chat stream response summary` |
| POST /v1/chat/completions | An OpenAI-compatible route: translated into a native request along the same path (tools, stop, num_ctx). Expectation: SSE with delta.content / delta.reasoning_content; tool_calls in delta (one frame). | `internal/balancer/llamacpp_translate_req.go`<br>`cmd/cppworker/handlers_openai_chat.go: handleV1ChatCompletions` | — | `handleOpenAIChatCompletions` |

## 2. Guards — what is rejected or replayed before the upstream

| Case | Expectation | Code | Check | Log markers |
|---|---|---|---|---|
| Repeat of the same body | Expectation: an idempotent repeat is NOT considered a divergence; a repeated generation over the same body is marked in the log (R758), the client gets a 409 only when this is already an explicit loop. Look at: repeat_count and first_at/last_at in the R758 line. | `internal/balancer/request_repeat_guard.go`<br>`internal/balancer/context_guard.go` | `internal/balancer/disk_load_failure_r758_test.go:: TestR758_RepeatTrackerCountsSameBody` | `R758: клиент ПОВТОРЯЕТ тот же запрос` |
| Context divergence | The balancer remembers the assistant answer for a turn. If the client sent a DIFFERENT answer for the same turn — that is assistant_modified. Expectation: a 409 assistant_modified with a hint and the X-Context-Divergence-Accept header (consciously accept the divergence). | `internal/balancer/context_guard.go: ctxReasonAssistantModified` | `internal/balancer/context_guard_r765_test.go:: TestR765_SameTurnReplayIsNotDivergence` | `assistant_modified` |
| Load circuit breaker | After a series of failed model loads on a backend the balancer does not hammer the upstream but answers 503 with Retry-After. Expectation: the reason with numbers in the log, a retry — after the window expires. | `internal/balancer/llamacpp_backend_helpers.go: shouldSkip` | — | `circuit breaker open` |

## 3. Backend choice — where the request will go and why

| Case | Expectation | Code | Check | Log markers |
|---|---|---|---|---|
| Backend choice | Active requests and capacity (max_slots), load, model availability and window compatibility are counted. A donor (by the R304 role or by the R824/R828 node fact) is NOT selected as the executor: it has no copy of the model of its own. | `internal/balancer/donor_exclusive.go: cannotHostModelR304`<br>`internal/balancer/backend_selector.go` | `internal/balancer/donor_self_declared_r824_test.go:: TestR828_SelfDeclaredDonorIsNotExecutor` | `selectBackend` |
| Client window against the loaded one | The resolver takes num_ctx from the body, raises it to the slot window and does NOT lower it below the loaded one. Expectation: X-Cpp-Ctx is the upper bound; the effective window = min(client, loaded). | `internal/balancer/num_ctx_resolver.go: ResolveNumCtx` | — | `ResolveNumCtx` |

## 4. Load and window — what we load, with which window and layout

| Case | Expectation | Code | Check | Log markers |
|---|---|---|---|---|
| Model is not loaded → lazy-load | The adaptive strategy computes the plan: the KV type is taken THE SAME as the one the load will apply (effective), otherwise the plan computed KV as f16 and cut the layers. The layer layout by default is chosen by llama.cpp (gpu_layers=-1): it counts by the actual buffers, not by the .gguf size. Expectation: offloaded N/N (all layers), planned_gpu and auto_gpu=true in the log. | `cmd/cppworker/lazyload.go: chooseLazyLoadWindow`<br>`cmd/cppworker/lazyload_layers.go: lazyLoadAutoLayersR834` | `cmd/cppworker/lazyload_layers_r834_test.go:: TestR834_AutoLayersForFitStages` | `lazy-load: adaptive SelectStrategy applied` |
| A BIGGER window is needed → reload | A reload is started only if prompt + n_predict do not fit into the loaded window. Expectation: gpuLayers -1 (or -2 = AUTO) goes into the load, the number of layers is not imposed by the balancer. | `internal/balancer/nctx_reload_execute.go: executeAsyncReload`<br>`internal/balancer/nctx_reload_layers.go: reloadGPULayersR835` | `internal/balancer/nctx_reload_layers_r835_test.go:: TestR835_FitStagesSendAuto` | `preflightNCtxReload(async): starting reload` |
| Window above the operator ceiling | CPPWORKER_MAX_N_CTX cuts the client window BEFORE the n_ctx gate, so that the gate sees exactly what will go into llama.cpp. Expectation: requested_window and applied_window in one log line. | `cmd/cppworker/nctx_cap.go: applyNCtxCapR833` | `cmd/cppworker/nctx_cap_r833_test.go:: TestR833_ContextSizeCapped` | `R833: окно загрузки ограничено CPPWORKER_MAX_N_CTX` |
| It does not fit entirely → partial offload | Expectation: some layers go to RAM, and this is VISIBLE: gpu_layers_actual < n_layers, offload_degraded=true, offload_note with numbers. Diagnostics: GPU util drops, CPU grows; the prefill slows down many times when layers remain on the CPU with a large window. | `cmd/cppworker/handlers_model_list.go: handleListModels` | — | `partial GPU offload: model does not fit VRAM` |

## 5. Generation — what we hold and what we give to the client

| Case | Expectation | Code | Check | Log markers |
|---|---|---|---|---|
| Stream: holding and printing | While call markup is possible in the tail, content is held; on a timeout/volume it is released and NOT sent as content (R827). Expectation: content = prose only; tool_calls — a separate frame; content_sealed/hold_released in the summary. | `cmd/cppworker/handlers_chat_stream_generation.go: releaseHoldIfOverdue` | `cmd/cppworker/chat_stream_hold_seal_r827_test.go` | `content_sealed` |
| Tools: the model format | tools[] go into the chat template; if the template rendered them — no text preamble is added. Tool results are given NATIVELY (role=tool → <tool_response>) if the template can do it; the flat form is only a fallback. Expectation in the prompt: <tool_response> N times, without "tool result (…):". | `cmd/cppworker/template_tools.go: tryRenderToolsPromptR434`<br>`cmd/cppworker/tool_history.go: buildTemplateToolHistoryR831` | `cmd/cppworker/tool_history_standalone_r831_test.go:: TestR831_StandaloneTemplateGetsNativeToolResults` | `R434: prompt rendered with tools in template` |
| A turn without a call after "continue" | For Cline an answer without tool_calls = "task finished". If the client asks to continue while the previous turn made no call at all — a hint to continue with a call is added to system. A post-hoc repair is impossible: on the no-thinking path the content is already at the client (R404). | `cmd/cppworker/turn_guard.go: turnGuardHintForR832` | `cmd/cppworker/turn_guard_r832_test.go:: TestR832_ContinuationAfterCallelessTurnGetsHint` | `turn guard hint injected (R832)` |
| Repeat of the very same call | The same call (name + arguments) is allowed N times in a row (CPPWORKER_TOOL_LOOP_LIMIT), then the loop is stopped by an explanatory text. R883: the explanation is streamed as a content delta, the final frame is empty (`final_content_len=0`) with no `tool_calls` — otherwise Cline receives two different texts for one turn and fails with `text part … not found`. This is protection against a loop, not a cure for the cause: the cause is looked for in the history and the prompt. | `cmd/cppworker/tool_loop_guard.go: applyToolLoopGuardR776` | `cmd/cppworker/tool_loop_breaker_r883_test.go` | `tool_loop_breaker=true` (plus `R776: инструмент вызывается повторно …`) |
| The client left earlier | A client cancel must stop the generation on the worker instead of letting it spin. Expectation: cancel upstream + slot release; duration and bytes in the summary. | `internal/balancer/cancel_upstream.go` | — | `cancel upstream: генерация отменена на воркере` |

## 6. History and prefix — what gets into the prompt and whether it is reused

| Case | Expectation | Code | Check | Log markers |
|---|---|---|---|---|
| Leaked markup tails | The call markup tails and fragments of bodies are removed from assistant messages with tool_calls (R830) — otherwise the model copies the genre "file body in the answer". Boundaries: prose without tool_calls, system and user are unchanged. | `cmd/cppworker/history_hygiene.go: historyHygieneR830` | `cmd/cppworker/history_hygiene_r830_test.go:: TestR830_PureMarkupFragmentDropped` | `R830: хвосты разметки вызова убраны из истории ассистента` |
| Compaction of old bodies (auto) | Only the argument bodies of CLOSED calls are compacted — into a stable digest `[тело аргумента было передано инструменту: N символов, sha256=…]` without "get it again". Tool results are NOT truncated, the active chain (everything after the last `user`) is untouched: otherwise the model re-reads files and repeats commands ("logical repetitions", the A10 archive). The auto mode: it turns on only when the bridge has already observed a failed prefix rollback. | `cmd/cppworker/history_compact.go: historyCompactR838` | `cmd/cppworker/history_compact_r838_test.go:: TestR864_ClosedTurnsCompactedResultsKept`<br>`cmd/cppworker/history_compact_r838_test.go:: TestR864_NoCompactionInsideActiveChain` | `R838: тела закрытых вызовов сжаты до стабильного дайджеста` |
| Prefix-KV reuse | The bridge caches the prompt tokens and on the next turn rolls the KV back to the common prefix. With regular attention the rollback works (a turn of ~0.1 s). Hybrid memory (qwen35) cannot roll back: every turn is a full prefill. It is treated with a substitute chat template (an empty <think> in the history) — R840. | `c/bridge/bridge.c: bridge_prefix_reuse_status`<br>`cmd/cppworker/chat_template_override.go: chatTemplateOverrideR840` | `cmd/cppworker/chat_template_override_r840_test.go:: TestR840_FileReadAndReload` | `partial rollback unsupported`<br>`R840: используется ПОДМЕННЫЙ chat-шаблон` |

## 7. Diagnostics — where to look at the fact, not a guess

| Case | Expectation | Code | Check | Log markers |
|---|---|---|---|---|
| Where to look at the fact | /api/models: ctx, gpu_layers_actual, offload_degraded, kv_cache_type — the layout fact. /api/v1/backends: temperature, throttleReasonsList (gpu_idle is not an alarm), activeRequests. request trace: duration_ms, first_byte_ms, bytes — where exactly the delay is. | `cmd/cppworker/handlers_model_list.go: handleListModels`<br>`internal/api/handlers_backends_list.go` | — | `request trace` |

## How the map does not drift from the code

The tab and this document are the same map. The test
`webui/tests/scheme-balancer-map-r841.test.js` checks:

- the scheme JSON is valid, the stages, nodes and edges are consistent;
- **every code anchor** (`path: symbol`) exists and the symbol is present in the file;
- **every test** from a card exists and contains the named function;
- **every log marker** occurs in the code;
- **every case** from the map is mentioned in this document by its name (the map and
  the document do not drift apart);
- in `scheme.html` there are two tabs, the canvas switches the datasets and supports
  a direct link `#scheme-balancer`;
- the Dockerfile copies the document into the image (a link from the tab does not
  lead to a 404).

This is how "the scheme is the source of expectations" becomes verifiable: if an
edit breaks the behaviour or renames a function/test/marker, the map test goes red
first.
