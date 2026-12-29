# Feature switches: what is on, what is off, what is lost

Date: 2026-11-02. Why this file exists: half of the "missing" functionality is not
broken code but a **flag that is off by default** or a **policy that replaces
the mode**. The operator sees "it does not work", the developer sees "that is by
design".

Rule: every `LB_*`/`CPPWORKER_*` that the code reads must be in this file. This is
checked by the steward
`internal/balancer/feature_switches_steward_test.go` (a variable without an entry here, or
an entry without a variable in the code, fails CI).

R1124: per-model behavior (reasoning default, sampling, response format) is set
by the model profile through API/WebUI, not by a per-model env variable. The
global R840 chat-template override and `CPPWORKER_REASONING_ARCHS` were removed.
The env switches below are worker-wide operations/defaults; model differences
belong in `model-profiles` and the data modules under `internal/modelfamily`.

## A. Dangerous defaults: the functionality exists but is off by default

If you think "the feature does not work", check this list first.

| Switch | Default | What does not work while it is off |
| --- | --- | --- |
| `LB_AUTO_CONTINUE_ON_TRUNCATION` | **off** | auto-continue of a truncated answer (the model does not "finish" the final block; the client gets the truncated answer as is) |
| `LB_OPENAI_AUTO_STREAM` | **off** | non-stream `/v1` requests wait for headers until the timeout, instead of "internal stream, one JSON to the client" |
| `LB_OPENAI_AUTO_STREAM_MAX_SEC` | **0 = no limit** (R548, was 300) | the TIME limit for buffering a non-stream response. 300 s cut off legitimate long generation (27B on an A10 answers for minutes, the client breaks at ~480 s — the balancer failed earlier than the client). A stuck worker is caught by the SILENCE watchdog `LB_STREAM_STALL_ABORT_SEC` (response `auto_stream_stalled`). The default lives in the settings registry (`internal/settings/builtin.go`), and the balancer constant must match it — checked by a test |
| `CPPWORKER_RPC_REQUIRE_VERSION` | **off** | a layout node with a different llama.cpp commit is allowed into the layout (the RPC protocol is version-sensitive — risk of an abort) |
| `LB_RESOURCE_LIMITS_HARD_BLOCK` | **off** | hard blocking by VRAM/RAM — soft mode: a warning in the log, but the request is let through |
| `LB_STREAM_FIRST_FRAME_ABORT_SEC` | **0 = off** | silence BEFORE the first byte is not aborted: the client waits for its own timeout (not ours) |
| `CPPWORKER_ENABLE_BATCHED_PARALLEL` | **off** | worker default; a profile/load with `parallel>1` or slotPlan auto-enables the batched path. The effective value is exposed in `flags.effective.enable_batched_parallel` (R1218), the env snapshot in `env_effective`; env=false does not prove the legacy path |
| `CPPWORKER_BATCHED_PREFILL_CHUNK` | **128** (R1256) | maximum prefill tokens per `BatchedScheduler` tick; smaller means faster force-unload but smaller prefill batches. `0`/`off` disables the cap and restores the previous n_batch |
| `CPPWORKER_ENABLE_MOE_CACHE` | **off** (R1115/R1134) | operator-only `moeCacheMib`/`moeCacheCpuShare` from the profile are rejected at load; `moE`/MTP are not enabled. R1134: `enableMoECache` is available via Config/API/WebUI; env is fallback |
| `CPPWORKER_ENABLE_N_CPU_MOE` | **off** (R1115/R1134) | operator-only `nCpuMoe` is rejected; MoE experts are not moved to CPU. R1134: `enableNCPUMoe` is available via Config/API/WebUI. R1218: preflight returns 400 `operator_gate_disabled` before load, and the effective value is visible in `flags.effective.enable_n_cpu_moe` |
| `CPPWORKER_ENABLE_MTP` | **off** (R1115/R1134/R1135/R1143/R1177/R1189) | `enableMTP` is available via Config/API/WebUI. Only with the gate **and** an actual `nextn_predict_layers>0` layer (Qwen4; also locally verified Qwen3.8-9B) is `operatorLoad.mtp=true` accepted: R1143/R1177 load the MTP layer and draft context; `operatorLoad.mtpMaxDraft` sets the draft depth 1..16 (empty = 3); single-seq vs per-sequence parallel selection is controlled by `CPPWORKER_ENABLE_MTP_PARALLEL` (default on). `operatorLoad.mtp` is rejected for every model without an MTP layer. An active reasoning-budget session disables batched MTP for the whole batch (R1193). A disabled gate is rejected by preflight before load with code `operator_gate_disabled` (R1218), and effective gates are in `flags.effective` |
| `CPPWORKER_ENABLE_MTP_PARALLEL` | **on** (R1177) | explicit `0`/`false` opts out of parallel-slots MTP; unset/true allows the per-sequence MTP path. The gate only applies to models with `nextn>0`; models without MTP are never switched to it |
| `CPPWORKER_OPERATOR_LOAD_SHADOW` | **off** (R1115/R1134) | operator-only MoE/MTP is validated in shadow mode but not applied; capability reports `mode=shadow`. R1134: `operatorLoadShadow` is available via Config/API/WebUI |
| `LB_ALLOW_REQUEST_TIMEOUTS` | **off** | per-model request timeouts are not applied (inference with no time limit) |
| `LB_ALLOW_PROFILE_TIMEOUTS` | **off** | timeouts from the model profile are ignored |
| `LB_ALLOW_NCTX_RELOAD_TIMEOUT` | **off** | the window reload timeout is not applied |
| `LB_ALLOW_LOAD_WAIT_CAP_SEC` | **off** | the upper limit on the load wait is not applied |
| `LB_CAPACITY_SINGLE_SOURCE` | `on` (R1093; compose) | the single capacity resolver. `on` makes the decisions; `shadow` only logs discrepancies while the legacy resolver decides; `off` is emergency legacy behaviour. A normal stand needs no env override |
| `LB_CAPACITY_NODE_CLAIM_TTL_SEC` | 900 s (effective with `on`) | the age of the node claim is not checked: `nodeClaimedCapacity`, computed once at agent startup, participates in the decision until the agent restarts. With a value `>0`, a claim older than the TTL is excluded from the decision (`0` — do not check) |
| `LB_POTENTIAL_PLACEMENT` | `off` (R908.2) | no potential-based node recommendation is computed. `shadow` — computes the recommendation among already-allowed candidates and logs the difference from the actual choice, but does NOT change the choice. `soft` — applies the recommendation as a tie-breaker among equal cold-load candidates. `on` (R909) — applies the potential recommendation among all allowed candidates, including changing the choice when the primary score differs |

## B. What is on by default and may "get in the way" of the operator

