# How a request flows and why the client sees this particular response (R417)

This is the human-readable scheme. Exact formulas, error codes, and function references are in the technical document [`request-lifecycle.md`](request-lifecycle.md).
Interactive version with step-by-step navigation: **WebUI → Settings → Help → "Request lifecycle: request, window, response"** (or `/scheme.html`).

The main point: we have **two different "context windows"** — the window per client (slot) and the model's total window. Almost all complaints — "the client sees the wrong value", "the response is truncated but finished", "it will not let me raise the window" — are confusion between them and between "the model finished" and "we cut it off".

---

## 1. Overall pipeline

```mermaid
flowchart LR
    C[Client<br/>Cline / OpenWebUI / curl] -->|/api/chat<br/>/v1/chat/completions<br/>/api/generate| A[Balancer:<br/>request parsing]
    A --> B[Backend selection<br/>and admission]
    B --> W{Window fits?}
    W -->|no, model not loaded| L[Load for the request window]
    W -->|no, copy is idle| R[Async reload<br/>window grows]
    W -->|no, hardware does not allow| E[Rejection 413<br/>with numbers]
    W -->|yes| G[Generation in cppworker]
    L --> G
    R -->|client waits/retries| G
    G --> T{Completion reason}
    T -->|model finished| S[done_reason=stop /<br/>finish_reason=stop]
    T -->|budget or unclosed think| LN[done_reason=length /<br/>finish_reason=length]
    T -->|tool calls| TC[finish_reason=tool_calls]
    T -->|empty output| ER[finish_reason=error]
    S --> O[Response to the client +<br/>usage]
    LN --> O
    TC --> O
    ER --> O
```

---

## 2. Cold request: who does what, step by step

```mermaid
sequenceDiagram
    autonumber
    participant Cli as Client (Cline)
    participant LB as Balancer
    participant CW as cppworker
    participant LL as llama.cpp

    Cli->>LB: POST /api/chat {num_ctx, messages}
    LB->>LB: extractRequestMeta: model, window, budget, tools
    LB->>LB: backend choice + admission (queue/slot)
    LB->>LB: preflight: slot window vs request
    alt model not loaded
        LB->>CW: POST /api/models/load {contextPerSeq, parallel, kv}
        CW->>LL: load (n_ctx = slot × parallel)
        LL-->>CW: loaded (context_size, context_per_seq)
        CW-->>LB: model loaded
    else window smaller than the request, copy idle
        LB->>CW: async reload to the request window
        LB-->>Cli: 503 Retry-After (numbers)
        Cli->>LB: retry
    end
    LB->>CW: POST /api/chat (X-Cpp-Ctx = slot window)
    CW->>LL: prefill + generate
    LL-->>CW: tokens (thinking / content)
    CW-->>LB: NDJSON/SSE deltas
    LB-->>Cli: deltas (single terminator)
    CW-->>LB: final chunk: done_reason, usage
    LB-->>Cli: done:true / [DONE] + usage
```

---

## 3. Context window states

```mermaid
stateDiagram-v2
    [*] --> NotLoaded
    NotLoaded --> Loaded: request loaded the model<br/>(window = request, per slot)
    Loaded --> Loaded: request ≤ slot window<br/>(no reload)
    Loaded --> Growing: request > slot window<br/>copy idle, hardware allows
    Growing --> Loaded: reload complete<br/>(window = request)
    Loaded --> Rejected: request > slot window<br/>active stream or hardware does not allow
    Rejected --> Loaded: client reduced the request<br/>or a slot became free
    Loaded --> Unloaded: operator/WebUI
    Unloaded --> [*]
```

Rule: **the window does not grow downward**. A request with a smaller window is served by the current slot window, without a reload.

---

## 4. Why the client sees "the wrong amount of context"

```mermaid
flowchart TB
    subgraph Model
      T[training context<br/>GGUF: for example 131072]
      P[parallel = 2 slots]
      S[total window<br/>= slot × parallel]
      SL[slot window<br/>= total / parallel]
      T --> S
      P --> S
      S --> SL
    end
    SL --> SHOW["/api/show: context_size<br/>(R402: window per slot)"]
    S --> SHOWT["/api/show: context_size_total<br/>+ parallel"]
    SHOW --> CL[Client computes utilization<br/>and request size]
    USG["usage:<br/>prompt_eval_count + eval_count"] --> CL
    CL --> OK{Enough?}
    OK -->|yes| CONT[Continues the session]
    OK -->|no| ERR["Increase the context manually"]
```

If the total window is given to the client as its own (as it was before R402), the client believes it has twice as much room as is available per slot: it fills the history to the imaginary limit, gets a real overflow, and asks to increase the context. If, at the same time, `eval_count` does not include thinking, the error gets worse: the client does not see that the budget is already spent.

