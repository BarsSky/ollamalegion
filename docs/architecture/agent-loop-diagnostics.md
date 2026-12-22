# Agent loop: why symptoms repeat on another stand (diagnostics plan)

**Status:** plan, no behavior changes. **Date:** 2026-11-07.
**Context:** on the A10 stand (qwen3.8-27B model, 131k context, VRAM headroom)
the symptoms of the 9B stand repeat: tools are not applied (files are not
edited), a turn goes into a model reload, Cline again reports text loss. Below are
hypotheses with a mechanism, a confirmation sign and which artifact is needed. None
of the hypotheses may be closed as "the model": first we rule out transport, window
and prompt.

---

## 1. Honest assessment of the method (why "the model did it")

What was actually done on the 9B stand:

- R474 — a detector for "tool-call arguments were returned as text" based on the FORM of
  text (code + JSON tail + `path` key). It does not depend on the model, but it does not
  remove the cause either: it replaces code with an explanation.
- R475 — call history is returned in the template form. Dependence is not on the model
  name, but on signs of the template text (`<function=` + `<parameter=`). This is broader
  than "one model", but still a family heuristic sign: the 27B template may be
  different, and then R475 silently does not turn on.

What is missing, and what is the real root:

1. **End-to-end request tracing.** There is no `X-Request-ID`: from balancer and
   worker logs one cannot prove that the "queued" line and the "reload" line belong to
   the same turn.
2. **Access to backend logs.** The user cannot download the stand logs
   (this is a separate request, see §4), so every analysis is correspondence, not an
   artifact.
3. **Checking "what actually reached the client".** There are only worker summary counters;
   no byte-level proof (hash/length of each chunk at both ends).

While these three things are missing, any fix is verified on one turn and one model —
that is exactly what happened.

---

## 2. How the stands objectively differ (and which symptom this explains)

| Difference | How it affects | Symptom |
|---|---|---|
| Images/commits (balancer, worker) | R474/R475 may not be deployed on A10 | "the same symptoms" — the fixes are simply absent from the image |
| The model's chat template | R475 turns on only with `<function=`+`<parameter=`; with another template the history stays a `[[…]]` dump | calls as text, "text part … not found" |
| Per-client window × slots | `perClientToTotal = Pad(window)×slots`; 131072×2 = 262144 with a ceiling of 131072 | 413/503 and window growth on every turn |
| Real fit of 131k | 27B KV on 24 GB may not fit: load fails → retry | "reloads" on tools |
| `parallel` (slots) | changes both the window and the queue: all slots busy → queue | "queued while memory is free" |
| Tool list and Cline mode | Plan/Act, 6 vs 25 tools; an undeclared call is dropped (R428/R468) | "file not edited" without a model error |
| Window setting in Cline | the client compacts context by its own number (32.7k in the live case) | "text part … not found" after compaction |
| Turn prompt size | file edits of 10–60 KB in history inflate the prompt | window growth/reload after the first edit |

---

## 3. Hypotheses (what we check and with what)

### H0. The wrong image on A10
**Mechanism:** the symptoms match the 9B stand BEFORE R474/R475.
**Confirmation:** `GET :18092/api/info` on every A10 worker → `build_commit` <
`30b9e0cb`; `GET :18080/api/version` on the balancer.
**Needed:** the output of two requests.

### H1. The 27B template is different → R475 did not turn on
**Mechanism:** `FunctionTagCalls=false` → history is `[[…]]` again → the model repeats the
dump → Cline cannot bind a text part.
**Confirmation:** the worker's `prompt-last.txt` (history must contain `<tool_call>`,
not `[[{`), plus the template itself from the GGUF (script in §5.3).
**Difference from the 9B stand:** there the template is `qwen35` with `<function=` — R475
turned on.

### H2. Window: 131072 per client × slots
**Mechanism:** with `parallel≥2` the total window = 262144 > ceiling `min(GGUF,
contextLengthMax, LB_NCTX_RELOAD_MAX_N_CTX)` → a physical refusal or an attempt to grow.
**Confirmation:** balancer log lines `R466`/`R472`/`R473` with numbers
(per-client, total, ceiling, slots) and `why_queued`; in the worker — `context_size`,
`parallel`.
**Needed:** `parallel`, `LB_NCTX_RELOAD_MAX_N_CTX`, `contextLength`/`contextLengthMax`
of the model profile, one "window" log line.