| Switch | Default | Behaviour |
| --- | --- | --- |
| `LB_OLLAMA_NATIVE_PATH` | **on** | native Ollama surface: the worker's answer goes as is (without OpenAI→Ollama translation) |
| `LB_OLLAMA_DONE_CONTENT` | **on** (duplicate removal) | text already delivered in deltas is removed from the final frame; `=keep` returns it as is |
| `LB_NCTX_GROW_FOR_AGENTS` | **on** | an agent request without `num_ctx` gets a window with an output reserve (`LB_AGENT_OUTPUT_RESERVE_TOKENS`) |
| `LB_NCTX_GROW_FOR_STREAM` | **on** (R385) | a streaming request with a larger window raises the model by reload |
| `LB_UNIFIED_ADMISSION` | 0 (legacy) | R493-12p, stage 4 "two brains": `1` — the handlers path (`/v1/*`) enters the unified admission queue (shared budget, per-session fairness, visibility in `/queue`); `0` — waits for a backend to appear in its own queue (`LB_BACKEND_WAIT_SEC`). There is no "shadow": waiting occupies a slot |
| `LB_WINDOW_UNIFIED` | 0 (legacy) | R493-12n, stage 3 "two brains": `1` — the kind of window verdict (serve / wait / grow to target / cannot grow) is computed by one function `decideWindowR493` on ALL paths; `2` — "shadow": the unified decision is computed and discrepancies are written to the log (`R493-12n shadow divergence`), while the behaviour stays legacy |
| `LB_IMAGE_TOOL_INJECT` | **always** | who gets the model-facing image tools (`generate_image`, `list_image_models`): `auto` — only clients that sent `tools[]`; `always` — everyone; `off` — nobody. With no healthy image backend/model the chat body is unchanged; if a client declares a tool with the same name, the image set is not added |
| `LB_UNIMATE_TOOL_INJECT` | **auto** (R953) | who gets the model-facing UniMate tools (variant B: `list_animation_rigs`, `generate_animation`, `get_animation_job`): `auto` — only clients that sent `tools[]`; `always` — everyone; `off` — nobody. With no healthy unimate backend, ready model or preprocessed rig, the chat body is unchanged |
| `LB_TOOL_GUARD` | `off` (R496) | the "weak agent turn" watchdog: `warn` — a turn ended without a tool call (there were `tools[]`, `done_reason=stop`, `tool_calls=0`, the text is empty or says "I'll do it now" without acting) is marked with the header `X-Tool-Guard: unresolved` + `X-Tool-Guard-Reason`, a Warn goes to the log and a counter; it does not change decisions. `retry` — reserved for one continuation of the turn (a separate step). Empty/`off` — previous behaviour |
| `LB_LAYOUT_HEAL` | **on** (R383) | auto-healing of a degenerate layout (node restart + reload) |
| `LB_AUTO_LOAD_ASYNC` | **on** | auto-load is asynchronous: the client gets 503+Retry-After instead of waiting for the load |
| `LB_NCTX_RELOAD_ASYNC` | **on** | window reload is asynchronous (503+Retry-After) |
| `LB_DUPLICATE_COPY_POLICY` | **fit_only** (R817; R1094 honours it for a busy covering copy too) | policy for a second model copy: `fit_only` — a duplicate only if the weights fit in the node's free VRAM (without partial offload to RAM); `always` — a duplicate on any free node with the file; `never` — duplicates are forbidden, the request waits for a slot of the existing copy. R1094: when all covering copies are busy, `fit_only`/`always` start a second copy on a free node instead of queueing; `never` keeps waiting. R817 live basis: a 9B copy with 13/32 layers on the GPU gave 248 s per answer and was cut off, while two copies of 27B occupy both cards at ~93 % |
| `CPPWORKER_RPC_SESSION_AUTO_UNLOAD` | **on** | losing the RPC session unloads the model on the master (otherwise it hangs as "loaded" without a node) |
| `CPPWORKER_VISION_MMPROJ` | **on** (R248) | the vision capability is published only if mmproj is actually loaded; `0`/`false`/`no`/`off` — operator stop (images → 415). A model without a projector stays without vision regardless of the flag |
| `LB_ADMISSION_KEEPALIVE_SEC` | **on (5 s)** | keepalive bytes while the request waits for a slot; `0` — stay silent |
| `LB_STREAMING_NEVER_TIMEOUT` | **off** (opt-in) | R498: a stream with no overall timeout. Enabled (`=1`) — the balancer does not abort the stream by its own timeout, it waits for a client cancel or EOF. Previously this said "on", although the code is off by default (`proxy_timeout.go:40`): the doc disagreed with the behaviour, and the operator considered the protection enabled when it was not |
| `LB_AUTO_TUNE` | **on** | AutoTune may reload the model for its plan |
| `LB_RPC_PROBE_CACHE_SEC` | **on (20 s)** | the node probe result is cached; `0` — probe every time |
| `LB_LOG_BUFFER_ENTRIES` | 5000 (R715; was 2000) | how many entries the log broker's ring buffer holds (for /ws/logs, `logs/export` and `balancer-logs.txt` in the archive); anything above 20000 is truncated. **Repeats are collapsed**: identical events occupy one entry with the fields `repeated` / `first_time` / `last_time`, so the window covers more time with less memory (≈1 KB per entry, 5000 ≈ 5 MB) |
| `LB_LOG_HISTORY_DIR` | `<dir of LB_STATE_PATH>/logs` (R1097) | persistent directory for the balancer's JSONL log journal; at startup the previous-session tail is restored into the live broker, so WebUI and `/api/v1/logs/export` still show it after a restart. Empty means derive from `LB_STATE_PATH` (normally `/app/data/logs` on `balancer_data`) |
| `CPPWORKER_UNPARSED_CAPTURE_FILE` | `/app/diag/unparsed-tool-calls.jsonl` (R427) | the RAW model output in an unrecognized call format is saved — for analyzing "why the tool was not called". It writes files to disk (up to 512 KB per case, a ring of 5): the path is set here, and the content is inspected via `GET /api/v1/cppworker/debug/unparsed` (`?clear=1` — clear) |
| `CPPWORKER_DEBUG_PROMPT_FILE` | **off** (R442) | path (for example `/app/diag/prompt-last.txt`) — write the FULL assembled prompt of the last request. Needed to prove byte by byte what reached the model (tool result, duplicate content). It contains the conversation — enable on purpose |
| `CPPWORKER_DEBUG_REQUEST_FILE` | **off** (R442) | path (for example `/app/diag/request-last.json`) — write the client request body after decoding (`messages`, `tools`). A pair with the previous one: you can see what the client sent and what we sent to the model |
| `CPPWORKER_TOOLS_THINKING` | `auto` (R470) | whether to give REASONING to the client on the `tools[]` path. `auto` — only if the client explicitly asked (`think:true`); `on` — previous behaviour (always echo), `off` — never give it. Live trigger: Cline sends `tools[]` without `think`, and it saves `message.thinking` as the assistant message TEXT — in the next turn's history the previous reasoning looks like our answer, and the model keeps "planning aloud", mixing languages. The output parsing itself and the prompt do not change: reasoning is still generated and counted in the budget |
| `CPPWORKER_CHAT_PARSE` | **on** (R867) | structural response parsing on the tools path: the model's chat template, via the llama.cpp auto-parser, names the channels `content` / `reasoning_content` / `tool_calls`; content goes to the client immediately, with no holds or sealing. `0/off/false/no/legacy` — the previous text path in full (needed if the auto-parser misparses a particular template). The fallback reason is visible in the turn summary: `chat_parse=false` + `chat_parse_fallback`. R1129: the same switch is available as `chatParseEnabled` in `GET /api/v1/cppworker/config` and the backend settings form; a value saved there is kept in `cppworker-runtime-overrides.json`, wins over the env on restart, and env remains the bootstrap/fallback |
| `CPPWORKER_CLIENT_HINTS` | **on** (R445) | add to system a short instruction about client REFUSALS that are already in the history (`role:"tool"`): the file exists → first `read_files`, then `editor` with the exact `old_text`; `new_text` is larger than the client limit (~6000) → split it into several calls. `0` — disable. The tool results themselves do not change; the hint only helps a weak model apply them |
| `CPPWORKER_CLIENT_TOOL_GUIDANCE` | **on** (R455/R456/R457) | three hints for live classes of "the tools stopped working": a command finished with an error and is repeated, the same command was called twice, a file body went into the chat instead of a call. Empty/`1`/`true` — enabled; `0`/`false`/`no`/`off` — disable. The hint is added to system and does not rewrite the model's answer |
| `CPPWORKER_DEBUG_TOOL_ARGS` | **off** (R440) | `1` — write outgoing `tool_call` arguments to the log (name, shape, length, the first 400 characters). Needed when the client rejects a call ("expected string, received undefined → at new_text") and only the argument shape is visible in the summary. It contains user file content — enable as needed |
| `CPPWORKER_TEMPLATE_TOOLS`' | **native** (R434) | `native` — tools[] go into the chat template, and if the template rendered a tools section, the text preamble is NOT added (the model sees the call format it was trained on); `prompt` — previous behaviour (text preamble only). A kill switch in case of a template that corrupts the prompt when tools are present |
| `CPPWORKER_HISTORY_HYGIENE` | **on** (R830) | history cleaning BEFORE prompt rendering: on assistant messages with `tool_calls`, tails of leaked call markup are removed (`</parameter>`, `</function>`, `</tool_call>`), a tail duplicating the end of this call's arguments, and line fragments (`.io`, `.1.0`). Live trigger: the client saved responses from earlier builds with a file body in `content`, and the model copied the genre — the turn ended with a heading and no call. Messages without `tool_calls` (where `content` is the answer) and system/user/tool are NOT touched. `off` — disable |
| `CPPWORKER_TOOL_RESULTS` | **on** (R831) | the tool result shape in the NATIVE renderer: empty/`on` — `role="tool"` for templates that render `<tool_response>` themselves (Qwen3.8; the model was trained on this tag, and the template's `multi_step_tool` logic looks for it too); `legacy` — the previous flat form `tool result (name): …` in a user message. The low-level `llama_chat_apply_template` (fallback) always gets the flat form: it does not know about `role="tool"` |
| `CPPWORKER_TURN_GUARD` | **on** (R832) | an anticipatory hint for an "empty continuation" turn: the client asks to continue ("продолжи", "дальше", "continue"), tools are present, and the previous assistant turn ended without a call. For Cline such a turn = "task finished", although the work is not done; a post-hoc repair on the no-thinking path is impossible (content is already at the client, R404 "stream already started"). `off` — disable |
| `CPPWORKER_TURN_POLICY` | **shadow** (R890) | turn classifier: `normal`, `clean_reset` on a repeated "call+result" pair, or `hold`. `shadow` — trace and log only, behaviour does not change; `on`/`1`/`true` are also treated as `shadow` in code (action is enabled only by R891); `off` — disable. It decides when Cline's history has looped, not merely repeated a long command |
| `CPPWORKER_TURN_RESET` | **off** (R891/R892; R898) | experimental `clean_reset`: system + task + the last real instruction + the last call/result pair; continuation — only the new suffix. It is **off** by default: Cline compaction itself changes the prefix, and the server-side reset led to a silent read-only loop. `on` — only deliberately, not for stock Cline. Reset does not trigger on compaction; a prefix mismatch no longer yields terminal. R1064: the reset note is a system policy; `[BRIDGE RESET R891]` in a user message was removed |
| `LB_TASK_CONTRACT` | **on** (R900, R1053/R1054) | task ledger in the balancer: accepts task/compaction only from explicit adapter metadata (`taskContextR1053`; the Cline adapter lives in `internal/agentadapter`); on explicit compaction it injects `<TASK CONTRACT>` into system; without metadata it is a no-op. Cline compaction strings are not read by core. `shadow` — log only, `off` — disable. Do not confuse it with loop-guard: it is memory about the goal, not a brake |
| `CPPWORKER_LOOP_GUARD_MODE` | **on** (R898) | a full-history guard over the original request history, before reset and before the model: periodic cycles (read-only 2 full cycles; non-read-only period 4 — 3 full cycles), read-only streak 12; **consecutive identical calls are now owned by R776**, R898 does not duplicate them (R1064). It returns ordinary text without tool_calls and does not rewrite the history. `shadow` — trace/log only; `off` — disable |
| `CPPWORKER_HISTORY_COMPACT` | **auto** (R838/R839) | compaction of OLD tool call bodies and tool results in the history: in assistant messages with `tool_calls`, string arguments longer than 1200 characters are replaced with a marker (the anchor keys `path` / `file_path` / `query` / `commands` are kept), and for old `role:"tool"` messages the first 600 characters remain. The last 2 calls with results are not touched. Why: on hybrid memory (qwen35) the prefix-KV is not reused between turns, and every turn prefills the whole history — file bodies in it cost tens of seconds, although the files are already on the client's disk (measurement: a non-hybrid 4B — 96-110 ms per turn, a hybrid 9B — 1.2-1.4 s with a history of 1.5k tokens). Modes: `auto` (default) — enable only when the bridge has ALREADY observed a failed prefix rollback (R839: hybrid memory does not reuse it), `on` — always, `off` — never. On a model with regular attention, compaction breaks prefix reuse (it changes the old part of the prompt), so by default it disables itself. R861: with `CPPWORKER_PREFIX_STATE=1/force/always`, auto-compaction is forcibly disabled — otherwise snapshot R860 will never match the prefix; an explicit `on` still wins |
| `CPPWORKER_MAX_N_CTX` | **no ceiling** (R833) | ceiling of the LOAD WINDOW: a client `options.num_ctx` above it is clipped before the load/reload. Live measurement on an 8 GB stand (Qwen3.8-9B Q4, kv=q8_0, one prompt of 5671 tokens): 65536 → `offloaded 30/34 layers` (1085 MiB in RAM), first content at 169 s, a repeat run 1057 s and 0 tokens delivered; 32768 → `offloaded 34/34`, first content 5.8 s, the turn closed with a valid `tool_call` in 92.6 s. `max_vram_n_ctx` (R83) counts only the KV budget and does not account for weights, so the operator sets the number: 0/empty — no ceiling |

## C. Network/behaviour thresholds (default values)

| Switch | Default | Meaning |
| --- | --- | --- |
| `LB_FIRST_BYTE_TIMEOUT_DEFAULT_SEC` | empty → R498 size estimate (2 GB→300 s, 22 GB→1800 s, unknown→900 s) | hard first-byte bound for streaming. An explicit number (including `0` = no bound) overrides the estimate; the compose default no longer forces 180 s |
| `LB_FIRST_BYTE_WARN_SEC` | 120 | warning only: `first byte still not received`; the request continues and backend status is unchanged. `0` disables the warning |
| `LB_STREAMING_IDLE_TIMEOUT_SEC` | resolver (120 s) | the pause between frames after which the stream is considered stalled |
| `LB_REQUEST_TIMEOUT_SEC` | 0 = no limit | the overall timeout of a non-streaming request |
| `LB_MAX_REQUEST_BODY_MB` | see code | request body limit |
| `LB_AUTO_LOAD_WAIT_SEC` | 180 (lower bound, grows with model size) | R498: how long the client waits for model auto-load. `0` — do not wait (503 at once), `-1` — wait while there is progress, up to the inactivity ceiling (24 h). Previously the doc promised 900 s while the code held 180: three defaults for one variable (`autoload_wait.go`, `stack.yml`, this doc) |
| `LB_BACKEND_WAIT_SEC` | 120 | R403: how long a request waits for a free **backend** (all offline/disabled/donors), FIFO per model; `0` = 503 immediately |
| `LB_BACKEND_DISABLED_SCOPE` | `global` (R1208) | global `disabled` exclusion: placement/group/donor/layout/inventory/background/image/media/presence skip disabled nodes while selectors always honor R250. Set to `selection` for a one-release rollback to selector-only behavior; invalid values keep the safe default |
| `LB_LOADING_RETRY_MAX_SEC` | an estimate by model size (2 GB → 300 s, 16 GB → 1800 s, unknown → 900 s), minimum 30 s | R547 (T-9 of the audit): the wait budget for a lazy load when the backend has already answered 503 "model is loading" (`waitForBackendModelLoaded`, path `/v1/*`). Before R547 it was a CONSTANT 30 s (60 attempts × 500 ms) against live 140–485 s for 16–27B, and the refusal text named a made-up number. An explicit value beats the estimate. It does **not** depend on `LB_STREAMING_NEVER_TIMEOUT`: that one is about stream timeouts |
| `LB_NCTX_PREFLIGHT_WAIT_SEC` | see code | preflight wait before window growth |
| `LB_NCTX_RELOAD_WAIT_SEC` | 120 (R771) | how long to HOLD an incoming request while the window is reloading, instead of an immediate `503 + Retry-After`. It works on both paths: reactive (the worker answered `413 prompt/ctx too long`) and preflight (the client declared a larger window). Live trigger: on the stand the client got 503 "retry in 30-60 seconds" while a 9B model reloaded, which took 1.1 s. `0` — previous behaviour (503 at once, the client retries). The retry happens exactly once: if the prompt still does not fit after the window grows, the refusal is terminal and carries the numbers (see [nctx-reload-wait-serve-r771.ru.md](../operations/nctx-reload-wait-serve-r771.ru.md)) |
| `LB_ROLE_CHANGE_WAIT_SEC` | 300 (R770) | how long to wait for generation to finish before changing a node's role: "Apply" on the "Backends" page does not interrupt the client's answer. `0` — change the role immediately |
| `LB_THERMAL_AUTO` | **off** (R774) | automatic fan control: GPU temperature (cluster snapshot) → curve → fan speed. Enabling it puts the fans into manual mode on the node, which is why it is off by default. Manual control and restoring automatic mode — `/api/v1/thermal/*` |
| `LB_THERMAL_INTERVAL_SEC` | 5 (R774) | the fan-control sweep period; values below 2 s are raised to 5 (NVML does not allow more often) |
| `LB_FAN_SYSFS_ROOT` | `/sys/class/hwmon` (R774) | the sysfs root for finding `pwmN` channels |
| `LB_FAN_PROFILES_PATH` | `data/fan-profiles.json` (R774) | the fan-control profile file in a writable volume |
| `LB_THERMAL_AGENT_TOKEN` | not set (R775b) | the token the balancer uses to ask the agent for fan control. **The main fan-control executor is cppworker** (the same `CPPWORKER_API_TOKEN`); the agent remains only a reserve for a host without cppworker |
| `CPPWORKER_FAN_SYSFS_ROOT` | `/sys/class/hwmon` (R775b) | where cppworker looks for `pwmN` channels; without mounting `/sys/class/hwmon` into the container there will be no channels — the status will honestly say "control unavailable" |
| `CPPWORKER_FAN_PROFILES_PATH` | `data/fan-profiles.json` (R775b) | the fan-control profile file in the worker's writable volume || `LB_AGENT_OUTPUT_RESERVE_TOKENS` | 4096 | output reserve when computing the window for agents |
| `LB_PREFLIGHT_EXACT_TOKENS` | **on** (R473) | ask the model tokenizer for the EXACT number of prompt tokens (`POST /api/tokenize`, R467) and use it to replace the `pkg/tokencount` estimate. Live overestimation by the heuristic on the stand: 49731 versus 9816, 36601 versus ~20.7k — this gave rise to 413 refusals (before R466), cancelled window growth (before R472), and reloads to a window larger than needed (40k where ~33k was enough). `0` — previous behaviour (heuristic + calibration only). The sample includes `tools[]` (in DSH, 35 schemas ≈ 12k tokens); for small prompts (<4 KB) the tokenizer is not asked, the timeout is 1.5 s, and on any failure the estimate remains |
| `LB_REQUEST_TRACE` | `summary` (R476) | a `request trace` line in the balancer log for every request: `request_id`, method, path, status, `duration_ms`, volume, `backend`. By this `request_id` the turn is found in the worker summary (`/api/chat stream response summary`) — previously the logs of the two sides lived separately. `off` — no lines (the `X-Request-ID` header remains), `full` — also a DEBUG line about the start (client, body size) |
| `CPPWORKER_LOG_BUFFER_ENTRIES` | 2000 (R476) | the worker's log ring buffer — the source of `logs.txt` in its diagnostic archive (`/api/v1/cppworker/debug/bundle`). Before R476 there was no buffer at all: worker logs lived only in stdout and were available only to whoever had docker on the stand. `0` — disable |
| `CPPWORKER_CRASH_EVIDENCE_FILE` | `/app/config/cppworker-crash-evidence.json` (R909) | path of the periodic crash-evidence snapshot: the llama.cpp tail, RPC-node status/log, the latest load errors and Go logs. The previous run's file is `<path>.previous`; both files are available in `GET /api/v1/cppworker/crash-evidence` and the diagnostic bundle. An explicit env is needed for a non-standard volume/tests |
| `SDWORKER_LOG_BUFFER_ENTRIES` | 2000 (R715) | the image worker's log ring buffer — the source of `logs.txt` in its archive (`/api/v1/sdworker/debug/bundle`, alias `/api/debug/bundle`). Before R715 there was no buffer: logs lived only in stdout, and the stand archive for `image_cpp` got only `note.txt`, so it was impossible to analyze "why the image model does not load". The buffer is aggregating (repeats collapse into an entry with `repeated`); the archive gets a tail of ≤2000 lines / 2 MB with an explicit truncation mark. `0` — disable |
| `CPPWORKER_LOG_LEVEL` | `info` (R476) | the worker's logging level without editing the command: `debug` / `info` / `warn` / `error`. Previously the only way was the `-verbose` flag, unavailable in compose. An unknown value does not change the level (a warning is written to stderr) |
| `LB_DIAG_RING` | not set (R476) | an alias for the balancer's log ring buffer size. **`LB_LOG_BUFFER_ENTRIES` takes precedence**; `LB_DIAG_RING` is read only if the main variable is not set or is set to garbage |
| `CPPWORKER_DIAG_RING` | not set (R476) | an alias for the worker's log ring buffer size (`CPPWORKER_LOG_BUFFER_ENTRIES` takes precedence) |
| `CPPWORKER_STREAM_TRACE` | `0` (R476) | byte-level proof of delivery: the turn summary gets `stream_chunks`, `stream_bytes`, `stream_sha256` — a hash of EVERYTHING written to the socket. Needed when there is a dispute about "the client got an incomplete answer": the hash can be compared with what the client sees. Off by default — hashing every chunk is extra work |
| `CPPWORKER_DIAG_KEEP_FILES` | `0` (R476) | how many PAST versions of the `prompt-last.txt`/`request-last.json` dumps to keep (`path.1` … `path.N`, maximum 50). `0` — previous behaviour (only the latest file). Live trigger: the "turn back" defect can no longer be analyzed because the dump has been overwritten || `LB_AGENT_WINDOW_BUDGET` | `minimal` | R451: what counts as the "needed window" when growing for an agent turn. `minimal` — only the minimum meaningful output (256): the client's `max_tokens` is "how much I am ready to accept", not "how much space the model needs". `client` — previous behaviour (prompt + the client's whole budget), paid for with reloads (live case: `max_tokens=15393` inflated the window to 40134 with 32768 loaded → unload+load 243 s, although the prompt fit) |
| `LB_ADMISSION_KEEPALIVE_SEC` | 5 | see section B |
| `LB_R459_REQUEST_NEED` | **on** (R480) | when a session moves, the "needed window" = `max(request need + reserve, window of the ACTIVE session within the TTL)`. `off` — R459 behaviour (session/client window only): a short request will again be unable to leave a busy wide copy |
| `LB_R459_NEED_RESERVE` | 4096 (R480) | the reserve added to the prompt in the "needed window"; `0` — exactly the prompt (less room for the answer → higher risk of a 413 during generation) |
| `LB_R459_SESSION_TTL_SEC` | 900 (R480) | how long a session is considered active: its window dictates the move. If the session has been idle longer, the request need decides the move. `0` — always take the session window into account (R459 behaviour) |
| `LB_R459_COLD_TTL_SEC` | 90 (R480) | the freshness lifetime of the window metric. A fresh metric without a model = "definitely absent" → the move is rejected; a stale/absent one = "unknown" → the candidate is allowed with a WARN. `0` — do not treat the metric as stale |
| `LB_GHOST_BACKEND_TTL_SEC` | 1800 | after how long a vanished backend is removed |
| `LB_RPC_NODE_PORT` | 50052 | the layout node port |
| `CPPWORKER_RPC_READY_WAIT_SEC` | see R215 | how long to wait for node readiness before loading |
| `CPPWORKER_LOAD_STALL_SEC` | see code | model load stall |
| `CPPWORKER_LOAD_FLIGHT_WAIT_SEC` | see code | waiting for "load in flight" between requests |
| `CPPWORKER_IDLE_UNLOAD_MINUTES` | 10 | unloading an idle model |
| `CPPWORKER_N_PARALLEL` | 1 | slots per model (the window is divided between slots!) |
| `CPPWORKER_MAX_PARALLEL_PER_USER` | see code | limit of parallel requests from one user |
| `CPPWORKER_MAX_N_PREDICT` | 16384 (R463) | the upper limit of the answer budget that the worker raises BY ITSELF (for reasoning models — up to `CPPWORKER_DEFAULT_N_PREDICT_REASONING`, 8192). The rule is one-way: the budget is only RAISED (the client's `num_predict`/`max_tokens` is not lowered), so `0` or an unintentional value does not break non-reasoning models. Live trigger: `max_output_tokens` could historically only reduce the budget, and a reasoning model on `/api/chat` cut its reasoning off at 2048 tokens ("the model generated only reasoning") |
| `CPPWORKER_VRAM_OVERHEAD_MB` | see code | the VRAM reserve subtracted from the budget |
| `CPPWORKER_COMPUTE_BUFFER_MB` | empty | VRAM reserve for the compute buffer (R521): empty = 1536 MB up to 12 GB of weights, 2048 MB for heavy ones |
| `CPPWORKER_TOOLS_HOLD_MAX_SEC` | 20 (R482) | how many seconds visible output may be held on the tools path while the reasoning block is open. If the model template does not close the channel (live case: Qwen3.8-27B on an A10 — "the answer arrived in one huge piece"), the hold is released: the accumulated text is not delivered, but subsequent tokens go to the client normally. `0` — the watchdog is off (R190/R471 behaviour: hold until the end of the turn). **R485**: the release is NOT applied if the hold is caused by reasoning (see the next switch) |
| `CPPWORKER_TOOLS_HOLD_MAX_BYTES` | 32768 (R482) | the same by volume: this many bytes may be held, after which the hold is released (the trigger is visible in the turn summary: `hold_released`/`hold_released_bytes`; a hold kept because of reasoning is visible as `hold_kept_reasoning=true`) |
| `CPPWORKER_TOOLS_HOLD_RELEASE_REASONING` | `0` (R485) | an emergency switch: whether to release a hold caused by REASONING. By default `0` — do not release: otherwise reasoning leaks into `content`, the client saves it as the model's previous answer, and the next turn starts with that contamination. Live archive of the second stand: assistant messages with `tool_calls` carried `content_len=65109/18720/12113` with planning text ("Alright. Let me check the target name…") — the model "turned inward", and tools were applied worse and worse. `1` — previous R482 behaviour (the turn streams again, but with a risk of contaminating the client's history). `CPPWORKER_TOOLS_THINKING=on` gives visibility of reasoning without contamination (reasoning in the `thinking` field, separate from `content`) |
| `CPPWORKER_TOOL_LOOP_LIMIT` | 3 (R776) | tool-loop fuse: how many times IN A ROW the same call (name + canonicalized arguments) may be **delivered** to the client. The first N are delivered; the **N+1th** is blocked and the worker returns an ordinary final answer explaining that the call was already delivered N times and the next attempt was stopped. The comparison is by sha256 of the canonicalized JSON, so key order cannot bypass the protection. R1064: state is keyed by `(model, X-Session-ID)` (the balancer forwards X-Session-ID; direct worker calls without it use the per-model fallback); if the last two observations of the same signature have different results, that is polling and the signature counter is reset. `0` — disable; garbage/negative — default. This is NOT a replacement for fixing the cause: R777/R778 cure "reasoning ate the answer budget → the client repeats the turn", while this switch stops repeated TOOL CALLS specifically |
| `CPPWORKER_REASONING_MIN_N_PREDICT` | 1024 (R783) | the minimum answer budget when reasoning is ENABLED for the request. Reasoning spends the same `num_predict`/`max_tokens` and is written first, so a "short" client budget yields not a short answer but an empty one: live measurement (Qwen3.8-9B, window 8192) — `think:true` + `num_predict=400` → `thinking_len=1752`, `content_len=0`, `done_reason=length`. At a value below the minimum, the budget is RAISED to it (bounded above by `CPPWORKER_MAX_N_PREDICT` and by fitting to the model window); a LARGER client budget is never reduced. `0` — disable the raise (the client budget is honored verbatim). Garbage — default |
| `CPPWORKER_REASONING_BUDGET` | `0` (R123/R493) | a soft reasoning budget for the tools path (R493): with `>0`, R406 starts a retry without thinking earlier, based on the number of generated tokens. In R900 it also serves as an alias of `CPPWORKER_REASONING_TOKEN_BUDGET` for R784 (when the latter is absent; `0` does not enable forced closing). The historical name mismatch has been fixed |
| `CPPWORKER_REASONING_TOKEN_BUDGET` | `-1` (R784) | REASONING BUDGET with forced closing of the block — like `--reasoning-budget` in llama.cpp. How many tokens the model may think: when exhausted, the reasoning block is closed FORCIBLY (the closing marker of the same pair that the template opened is emitted), and the remainder of `num_predict` goes to the visible answer. One pass, with no regeneration and no raising of the client limit — therefore with a budget set, the R783 protection (minimum raise and retry) is not enabled. `-1`/empty — disabled, `0` — close reasoning immediately, `N > 0` — budget. Overridden by the request field `reasoning_budget` (priority: request → env). Visible in the log: `reasoning budget armed (R784)` and `[bridge] reasoning budget: budget=N counted=… forced=1` |
| `CPPWORKER_REASONING_BUDGET_MESSAGE` | see code (R784) | a hint inserted INSIDE the reasoning immediately before the forced closing of the block (analogous to `--reasoning-budget-message` in llama.cpp). Live fact (stand r798, budget 64): after the forced `</think>` the model continued PLANNING in the visible answer — the client got 3027 characters of internal monologue instead of five commands; the short phrase "I have thought enough. Answer the user now." switches it to answering. EMPTY/not set — the default (compose always passes the variable, so an empty string cannot mean "disabled"); the hint can be disabled by the explicit word `none`/`off`/`0` — then only the closing marker remains. Every token of the hint is taken from the client's budget |
| `CPPWORKER_PREFIX_CACHE` | `1` (R493) | prefill cache in the C bridge: a repeated prompt reuses already computed KV positions instead of a full prefill. `0` — disable (diagnostics of suspicious cases). The value is read in C (`c/bridge/prefix_cache.c`), and R786 shows it in the backend flags snapshot |
| `CPPWORKER_PREFIX_STATE` | empty (R860) | a full sequence-state snapshot for hybrid memory (Qwen4/Qwen3.8: Gated DeltaNet + attention), where partial `seq_rm` is impossible. `0` — disable; `1/force/always` — save from the first turn; empty — auto (after the first failed `seq_rm`). The snapshot is restored only when the prefix matches exactly; otherwise a full prefill. R861: `1/force/always` also disables history auto-compaction (R838), because compaction changes the prefix; an explicit `CPPWORKER_HISTORY_COMPACT=on` overrides this. Metrics — `/metrics` and `/api/infer/metrics` |
| `CPPWORKER_PREFIX_STATE_MAX_MB` | `8192` (R860) | the maximum size of one state snapshot, MB. `0` — do not save snapshots. If exceeded, the snapshot is skipped and the work proceeds the old way |
| `CPPWORKER_RPC_ENABLE` | `0` (R101/R123) | whether model layout across nodes (rpc-server) is requested. `1` enables the layout if a node list is set. Since R123 a donor node can be started by the worker itself (`CPPWORKER_RPC_SERVER_*`). The value is visible in the backend flags snapshot (R786) |
| `CPPWORKER_RPC_SERVERS` | empty (R101) | a comma-separated list of layout nodes `host:port`. A non-empty list by itself enables the RPC layout; empty — self-contained mode. To accept requests, a node must report `/api/models` (`rpc_server`) || `CPPWORKER_REASONING_FALLBACK_WITHOUT_THINKING` | `1` (R783) | an emergency retry when the budget still went into reasoning (the model thought longer than the minimum above): one pass of the prompt with `enable_thinking=false`, so the client gets a visible answer instead of emptiness. `0` — do not retry: the turn honestly closes with `done_reason=length` and the explanation "only reasoning was generated" (R461). The retry is visible in the log (`reasoning spent the whole budget — retrying with thinking disabled`) and does not duplicate already delivered reasoning. On the tools path a similar retry has existed since R406 |
| `LB_AUTOTUNE_APPLY` | **recommend** (R444) | whether AutoTune may apply its plan (layers/KV/window) BY ITSELF. `recommend` — the plan is only shown (panel, `POST /api/v1/admin/autotune/{id}/apply` — manually); `auto` — previous behaviour: reload starts automatically. Live trigger: Cline's agent loop paid 43–67 s for unload+load before every turn because the plan was built from the momentary free VRAM |
| `LB_AUTOTUNE_KV_MODE`' | `recommend` | R419: whether AutoTune may change the KV-cache type BY ITSELF. `recommend` — recommendation in the panel only (applied manually); `auto` — previous behaviour with the profile and hysteresis of R416. Changed without a restart |
| `LB_CONTEXT_GUARD` | **strict** (R765) | strict comparison of the client's context with the model's. The turn journal remembers the last delivered answer (content/tool_calls fingerprints, last-question fingerprint, `turn_id`). On a new request the client's history is compared with it: `same_turn_replay` (an idempotent replay, not a refusal), `assistant_modified` (the client sent a DIFFERENT assistant answer for the same turn), `tool_result_mismatch` (a tool result without an issued call), `assistant_missing` (the history was truncated), `foreign_assistant`, `no_prior_turn`/`state_unknown` (nothing to compare — not a refusal). `strict` — on a PROVEN divergence, 409 with `code`/`turn_id`/`detail`; `warn` — journal and log only; `off` — disabled. Force majeure — the header `X-Context-Divergence-Accept: <turn_id>` (recorded as `accepted`). Journal and counters by code — in `/api/v1/diag/summary` → `context_guard`; no client text (R761) |
| `LB_ALLOW_SENSITIVE_LOG_TEXT` | **0** (R761) | the only consent for client and model-answer TEXT in journals and diagnostics. `0` — the log gets the length and a fingerprint (`128 B sha256=1a2b3c4d5e6f`), and the diagnostics ZIP has no `prompt-last.txt`, `request-last.json` or `unparsed-tool-calls.jsonl` (instead of them, `TEXT-REDACTED.txt`); `1` — previous behaviour, texts are written in full. Live reason: "entries with parts of client texts periodically appear in backend logs". One rule for the whole stack (`pkg/redact`): `CPPWORKER_DEBUG_TOOL_PROMPT` by itself no longer reveals text. Enable only for a targeted investigation |