---

## 5. Why the response is "finished" although it is truncated

```mermaid
flowchart TB
    A[Generation stopped] --> B{Output budget reached?<br/>tokens by the tokenizer}
    B -->|yes| L[done_reason / finish_reason = length]
    B -->|no| C{Unclosed thinking<br/>block?}
    C -->|yes| L
    C -->|no| D{Are there tool_calls?}
    D -->|yes| TC[tool_calls]
    D -->|no| E{Empty visible answer?}
    E -->|yes| ER[error / explanation]
    E -->|no| S[stop]
    L --> CLI[Client continues the turn<br/>or shows it as truncated]
    S --> CLI2[Client considers the answer complete]
```

Before R402, on the OpenAI stream the budget was counted by the number of callbacks, not tokens: there are fewer callbacks than tokens, so a truncated response went out with `finish_reason=stop` — Cline closed the turn. Now the budget is counted by the tokenizer over the raw output (including thinking), as in the native path since R394.

**R404: thinking on the tools path is streamed as deltas.** If the client sends `tools[]` (Cline almost always does), the response went through `writeChatStreamResponseWithTools`, and the start of the thinking block enabled holding the entire output until the block was closed. When the budget ran out inside the thinking block, the block was never closed: the client received not a byte for minutes (only keepalive), then an empty final chunk and another retry for the same minutes. Now `thinking` goes out immediately as `message.thinking` frames, and generation retry does not start if at least one frame has already gone to the client.

**R411: the output budget is the same on /api/chat and /v1.** Previously the native path left `n_predict=4096` even for reasoning models, while the OpenAI path gave 8192. Gemma-4 cut off at the 4096th token in the middle of an answer, Cline saw `done_reason=length` and started overflow-recovery at `inputTokens≈1700` — that is, it compacted an almost empty history and lost part of the conversation. Now the policy is one: the client's explicit `num_predict`/`max_tokens` → 8192 for reasoning models (`CPPWORKER_DEFAULT_N_PREDICT_REASONING`) → 4096; the upper bound declared by the client (`max_output_tokens`) can only lower the value.

**R414: service markers do not get into the response text.** On the tools path, the stream is cut as a raw buffer, so the gemma-4 channel closing marker (`<channel|>`) went to the client as ordinary text: in a live Cline session the answer ended with `…run the check command.<channel|>`. Now an incomplete marker at the tail is held, and a complete one is skipped.

**R413: a client cancelled while queued for a slot does not "eat" the slot.** The worker has one slot (`parallel=1`); if the client closed the connection at the exact moment the slot was released, the slot could stay reserved for the cancelled waiter — and the worker jammed forever: `active_queries=1`, the GPU is idle, new requests hang in the queue. Now such a slot is returned to circulation. Side effect: if you see "all slots busy" for more than a few minutes with an idle GPU on an old build, restart cppworker; on R413+ this state should not occur.

---

## 6. Why it will not let you raise the window (decision tree)

```mermaid
flowchart TB
    Q[Client requests a larger window] --> A{Model loaded?}
    A -->|no| L[Load for the request window]
    A -->|yes| B{Request > slot window?}
    B -->|no| OK[Serve as is]
    B -->|yes| C{Copy idle?<br/>no streams/requests}
    C -->|no| WAIT[503 + Retry-After<br/>growth deferred]
    C -->|yes| D{target_total = request × parallel<br/>≤ physical ceiling?}
    D -->|yes| GROW[Async reload<br/>window grows]
    D -->|no| E{Is the cause parallel?}
    E -->|yes| P[Reject: slot window = total/parallel.<br/>For one session set parallel=1]
    E -->|no| F[Reject: training context / VRAM.<br/>Shorten the history or change the model]
```

Key arithmetic: with a training context of 131072 and `parallel=2`, the slot window is 65536. One client (Cline is one session) will not get 131072 while the model is loaded with two slots.

---

## 7. Where to look for the reason in the logs