### H3. 131072 does not fit physically on A10
**Mechanism:** loading 131072 fails (OOM/timeout) → the worker retries → every turn
starts with a reload; the tool does not get applied in time.
**Confirmation:** worker log `async reload`/load fail, `vramFreeMB` before/after,
`/api/ps` (`context_size`), `/api/info` (`loadedModels` fluctuating).
**Needed:** model load log on A10 (one fragment) + `vramTotalMB`.

### H4. Window growth on every turn
**Mechanism:** R301/R385 (growth on stream/agent) triggers because the loaded
window is smaller than requested; a stream cannot be reloaded → 503 "started reloading" →
Cline retries → growth again.
**Confirmation:** repeated growth lines in the log with the same numbers and `202
accepted`; in the worker summary — `n_predict`, `budget_exhausted`, `elapsed_ms`.
**Needed:** 10–20 balancer log lines around one turn.

### H5. "Text loss" — three different causes
**H5a our R474 note:** if the model returned arguments as text, the client sees
"The model returned a tool call as TEXT instead of a call … file not created".
**H5b Cline context compaction:** after `Context compacted` the client may not find
part of the previous message (this is its internal part binding).
**H5c our output path:** hold/strip on the stream (R430/R471) could eat the tail.
**R482 (2026-11-10): fixed.** The cause of "answer in one huge chunk" was that
output holding was not released when the model template does not close the
reasoning channel: R190/R471 release the hold only on the closing marker. A guard was
added, `CPPWORKER_TOOLS_HOLD_MAX_SEC`/`..._MAX_BYTES`: after the limit the hold is
released and subsequent tokens go to the client normally. The turn summary gained
`hold_released`, `hold_released_ms`, `hold_released_bytes`, `first_content_ms`.
**H1 (R482): a call inside reasoning.** If the model puts a tool call inside the reasoning
block (including without a closing tag), the call is now searched there too:
`tool_calls_from_reasoning=true` in the summary, WARN "tool call found inside the reasoning
block".
**Confirmation:** worker summary (`streamed_content_bytes`, `emitted_len`,
`final_content_len`, `dumped_args_instead_of_call`, `tool_calls_from_reasoning`,
`hold_released*`, `first_content_ms`) against the text in Cline; byte-for-byte — only with
chunk tracing (see §4, `CPPWORKER_STREAM_TRACE`). **R483:** on the
balancer side the `request trace` line has `first_byte_ms` — if it is close to
`duration_ms`, the worker/balancer held the answer, not the client; worker events without
5xx (`hold_released`, `client_gone`, `client_cancelled`,
`unparsed_tool_markup`, `turn_retry`) are in the archive's `failures.json`.