## D. Infrastructure and parameter variables

Two categories in one list:

- **plumbing** (tokens, paths, ports, build) — the value is set by the container
  environment;
- **model load parameters** (`CPPWORKER_CTX_SIZE`, `*_GPU_LAYERS`,
  `CPPWORKER_KV_CACHE_TYPE`, `CPPWORKER_FLASH_ATTN*`, `*_N_PARALLEL`,
  `*_USE_MMAP`, `*_NO_KV_OFFLOAD`, RoPE/YaRN, etc.) — these are ENVIRONMENT
  defaults that are overridden by the model profile and an explicit request
  parameter (R364 order: request → profile → env). To check "why the window is not
  the expected one", go top-down in this order, not only in `.env`.

The presence of every name in this file is checked by a steward.

**R1129/R1130/R1131: env→API/WebUI wave 1.** `chatParseEnabled`,
`toolsThinking`, `toolsStreamContent`, `historyCompact`, `toolLoopLimit`,
`defaultNPredictReasoning`, `reasoningMinNPredict`,
`reasoningFallbackWithoutThinking`, `maxNPredict`, `reasoningTokenBudget`,
`maxNCtx` and `reasoningBudgetMessage` can be read and updated through
`GET/PUT /api/v1/cppworker/config*` and the backend settings form. The saved
value lives in `cppworker-runtime-overrides.json` and wins over the
corresponding env on restart; the env variables above remain the
bootstrap/fallback layer.