| What you want to understand | Line in the balancer log | File |
|---|---|---|
| why the window was rejected | `requested_window_above_physical_ceiling` / `auto_reload_ceiling_reason` | `preflight_nctx.go` |
| why it did not grow | `growth_blockers`, `active_streams`, `reload_pending` | `internal/balancer/growth_guard.go` |
| which window will go into the load | `declared n_ctx window resolved`, `context_per_seq` | `internal/balancer/nctx_declared.go` |
| why it finished | `done_reason`, `finish_reason`, `budget_exhausted`, `generated_tokens` | `handlers_*.go` |
| what the client sees about the window | `context_size`, `context_size_total`, `parallel` | `handlers_model.go` |
| whether the request is waiting for a worker slot | `inference: all slots busy, request will wait` → `inference: slot acquired after waiting` | `internal/cppbackend/backend.go` |
| why the AutoTune reload was not applied | `autotune reload failed … unload failed: cppworker error (HTTP 401)` | `internal/balancer/autotune.go` |
| where `<channel\|>` in the response comes from | the raw delta tail; on the tools path — `toolsStreamMarkerScanR414` | `cmd/cppworker/tools_stream_markers.go` |
| why the turn took minutes but the answer arrived in one piece | `chat_parse`, `chat_parse_fallback`, `content_sealed`, `streamed_content_bytes`, `final_content_len` | `cmd/cppworker/handlers_chat_parse.go` |

### Why the response arrived in one piece (R867, 2026-12-09)

The boundaries of `reasoning_content` / `content` / `tool_calls` used to be guessed from text markers. While the thinking block was not closed, output was held (R471/R482); after 20 s / 32 KB, content was "sealed" (R827), and the client got an empty answer even though the text was in the buffer. Live archive A10 (2026-12-09, Qwen3.8-27B): 33 of 33 turns with `final_content_len=0`; in 8 of them the client received about 2 bytes while 1.1–1.6 KB of text had accumulated.

Now the channels are named by the model's chat template (the llama.cpp PEG parser): `content` goes out immediately, `reasoning_content` goes to `message.thinking` via `think:true` (R470), and `tool_calls` goes as a structure. Holding and sealing remain only as a fallback (no template, the template does not describe calls or a thinking block, the generation prompt did not match). The reason is visible in the `chat_parse` / `chat_parse_fallback` fields; the invariant is `streamed_content_bytes` + `final_content_len` = all visible text, `content_sealed=false`. If the model has not closed the call block, markup does not enter the stream: the tail is held by a window, emission stops at the marker, and the call is recovered by the text parser; otherwise the client receives an explanation rather than the call body.

---

## 8. What is decided and what remains

Decided (R403):

1. **`parallel` defaults to 1.** Slots share the window, so a single session (Cline) gets the whole window. The operator sets more themselves in the model profile or in `CPPWORKER_N_PARALLEL`.
2. **A separate queue waiting for a free backend** (`LB_BACKEND_WAIT_SEC`, default 120 s): when there is not a single suitable backend (offline/disabled/donor), the request waits in FIFO order per model for one to appear, instead of getting a 503 immediately. This is not a slot queue: the slot is waited for on the chosen backend. In mixed mode (standard), the same waiting is done by the unified admission queue ("any backend + slot"); the separate R403 queue works on the llama.cpp-router path. The "do not use backend" toggle now acts on both paths (R403.1/R403.2).
3. **`/api/show.parameters` = `num_ctx <окно>`**, like real Ollama; the model size remained in `details.parameter_size`.

Decided (R412–R414):

4. **AutoTune reload no longer fails with 401.** The unload in the reload plan passed the model name instead of the backend ID, so the token header was not set and the worker answered `401 invalid or missing API token`. Now the unload carries the token of its own backend, while "busy" (409) is still deferred with backoff rather than treated as a failure.
5. **Slot/budget/markers** — see the "Why the response is finished although it is truncated" block above: R411 (budget), R413 (worker slot), R414 (markers in the text).

Decided (R415–R417):

6. **Qwen3.8 is a reasoning model.** `qwen3.8` was added to `ReasoningArchPrefixes`: without this, 9B/27B Qwen3.8 on `/api/chat` received `n_predict=4096` and cut off mid-answer (the same trouble R411 fixed for gemma-4).
7. **AutoTune does not reload the model after every answer.** The cause was the feedback loop "optimal KV by free VRAM": q8_0 → q4_0 → q8_0, plus `layers=-1` when offload was already complete, plus an unknown/saved `n_ctx`. Four guards (R416/R416b/R416c/R416d) stop the loop; AutoTune does not dispute the profile's explicit `kvCacheType`.
8. **A tool call is the answer of the turn.** When `tool_calls` are recognized, the explanation "the model generated only thinking" is no longer inserted into `content` (R417): the client saved it as an assistant message next to a valid call.

Decided (R423):

9. **The model profile map is under a lock.** Profiles were written by the admin handler (`PUT/DELETE /api/v1/cppworker/model-profiles`, per-model AutoTune, `config.json` import) and read by hot request paths — window resolution, `n_ctx` preflight, model selection for loading, AutoTune, timeouts. These are different goroutines, and a plain Go map does not survive that: CI caught `DATA RACE`, and in production it could end in a fatal `concurrent map read and map write` (crashing the whole balancer). Now the proxy has `profilesMu`, readers take a SNAPSHOT of the map and work with it without the lock (no logic under the lock — a deadlock is impossible), and writes go through `SetModelProfile`/`DeleteModelProfile`/`UpdateModelProfile`/`ReplaceModelProfiles`. Config import replaces `config` entirely under the same lock (`SwapConfigContentR423`).