**H5d (R485, 2026-11-10): reasoning hold is not released into `content`.**
Live archive from the second stand: assistant messages WITH `tool_calls` carried
`content_len=65109 / 18720 / 12113` with planning text ("Alright. Let me
check the target name…"). Mechanism: the R482 guard released the hold on timeout and
wrote everything after that as `content`; the client saved that as the previous model
answer, and the next turn started polluted — "loops into itself", tools apply worse
and worse. Now the guard does not release a hold caused by reasoning (an open block,
a marker at the start of output, a channel opened by the template per R471): the answer
goes in the terminal part of the turn, and reasoning is separated by regular parsing.
**Confirmation:** `hold_kept_reasoning=true` in the turn summary (and the
`hold_kept_reasoning` event in `failures.json`), `streamed_content_bytes`
close to zero with a non-empty `thinking_len`; in `request-last.json` of the NEXT turn,
assistant messages with `tool_calls` have `content_len` close to zero.
Emergency switch — `CPPWORKER_TOOLS_HOLD_RELEASE_REASONING=1`; visibility of
reasoning without polluting history — `CPPWORKER_TOOLS_THINKING=on`.

### H6. A call dropped as undeclared
**Mechanism:** R428/R468: the call is recognized, but the tool is not in the declared set
(Plan mode, another toolset) → the client gets an explanation, no file.
**Confirmation:** `reason=call_undeclared`, `dropped_tool_names={…}` in the worker log
and `unparsed-tool-calls.jsonl`.

### H7. Model weakness in tool-use — only after H0–H6
**Rule:** we move to this hypothesis when transport, window, prompt and the tool set
are ruled out and confirmed by artifacts. Otherwise this is exactly "blaming the
model".

---

## 4. What has already been done for diagnostics (R476, 2026-11-07)

> The section was originally a plan; below is the actual state. Everything listed
> works and is verified by tests (Go + WebUI) and on the stand.

### 4.1. End-to-end request identifier
The balancer issues `X-Request-ID` (or accepts one from the client), writes it into the
trace line and passes it to the worker (the mechanism existed since R376 — now it is
visible in the log on every turn). One line per request:

```
request trace request_id=… method=POST path=/api/chat status=200
              duration_ms=64201 bytes=18244 backend=cppworker-gpu
```

The worker has the same id in its summary:

```
/api/chat stream response summary ... request_id=… streamed_content_bytes=…
final_content_len=… tool_calls=… done_reason=… dumped_args_instead_of_call=…
```

Enable: `LB_REQUEST_TRACE=off|summary|full` (default `summary`).

### 4.2. Export in one archive
- Balancer: `GET /api/v1/diag/summary` — summary (versions, set/unset flags,
  `nctx_reload`, `nctx_ceiling`, model profiles with the effective window, cluster snapshot,
  queue statistics).
- Balancer: `GET /api/v1/diag/bundle` — zip: summary + balancer logs + for each
  worker its archive and `/api/info`.
- Worker: `GET /api/v1/cppworker/debug/bundle` — zip: `info.json`, `logs.txt`
  (ring buffer), `last-prompt.json`, `last-stream.json`, `prompt-last.txt`,
  `request-last.json`, `unparsed-tool-calls.jsonl`, `unparsed-ring.json`,
  `env.json` (allowlist), `README.txt`.
- WebUI: the **"Diagnostics"** page (`#diagnostics`) — blocks with a "copy block" button,
  the value is copied by click, and a "Download diagnostic archive" button.
  There are no secrets in the export (allowlists + tests for that).

### 4.3. Logging flags

| Flag | Meaning | Values |
|---|---|---|
| `LB_REQUEST_TRACE` | one `request trace` line per request | `off` / `summary` (default) / `full` |
| `LB_LOG_BUFFER_ENTRIES` | balancer log lines in memory (already existed, R390) | `0` … `50000` |
| `LB_LOG_HISTORY_DIR` | persistent directory for the JSONL journal of the previous/current session (R1097) | a path; empty = `<dir of LB_STATE_PATH>/logs` |
| `CPPWORKER_LOG_BUFFER_ENTRIES` | worker log lines in memory (new) | `0` … `50000` |
| `CPPWORKER_LOG_LEVEL` | worker log level without editing command | `debug` / `info` / `warn` / `error` |
| `CPPWORKER_DEBUG_PROMPT_FILE` | prompt dump path | a path (`/app/diag/prompt-last.txt`) |
| `CPPWORKER_DEBUG_REQUEST_FILE` | request body dump path | a path (`/app/diag/request-last.json`) |
| `CPPWORKER_DEBUG_TOOL_ARGS` | dump of outgoing call arguments | `0` / `1` |
| `LB_DIAG_RING` / `CPPWORKER_DIAG_RING` | aliases for buffer sizes (primary names take precedence) | a number / empty |
| `CPPWORKER_STREAM_TRACE` | chunks, bytes and sha256 of what was written — proof that "everything was sent" | `0` / `1` |
| `CPPWORKER_DIAG_KEEP_FILES` | how many previous dump versions to keep | `0` … `50` |

Time-filtered export: `GET /api/v1/diag/bundle?since=30m` (or RFC3339).
The filter trims its own log buffer and is passed to each worker; an unclear value
does not turn into an empty archive — a warning and the full set arrive.

All the listed variables are passed into `deployments/docker-compose.stack.yml`
and described in `.env.example` (the R274 guard no longer complains).

### 4.4. How to prove WHICH image is running (R486)

Half of the "the fix did not work" analyses are an old image in the container.
Since R486 the build identity is baked into the image, so the answer is provable, not
assumed from the stand's env:

| By what | What it shows |
|---|---|
| `identity.json` in the diagnostic archive | what is BAKED into the image (`env.json` shows what was PASSED into it); the file is in both the balancer archive and the worker archive |
| `/api/version` (`build`, `build_commit`, `build_commit_full`, `build_commit_date`, `build_date`, `build_author`, `build_image_tag`, `build_service`, `llama_commit`, `llama_date`, `rpc_proto`) | what the process says about itself; the worker now has the same fields as the balancer |
| `docker image inspect <image> --format '{{json .Config.Labels}}'` | `org.opencontainers.image.revision/.created/.version` and `ru.ollamalegion.git.commit`/`.image.tag` — a property of the image, no need to start the container |
| `docker run --rm --entrypoint sh <image> -c 'cat /app/identity.json'` | the baked manifest when the container does not start |
| `/api/v1/backends` → `workerCommit`/`workerVersion`/`workerBuildDate`/`workerRpcProto` and `workerReleaseMismatch` | which release the layout node was built from; `true` = the node is from a different release than the balancer (empty values do not overwrite known ones — the old image remains visible) |

Separately: a container whose binary and baked `/app/identity.json` do not match
(commit, presence of build date, service name) **does not start** — the log says
`FATAL: R486: image identity does not match the binary (...)`. This is not a parsing
defect, but proof that the image and the code inside it come from different builds:
rebuild, do not look for a cause in request logs. The check is `VerifyR486` in
`pkg/version/identity.go`, called on the first line of `main()`.


---

## 5. A10 checklist (what to send so the analysis is based on facts)

> A fast path: open the **"Diagnostics"** page in the WebUI → "Download diagnostic
> archive" and attach the file. It contains everything below, including worker
> archives. Manual collection below — if the page is unavailable.

1. `curl /api/version` on the balancer and `curl /api/info` on EVERY worker
   (`build_commit`, `llama_build`, `cuda_arch_ok`, `vramTotalMB`).
2. The stand `.env`, only these keys: `LB_NCTX_RELOAD_MAX_N_CTX`,
   `LB_NCTX_GROW_FOR_STREAM`, `LB_NCTX_GROW_FOR_AGENTS`, `LB_PREFLIGHT_EXACT_TOKENS`,
   `LB_AUTOLOAD*`, `CPPWORKER_MAX_N_PREDICT`, `CPPWORKER_TOOLS_THINKING`,
   `CUDA_ARCH`, `parallel` (or `/api/v1/cppworker/config/runtime`).
3. The model profile: `contextLength`, `contextLengthMax` for qwen3.8-27B.
4. **One failed turn, in full:** balancer log lines (window + backend selection +
   queue + reload) and worker log lines (load + `/api/chat` summary).
   Better as the archive from §4.2, as soon as it exists.
5. `prompt-last.txt` and `request-last.json` from the worker (`/app/diag/`) — there one can see
   the shape of the history and `num_ctx` from the Cline request.
6. Cline settings: Model Context Window, mode (Plan/Act), which task
   (the model is fixed per task), and the text Cline showed as "loss".

Command for the template (without loading the model, reading the GGUF only):

```bash
docker exec <worker> sh -c "head -c 40000000 '/app/models/<model>.gguf' > /tmp/h.gguf"
docker cp <worker>:/tmp/h.gguf ./h.gguf
python gguf_template.py h.gguf > chat_template.jinja   # script: docs/architecture/tools/
```

---

## 6. Debt: "a free backend, yet the request queues" (OpenAI surface)

Symptom: a new client through the OpenAI API gets queued although a free backend
that could load the model is nearby.

Likely mechanisms (checked from logs, not by guessing):

- **Q1.** Backend selection prefers a backend with the model loaded, even if all
  its slots are busy; a cold free backend does not enter the selection → queue.
- **Q2.** Autoload (`ensureModelLoaded*`) runs BEFORE enqueueing and loses by
  timeout, after which the request gets queued, although a load on a
  free backend could have started in parallel.
- **Q3.** For the OpenAI surface, autoload is disabled/not called, unlike the
  native one. Checked by the presence of `ensureModelLoaded` lines in the log for the same
  `X-Request-ID`.

What is needed for the analysis: the line `admission: request queued` with fields `why_queued`,
`rejected_backends` (R460) specifically for the OpenAI request, and the backend list at that
moment (loaded model, busy slots).

---

## 7. Order of work (proposal)

1. **Tooling** (§4): `X-Request-ID` + ring + bundle + flags. Without it, the
   next analysis will again be correspondence.
2. **A10 by the checklist** (§5): H0–H4 are closed by artifacts, not explanations.
3. **Queue debt** (§6) — after `X-Request-ID` exists, otherwise it cannot be proven.
4. Only then — fixes in the window/prompt based on a confirmed cause, with verification on
   both stands (9B and 27B) using the same scenario.