- `CPPWORKER_API_TOKEN`
- `CPPWORKER_AUTO_GPU_DIST`
- `CPPWORKER_AVAILABLE_RAM_BYTES`
- `CPPWORKER_BATCH_SIZE`
- `CPPWORKER_CACHE_DIR`
- `CPPWORKER_CONFIG_DIR`
- `CPPWORKER_CHAT_PARSE`
- `CPPWORKER_CTX_SIZE`
- `CPPWORKER_DEFAULT_CTX_SIZE`
- `CPPWORKER_DEFAULT_ENABLE_REASONING`
- `CPPWORKER_DEFAULT_REASONING_BUDGET`
- `CPPWORKER_DOWNLOADS_DIR`
- `CPPWORKER_ENABLE_METRICS`
- `CPPWORKER_ENABLE_REASONING`
- `CPPWORKER_FLASH_ATTN`
- `CPPWORKER_FLASH_ATTN_TYPE`
- `CPPWORKER_GPU_LAYERS`
- `CPPWORKER_HOST`
- `CPPWORKER_KV_CACHE_TYPE`
- `CPPWORKER_LLAMA_BUILD` — not a switch: identity from the image (R862)
- `CPPWORKER_LLAMA_BUILD_DATE` — not a switch: identity from the image (R862)
- `CPPWORKER_MAIN_GPU`
- `CPPWORKER_METRICS_PORT`
- `CPPWORKER_MODELS_DIR`
- `CPPWORKER_N_THREADS`
- `CPPWORKER_NO_KV_OFFLOAD`
- `CPPWORKER_NO_MEMORY_MAP`
- `CPPWORKER_NUMA`
- `CPPWORKER_PORT`
- `CPPWORKER_REASONING_BUDGET`
- `CPPWORKER_RMS_NORM_EPS`
- `CPPWORKER_ROPE_FREQ_BASE`
- `CPPWORKER_ROPE_FREQ_SCALE`
- `CPPWORKER_ROPE_SCALING_FACTOR`
- `CPPWORKER_ROPE_SCALING_TYPE`
- `CPPWORKER_RPC_BACKEND`
- `CPPWORKER_RPC_EXPECT_BUILD`
- `CPPWORKER_RPC_EXTERNAL_ADDR`
- `CPPWORKER_RPC_SERVER_BIN`
- `CPPWORKER_RPC_SERVER_BIND`
- `CPPWORKER_RPC_SERVER_DEBUG`
- `CPPWORKER_RPC_SERVER_ENABLED`
- `CPPWORKER_RPC_SERVER_PORT`
- `CPPWORKER_RPC_SERVER_RESTART`
- `CPPWORKER_TENSOR_SPLIT_STRATEGY`
- `CPPWORKER_USE_MLOCK`
- `CPPWORKER_USE_MMAP`
- `CPPWORKER_YARN_ATTN_FACTOR`
- `CPPWORKER_YARN_BETA_FAST`
- `CPPWORKER_YARN_BETA_SLOW`
- `CPPWORKER_YARN_EXT_FACTOR`
- `LB_ADMIN_ENV_SYNC`
- `LB_ADMIN_PASSWORD`
- `LB_ADMIN_USER`
- `LB_API_TOKEN`
- `LB_AUTO_CONTINUE_CHAT_POLICY`
- `LB_AUTO_CONTINUE_MAX_TOKENS`
- `LB_AUTO_CONTINUE_TIMEOUT_SEC`
- `LB_LLAMA_UPSTREAM_REPO`
- `LB_PORT`
- `LB_RPC_LINK_MBPS`
- `LB_RPC_LINK_MEASURE_SEC`
- `LB_RPC_LINK_MEASURED_AT`
- `LB_RPC_LINK_SOURCE`
- `LB_SELF_BASE_URL`
- `LB_SESSIONS_FILE`
- `LB_USERS_FILE`