Decided (R425):

10. **AutoTune does not lower the window below the model profile.** The profile (`contextLength`) is the operator's policy, not a reason for an "over-allocation fix". A live case on the stand (balancer r261103-2245): immediately after the first request without `num_ctx`, AutoTune unloaded the model to set the window 32768 → 20654, although the profile declared 32768 (ceiling 65536). A client with a 32768 window would have received 20654 and cut off on context. The lower bound of the plan = max(client request R69, the profile's `contextLength`).
11. **Monitor advice takes the backend TYPE into account.** A request to llama.cpp was sitting in the queue, while the banner called imageworker (image.cpp) free and offered to "redistribute" the load: moving a text model to an image backend is guaranteed to fail (backend type isolation). Free/alternative backends are now filtered by type, a long model name and User-Agent are truncated to the card width, and the hint wraps at word boundaries.

Decided (R426–R433) — why Cline "could not work with the balancer":

12. **The tool preamble is no longer ambiguous** (R426). The tool list went into the system preamble with wording that read as "you may answer in text": the model (especially a small one) wrote file contents into the answer as prose and did not call `editor`. Now the call format is single and explicit.
13. **The raw output of an unrecognized call is preserved** (R427). Previously the reason "why the tool was not called" was invisible: the log had only `tool_calls=0`, and the model's output itself was discarded. Now it is stored in a file (`CPPWORKER_UNPARSED_CAPTURE_FILE`, default `/app/diag/…`) and is available via `GET /api/v1/cppworker/debug/unparsed` together with tool names and the response budget.
14. **The gemma call form `call:NAME(…)` is recognized** (R428). With large content, gemma-4 produces a Python-style call notation: parentheses, `ключ: значение` pairs, without a closing tag and with junk `"}]` at the end. Previous strategies did not see it → `tool_calls=0`. Plus two rules: a call to an UNDECLARED tool (`write_file`) is translated to a declared one (`editor`) or dropped, and unrecognized markup no longer kills the turn (`done_reason:error` is replaced with a normal answer with an explanation).
15. **The call body does not get into content** (R429). After a recognized call, cppworker "picked up" the tail as prose — and the client received the whole call body in the answer: a live Cline run accepted 3441 bytes of 3442, that is, the entire HTML file (it settled in Cline's history and spoiled the following turns). Now the tail is cut at the START of the call markup (tags, JSON forms, `call:NAME(`), a brace with a newline after it also counts as the start of a call, and lone thinking markers (`<channel|>`) are cleaned out of deltas. The summary was also fixed: `streamed_content_bytes` now counts the bytes actually sent to the client (previously it printed the position in the buffer and understated the stream: 3714 against 14133 accepted by the client), and an `emitted_len` field appeared next to it.
16. **Over-escaped markup is recognized** (R430). The same class, a different form: gemma emits `\"function\":{\"name\":\"editor\"…` — key quotes are over-escaped, braces are unbalanced. No parser saw it, and the check "is this call markup?" answered "no", so neither the explanation nor saving of the raw output fired: 3441 bytes of 3442 went to the client. Now the form is recognized and goes to diagnostics, it is not in content, and the client receives the prose + the explanation "the call was not executed, retry" — on both streaming and NON-streaming surfaces (`/api/chat`, OpenAI). We deliberately do NOT try to parse it: to fix would mean guessing what the model meant, and the cost of an error is writing a file with someone else's text.
17. **A call without the `name` field is recovered from `id`** (R431). A live operator screenshot (Cline in VS Code): the model listed a plan in prose, then emitted `[TOOL_CALLS][{"id":"call_read_files","type":"function","function":{"files":["TASK.md"]}}]` — there is no name, the arguments are nested directly inside `function`. All parsers require `name` → `tool_calls` is empty → the turn closed with `done_reason=stop`, and Cline showed "COMPLETED" with an explanation in the response body: the file was not created, the loop stalled. Now the name is taken from `id` by the `call_<имя>` convention and is accepted ONLY if such a tool is declared in the request itself; the arguments are `arguments` or the remaining keys of `function`. Then schema coercion and the R428 filter apply, so a foreign tool still will not be executed.
18. **The tool preamble no longer IMPOSES a made-up format** (R432). The main reason "gemma-4 stopped being agentic": R426 required "exactly one line"
    `[TOOL_CALLS][{"id":"call_<tool>","type":"function","function":{"name":…,"arguments":…}}]`
    — a hybrid of the Mistral marker and an OpenAI object that exists in no format on which the models were trained. The model copied the skeleton and lost fields: the output captured live was `[TOOL_CALLS][{"id":"call_read_files","type":"function","function":{"files":["TASK.md"]}}]`
    (no `name`, no `arguments`, the arguments nested inside `function`). Now the preamble lists the REAL forms (`<tool_call>{"name":…,"arguments":…}`, `[TOOL_CALLS][{"name":…}]`, `call:<tool>(<arg>: <value>, …)`), and the model may use the one its template defines. The behavioral rules of R426 ("call the tool, do not paste the artifact into the answer") are preserved.
19. **Two native forms stopped being lost** (R432): strings in gemma special tokens (`call:read_files(files:[<|"|>TASK.md<|"|>])`) and in Python single quotes (`read_files(files: ['C:\\…\\TASK.md'])`). The argument trim was also fixed: the trailing `]` of an ARRAY value is no longer stripped as "junk" (this used to lose calls with arrays, for example `run_commands`).
20. **A JSON wrapper with `tool_calls` is a call** (R433). The model answered with a whole document `{"tool_calls":[{"name":"read_files","arguments":{…}}],"output":""}` — there are no top-level `name`/`arguments`, so the call was treated as text and went to the client as the answer. Now the wrapper is parsed (and considered call markup so it does not get into `content`).

Remaining (architectural, next step):

- **Tools are not passed into the chat template** — DONE in R434, see below.

Decided (R434–R436):

21. **Tools go into the CHAT TEMPLATE ITSELF (R434).** Before this, `common_chat_templates_apply` was called with an empty `inputs.tools`: the model did not see the native tools section of its template, and the call format was set by our text preamble — hence the whole class of "the model copies the wrong format". Now `tools[]` from the request (the OpenAI array as is) is parsed by `common_chat_tools_parse_oaicompat` and goes into the template; "the template rendered the tools" is determined honestly — by comparing renders with and without tools, so the decision does not depend on model names. The preamble remains ONLY a fallback: if the template did not render the tools, the previous text list is enabled. The kill switch `CPPWORKER_TEMPLATE_TOOLS=prompt` restores the previous behavior. On the stand, gemma-4 receives the native section (`tool_format=3`) and emits the call in its template's form; the call format here matches the client's JSON schema (`files: [{path: …}]`), not the simplified notation.
22. **Coercing an array to the item type (R435).** If the schema declares `items: string` and the model sent an array of wrapper objects (`files: [{"path": "TASK.md"}]`), the values are unwrapped into strings; arrays of real objects and parameters without a declared `items` are left untouched. Also `params` is accepted as the arguments key (the form `{"tool_name":…,"params":{…}}`, a live gemma-4 answer).
23. **The Ollama→OpenAI converter in the balancer brings the history to the OpenAI contract (R436).** The bottleneck: `translateOllamaChatToOpenAI` passed `messages` through as is, while OpenAI requires `function.arguments` as a STRING (the Ollama client sends an OBJECT). The backend (llama.cpp speaking the OpenAI API) does not parse such a call from history — on the next turn the model sees "a call without arguments" and compensates with a retry or text. Now object arguments are converted to a JSON string (we do not re-escape an already-string), call `id`s and `tool_call_id` are preserved, and nothing is invented.

24. **A stringified array in an array field is unwrapped (R437).** On the native path, the model sometimes puts a STRING containing a serialized array into an array (`files: ["[{\"path\": \"…\"}]"]`) or an array string into a scalar field. Now such a string is parsed and the PARSED value is substituted; an array of real objects and a single string (when `items: string`) are unchanged.

25. **Invalid escapes in arguments are fixed rather than "wrapped into path" (R439).** A live Cline failure: `Invalid input: expected string, received
    undefined → at new_text`, six retries and the task stops. The reason: the model wrote a Windows path with SINGLE backslashes (`d:\cline-e2e-web\…`) — in JSON these are invalid escapes (`\c`, `\i`), so the argument string is invalid as a whole. The old fallback "this is not JSON" wrapped the ENTIRE argument block into the first scalar parameter of the schema (`path`), so `new_text` disappeared and `path` contained the whole call (on the next attempt — one level deeper; that is exactly what was visible in the screenshot). Now, before giving up on parsing, invalid escapes are doubled (`\c` → `\\c`), and the call keeps all its fields. Incidentally, `compactJSON` no longer HTML-escapes (`<` → `\u003c`): when writing HTML files this bloated the arguments many times over.
26. **Diagnostics of outgoing arguments (R440).** `CPPWORKER_DEBUG_TOOL_ARGS=1` writes to the log the tool name, the form, the length, and the first 400 characters of the arguments that go to the client. Previously the log had only the form ("object"), and analyzing a client refusal had to be reconstructed from a screenshot. Disabled by default (this is user file content); it is also enabled via `deployments/.env` (forwarding added to compose).

27. **The converter no longer invents `tool_choice` (R438).** When `tools[]` is present, the Ollama→OpenAI translation substituted `"tool_choice":"auto"`, which the client did not send: under the OpenAI contract the mode is already `auto`, and a strict backend could answer 400 to the extra field. Now the field is passed through only if the client set it; two old tests pinned the invented behavior and have been rewritten.
28. **The native gemma call body is parsed by a scanner (R441).** Raw output captured by diagnostics: `<|tool_call>call:editor{new_text:<|"|><!DOCTYPE html><html
    lang="ru">…<|"|>,path:<|"|>d:\…<|"|>}<tool_call|>`. In the native syntax, `<|"|>` is a string DELIMITER: quotes inside the value are literal. The previous path replaced the tokens with `"` and tried to produce JSON — the file contents broke parsing, and the entire argument block went into one parameter (`new_text`), which is why the client wrote "expected string, received undefined → at new_text". Now `ключ: значение` pairs are parsed taking delimiters, nested objects, and single quotes into account; already valid JSON passes as is.
29. **Diagnostics of "what the client sent / what went to the model" (R442).** The variables `CPPWORKER_DEBUG_REQUEST_FILE` and `CPPWORKER_DEBUG_PROMPT_FILE` write the request body and the full assembled prompt. This is exactly how it was proven that client errors ("already exists, old_text omitted") reach the model: they are in the prompt.
30. **By default AutoTune only recommends (R444) + "an unknown window is not a change" (R443).** The live loop paid 43–67 s for unload+load before every turn: the plan was built from the momentary free VRAM, and "saving the window" with an empty snapshot looked like a change. Now reload does not start at all (`LB_AUTOTUNE_APPLY=recommend`), recommendations remain in the panel; `auto` restores the previous behavior.
31. **A hint for client refusals (R445).** If the latest tool results contain a refusal ("file exists, old_text not provided", "new_text exceeds the client limit of ~6000"), one short instruction (what to do) is added to system, not a repeat of the data. In a live run, after a refusal the model switched to `read_files` and created the missing files. Kill switch: `CPPWORKER_CLIENT_HINTS=0`.
32. **A flake in the replication test (R446).** `TestSelectBackend_WithReplicationGroup` checked the group immediately, but it is created asynchronously: in CI under `-race` it did not have time. Now the test waits for the group to appear (up to 5 s) — like R81 in cppworker.
33. **The window grows only when the request demands it (R447).** `needed` = prompt estimate + output budget, and the budget is not a model requirement: the worker trims `num_predict` to the free space itself. The balancer, however, compared exactly `needed` against the window, so a short question to a model with a 2048 window got 503 "needs 4099 tokens of context … retry in 60 seconds" and STARTED a model reload ("started reloading the model to the requested window"). The outcome depended on free VRAM (growth is allowed only while the hardware allows it), so the same input gave either 200 (0.01 s) or 503+reload (0.5 s) — this was the red `TestChatStreaming` in CI, and the same was visible on the stand as "slow and falls off". Now growth is considered only when the request itself requires it: the prompt does not fit in the slot window, OR the client explicitly asked for a window larger than the loaded one (R385), OR after prefill less than 256 tokens remain for the answer (`agentOutputReserveMinTokens` from R253 — a 2048 window with a 2000-token prompt; a 2048 window with a 3-token prompt, where about 2045 are free, does NOT fall here). Everything else is served by the loaded window — without a reload and without a refusal.

34. **The refusal body names the same numbers as its text (R447).** The body was assembled by a second calculation — AFTER the reload had already started — so the client received `loadedWindowTokens: 32768` next to "the loaded window is 2048" and `retryAfterSec: 30` next to "retry in 60 seconds". Now the numbers are taken once (in the verdict) and passed to the writer as a snapshot through the request context: the response describes the state at the moment of the decision, not the one the reload it itself started managed to create.

35. **Moving a live session does not shrink the window (R459).** Rebalancing looked ONLY at load: a live session was moved to a copy with a 32768 window while 65536 was running, and the agent turn broke in the middle. Now a move is forbidden if the candidate gives a smaller window (the client's `num_ctx`, otherwise the loaded window of the current backend), and forbidden to a backend without a loaded copy (that is unload+load in the middle of a turn). The rule is applied in BOTH rebalancing places; filtering happens in the same selection pass (`…Where` search variants).
36. **The queue explains itself (R460).** When a request enters the admission queue, the log records a reason for EACH backend, built from the same predicates as selection: `disabled_by_operator`, `donor_or_group_worker`, `not_healthy`, `model_not_loaded`, `resource_limit`, `all_slots_busy` (with numbers `1/1`), `no_slots_configured`, `over_load_threshold`, `window_too_small`, `vram_insufficient` (need/free in GiB), and since R493 also `file_absent` and `catalog_unavailable` — "the model file is not on the node's disk" and "the node's catalog is unavailable"; both are named INSTEAD OF `model_not_loaded`, because loading does not cure them, and both are built from the three catalog states of R91/R93 (no snapshot = "we do not know" → `model_not_loaded` remains). The same structure (`backend_rejections`) goes into the 503 body on wait timeout. The live reason: "there is a free backend, but the request queued" — previously it was impossible to distinguish "disabled by the operator" from "it has no copy". The POLICY this makes visible: we consciously do NOT use a free backend without a loaded model (see R459) — a live session is cheaper to wait for its own slot than to pay unload+load and possibly a smaller window. A cold start remains normal only for a NEW session (there is no live window to lose).
37. **"Thinking only" — without a false "budget exhausted" (R461).** The explanation in `content` claimed budget exhaustion ALWAYS (the sign "there is no visible text" does not prove it). The client read this as fact and increased `max_tokens` with a 131072 window. Now where the numbers are known — "budget exhausted (X of Y)" or "not exhausted (X of Y), the model stopped on its own"; where they are unknown — neutral text without a claim.
38. **The output budget is raised to the ceiling, but only upward (R463–R465).** Historically `max_output_tokens` could only DECREASE `num_predict`, which is why a reasoning model on `/api/chat` cut off at 2048. Now the budget is raised to `CPPWORKER_DEFAULT_N_PREDICT_REASONING` (8192) and not above `CPPWORKER_MAX_N_PREDICT` (16384); the client's `num_predict` is not lowered; the effective values are visible in `GET /api/v1/cppworker/config[/runtime]`.
39. **Our prompt ESTIMATE does not refuse on hardware (R466).** Live case: the client showed 63.6k used, while the balancer answered "151743 tokens are required for the context window" and did not raise the window. 151743 is our heuristic (without a tokenizer), overshooting by 2–3 times; the client did not send `num_ctx`. Now a 413 on the physical ceiling remains only for a window explicitly requested by the client, while a derived window is capped to the per-client ceiling (`ceiling/slots`, down to 256) and loaded. The same in the streaming verdict; the per-client → total accounting for `slots>1` is fixed there too.

40. **The client is given the EFFECTIVE window ceiling, not GGUF metadata (R469).** The live symptom is two numbers about one turn: the client (Cline) showed 63.6k used and did not start context compaction, while the balancer refused on the ceiling `LB_NCTX_RELOAD_MAX_N_CTX=65536`. The cause of the discrepancy was our headers: `X-Model-Max-Context` carried the GGUF ceiling (131072), although we could not serve above the cap. Now `X-Model-Max-Context` is the minimum of GGUF, the model profile, and the operator cap (that is, exactly what we will give), and the raw GGUF goes in a separate `X-Model-Gguf-Max-Context`. For a model that is not in the metrics, no ceiling is promised at all (its own limit is unknown). Important: context compaction is started by the CLIENT according to its own threshold and its own auto-compact setting; our part is not to give it inflated numbers.

    **R505 (2026-11-19, audit N-8): the unit is PER SLOT.** The client sends `num_ctx` as the window of ITS request, that is, per slot, while our operator cap and loaded window are TOTAL: declaring them as is meant promising twice as much with `parallel=2` — the client set our own number and got 413 or a second reload. Now `X-Model-Max-Context` = the minimum of the GGUF ceiling (it is already per sequence), the model `maxContext`, and the **share** of the operator cap (`ceiling/slots`, down to 256); the total ceiling goes in a separate `X-Model-Max-Context-Total` (only when `slots>1`), and the instance's current window is `X-Model-Context-Length` (per slot).

41. **A tool call emitted as TEXT does not go to the client as the answer (R474).** Live case (Cline, Qwen3.8-9B, `/api/chat` + 6 tools): the turn ended with `final_content_len=7095, tool_calls=0`. The client received ~7 KB of JavaScript as the assistant answer, and the last characters were serialized arguments (`…"path":"d:\cline-e2e-web\public\app.js"}]}}`). The file was not created; the code remained in the client's history, and the next turn lost context (Cline then reported "text part … not found" — that is its reaction to such an answer). From the outside, the turn looked like a normal `done_reason=stop`.

    Why the previous detectors were silent: the output has no call wrapper (`<tool_call>`, `[TOOL_CALLS]`, `call:NAME(`), so R430 did not fire; R457 looks at the START of the text (DOCTYPE/html/fence/`package main`) — but here the text starts immediately with code (`ctx.strokeStyle = …`); call parsers (R113/R119/R246/R428/R441) require a function name or wrapper — here there is only a TAIL of arguments.

    The rule (only when the client declared tools): the answer ends with the closure of a JSON structure (`}`, `}}`, `]}}`, `}]}`), in the tail the key `"path"` stands at the position of a JSON object key (preceded by `{`, `,`, `[`, or a space), the length is ≥ 1200 characters, and there are ≥ 2 code signs (`function `, `=>`, `const `, `document.`, …). Then we do not return the text: the client receives an honest explanation (what happened, which tool, which path, that the file was not created), diagnostics writes reason `arguments_as_text`, and the turn summary — `dumped_args_instead_of_call`.

    What we deliberately do not do: we do not parse such output into a call (the R430 precedent: "to fix" = to guess, and the cost of an error is a file with someone else's content) and do not touch answers to "show the code" — for them there is no junction "code + JSON closure + key at the key position".

42. **The call history is shown to the model in its template's form (R475).** The cause of the previous item is not only the model. The live prompt of a Cline turn (`/app/diag/prompt-last.txt`, 66966 characters) contained 13 assistant messages with calls, and all 13 were shown as a JSON dump in text:

        <|im_start|>assistant
        [[{"id":"call_editor","type":"function","function":{"name":"editor",…}}]]<|im_end|>
        <|im_start|>user
        tool result (editor): {"query":"insert:…","result":"…"<|im_end|>

    And the `tokenizer.chat_template` of this model (Qwen3.x, extracted from GGUF) prescribes the form `<tool_call><function=NAME><parameter=имя>значение</parameter></function>` and explicitly requires it in the `<IMPORTANT>` block. The model learns from history: 12 of 12 examples were a dump — so it repeated the dump (first the whole block as an answer, then a command in a fence instead of a `run_commands` call).

    Now `templateToolCaps.FunctionTagCalls` (based on the template text: `<function=` and `<parameter=`) makes the text history return the call in the template's form (`cmd/cppworker/tool_history_callformat.go`): parameters in the order sent by the client, strings without JSON quotes, objects/arrays as compact JSON. For templates without such a form, the behavior is the previous one (a `[[…]]` dump); broken arguments also fall into the dump. The tool result channel and the R246 structural path are unchanged.

43. **Stand diagnostics in one archive (R476).** Analyzing any defect of the agent loop ran into access: the data lay in five places (versions — `/api/version`, window and profiles — admin, flags — `.env` on another host, logs — docker, turn summary — worker stdout). "Send the logs" turned into a correspondence, and the analysis went by guesswork.

    Now: the balancer writes one `request trace` line per request (id, method, path, status, duration, backend), the worker puts the same `request_id` into the `/api/chat stream response summary`; `GET /api/v1/diag/summary` returns the summary (versions, flags set/unset, `nctx_reload`, `nctx_ceiling`, profiles with the effective window, cluster, queue), `GET /api/v1/diag/bundle` — a zip with balancer logs and worker archives (`GET /api/v1/cppworker/debug/bundle`: log ring buffer, prompt, request body, call parsing failures, env by whitelist). In WebUI — the "Diagnostics" page with copy and download.

    There are no secrets in the export (whitelists + tests). Flags: `LB_REQUEST_TRACE`, `CPPWORKER_LOG_BUFFER_ENTRIES`, `CPPWORKER_LOG_LEVEL` — see `docs/architecture/feature-switches.ru.md`.
Remaining (needs a decision/next step):

1. **Window semantics per protocol.** Switching the semantics (per-seq as in Ollama vs total as now) must not be global: it is isolated per protocol (ollama / openai and future routes). The mechanism is a semantics resolver by `request path`; until it is enabled, both paths work on the current semantics.
2. Automatic reduction of `parallel` for a single client's request (if there are no other sessions) — not implemented; under discussion.
3. **The `n_predict` ceiling for reasoning models** (R411: 8192 by default). On a weak GPU this is tens of minutes per turn. R463 added explicit knobs: `CPPWORKER_DEFAULT_N_PREDICT_REASONING` (what a reasoning model gets without a client value) and `CPPWORKER_MAX_N_PREDICT` (the limit of automatic increase). The default of 8192 was chosen as a compromise; the operator can now lower it consciously, seeing the effective value in `/api/v1/cppworker/config`. It remains to decide whether auto-selection by free VRAM is needed (for now deliberately no — it was exactly this feedback loop that caused the unload+load cycle, R416/R444).