### cmd

- `CPPWORKER_ADVERTISE_HOST`
- `CPPWORKER_ADVERTISE_PORT`
- `CPPWORKER_AUTO_KV_CACHE`
- `CPPWORKER_AUTO_OFFLOAD`
- `CPPWORKER_AUTO_TUNE_NCTX`
- `CPPWORKER_AUTO_TUNE_NCTX_ON_LOAD`
- `CPPWORKER_BALANCER_TOKEN`
- `CPPWORKER_BALANCER_URL`
- `CPPWORKER_CPU_ONLY_MAX_NCTX`
- `CPPWORKER_DEBUG_TOOL_PROMPT`
- `CPPWORKER_DEFAULT_N_PREDICT_REASONING`
- `CPPWORKER_EMPTY_OUTPUT_RETRY`
- `CPPWORKER_FALLBACK_ESTIMATED_LAYERS`
- `CPPWORKER_FALLBACK_KV_RESERVE_MB`
- `CPPWORKER_FALLBACK_OVERHEAD_MB`
- `CPPWORKER_FALLBACK_SAFETY_FACTOR`
- `CPPWORKER_FREE_VRAM_BYTES`
- `CPPWORKER_LAZY_LOAD_TIMEOUT_SEC`
- `CPPWORKER_LOAD_WAIT_SEC`
- `CPPWORKER_RAM_FALLBACK_ALLOW_TOOLS`
- `CPPWORKER_RAM_FALLBACK_GPU_LAYERS`
- `CPPWORKER_RAM_FALLBACK_MAX_N_CTX`
- `CPPWORKER_RAM_FALLBACK_N_CTX`
- `CPPWORKER_READ_TIMEOUT`
- `CPPWORKER_REGISTER_DISABLE`
- `CPPWORKER_REGISTER_GPU_MODE`
- `CPPWORKER_REGISTER_HEARTBEAT`
- `CPPWORKER_REGISTER_MAX_RETRIES`
- `CPPWORKER_REGISTER_NAME`
- `CPPWORKER_REGISTER_RETRY_INTERVAL`
- `CPPWORKER_STREAM_TRACE`
- `CPPWORKER_SPLIT_MODE`
- `CPPWORKER_TOOLS_HOLD_MAX_BYTES`
- `CPPWORKER_TOOLS_HOLD_MAX_SEC`
- `CPPWORKER_TOOLS_HOLD_RELEASE_REASONING`
- `CPPWORKER_TOOLS_STREAM_CONTENT`
- `CPPWORKER_TOOLS_THINKING`
- `CPPWORKER_UNPARSED_CAPTURE_FILE`
- `CPPWORKER_VRAM_BYTES`
- `CPPWORKER_WRITE_TIMEOUT`
- `LB_ALGORITHM`
- `LB_ASYNC_WORK_SHUTDOWN_WAIT_SEC`
- `LB_AUTH_TOKENS`
- `LB_DATA_DIR`
- `LB_MODEL_AFFINITY`
- `LB_SESSION_STICKINESS`
- `LB_SHUTDOWN_DRAIN_SEC`

### Build identity — not a switch but build-time (R486)

Sections A–D do not contain it and cannot: there is nothing to switch. Eight build
arguments — `SERVICE`, `VERSION`, `IMAGE_TAG`, `GIT_COMMIT`, `GIT_COMMIT_FULL`,
`GIT_COMMIT_DATE`, `BUILD_DATE`, `BUILD_AUTHOR` — plus three llama.cpp ones
(`LLAMA_BUILD`, `LLAMA_BUILD_DATE`, `RPC_PROTO`, cppworker only) and `RELEASE`
(webui only) are set once at build time. After that they live in `-ldflags`,
`/app/identity.json` and the image's OCI labels and are not overridden at startup:
env remains the last source only for `go run` in dev. There is one calculator —
`scripts/build-identity.ps1`; if a value is not computed, it throws an exception,
and the Dockerfile fails at the guard before `go build` instead of baking "unknown".
R1238: a worktree with tracked modifications produces a short build commit with a
`-dirty` suffix (`GitCommitFull` stays the clean full hash); `check-image-tags.ps1`
accepts that suffix, so the image cannot silently claim a clean commit.

The pairs `<SERVICE>_GIT_COMMIT` / `<SERVICE>_BUILD_DATE` (`BALANCER_GIT_COMMIT`,
`BALANCER_BUILD_DATE`, `CPPWORKER_GIT_COMMIT`, `CPPWORKER_BUILD_DATE`,
`WEBUI_GIT_COMMIT`, `WEBUI_BUILD_DATE`, `AGENT_GIT_COMMIT`, `AGENT_BUILD_DATE`)
are REMOVED from the compose files: in `.env` they no longer configure or enable
anything. `CPPWORKER_LLAMA_BUILD` and `CPPWORKER_LLAMA_BUILD_DATE` — **not a switch:
identity from the image (R862)**: the llama.cpp commit/date and the RPC protocol version
are baked at build time (build arguments `LLAMA_BUILD` / `LLAMA_BUILD_DATE` /
`RPC_PROTO`), and at startup the variables are ignored — the log has WARN
"CPPWORKER_LLAMA_BUILD/_DATE заданы, но ИГНОРИРУЮТСЯ", `/api/info` has
`llama_build_env_ignored=true` and `llama_build_mismatch=false`. They must not be in
`deployments/.env`: `scripts/check-image-tags.ps1` fails on those lines.

## E. What is already managed from the WebUI (hot settings registry)

The **"Hot settings"** panel (`GET/PUT /api/v1/settings`) renders the whole registry:
the value, the source (panel → env → default) and the "applies without a restart"
flag. Therefore a switch registered in the registry appears in the UI automatically —
no separate panel code is needed.

Registered (as of 2026-11-02): 18 settings from R278 + 5 behavioural ones from R388:

| Setting | Hot | Default |
| --- | --- | --- |
| `LB_LAYOUT_HEAL` | yes | 1 (on) |
| `LB_NCTX_GROW_FOR_STREAM` | yes | 1 (on) |
| `LB_WINDOW_UNIFIED` | yes | 0 (legacy behaviour; 1 — unified decision, 2 — "shadow") |
| `LB_UNIFIED_ADMISSION` | yes | 0 (two wait mechanisms; 1 — the handlers path in the unified admission queue) |
| `LB_ONE_INFERENCE` | yes | 0 (legacy: generic `/api/chat` without balancer-owned model-facing tools) / 1 (R86/R953 parity: image and UniMate tools are declared and executed on generic `/api/chat` too; T1/R1066 — shared composition builder). Registry default 0; enabled as 1 on the current stand after T1b (streaming server-tool loop) |
| `LB_STREAM_PIPE` | yes | 0 (legacy: every loop writes directly; 1 — one stream sink: frame rule, counter, flush) |
| `LB_OPENAI_AUTO_STREAM` | yes | 0 (off) |
| `LB_AUTO_CONTINUE_ON_TRUNCATION` | yes | 0 (off) |
| `LB_TRUNCATION_PROBE_BUDGET` | yes | 4 (R801: client budget ≤ 4 tokens — a probe/warm-up, no warning is shown; 0 — previous behaviour "any length = truncation") |
| `LB_TRUNCATION_NOTICE` | yes | 1 (on; 0 — do not show the warning "Not enough room for a full answer", while accounting in diagnostics remains) |
| `LB_OLLAMA_NATIVE_PATH` | **no** (restart only) | 1 (on) |

The other switches from sections A–D are not in the registry: they are read by
`os.Getenv` at startup/on every request and change only via env and recreating the
container. The panel does not show them — and that is more honest than a button
that "does not apply".

### R1061: per-backend runtime policy (managed from the WebUI)

Besides the Hot settings registry, the assistant card on the **Backends** page
manages a per-backend `RuntimePolicy`: `assistantPolicy` (R1049),
`toolLoopGuard` (`mode: on|shadow|off`, `limit` for R776) and `clientGuidance`
(R455–R457). The policy is stored in `runtime-overrides/assistant-policy.json`
(the format is backward-compatible), API —
`/api/v1/backends/{id}/runtime-policy`. The balancer passes it to the worker in
the `X-OllamaLegion-Runtime-Policy` header; env variables remain the fallback.
Changes apply on the next request without restarting the container.
`toolLoopGuard.mode=shadow` only logs WARN/trace, `off` disables the guard.
R887/R898 are not part of stage 1; R1049 keeps compatibility through the legacy
`/assistant-policy` endpoint.
## F. WebUI container variables (not the balancer's)

The WebUI is static files + an nginx proxy; it does not read credentials. It needs
only the balancer address and a token:

| Variable | Default | Meaning |
| --- | --- | --- |
| `LB_API_URL` | none | balancer address `http://host:18081`; R391: read by the entrypoint (previously passed but ignored) |
| `API_HOST` / `API_PORT` | `loadbalancer` / `18081` | the same in parts; the name `loadbalancer` exists only in the compose network |
| `API_TOKEN` | empty | token for access checks and emergency login; fallback `WEBUI_API_TOKEN` → `LB_API_TOKEN` → `BALANCER_API_TOKEN` |
| `LB_ADMIN_USER` / `LB_ADMIN_PASSWORD` | — | **NOT read here**: the accounts belong to the balancer, see docs/operations/webui-auth.ru.md |
## G. Separate Ollama-backend agent (`ollama-agent`)

Its own identity and port, to avoid clashing with the worker's built-in agent
(18034) and the legacy agent (18032): `AGENT_ID=ollama-agent`, `AGENT_PORT=18036`,
`BACKEND_TYPE=ollama`, `NODE_LABELS=gpu,ollama`. The backend address comes from
`OLLAMA_URL` (R392), not from the agent's address. Details and verification —
`docs/operations/ollama-agent.ru.md`.
## How this relates to the operator rules

`docs/architecture/operator-rules.ru.md` records **requirements** (what must
work), while this file records **switches** (what can turn it off). A new flag
without an entry here, or a rule without a test, fails CI, so "lost" no longer
means "nobody noticed".

## H. RPC manifest and capacity planning (R901–R902)

| Variable | Default | Meaning |
| --- | --- | --- |
| `CPPWORKER_RPC_PEER_HTTP_PORT` | `18092` | the HTTP port on which the master asks a donor for `GET /api/v1/cppworker/rpc-devices`. `0` disables the manifest request; without a manifest, CPU/RAM classification remains fallback-GPU |
| `CPPWORKER_RPC_SERVER_INCLUDE_CPU` | `true` | the donor passes its own CPU to `rpc-server -d` as an RPC device. R906: its RAM is a separate fallback pool, spent only after VRAM and local RAM; a share in tensor_split is allocated only for the remainder. `0` — GPU only |
| `CPPWORKER_RPC_SERVER_DEVICES` | empty | an explicit device list for `rpc-server -d` (for example `CUDA0,CPU`) instead of auto-assembly; takes precedence over `INCLUDE_CPU` |

R902: `POST /api/v1/cppworker/capacity/plan` — a fresh planning snapshot with a
one-shot `plan_id`; `/api/models` remains informational and does not go over RPC.
The `/api/models` response contains `remote_snapshot_*`, `ram_remote_last_known_*`,
`vram_remote_last_known_*`, `rpc_registry_stale` and `device_classification`.
The lease is invalidated on load/unload/a change of the RPC config and on a
generation change of the RPC snapshot; a stale RPC registry (the manifest disagrees
with the number of llama.cpp devices) blocks loading until the worker restarts.

## I. Updating the worker image from the WebUI (R900)

| Variable | Default | Meaning |
| --- | --- | --- |
| `LB_WORKER_UPDATE_ENABLED` | `false` | allow manual updating of the worker container from the WebUI/API |
| `LB_WORKER_UPDATE_PROJECT_DIR` | empty | absolute path to the project on the host (mounted into the container) |
| `LB_WORKER_UPDATE_COMPOSE_FILE` | `deployments/docker-compose.stack.yml` | the compose file used by the update command |
| `LB_WORKER_UPDATE_ENV_FILE` | `deployments/.env` | the env file for compose |
| `LB_WORKER_UPDATE_TIMEOUT_SEC` | `300` | update operation timeout |
| `LB_WORKER_UPDATE_IMAGE_REPO` | `ollama-legion` | worker image repository |
| `LB_WORKER_UPDATE_IMAGE_PREFIX` | `gpu-` | worker image tag prefix |
| `LB_WORKER_UPDATE_SERVICE` | `cppworker-gpu` | compose service name to update |
| `LB_WORKER_UPDATE_PROFILE` | `worker` | worker compose profile |
| `LB_WORKER_UPDATE_DOCKER_BIN` | `docker` | path to the docker CLI inside the container |
